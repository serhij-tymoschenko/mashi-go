package combiner

import (
	"context"
	"log"
	"sync"
	"time"
	"uuid"
)

const (
	// Most history writes running at once.
	maxHistoryWrites = 8
	// Time limit for one save, including the wait for a free write slot.
	historyTimeout = 30 * time.Second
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

	saveSlots chan struct{}  // limits concurrent history writes
	saves     sync.WaitGroup // pending saves, for Wait
}

// New creates a Renderer.
func New(pool *Pool, history History, fps int) *Renderer {
	return &Renderer{
		pool:      pool,
		history:   history,
		fps:       float64(fps),
		saveSlots: make(chan struct{}, maxHistoryWrites),
	}
}

// Wait blocks until all pending history saves have finished or timed out.
// Call it on shutdown, after new renders have stopped and before closing the database.
func (r *Renderer) Wait() {
	r.saves.Wait()
}

// saveHistory stores the result in the background. At most maxHistoryWrites saves run at once;
// a save that can't get a slot and finish within historyTimeout is dropped and logged.
func (r *Renderer) saveHistory(wallet string, data []byte) {
	if r == nil || r.history == nil || wallet == "" {
		return
	}

	// The caller keeps data, so the goroutine works on its own copy.
	image := make([]byte, len(data))
	copy(image, data)
	ts := time.Now() // render time, not save time

	r.saves.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
		defer cancel()

		select {
		case r.saveSlots <- struct{}{}:
			defer func() { <-r.saveSlots }()
		case <-ctx.Done():
			log.Printf("history: dropped save for wallet %s: no free slot within %s", wallet, historyTimeout)
			return
		}

		if err := r.history.AddHistory(ctx, uuid.New(), wallet, image, ts); err != nil {
			log.Printf("history: failed to save for wallet %s: %v", wallet, err)
		}
	})
}
