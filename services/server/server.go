package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"mashi-go/utils/config/constants"
)

const shutdownTimeout = 10 * time.Second

// StartServer serves HTTP until ctx is cancelled, then shuts down gracefully.
func StartServer(ctx context.Context, d Deps) error {
	srv := &http.Server{
		Addr:              ":" + constants.ServerPort,
		Handler:           SetupRouter(ctx, d),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
