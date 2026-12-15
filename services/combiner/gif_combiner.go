package combiner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"mashi-go/data/models/img"
	"mashi-go/utils/config/constants"

	"github.com/chromedp/chromedp"
)

const (
	keyHex          = "111214"
	keySimilarity   = "0.0001"
	captureTimeout  = 3 * time.Minute
	minFramesPerTab = 6

	// Each chunk (one ffmpeg + one gifsicle) gets at least this many runs. Lower = more chunks on
	// short GIFs, but every chunk starts with a full frame, so the file grows a little with each one.
	minRunsPerChunk = 2

	// Most chunks one GIF may encode at once.
	maxEncodeChunks = 12

	// format=rgba BEFORE colorkey so keyed pixels get alpha = 0.
	keyFilter  = "format=rgba,colorkey=0x" + keyHex + ":" + keySimilarity + ":0.0"
	paletteUse = "paletteuse=dither=bayer:bayer_scale=3:alpha_threshold=128"
)

// initJS is installed once per page, AFTER preparePage (which styles <img> elements).
// It replaces animated WebP <img> with canvases drawable at any time and exposes:
//
//	window.__sig(tMs)  -> string identifying which frame each layer shows (no drawing)
//	window.__seek(tMs) -> draws those frames
//
// It returns the duration (ms) of the longest animated layer, or 0 if none is animated.
const initJS = `
async () => {
  const isWebp = (b) => b.length > 12 &&
    String.fromCharCode(b[0], b[1], b[2], b[3]) === 'RIFF' &&
    String.fromCharCode(b[8], b[9], b[10], b[11]) === 'WEBP';

  // Decodes one layer. Returns null for anything that is not an animated WebP.
  const decodeLayer = async (img) => {
    const src = img.currentSrc || img.src;
    let bytes;
    try {
      bytes = new Uint8Array(await (await fetch(src)).arrayBuffer());
    } catch (e) { return null; }
    if (!isWebp(bytes)) return null;

    const dec = new ImageDecoder({ data: bytes, type: 'image/webp' });
    await dec.tracks.ready;
    const n = dec.tracks.selectedTrack.frameCount;
    if (n <= 1) { dec.close(); return null; }   // static WebP: leave the <img> alone

    const frames = [];
    let t = 0;
    for (let i = 0; i < n; i++) {
      const { image } = await dec.decode({ frameIndex: i });
      const dur = (image.duration || 100000) / 1000;   // microseconds -> ms
      frames.push({ start: t, end: t + dur, bitmap: await createImageBitmap(image) });
      t += dur;
      image.close();
    }
    dec.close();
    return { img, frames, total: t };
  };

  // All layers decode at the same time; frames within one layer must decode in order.
  const decoded = (await Promise.all(Array.from(document.images).map(decodeLayer))).filter(Boolean);

  // Swap in the canvases afterwards, in layer order, so styles are read from the untouched page.
  const items = decoded.map(({ img, frames, total }) => {
    const cs = getComputedStyle(img);
    const canvas = document.createElement('canvas');
    canvas.width = frames[0].bitmap.width;
    canvas.height = frames[0].bitmap.height;
    canvas.className = img.className;
    if (img.id) canvas.id = img.id;
    canvas.setAttribute('style', img.getAttribute('style') || '');
    for (const p of ['position', 'left', 'top', 'right', 'bottom', 'transform',
                     'transformOrigin', 'width', 'height', 'objectFit', 'objectPosition',
                     'zIndex', 'opacity', 'mixBlendMode', 'imageRendering', 'display', 'margin']) {
      canvas.style[p] = cs[p];
    }
    return { canvas, frames, total, img };
  });
  for (const it of items) it.img.replaceWith(it.canvas);

  // Make sure the remaining (static) images are decoded before the first screenshot.
  await Promise.all(Array.from(document.images).map(i => i.decode().catch(() => {})));

  const frameAt = (it, tMs) => {
    const t = it.total > 0 ? tMs % it.total : 0;
    for (let i = 0; i < it.frames.length; i++) {
      if (t >= it.frames[i].start && t < it.frames[i].end) return i;
    }
    return it.frames.length - 1;
  };

  window.__sig = (tMs) => items.map(it => frameAt(it, tMs)).join(',');

  window.__seek = async (tMs) => {
    for (const it of items) {
      const f = it.frames[frameAt(it, tMs)];
      const ctx = it.canvas.getContext('2d');
      ctx.clearRect(0, 0, it.canvas.width, it.canvas.height);
      ctx.drawImage(f.bitmap, 0, 0);
    }
    await new Promise(r => requestAnimationFrame(() => r()));
  };
  return Math.max(0, ...items.map(it => it.total));   // longest animation in ms
}`

// run is a stretch of consecutive output frames that look identical.
// frameIndex is the first frame ever rendered with this look, i.e. the PNG on disk.
type run struct {
	frameIndex int
	count      int
}

// Animation renders the layers (bottom to top) into a GIF. It lasts constants.MinDurSec seconds,
// or as long as the longest animated layer if that is longer.
//
// The first tab (the leader) plans the frames and captures. Up to maxCaptureTabs-1 helper tabs
// load the page at the same time and join the capture if they get a tab while frames are still
// left. All tabs are released as soon as the frames are on disk; encoding runs without a tab.
func (r *Renderer) Animation(ctx context.Context, layers []Layer, args img.Args, wallet string) ([]byte, error) {
	if len(layers) == 0 {
		return nil, errors.New("no layers to render")
	}
	if r.fps <= 0 {
		return nil, errors.New("invalid fps")
	}

	workDir, err := os.MkdirTemp("", "mashi-anim-")
	if err != nil {
		return nil, fmt.Errorf("animation: %w", err)
	}
	defer os.RemoveAll(workDir)

	files := func(base string) map[string]file { return jobFiles(base, layers, args, false) }

	var runs []run
	err = r.pool.withTab(ctx, captureTimeout, files,
		func(tabCtx context.Context, base string) error {
			var err error
			runs, err = r.captureFrames(ctx, tabCtx, base, files, args, workDir, hasAnimatedWebp(layers))
			return err
		})
	if err != nil {
		return nil, fmt.Errorf("animation: %w", err)
	}

	// The tab is back in the pool: encoding works only from the PNGs on disk.
	// ffmpeg and gifsicle use the caller's context, not the capture timeout.
	gifPath, err := encodeGif(ctx, runs, workDir, r.fps)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("animation: %w", ctx.Err())
		}
		// Never lose a render to the fast path: fall back to one unoptimized ffmpeg pass.
		log.Printf("animation: parallel encode failed, using single-pass GIF: %v", err)
		if gifPath, err = makeGif(ctx, runs, workDir, r.fps); err != nil {
			return nil, fmt.Errorf("animation: %w", err)
		}
	}
	result, err := os.ReadFile(gifPath)
	if err != nil {
		return nil, fmt.Errorf("animation: %w", err)
	}

	r.saveHistory(wallet, result)
	return result, nil
}

// captureJob is what the leader shares with its helper tabs. ready is closed once the plan
// fields are set, or when the leader gives up (then queue is nil).
type captureJob struct {
	ready    chan struct{}
	times    []float64
	queue    chan int      // frames not yet taken by any tab
	finished chan int      // frames a helper has written to disk
	slots    chan struct{} // one token per helper the plan has work for
	dir      string
}

// planned reports whether the leader has published the plan (or given up).
func (j *captureJob) planned() bool {
	select {
	case <-j.ready:
		return true
	default:
		return false
	}
}

// takeSlot claims one helper place in the plan. It fails when the plan needs no more helpers.
func (j *captureJob) takeSlot() bool {
	select {
	case <-j.slots: // nil when the leader gave up: never ready
		return true
	default:
		return false
	}
}

// captureFrames screenshots each distinct picture once, sharing the work with helper tabs,
// and returns the timeline as runs.
//
// Helpers start right away, so they load the page while the leader does, and are ready to capture
// as soon as the plan is made. Helpers the plan has no work for give their tab back.
//
// Deadlock-free by design: the leader never waits for a helper to get a tab or to load its page.
// Frames are handed out from a queue that the leader drains too; afterwards the leader waits only
// for frames a helper has already taken. Whatever a helper fails to write, the leader recaptures.
func (r *Renderer) captureFrames(
	ctx, tabCtx context.Context,
	base string,
	files func(base string) map[string]file,
	args img.Args,
	dir string,
	animated bool,
) ([]run, error) {
	job := &captureJob{ready: make(chan struct{}), dir: dir}
	publish := sync.OnceFunc(func() { close(job.ready) })
	defer publish() // the leader failed before planning: helpers see a nil queue and stop

	// helpCtx stops helpers (leader failed, or request gone); acquireCtx stops those still waiting
	// for a tab. On success helpers are not stopped: one still loading its page finishes and returns
	// its tab normally instead of having it closed.
	helpCtx, stopHelpers := context.WithCancel(ctx)
	acquireCtx, stopAcquiring := context.WithCancel(helpCtx)
	defer stopAcquiring()

	maxHelpers := 0
	if animated { // a still picture is one frame: no helper could ever get work
		maxHelpers = min(constants.MaxCaptureTabs, constants.MaxTabs) - 1
	}
	var wg sync.WaitGroup
	for range maxHelpers {
		wg.Go(func() { r.captureHelper(helpCtx, acquireCtx, files, args, job) })
	}
	helpersDone := make(chan struct{})
	go func() {
		wg.Wait()
		stopHelpers() // releases helpCtx once every helper has returned its tab
		close(helpersDone)
	}()

	fail := func(err error) ([]run, error) {
		stopHelpers()
		return nil, err
	}

	maxAnimMs, err := setupAnimPage(tabCtx, base, args)
	if err != nil {
		return fail(err)
	}

	duration := math.Max(constants.MinDurSec, maxAnimMs/1000)
	total := int(math.Round(duration * r.fps))
	times := make([]float64, total)
	for i := range times {
		times[i] = float64(i) * 1000 / r.fps
	}

	sigs, err := chromedp.Run(tabCtx, call[[]string]("ts => ts.map(t => window.__sig(t))", times))
	if err != nil {
		return fail(fmt.Errorf("plan frames: %w", err))
	}

	first := make(map[string]int) // signature -> first frame with that look
	var unique []int              // those first frames, ascending: the only ones captured
	for i, s := range sigs {
		if _, seen := first[s]; !seen {
			first[s] = i
			unique = append(unique, i)
		}
	}

	queue := make(chan int, len(unique))
	for _, i := range unique {
		queue <- i
	}
	close(queue)

	needed := min(maxHelpers, (len(unique)-1)/minFramesPerTab)
	slots := make(chan struct{}, needed)
	for range needed {
		slots <- struct{}{}
	}
	job.times, job.queue, job.slots = times, queue, slots
	job.finished = make(chan int, len(unique)) // never blocks a helper
	publish()
	if needed == 0 {
		stopAcquiring()
	}

	// The leader captures too, until the queue is empty.
	captured := make([]bool, len(sigs)) // owned by the leader
	missing := len(unique)
	for i := range queue {
		if err := captureFrame(tabCtx, i, times[i], dir); err != nil {
			return fail(err)
		}
		captured[i] = true
		missing--
	}
	stopAcquiring()

	// Collect the frames helpers took. Stop early once all are on disk, so a helper still loading
	// its page doesn't hold up the render; stop when no helper is left, to recapture what's missing.
	collect := func(i int) {
		if !captured[i] {
			captured[i] = true
			missing--
		}
	}
wait:
	for missing > 0 {
		select {
		case i := <-job.finished:
			collect(i)
		case <-helpersDone:
			for {
				select {
				case i := <-job.finished:
					collect(i)
				default:
					break wait
				}
			}
		case <-tabCtx.Done():
			return fail(tabCtx.Err())
		}
	}

	// A helper that failed may have taken frames it never wrote: capture those here.
	for _, i := range unique {
		if !captured[i] {
			if err := captureFrame(tabCtx, i, times[i], dir); err != nil {
				return fail(err)
			}
			captured[i] = true
		}
	}
	return buildRuns(sigs, first), nil
}

// captureHelper joins the capture on a tab of its own. It loads the page as soon as it has a tab,
// then captures from the queue if the plan has room for it.
// Its errors are only logged: the leader recaptures whatever it did not finish.
func (r *Renderer) captureHelper(
	ctx, acquireCtx context.Context,
	files func(base string) map[string]file,
	args img.Args,
	job *captureJob,
) {
	t, err := r.pool.acquire(acquireCtx)
	if err != nil {
		return // the queue was drained first, or the job was cancelled
	}
	// A tab that arrives after planning only loads the page if there is still work for it.
	early := !job.planned()
	if !early && (len(job.queue) == 0 || !job.takeSlot()) {
		r.pool.release(t, false)
		return
	}

	err = r.pool.runOnTab(ctx, t, captureTimeout, files, func(tabCtx context.Context, base string) error {
		if _, err := setupAnimPage(tabCtx, base, args); err != nil {
			return err
		}
		if early {
			select {
			case <-job.ready:
			case <-tabCtx.Done():
				return tabCtx.Err()
			}
			if !job.takeSlot() {
				return nil // the leader failed, or the plan needs fewer helpers
			}
		}
		for i := range job.queue {
			if err := captureFrame(tabCtx, i, job.times[i], job.dir); err != nil {
				return err
			}
			job.finished <- i
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		log.Printf("animation: helper tab failed, the leader recaptures its frames: %v", err)
	}
}

// hasAnimatedWebp reports whether any layer is an animated WebP (VP8X header with the animation
// flag). Only then can the capture need more than one frame, and so helper tabs.
func hasAnimatedWebp(layers []Layer) bool {
	for _, l := range layers {
		d := l.Data
		if len(d) > 20 && string(d[0:4]) == "RIFF" && string(d[8:12]) == "WEBP" &&
			string(d[12:16]) == "VP8X" && d[20]&0x02 != 0 {
			return true
		}
	}
	return false
}

// setupAnimPage loads the job page and installs initJS. It returns the longest animation in ms.
// preparePage must run while the layers are still <img> elements (it reads naturalWidth/Height),
// and before initJS, which replaces animated ones with canvases.
func setupAnimPage(tabCtx context.Context, base string, args img.Args) (float64, error) {
	err := chromedp.Do(tabCtx,
		load(base+"/index.html", args.ImageWidth, args.ImageHeight, false),
		preparePage(args),
	)
	if err != nil {
		return 0, fmt.Errorf("prepare page: %w", err)
	}
	maxAnimMs, err := chromedp.Run(tabCtx, call[float64](initJS, nil))
	if err != nil {
		return 0, fmt.Errorf("init animation: %w", err)
	}
	return maxAnimMs, nil
}

// captureFrame draws the page at tMs and saves a screenshot as frame i.
func captureFrame(tabCtx context.Context, i int, tMs float64, dir string) error {
	if err := chromedp.Do(tabCtx, call[chromedp.Void]("t => window.__seek(t)", tMs)); err != nil {
		return fmt.Errorf("seek frame %d: %w", i, err)
	}
	png, err := screenshot(tabCtx, true)
	if err != nil {
		return fmt.Errorf("capture frame %d: %w", i, err)
	}
	return os.WriteFile(filepath.Join(dir, frameName(i)), png, 0o600)
}

// buildRuns collapses consecutive frames with the same signature. A look that comes back later
// (loop wrap, ping-pong) is a separate run pointing at the same PNG.
func buildRuns(sigs []string, first map[string]int) []run {
	var runs []run
	start := 0
	for i := 1; i <= len(sigs); i++ {
		if i == len(sigs) || sigs[i] != sigs[start] {
			runs = append(runs, run{frameIndex: first[sigs[start]], count: i - start})
			start = i
		}
	}
	return runs
}

func frameName(i int) string { return fmt.Sprintf("%05d.png", i) }

// encodeGif builds the final GIF on several cores. One palette is made from every frame, then each
// chunk of runs is encoded by its own ffmpeg and optimized by its own gifsicle, and the chunks are
// joined. The palette is shared and Bayer dithering depends only on pixel position, so the result
// looks exactly like a single-pass encode.
func encodeGif(ctx context.Context, runs []run, dir string, fps float64) (string, error) {
	if len(runs) == 0 {
		return "", errors.New("no frames to encode")
	}

	palette := filepath.Join(dir, "palette.png")
	if err := makePalette(ctx, runs, dir, fps, palette); err != nil {
		return "", err
	}

	// GOMAXPROCS follows container CPU limits (Go 1.25+); NumCPU would report the host's cores.
	chunks := max(1, min(maxEncodeChunks, runtime.GOMAXPROCS(0), len(runs)/minRunsPerChunk))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	parts := make([]string, chunks)
	errs := make([]error, chunks)
	var wg sync.WaitGroup
	for i := range chunks {
		lo, hi := i*len(runs)/chunks, (i+1)*len(runs)/chunks
		wg.Go(func() {
			parts[i], errs[i] = encodeChunk(ctx, runs[lo:hi], i, i == chunks-1, palette, dir, fps)
			if errs[i] != nil {
				cancel() // no point finishing the other chunks
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return "", err
	}
	if chunks == 1 {
		return parts[0], nil
	}

	// Joining copies the already-optimized frames as they are; no -O here.
	output := filepath.Join(dir, "result-opt.gif")
	args := append([]string{"--no-warnings", "--loopcount=forever"}, parts...)
	if err := runCmd(ctx, "gifsicle", append(args, "-o", output)...); err != nil {
		return "", fmt.Errorf("join chunks: %w", err)
	}
	return output, nil
}

// makePalette builds one palette from all frames, as the single-pass filter graph does.
func makePalette(ctx context.Context, runs []run, dir string, fps float64, palette string) error {
	list := filepath.Join(dir, "frames.txt")
	if err := writeConcatList(list, runs, dir, fps); err != nil {
		return err
	}
	err := runCmd(ctx, "ffmpeg", "-y", "-threads", "0",
		"-f", "concat", "-safe", "0", "-i", list,
		"-filter_complex", "[0:v]"+keyFilter+",palettegen=max_colors=256:stats_mode=full:reserve_transparent=1",
		"-update", "1", "-frames:v", "1",
		palette)
	if err != nil {
		return fmt.Errorf("palette: %w", err)
	}
	return nil
}

// encodeChunk encodes runs with the shared palette and optimizes them with gifsicle.
func encodeChunk(
	ctx context.Context,
	runs []run,
	i int,
	last bool,
	palette, dir string,
	fps float64,
) (string, error) {
	list := filepath.Join(dir, fmt.Sprintf("chunk-%03d.txt", i))
	raw := filepath.Join(dir, fmt.Sprintf("chunk-%03d.gif", i))
	opt := filepath.Join(dir, fmt.Sprintf("chunk-%03d-opt.gif", i))

	if err := writeConcatList(list, runs, dir, fps); err != nil {
		return "", err
	}
	err := runCmd(ctx, "ffmpeg", "-y", "-threads", "1",
		"-f", "concat", "-safe", "0", "-i", list, "-i", palette,
		"-filter_complex", "[0:v]"+keyFilter+"[keyed];[keyed][1:v]"+paletteUse,
		"-fps_mode", "vfr",
		"-gifflags", "-offsetting-transdiff",
		"-loop", "0",
		raw)
	if err != nil {
		return "", fmt.Errorf("encode chunk %d: %w", i, err)
	}

	// --unoptimize makes every frame complete on its own before -O3 works on it.
	args := []string{"--unoptimize", constants.GifsicleOptimizeLevel, "--lossy=" + constants.GifsicleLossy,
		"--no-warnings", raw}
	// The list repeats its last picture so that picture keeps its duration. If ffmpeg turns the
	// repeat into an extra frame, only the final chunk may keep it, as a single-pass encode would.
	if !last {
		args = append(args, fmt.Sprintf("#0-%d", len(runs)-1))
	}
	args = append(args, "-o", opt)
	if err := runCmd(ctx, "gifsicle", args...); err != nil {
		return "", fmt.Errorf("optimize chunk %d: %w", i, err)
	}
	return opt, nil
}

// makeGif is the single-pass fallback: one ffmpeg, no gifsicle.
func makeGif(ctx context.Context, runs []run, dir string, fps float64) (string, error) {
	if len(runs) == 0 {
		return "", errors.New("no frames to encode")
	}

	gifPath := filepath.Join(dir, "result.gif")
	listPath := filepath.Join(dir, "frames.txt")
	if err := writeConcatList(listPath, runs, dir, fps); err != nil {
		return "", err
	}

	filter := "[0:v]" + keyFilter + ",split[stream][paletteSource];" +
		"[paletteSource]palettegen=max_colors=256:stats_mode=full:reserve_transparent=1[palette];" +
		"[stream][palette]" + paletteUse

	err := runCmd(ctx, "ffmpeg", "-y", "-threads", "0",
		"-f", "concat", "-safe", "0", "-i", listPath,
		"-filter_complex", filter,
		"-fps_mode", "vfr",
		"-gifflags", "-offsetting-transdiff",
		"-loop", "0",
		gifPath)
	return gifPath, err
}

// writeConcatList writes an ffmpeg concat list with one picture per run, each with its real duration.
func writeConcatList(path string, runs []run, dir string, fps float64) error {
	quoted := func(p string) string { return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'" }

	var list strings.Builder
	for _, x := range runs {
		fmt.Fprintf(&list, "file %s\nduration %.6f\n",
			quoted(filepath.Join(dir, frameName(x.frameIndex))), float64(x.count)/fps)
	}
	// The concat demuxer ignores the duration of the last entry unless the file is repeated.
	fmt.Fprintf(&list, "file %s\n", quoted(filepath.Join(dir, frameName(runs[len(runs)-1].frameIndex))))
	return os.WriteFile(path, []byte(list.String()), 0o600)
}

func runCmd(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		if len(out) > 2000 {
			out = out[len(out)-2000:]
		}
		return fmt.Errorf("%s: %w: %s", name, err, out)
	}
	return nil
}
