package converters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"mashi-go/data/models/img"
)

const (
	maxWidth       = 828
	maxHeight      = 1104
	convertTimeout = 120 * time.Second
)

const pillowScript = `
import sys
from PIL import Image, ImageSequence

src, dst = sys.argv[1], sys.argv[2]
max_w, max_h = int(sys.argv[3]), int(sys.argv[4])

with Image.open(src) as im:
    frames, durations = [], []
    for frame in ImageSequence.Iterator(im):
        durations.append(int(frame.info.get("duration", 100)))
        f = frame.convert("RGBA")
        f.thumbnail((max_w, max_h), Image.LANCZOS)
        frames.append(f)

frames[0].save(
    dst,
    "WEBP",
    save_all=len(frames) > 1,
    append_images=frames[1:],
    duration=durations,
    loop=0,
    lossless=True,
    quality=80,
    method=4,
)
`

// ConvertToWebp converts an image (static or animated) to WebP, scaled down to fit
// maxWidth x maxHeight. The conversion is killed if ctx is cancelled, so pass a context
// that outlives the HTTP request when the result is to be cached.
func ConvertToWebp(ctx context.Context, imageBytes []byte, imageType img.ImageType) ([]byte, error) {
	if len(imageBytes) == 0 {
		return nil, errors.New("empty image")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("pillow conversion canceled before start (declared=%s): %w", imageType, err)
	}

	inFile, err := os.CreateTemp("", "img_input_*.img")
	if err != nil {
		return nil, fmt.Errorf("create temp input file: %w", err)
	}
	inPath := inFile.Name()
	defer func() { _ = os.Remove(inPath) }()

	if _, err := inFile.Write(imageBytes); err != nil {
		_ = inFile.Close()
		return nil, fmt.Errorf("write temp input file: %w", err)
	}
	if err := inFile.Close(); err != nil {
		return nil, fmt.Errorf("close temp input file: %w", err)
	}

	outFile, err := os.CreateTemp("", "img_output_*.webp")
	if err != nil {
		return nil, fmt.Errorf("create temp output file: %w", err)
	}
	outPath := outFile.Name()
	_ = outFile.Close()
	defer func() { _ = os.Remove(outPath) }()

	runCtx, cancel := context.WithTimeout(ctx, convertTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		runCtx,
		"python3", "-I", "-c", pillowScript,
		inPath,
		outPath,
		strconv.Itoa(maxWidth),
		strconv.Itoa(maxHeight),
	)

	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	if err := cmd.Run(); err != nil {
		// Our own timeout fired.
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, fmt.Errorf("pillow conversion timed out after %v (declared=%s): %w", convertTimeout, imageType, err)
		}
		// The caller's context was cancelled (or hit its own deadline), so Go killed
		// the process. This is not a pillow failure.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("pillow conversion canceled (declared=%s): %w", imageType, ctxErr)
		}
		// Killed by something else, most likely the kernel's OOM killer.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf(
				"pillow conversion failed with exit code %d (declared=%s): %s: %w",
				exitErr.ExitCode(), imageType, output.String(), err,
			)
		}
		return nil, fmt.Errorf("run pillow conversion (declared=%s): %s: %w", imageType, output.String(), err)
	}

	result, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("read converted webp: %w", err)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("pillow produced an empty file (declared=%s): %s", imageType, output.String())
	}

	return result, nil
}
