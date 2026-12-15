package combiner

import (
	"context"
	"errors"
	"fmt"
	"mashi-go/utils/config/constants"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

const (
	// MaxTabs is the number of tabs, i.e. how many captures can run at once.
	// One GIF may use several of them (see maxCaptureTabs).

	// A tab is closed and reopened after this many jobs to cap renderer memory growth.
	maxUsesPerTab = 100

	// How long a released tab may take to navigate to about:blank before it is closed instead.
	blankTimeout = 5 * time.Second

	origin = "http://localhost"
)

// ErrPoolClosed is returned for jobs submitted after Close.
var ErrPoolClosed = errors.New("combiner: pool is closed")

// Pool owns one Chrome process with up to MaxTabs tabs.
// Chrome is launched lazily and relaunched if it died.
type Pool struct {
	allocOpts []chromedp.ExecAllocatorOption

	slots     chan *tab // holds the idle tabs; its capacity is the concurrency limit
	done      chan struct{}
	closeOnce sync.Once

	mu            sync.Mutex // guards the fields below
	browserCtx    context.Context
	browserCancel context.CancelFunc
	allocCancel   context.CancelFunc
	jobSeq        uint64
}

// tab is one slot of the pool. A slot is used by only one job at a time.
type tab struct {
	ctx    context.Context // nil until first use
	cancel context.CancelFunc
	uses   int

	mu    sync.Mutex // guards files, which the request listener reads
	files map[string]file
}

type file struct {
	contentType string
	body        []byte
}

// NewPool creates the pool. extra options are applied after the defaults,
// e.g. chromedp.ExecPath("/usr/bin/chromium").
func NewPool(extra ...chromedp.ExecAllocatorOption) *Pool {
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.Flag("headless", "new"),
		chromedp.NoSandbox,
		chromedp.Flag("disable-setuid-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true), // Docker: /dev/shm is often tiny and crashes Chrome
		chromedp.Flag("force-color-profile", "srgb"), // deterministic colors (matters for the colorkey)
		chromedp.Flag("disable-extensions", true),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-background-timer-throttling", true),
		chromedp.Flag("disable-renderer-backgrounding", true),
		chromedp.Flag("disable-backgrounding-occluded-windows", true),
		chromedp.Flag("mute-audio", true),
		// Headless Chrome paces frames at 60 Hz. Unpaced, each seek + screenshot returns as soon as
		// the frame is drawn instead of waiting for the next tick. Pixels are unchanged.
		chromedp.Flag("disable-gpu-vsync", true),
		chromedp.Flag("disable-frame-rate-limit", true),
		// Replaces the default disable-features value, so the defaults are repeated here.
		// BackForwardCache would keep finished job pages (and their decoded frames) in memory
		// after the tab navigates away.
		chromedp.Flag("disable-features", "site-per-process,Translate,BlinkGenPropertyTrees,BackForwardCache"),
	)

	p := &Pool{
		allocOpts: append(opts, extra...),
		slots:     make(chan *tab, constants.MaxTabs),
		done:      make(chan struct{}),
	}
	for range constants.MaxTabs {
		p.slots <- &tab{}
	}
	return p
}

// WarmUp launches Chrome and opens all tabs, so the first requests don't pay the startup cost.
// Call it once at application start.
func (p *Pool) WarmUp(ctx context.Context) error {
	var held []*tab
	defer func() {
		for _, t := range held {
			p.slots <- t
		}
	}()

	for len(held) < constants.MaxTabs {
		t, err := p.acquire(ctx)
		if err != nil {
			return err
		}
		held = append(held, t)
		if err := p.ensureTab(t); err != nil {
			return err
		}
	}
	return nil
}

// Close rejects new jobs, aborts running ones and stops Chrome.
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		close(p.done)
		p.stopBrowserLocked()
	})
}

func (p *Pool) acquire(ctx context.Context) (*tab, error) {
	select {
	case <-p.done:
		return nil, ErrPoolClosed
	default:
	}
	select {
	case t := <-p.slots:
		return t, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.done:
		return nil, ErrPoolClosed
	}
}

// release returns the slot. Before that, the tab leaves the job page so Chrome can free its
// memory. A tab whose job failed, or that cannot be emptied, is thrown away, because its state
// is unknown.
func (p *Pool) release(t *tab, failed bool) {
	t.setFiles(nil)
	if !failed && t.uses < maxUsesPerTab && !t.blank() {
		failed = true
	}
	if failed || t.uses >= maxUsesPerTab {
		t.close()
	}
	p.slots <- t // never blocks: there are exactly MaxTabs slots
}

// browser returns a healthy browser context, launching Chrome if needed.
func (p *Pool) browser() (context.Context, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	select {
	case <-p.done:
		return nil, ErrPoolClosed
	default:
	}
	if p.browserCtx != nil && p.browserCtx.Err() == nil {
		return p.browserCtx, nil // chromedp cancels this context when Chrome dies
	}
	p.stopBrowserLocked()

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), p.allocOpts...)
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	// The first run starts Chrome. It must not use a short-lived context, or Chrome would die with it.
	// Do with no steps only starts the browser and opens its first tab.
	if err := chromedp.Do(browserCtx); err != nil {
		browserCancel()
		allocCancel()
		return nil, fmt.Errorf("launch chrome: %w", err)
	}
	p.browserCtx, p.browserCancel, p.allocCancel = browserCtx, browserCancel, allocCancel
	return browserCtx, nil
}

func (p *Pool) stopBrowserLocked() {
	if p.browserCancel != nil {
		p.browserCancel()
		p.allocCancel()
		p.browserCtx, p.browserCancel, p.allocCancel = nil, nil, nil
	}
}

// ensureTab opens the slot's tab if it has none or if its tab (or browser) is gone.
func (p *Pool) ensureTab(t *tab) error {
	browserCtx, err := p.browser()
	if err != nil {
		return err
	}
	if t.ctx != nil && t.ctx.Err() == nil {
		return nil
	}
	t.close()

	// ctx is declared first because the listener below refers to it.
	var ctx context.Context
	var cancel context.CancelFunc
	// Each tab gets its own window. Tabs sharing a window are hidden except one, and hidden
	// pages get no animation frames, which stalls requestAnimationFrame and screenshots.
	// WithListener is installed before the tab's first command, so no paused request is missed.
	ctx, cancel = chromedp.NewContext(browserCtx,
		chromedp.WithNewWindow(true),
		chromedp.WithListener(func(ev any) {
			if e, ok := ev.(*fetch.EventRequestPaused); ok {
				go t.fulfill(ctx, e) // a listener must not run commands itself
			}
		}),
	)

	// The first command opens the tab.
	setup := func() error {
		if _, err := chromedp.Call(ctx, network.Enable, network.EnableParams{}); err != nil {
			return err
		}
		if _, err := chromedp.Call(ctx, network.SetCacheDisabled, network.SetCacheDisabledParams{CacheDisabled: true}); err != nil {
			return err
		}
		_, err := chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{
			Patterns: []*fetch.RequestPattern{{URLPattern: origin + "/*"}},
		})
		return err
	}
	if err := setup(); err != nil {
		cancel()
		return fmt.Errorf("set up tab: %w", err)
	}
	t.ctx, t.cancel, t.uses = ctx, cancel, 0
	return nil
}

// withTab waits for a free tab, serves files to it and runs fn.
// base is the URL prefix under which the files are reachable; it is unique per call.
// The context passed to fn is cancelled when ctx is.
func (p *Pool) withTab(
	ctx context.Context,
	timeout time.Duration,
	files func(base string) map[string]file,
	fn func(tabCtx context.Context, base string) error,
) error {
	t, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	return p.runOnTab(ctx, t, timeout, files, fn)
}

// runOnTab serves files to an already acquired tab, runs fn on it and releases the tab.
// Splitting this from acquire lets a caller stop waiting for a tab without disturbing a tab
// that is already working (see captureHelper).
func (p *Pool) runOnTab(
	ctx context.Context,
	t *tab,
	timeout time.Duration,
	files func(base string) map[string]file,
	fn func(tabCtx context.Context, base string) error,
) (err error) {
	ok := false
	defer func() { p.release(t, !ok) }() // also runs on panic

	if err := p.ensureTab(t); err != nil {
		return err
	}
	t.uses++

	p.mu.Lock()
	p.jobSeq++
	base := fmt.Sprintf("%s/job/%d", origin, p.jobSeq)
	p.mu.Unlock()
	t.setFiles(files(base))

	// Cancelling a context derived from the tab context stops the work but keeps the tab.
	jobCtx, cancel := context.WithTimeout(t.ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	if err := fn(jobCtx, base); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		// Close cancels the browser, which surfaces here as a generic context error.
		select {
		case <-p.done:
			return ErrPoolClosed
		default:
		}
		return err
	}
	ok = true
	return nil
}

func (t *tab) setFiles(files map[string]file) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.files = files
}

// blank navigates the tab away from the job page so Chrome can free its images, canvases and
// decoded animation frames. It reports whether the tab is still usable.
func (t *tab) blank() bool {
	if t.ctx == nil || t.ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(t.ctx, blankTimeout)
	defer cancel()
	return chromedp.Do(ctx, chromedp.Navigate("about:blank")) == nil
}

// fulfill answers an intercepted request from memory.
func (t *tab) fulfill(ctx context.Context, e *fetch.EventRequestPaused) {
	t.mu.Lock()
	f, found := t.files[strings.SplitN(e.Request.URL, "?", 2)[0]]
	t.mu.Unlock()

	params := fetch.FulfillRequestParams{RequestID: e.RequestID, ResponseCode: 404}
	if found {
		params.ResponseCode = 200
		params.ResponseHeaders = []*fetch.HeaderEntry{
			{Name: "Content-Type", Value: f.contentType},
			{Name: "Cache-Control", Value: "no-store"},
		}
		params.Body = f.body // []byte: the protocol encoding to base64 is done by cdproto
	}
	// An error here means the tab is gone; the job fails through its own context.
	_, _ = chromedp.Call(ctx, fetch.FulfillRequest, params)
}

func (t *tab) close() {
	if t.cancel != nil {
		t.cancel() // closes the target
	}
	t.ctx, t.cancel, t.uses = nil, nil, 0
}
