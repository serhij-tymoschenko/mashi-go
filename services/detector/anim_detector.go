package detector

import (
	"context"
	"log"
	"mashi-go/utils/config/constants"
	"sync"
	"sync/atomic"

	"mashi-go/data/models/mappers"
	"mashi-go/data/models/mashup"
	"mashi-go/data/network/apis"
	"mashi-go/data/network/dto"
	"mashi-go/utils/helpers"
)

// animIpfsRetries is how many times each asset is requested from IPFS.

type AnimDetector struct {
	ipfs *apis.IpfsApi
}

func NewAnimDetector(ipfs *apis.IpfsApi) *AnimDetector {
	return &AnimDetector{ipfs: ipfs}
}

// IsAnimated reports whether any of the notification's assets is an animated image.
// Assets are fetched concurrently; as soon as one is found animated, the remaining
// fetches are cancelled. Assets that fail to download are logged and ignored.
// The only error returned is the caller's context error.
func (d *AnimDetector) IsAnimated(ctx context.Context, n dto.NotifyDto) (bool, error) {
	assets := distinctByImage(mappers.GetAssets(n))
	if len(assets) == 0 {
		return false, nil
	}

	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var found atomic.Bool
	var wg sync.WaitGroup
	for _, asset := range assets {
		wg.Go(func() {
			data, err := d.ipfs.GetImageSrc(fetchCtx, asset.Image, constants.IpfsRetries)
			if err != nil {
				if fetchCtx.Err() == nil { // not just cancelled because another asset was animated
					log.Printf("anim detector: fetch %s: %v", asset.Image, err)
				}
				return
			}
			if helpers.IsImageAnimated(data).IsAnimated {
				found.Store(true)
				cancel()
			}
		})
	}
	wg.Wait()

	if found.Load() {
		return true, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// distinctByImage keeps the first asset for each image URL, in order.
func distinctByImage(assets []mashup.Asset) []mashup.Asset {
	seen := make(map[string]struct{}, len(assets))
	out := make([]mashup.Asset, 0, len(assets))
	for _, a := range assets {
		if _, dup := seen[a.Image]; dup {
			continue
		}
		seen[a.Image] = struct{}{}
		out = append(out, a)
	}
	return out
}
