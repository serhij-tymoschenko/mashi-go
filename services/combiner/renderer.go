package combiner

import (
	"context"
	"log"
	"time"
)

// History stores finished renders. Adapt your history DAO to it.
type History interface {
	AddHistory(ctx context.Context, wallet string, image []byte) error
}

// Renderer produces composites (PNG) and animations (GIF) using the shared Pool.
type Renderer struct {
	pool    *Pool
	history History // may be nil
	fps     float64
}

// New creates a Renderer. fps is the GIF playback rate (PLAYBACK_FPS in the Kotlin code).
func New(pool *Pool, history History, fps int) *Renderer {
	return &Renderer{pool: pool, history: history, fps: float64(fps)}
}

// saveHistory stores the result in the background, so the caller does not wait for the database.
func (r *Renderer) saveHistory(wallet string, data []byte) {
	if r.history == nil || wallet == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := r.history.AddHistory(ctx, wallet, data); err != nil {
			log.Printf("failed to save history for wallet %s: %v", wallet, err)
		}
	}()
}
