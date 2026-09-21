package main

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"

	"github.com/hivemind/backend/config"
	"github.com/hivemind/backend/pkg/grpcmiddleware"
)

// registerHealth adds the two probes an orchestrator needs:
//
//	/healthz — the process is up (liveness; never touches dependencies, so a database blip doesn't restart the pod)
//	/readyz  — it can serve traffic: Postgres and Redis answer within 2 s (readiness; a failing pod is taken out of rotation)
func registerHealth(mux *http.ServeMux, pool *pgxpool.Pool, rdb *redis.Client) {
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		w.Header().Set("Cache-Control", "no-store")
		if err := pool.Ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := rdb.Ping(ctx).Err(); err != nil {
			http.Error(w, "redis unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready"))
	})
}

// registerMetrics serves Prometheus metrics at /metrics, but only when METRICS_TOKEN is set (then the scraper
// must send it as a bearer token): metrics reveal traffic patterns, so they are never open by default.
func registerMetrics(mux *http.ServeMux, cfg config.Config) {
	if cfg.MetricsToken == "" {
		return
	}
	h := promhttp.HandlerFor(grpcmiddleware.Registry, promhttp.HandlerOpts{})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(cfg.MetricsToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}
