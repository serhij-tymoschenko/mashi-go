package repos

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"

	"mashi-go/data/db/daos"
	"mashi-go/data/models/composite"
	"mashi-go/data/models/download"
	"mashi-go/data/models/img"
	"mashi-go/data/models/mashup"
	"mashi-go/data/network/apis"
	"mashi-go/services/combiner"
	"mashi-go/utils/config/io"
	"mashi-go/utils/converters"
	"mashi-go/utils/helpers"
)

// ipfsMaxRetries is how many times one asset is requested from IPFS before giving up.
const ipfsMaxRetries = 3

// ErrNothingToRender is returned when a mashup has no traits, or none of its layers could be loaded.
var ErrNothingToRender = errors.New("image repo: no layers to render")

// ErrImageUnavailable means an image is not cached and could not be fetched, or its type is unknown.
var ErrImageUnavailable = errors.New("image repo: image unavailable")

type ImageRepo struct {
	renderer *combiner.Renderer
	images   *daos.ImageDao
	ipfs     *apis.IpfsApi
}

func NewImageRepo(renderer *combiner.Renderer, images *daos.ImageDao, ipfs *apis.IpfsApi) *ImageRepo {
	return &ImageRepo{renderer: renderer, images: images, ipfs: ipfs}
}

// GetAsset returns the asset's image: from the database if cached, otherwise from IPFS, after which
// it is converted (SVG fixed up, rasters to WebP) and cached. SVGs are recoloured on every call;
// the cached copy stays uncoloured.
func (r *ImageRepo) GetAsset(ctx context.Context, asset mashup.Asset, colors mashup.Colors) (img.ImageDetails, error) {
	name := strings.ToLower(asset.Name)
	url := asset.Image
	imageID := url[strings.LastIndex(url, "/")+1:]

	data, imageType, err := r.cached(ctx, imageID)
	if err != nil {
		return img.ImageDetails{}, fmt.Errorf("asset %q: read cache: %w", name, err)
	}
	if data == nil {
		data, imageType, err = r.fetchAndStore(ctx, url, imageID)
		if err != nil {
			return img.ImageDetails{}, fmt.Errorf("asset %q: %w", name, err)
		}
	}

	if imageType == img.Svg {
		data = helpers.ReplaceColors(data, colors.Base, colors.Eyes, colors.Hair)
	}
	return img.ImageDetails{Name: &name, Data: data, ImageType: imageType}, nil
}

// ImageType returns the stored type of the image. If it is not cached yet, the image is fetched
// from url, converted and cached first. ErrImageUnavailable means that fetch failed.
func (r *ImageRepo) ImageType(ctx context.Context, imageID, url string) (img.ImageType, error) {
	t, err := r.images.GetImageType(ctx, imageID)
	if err == nil && t != img.Unknown {
		return t, nil
	}
	if err != nil && !errors.Is(err, daos.ErrNotFound) {
		return img.Unknown, err
	}

	_, t, err = r.fetchAndStore(ctx, url, imageID)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return img.Unknown, ctxErr
		}
		return img.Unknown, fmt.Errorf("%w: %v", ErrImageUnavailable, err)
	}
	return t, nil
}

// cached returns the stored image, or nil data if there is no usable row.
func (r *ImageRepo) cached(ctx context.Context, imageID string) ([]byte, img.ImageType, error) {
	data, err := r.images.GetImage(ctx, imageID)
	if errors.Is(err, daos.ErrNotFound) {
		return nil, img.Unknown, nil
	}
	if err != nil {
		return nil, img.Unknown, err
	}
	if len(data) == 0 { // the data column is nullable
		return nil, img.Unknown, nil
	}

	t, err := r.images.GetImageType(ctx, imageID)
	if errors.Is(err, daos.ErrNotFound) {
		return nil, img.Unknown, nil
	}
	if err != nil {
		return nil, img.Unknown, err
	}
	if t == img.Unknown {
		return nil, img.Unknown, nil
	}
	return data, t, nil
}

// fetchAndStore downloads the image from IPFS, converts it for storage and caches it.
// A failed conversion keeps the original bytes; a failed cache write is logged, not returned.
func (r *ImageRepo) fetchAndStore(ctx context.Context, url, imageID string) ([]byte, img.ImageType, error) {
	log.Printf("Fetching from IPFS: %s", url)
	raw, err := r.ipfs.GetImageSrc(ctx, url, ipfsMaxRetries)
	if err != nil {
		return nil, img.Unknown, fmt.Errorf("fetch %s: %w", url, err)
	}

	imageType := helpers.GetImageType(raw)
	if imageType == img.Unknown {
		return nil, img.Unknown, fmt.Errorf("unknown image type for %s", url)
	}

	data, storeType := raw, imageType
	switch {
	case imageType == img.Svg:
		if fixed, err := converters.ProcessSvg(raw); err != nil {
			log.Printf("SVG correction failed for %s: %v", url, err)
		} else {
			data = fixed
		}
	case imageType != img.Webp:
		if webp, err := converters.ConvertToWebp(ctx, raw, imageType); err != nil {
			log.Printf("WebP conversion failed for %s: %v", url, err)
		} else {
			data, storeType = webp, img.Webp
		}
	}

	if err := r.images.AddImage(ctx, imageID, data, storeType); err != nil {
		log.Printf("caching image %s failed: %v", imageID, err)
	}
	return data, storeType, nil
}

// GetComposite renders the mashup as a PNG or a GIF. Traits that fail to load are skipped;
// if none load, ErrNothingToRender is returned.
func (r *ImageRepo) GetComposite(
	ctx context.Context,
	m mashup.Mashup,
	downloadType download.Type,
	wallet string,
	res img.Res,
) (*composite.Composite, error) {
	if len(m.Assets) == 0 {
		return nil, ErrNothingToRender
	}

	// Load all traits concurrently. Each goroutine writes only its own slot.
	loaded := make([]img.ImageDetails, len(m.Assets))
	var wg sync.WaitGroup
	for i, asset := range m.Assets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := r.GetAsset(ctx, asset, m.Colors)
			if err != nil {
				log.Printf("skipping trait: %v", err)
				return
			}
			loaded[i] = d
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// First loaded image per name, in trait order (like firstOrNull).
	// Failed traits keep the zero value, whose Name is nil.
	byName := make(map[string]img.ImageDetails, len(loaded))
	for _, d := range loaded {
		if d.Name == nil || len(d.Data) == 0 || d.ImageType == img.Unknown {
			continue
		}
		if _, dup := byName[*d.Name]; !dup {
			byName[*d.Name] = d
		}
	}

	// Layers in draw order; names without a loaded image are skipped.
	var layers []combiner.Layer
	for _, name := range io.GetAssetOrder() {
		d, ok := byName[name]
		if !ok {
			continue
		}
		layers = append(layers, combiner.Layer{ContentType: helpers.GetMime(d.ImageType), Data: d.Data})
	}
	if len(layers) == 0 {
		return nil, ErrNothingToRender
	}

	args := io.GetImageArgs(res)

	var out []byte
	var err error
	if downloadType == download.Png {
		out, err = r.renderer.Composite(ctx, layers, args, wallet)
	} else {
		out, err = r.renderer.Animation(ctx, layers, args, wallet)
	}
	if err != nil {
		return nil, err
	}
	return &composite.Composite{Bytes: out, Length: int64(len(out))}, nil
}

// GetImage is the backward-compatible helper: medium resolution, no history entry.
func (r *ImageRepo) GetImage(ctx context.Context, m mashup.Mashup, downloadType download.Type) ([]byte, error) {
	c, err := r.GetComposite(ctx, m, downloadType, "", img.Medium)
	if err != nil {
		return nil, err
	}
	return c.Bytes, nil
}
