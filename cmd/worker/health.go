package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

// A worker whose loop stopped turning (stuck database call, dead NATS connection) is up but useless; /healthz
// reports it so the orchestrator restarts it. Healthy = the outbox loop ran within the last 30 seconds.
const healthyWithin = 30 * time.Second

func serveHealth(ctx context.Context, port int, lastTick *atomic.Int64, logger *slog.Logger) {
	if port <= 0 {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		age := time.Since(time.Unix(lastTick.Load(), 0))
		if age > healthyWithin {
			http.Error(w, fmt.Sprintf("worker loop stalled for %s", age.Round(time.Second)), http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})
	srv := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("worker health server", "error", err)
		}
	}()
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
}
