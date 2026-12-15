package combiner

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"

	"mashi-go/data/models/img"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Layer is one image layer, as raw bytes plus its MIME type.
type Layer struct {
	ContentType string
	Data        []byte
}

// rgba is a colour whose alpha is always sent. cdp.RGBA leaves A out when it is 0, and Chrome then
// uses its default of 1 (opaque), so a "transparent" background would come out solid black.
type rgba struct {
	R int64   `json:"r"`
	G int64   `json:"g"`
	B int64   `json:"b"`
	A float64 `json:"a"`
}

// backgroundParams are the parameters of Emulation.setDefaultBackgroundColorOverride.
// A nil Color removes the override.
type backgroundParams struct {
	Color *rgba `json:"color,omitempty"`
}

var setBackground = cdp.Command[backgroundParams, cdp.Empty]{
	Method: emulation.CommandSetDefaultBackgroundColorOverride,
}

// A zero alpha is what makes the screenshot background transparent.
var transparentColor = rgba{R: 0, G: 0, B: 0, A: 0}

func prepareHTML(urls []string, width, height int, transparent bool) string {
	var tags strings.Builder
	for i, u := range urls {
		fmt.Fprintf(&tags, `<div style="position:absolute; inset:0; display:flex; align-items:center; justify-content:center; z-index:%d;">
    <img src="%s" style="width:100%%; height:100%%; object-fit:contain;" />
</div>
`, i, html.EscapeString(u))
	}

	background := "#" + keyHex
	if transparent {
		background = "transparent"
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<style>
    * { box-sizing: border-box; }
    img, canvas {
        /* Force smooth scaling across engines */
        image-rendering: auto;
        image-rendering: smooth;
    }
</style>
</head>
<body style="margin:0; width:%dpx; height:%dpx; background:%s; overflow:hidden;">
%s</body>
</html>`, width, height, background, tags.String())
}

// preparePageJS adds padding around layers whose aspect ratio is not the standard 0.75
// (trait-sized layers). It must run while the layers are still <img> elements.
// Broken images resolve instead of hanging forever (onerror).
const preparePageJS = `
(args) => {
    const imgs = Array.from(document.images);
    return Promise.all(
        imgs.map(img => img.complete
            ? Promise.resolve()
            : new Promise(res => { img.onload = res; img.onerror = res; }))
    ).then(() => {
        const padX = (args.imageWidth - args.traitWidth) / 2;
        const padY = (args.imageHeight - args.traitHeight) / 2;
        document.querySelectorAll('img').forEach(img => {
            if (!img.naturalHeight) return;
            const ratio = img.naturalWidth / img.naturalHeight;
            if (Math.abs(ratio - 0.75) > 0.01) {
                img.parentElement.style.padding = padY + 'px ' + padX + 'px';
            }
        });
    });
}`

// call evaluates the JS function fn with one JSON argument (nil for none), awaits any promise
// and decodes the result into T. Use chromedp.Void for a function whose result is not needed.
func call[T any](fn string, arg any) chromedp.Action[T] {
	return func(ctx context.Context, t *chromedp.Target) (T, error) {
		argJSON := []byte("")
		if arg != nil {
			var err error
			if argJSON, err = json.Marshal(arg); err != nil {
				var zero T
				return zero, err
			}
		}
		return chromedp.Evaluate[T](fmt.Sprintf("(%s)(%s)", fn, argJSON), chromedp.EvalAwaitPromise)(ctx, t)
	}
}

func preparePage(args img.Args) chromedp.Action[chromedp.Void] {
	return call[chromedp.Void](preparePageJS, map[string]int{
		"imageWidth":  args.ImageWidth,
		"imageHeight": args.ImageHeight,
		"traitWidth":  args.TraitWidth,
		"traitHeight": args.TraitHeight,
	})
}

// load sizes the viewport and opens url. Navigate waits for the load event, i.e. for all <img>.
// Tabs are reused, so every setting that differs between jobs is set explicitly here.
func load(url string, width, height int, transparent bool) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             int64(width),
			Height:            int64(height),
			DeviceScaleFactor: 1,
		})
		if err != nil {
			return err
		}

		var color *rgba // nil = remove the override
		if transparent {
			color = &transparentColor
		}
		if _, err := cdp.Call(ctx, t, setBackground, backgroundParams{Color: color}); err != nil {
			return err
		}

		_, err = chromedp.Navigate(url)(ctx, t)
		return err
	})
}

func screenshot(ctx context.Context, fast bool) ([]byte, error) {
	res, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{
		Format:           page.CaptureScreenshotFormatPng,
		OptimizeForSpeed: &fast, // faster, larger PNG; still lossless
	})
	if err != nil {
		return nil, err
	}
	return res.Data, nil
}
