package balancer

import (
	"context"
	"errors"
	"fmt"

	"mashi-go/data/models/composite"
	"mashi-go/data/models/download"
	"mashi-go/data/models/img"
	"mashi-go/data/models/mappers"
	"mashi-go/data/models/mashup"
	"mashi-go/data/network/apis"
	"mashi-go/data/network/dto"
	"mashi-go/data/repos"
	"mashi-go/utils/config/constants"
)

// ErrNoMashup is returned when the wallet has no mashup.
var ErrNoMashup = errors.New("balancer: no mashup for wallet")

// Colours used for animations rendered from a notification, which carries no colours of its own.
var defaultAnimColors = mashup.Colors{
	Base: "#A15A05",
	Eyes: "#C9C937",
	Hair: "#8E8EC1",
}

// ImageBalancer limits how many generations (asset loading plus rendering) run at once.
type ImageBalancer struct {
	mashit *apis.MashitApi
	repo   *repos.ImageRepo
	sem    chan struct{} // counting semaphore, capacity MaxGenerations
}

func NewImageBalancer(mashit *apis.MashitApi, repo *repos.ImageRepo) *ImageBalancer {
	return &ImageBalancer{
		mashit: mashit,
		repo:   repo,
		sem:    make(chan struct{}, constants.MaxGenerations),
	}
}

// getComposite waits for a free generation slot, then renders.
func (b *ImageBalancer) getComposite(
	ctx context.Context,
	m mashup.Mashup,
	downloadType download.Type,
	wallet string,
	res img.Res,
) (*composite.Composite, error) {
	select {
	case b.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-b.sem }()

	return b.repo.GetComposite(ctx, m, downloadType, wallet, res)
}

// QueueComposite fetches the wallet's latest mashup and renders it.
// It returns ErrNoMashup if the wallet has none.
func (b *ImageBalancer) QueueComposite(
	ctx context.Context,
	wallet string,
	res img.Res,
	downloadType download.Type,
) (*composite.Composite, error) {
	d, err := b.mashit.GetMashup(ctx, wallet)
	if err != nil {
		return nil, fmt.Errorf("balancer: %w", err)
	}
	if d == nil {
		return nil, ErrNoMashup
	}

	c, err := b.getComposite(ctx, mappers.ToMashup(*d), downloadType, wallet, res)
	if err != nil {
		return nil, fmt.Errorf("balancer: %w", err)
	}
	return c, nil
}

// QueueAnim renders the notification's assets as a small GIF with the default colours.
// No history entry is saved.
func (b *ImageBalancer) QueueAnim(ctx context.Context, n dto.NotifyDto) ([]byte, error) {
	m := mashup.Mashup{
		Colors: defaultAnimColors,
		Assets: mappers.GetAssets(n),
	}

	c, err := b.getComposite(ctx, m, download.Gif, "", img.Small)
	if err != nil {
		return nil, fmt.Errorf("balancer: %w", err)
	}
	return c.Bytes, nil
}
