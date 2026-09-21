package grpcmiddleware

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

var (
	grpcRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "hivemind_grpc_requests_total", Help: "gRPC calls by method and status code.",
	}, []string{"method", "code"})
	grpcLatency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "hivemind_grpc_request_seconds", Help: "gRPC call duration.", Buckets: prometheus.DefBuckets,
	}, []string{"method"})
)

// Registry holds HiveMind's metrics (served at /metrics on the HTTP port, see cmd/api).
var Registry = func() *prometheus.Registry {
	r := prometheus.NewRegistry()
	r.MustRegister(grpcRequests, grpcLatency)
	return r
}()

// MetricsUnaryInterceptor counts calls and times them. Place it first so it sees everything.
func MetricsUnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		grpcRequests.WithLabelValues(info.FullMethod, status.Code(err).String()).Inc()
		grpcLatency.WithLabelValues(info.FullMethod).Observe(time.Since(start).Seconds())
		return resp, err
	}
}
