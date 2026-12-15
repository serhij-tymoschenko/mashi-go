package combiner

import (
	"context"
	"log"
	"time"
	"uuid"
)

// History stores finished renders.
type History interface {
	AddHistory(ctx context.Context, id uuid.UUID, wallet string, image []byte, ts time.Time) error
}

// Renderer produces composites (PNG) and animations (GIF).
type Renderer struct {
	pool    *Pool
	history History
	fps     float64
}

// New creates a Renderer.
func New(pool *Pool, history History, fps int) *Renderer {
	return &Renderer{
		pool:    pool,
		history: history,
		fps:     float64(fps),
	}
}

// saveHistory stores the result in the background.
func (r *Renderer) saveHistory(wallet string, data []byte) {
	if r == nil || r.history == nil || wallet == "" {
		return
	}

	// Copy image data before starting the goroutine.
	image := make([]byte, len(data))
	copy(image, data)

	go func() {
		ctx, cancel := context.WithTimeout(
			context.Background(),
			30*time.Second,
		)
		defer cancel()

		err := r.history.AddHistory(
			ctx,
			uuid.New(),
			wallet,
			image,
			time.Now(),
		)

		if err != nil {
			log.Printf(
				"failed to save history for wallet %s: %v",
				wallet,
				err,
			)
		}
	}()
}
