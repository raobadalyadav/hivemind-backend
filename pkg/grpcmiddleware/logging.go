package grpcmiddleware

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type callKey struct{}

// call is what the logger learns about a request while it runs: the auth interceptor (which runs after the
// logger) fills in who called.
type call struct{ userID string }

func noteUser(ctx context.Context, userID string) {
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		c.userID = userID
	}
}

// LoggingUnaryInterceptor logs every call with a request id (the caller's x-request-id, or a fresh one — also
// returned as a response header so a support ticket can quote it), the signed-in user, status code and duration.
// Place it before auth so it also sees the calls auth refuses.
func LoggingUnaryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		start := time.Now()
		requestID := ""
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			if v := md.Get("x-request-id"); len(v) > 0 && len(v[0]) <= 64 {
				requestID = v[0]
			}
		}
		if requestID == "" {
			requestID = uuid.NewString()
		}
		_ = grpc.SetHeader(ctx, metadata.Pairs("x-request-id", requestID))
		c := &call{}
		resp, err := handler(context.WithValue(ctx, callKey{}, c), req)
		logger.Info("grpc request",
			"request_id", requestID,
			"method", info.FullMethod,
			"user_id", c.userID,
			"code", status.Code(err).String(),
			"duration_ms", time.Since(start).Milliseconds(),
			"error", errString(err),
		)
		return resp, err
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
