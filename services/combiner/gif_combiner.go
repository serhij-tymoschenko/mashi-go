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

  const items = [];
  for (const img of Array.from(document.images)) {
    const src = img.currentSrc || img.src;
    let bytes;
    try {
      bytes = new Uint8Array(await (await fetch(src)).arrayBuffer());
    } catch (e) { continue; }
    if (!isWebp(bytes)) continue;

    const dec = new ImageDecoder({ data: bytes, type: 'image/webp' });
    await dec.tracks.ready;
    const n = dec.tracks.selectedTrack.frameCount;
    if (n <= 1) { dec.close(); continue; }   // static WebP: leave the <img> alone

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
    img.replaceWith(canvas);
    items.push({ canvas, frames, total: t });
  }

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
// The first tab (the leader) plans the frames, captures, and encodes. Up to maxCaptureTabs-1
// helper tabs join the capture if they can get a tab while frames are still left.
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

	var result []byte
	err = r.pool.withTab(ctx, captureTimeout, files,
		func(tabCtx context.Context, base string) error {
			runs, err := r.captureFrames(ctx, tabCtx, base, files, args, workDir)
			if err != nil {
				return err
			}
			// ffmpeg and gifsicle use the caller's context, not the capture timeout.
			raw, err := makeGif(ctx, runs, workDir, r.fps)
			if err != nil {
				return err
			}
			result, err = os.ReadFile(optimizeGif(ctx, raw, workDir))
			return err
		})
	if err != nil {
		return nil, fmt.Errorf("animation: %w", err)
	}

	r.saveHistory(wallet, result)
	return result, nil
}

// captureFrames screenshots each distinct picture once, sharing the work with helper tabs,
// and returns the timeline as runs.
//
// Deadlock-free by design: the leader never waits for a helper to get a tab. Frames are handed out
// from a queue that the leader drains too, so it only ever waits for helpers that already hold a
// tab and are busy; helpers still waiting for a tab are cancelled once the queue is empty.
func (r *Renderer) captureFrames(
	ctx, tabCtx context.Context,
	base string,
	files func(base string) map[string]file,
	args img.Args,
	dir string,
) ([]run, error) {
	maxAnimMs, err := setupAnimPage(tabCtx, base, args)
	if err != nil {
		return nil, err
	}

	duration := math.Max(constants.MinDurSec, maxAnimMs/1000)
	total := int(math.Round(duration * r.fps))
	times := make([]float64, total)
	for i := range times {
		times[i] = float64(i) * 1000 / r.fps
	}

	sigs, err := chromedp.Run(tabCtx, call[[]string]("ts => ts.map(t => window.__sig(t))", times))
	if err != nil {
		return nil, fmt.Errorf("plan frames: %w", err)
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
	done := make([]bool, len(sigs)) // done[i]: frame i is on disk. Each index has one writer.

	// helpCtx stops helpers mid-capture (leader failed); acquireCtx stops those still waiting for a tab.
	helpCtx, stopHelpers := context.WithCancel(ctx)
	defer stopHelpers()
	acquireCtx, stopAcquiring := context.WithCancel(helpCtx)
	defer stopAcquiring()

	helpers := min(min(constants.MaxCaptureTabs, constants.MaxTabs)-1, (len(unique)-1)/minFramesPerTab)
	var wg sync.WaitGroup
	for range helpers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.captureHelper(helpCtx, acquireCtx, files, args, times, queue, done, dir)
		}()
	}

	leaderErr := captureQueue(tabCtx, queue, times, done, dir)
	stopAcquiring()
	if leaderErr != nil {
		stopHelpers()
	}
	wg.Wait()
	if leaderErr != nil {
		return nil, leaderErr
	}

	// A helper that failed may have taken frames it never wrote: capture those here.
	for _, i := range unique {
		if !done[i] {
			if err := captureFrame(tabCtx, i, times[i], dir); err != nil {
				return nil, err
			}
			done[i] = true
		}
	}
	return buildRuns(sigs, first), nil
}

// captureHelper joins the capture on a tab of its own, if it gets one while frames are left.
// Its errors are only logged: the leader recaptures whatever it did not finish.
func (r *Renderer) captureHelper(
	ctx, acquireCtx context.Context,
	files func(base string) map[string]file,
	args img.Args,
	times []float64,
	queue <-chan int,
	done []bool,
	dir string,
) {
	t, err := r.pool.acquire(acquireCtx)
	if err != nil {
		return // the queue was drained first, or the job was cancelled
	}
	if len(queue) == 0 {
		r.pool.release(t, false)
		return
	}

	err = r.pool.runOnTab(ctx, t, captureTimeout, files, func(tabCtx context.Context, base string) error {
		if _, err := setupAnimPage(tabCtx, base, args); err != nil {
			return err
		}
		return captureQueue(tabCtx, queue, times, done, dir)
	})
	if err != nil && ctx.Err() == nil {
		log.Printf("animation: helper tab failed, the leader recaptures its frames: %v", err)
	}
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

// captureQueue captures frames from the queue until it is empty.
func captureQueue(tabCtx context.Context, queue <-chan int, times []float64, done []bool, dir string) error {
	for i := range queue {
		if err := captureFrame(tabCtx, i, times[i], dir); err != nil {
			return err
		}
		done[i] = true
	}
	return nil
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

// makeGif encodes one picture per run with the concat demuxer, so each keeps its real duration.
func makeGif(ctx context.Context, runs []run, dir string, fps float64) (string, error) {
	if len(runs) == 0 {
		return "", errors.New("no frames to encode")
	}

	gifPath := filepath.Join(dir, "result.gif")
	listPath := filepath.Join(dir, "frames.txt")

	quoted := func(p string) string { return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'" }

	var list strings.Builder
	for _, x := range runs {
		fmt.Fprintf(&list, "file %s\nduration %.6f\n",
			quoted(filepath.Join(dir, frameName(x.frameIndex))), float64(x.count)/fps)
	}
	// The concat demuxer ignores the duration of the last entry unless the file is repeated.
	fmt.Fprintf(&list, "file %s\n", quoted(filepath.Join(dir, frameName(runs[len(runs)-1].frameIndex))))
	if err := os.WriteFile(listPath, []byte(list.String()), 0o600); err != nil {
		return "", err
	}

	// format=rgba BEFORE colorkey so keyed pixels get alpha = 0.
	filter := "[0:v]format=rgba,colorkey=0x" + keyHex + ":" + keySimilarity + ":0.0,split[stream][paletteSource];" +
		"[paletteSource]palettegen=max_colors=256:stats_mode=full:reserve_transparent=1[palette];" +
		"[stream][palette]paletteuse=dither=bayer:bayer_scale=3:alpha_threshold=128"

	err := runCmd(ctx, "ffmpeg", "-y", "-threads", "0",
		"-f", "concat", "-safe", "0", "-i", listPath,
		"-filter_complex", filter,
		"-fps_mode", "vfr",
		"-gifflags", "-offsetting-transdiff",
		"-loop", "0",
		gifPath)
	return gifPath, err
}

// optimizeGif runs lossy gifsicle. If it is missing, fails or produces a larger file,
// the original is used, so this step can never break or bloat a render.
func optimizeGif(ctx context.Context, input, dir string) string {
	output := filepath.Join(dir, "result-opt.gif")
	err := runCmd(ctx, "gifsicle", constants.GifsicleOptimizeLevel, "--lossy="+constants.GifsicleLossy,
		"--no-warnings", input, "-o", output)
	if err != nil {
		log.Printf("gifsicle optimization failed, using unoptimized GIF: %v", err)
		return input
	}
	in, inErr := os.Stat(input)
	out, outErr := os.Stat(output)
	if inErr != nil || outErr != nil || out.Size() == 0 || out.Size() >= in.Size() {
		return input
	}
	return output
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
