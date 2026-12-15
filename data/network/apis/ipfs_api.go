package apis

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mashi-go/utils/config/constants"
	"mashi-go/utils/helpers/network"
	"net/http"
	"strings"
	"sync"
	"time"
)

var ErrNotFound = errors.New("ipfs: resource not found")

const (
	minRequestInterval = 250 * time.Millisecond // max 4 request starts per second
	maxRetryDelay      = 10 * time.Second
)

var htmlSignatures = []string{"<!doctype", "<html", "<head"}

type IpfsApi struct {
	client *http.Client

	sem   chan struct{} // counting semaphore
	rlMu  sync.Mutex
	lastT time.Time
}

func NewIpfsApi(client *http.Client) *IpfsApi {
	return &IpfsApi{
		client: client,
		sem:    make(chan struct{}, constants.MaxIpfsRequests),
	}
}

func (a *IpfsApi) GetImageSrc(ctx context.Context, imageURL string, maxRetries int) ([]byte, error) {
	if maxRetries < 0 {
		maxRetries = 0
	}

	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		data, err := a.fetchOnce(ctx, imageURL)
		if err == nil && data != nil {
			return data, nil
		}
		if errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			lastErr = err
			log.Printf("Attempt %d failed for %s: %v", attempt+1, imageURL, err)
		}

		if attempt < maxRetries-1 {
			if err := sleep(ctx, retryDelay(attempt)); err != nil {
				return nil, err
			}
		}
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("ipfs: no valid response for %s after %d attempts", imageURL, maxRetries)
	}
	return nil, lastErr
}

func (a *IpfsApi) fetchOnce(ctx context.Context, imageURL string) ([]byte, error) {

	select {
	case a.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-a.sem }()

	if err := a.waitForRateLimit(ctx); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, network.FormatURL(imageURL), nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		if isHTMLResponse(body) {
			return nil, nil
		}
		return body, nil
	case http.StatusNotFound:
		return nil, ErrNotFound
	default:
		return nil, nil
	}
}

func (a *IpfsApi) waitForRateLimit(ctx context.Context) error {
	a.rlMu.Lock()
	defer a.rlMu.Unlock()

	if remaining := minRequestInterval - time.Since(a.lastT); remaining > 0 {
		if err := sleep(ctx, remaining); err != nil {
			return err
		}
	}
	a.lastT = time.Now()
	return nil
}

func retryDelay(attempt int) time.Duration {
	d := time.Second << uint(attempt)
	if d > maxRetryDelay || d <= 0 {
		return maxRetryDelay
	}
	return d
}

func isHTMLResponse(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	n := min(len(b), 50)
	sample := strings.ToLower(strings.TrimSpace(string(bytes.TrimSpace(b[:n]))))
	for _, sig := range htmlSignatures {
		if strings.HasPrefix(sample, sig) {
			return true
		}
	}
	return false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
