package combiner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mashi-go/data/models/img"

	"github.com/chromedp/chromedp"
)

const compositeTimeout = 60 * time.Second

// firstFrameJS replaces animated images with a PNG of their first frame.
// Unsupported formats and decoding failures retain their original source.
const firstFrameJS = `
async () => {
	if (!('ImageDecoder' in window)) return;

	const imgs = Array.from(document.images);

	await Promise.all(imgs.map(async img => {
		const originalSrc = img.src;
		let objectURL = null;
		let decoder = null;
		let decodedImage = null;

		try {
			const res = await fetch(originalSrc);
			if (!res.ok || !res.body) return;

			const type = (res.headers.get('content-type') || '')
				.split(';')[0]
				.trim()
				.toLowerCase();

			if (!type || !(await ImageDecoder.isTypeSupported(type))) {
				return;
			}

			decoder = new ImageDecoder({
				data: res.body,
				type
			});

			const result = await decoder.decode({ frameIndex: 0 });
			decodedImage = result.image;

			const canvas = document.createElement('canvas');
			canvas.width = decodedImage.displayWidth;
			canvas.height = decodedImage.displayHeight;

			const context = canvas.getContext('2d');
			if (!context) return;

			context.drawImage(decodedImage, 0, 0);

			const blob = await new Promise(resolve => {
				canvas.toBlob(resolve, 'image/png');
			});

			if (!blob) return;

			objectURL = URL.createObjectURL(blob);
			img.src = objectURL;

			await img.decode();

		} catch (e) {
			if (objectURL) {
				img.src = originalSrc;
			}
		} finally {
			if (decodedImage) {
				try { decodedImage.close(); } catch (_) {}
			}

			if (decoder) {
				try { decoder.close(); } catch (_) {}
			}

			if (objectURL) {
				URL.revokeObjectURL(objectURL);
			}
		}
	}));
}
`

// decodeJS waits for all images to decode and returns the broken count.
const decodeJS = `
async () => {
	const imgs = Array.from(document.images);

	await Promise.all(
		imgs.map(img => img.decode().catch(() => {}))
	);

	await new Promise(resolve =>
		requestAnimationFrame(() =>
			requestAnimationFrame(resolve)
		)
	);

	return imgs.filter(img =>
		!(img.complete &&
		  img.naturalWidth > 0 &&
		  img.naturalHeight > 0)
	).length;
}
`

// Composite stacks image layers from bottom to top into a transparent PNG.
func (r *Renderer) Composite(
	ctx context.Context,
	layers []Layer,
	args img.Args,
	wallet string,
) ([]byte, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("renderer or pool is nil")
	}

	if ctx == nil {
		return nil, errors.New("context is nil")
	}

	if len(layers) == 0 {
		return nil, errors.New("no layers to render")
	}

	if args.ImageWidth <= 0 || args.ImageHeight <= 0 {
		return nil, errors.New("invalid image dimensions")
	}

	if args.TraitWidth <= 0 || args.TraitHeight <= 0 {
		return nil, errors.New("invalid trait dimensions")
	}

	for i, layer := range layers {
		if len(layer.Data) == 0 {
			return nil, fmt.Errorf("layer %d has empty data", i)
		}
		if layer.ContentType == "" {
			return nil, fmt.Errorf("layer %d has empty content type", i)
		}
	}

	var result []byte

	err := r.pool.withTab(
		ctx,
		compositeTimeout,
		func(base string) map[string]file {
			return jobFiles(base, layers, args, true)
		},
		func(tabCtx context.Context, base string) error {
			// Load the document and extract first frames before layout.
			if err := chromedp.Do(
				tabCtx,
				load(
					base+"/index.html",
					args.ImageWidth,
					args.ImageHeight,
					true,
				),
				call[chromedp.Void](firstFrameJS, nil),
			); err != nil {
				return fmt.Errorf("load images: %w", err)
			}

			broken, err := chromedp.Run(tabCtx, call[int](decodeJS, nil))
			if err != nil {
				return fmt.Errorf("decode images: %w", err)
			}
			if broken > 0 {
				return fmt.Errorf(
					"%d image(s) failed to load",
					broken,
				)
			}

			// Apply trait-based padding after image dimensions are known.
			if err := chromedp.Do(tabCtx, preparePage(args)); err != nil {
				return fmt.Errorf("prepare page: %w", err)
			}

			broken, err = chromedp.Run(tabCtx, call[int](decodeJS, nil))
			if err != nil {
				return fmt.Errorf("decode images after preparePage: %w", err)
			}
			if broken > 0 {
				return fmt.Errorf(
					"%d image(s) failed to load after preparePage",
					broken,
				)
			}

			// Assign to the outer result: a ":=" here would shadow it and Composite
			// would return an empty image with no error.
			shot, err := screenshot(tabCtx, false)
			if err != nil {
				return fmt.Errorf("capture screenshot: %w", err)
			}

			if len(shot) == 0 {
				return errors.New("empty screenshot")
			}

			result = shot
			return nil
		},
	)

	if err != nil {
		return nil, fmt.Errorf("composite: %w", err)
	}

	r.saveHistory(wallet, result)

	return result, nil
}

// jobFiles creates the HTML document and in-memory image files.
func jobFiles(
	base string,
	layers []Layer,
	args img.Args,
	transparent bool,
) map[string]file {
	files := make(map[string]file, len(layers)+1)

	urls := make([]string, len(layers))

	for i, layer := range layers {
		url := fmt.Sprintf("%s/img/%d", base, i)

		urls[i] = url
		files[url] = file{
			contentType: layer.ContentType,
			body:        layer.Data,
		}
	}

	html := prepareHTML(
		urls,
		args.ImageWidth,
		args.ImageHeight,
		transparent,
	)

	files[base+"/index.html"] = file{
		contentType: "text/html; charset=utf-8",
		body:        []byte(html),
	}

	return files
}
