package grpcmiddleware

import (
	"context"
	"log/slog"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// auditedHere are staff actions whose own packages don't write an audit row; the interceptor does it for them.
// (The AdminService RPCs write theirs in the same transaction as the change, which is stronger.)
var auditedHere = map[string]string{
	"/social.v1.PaymentService/RefundPayment":         "refund_payment",
	"/social.v1.ModerationService/ResolveCase":        "resolve_case",
	"/social.v1.AdminService/CreateCoupon":            "create_coupon",
	"/social.v1.AdminService/DeactivateCoupon":        "deactivate_coupon",
	"/social.v1.NotificationService/SendNotification": "send_notification",
}

// AuditRecorder stores one audit row (audit_logs) — see cmd/api.
type AuditRecorder func(ctx context.Context, actorID, action, subjectID string, details []byte) error

// StaffAuditInterceptor records who did what after one of the auditedHere RPCs succeeds. Place it after auth.
func StaffAuditInterceptor(record AuditRecorder, logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		action, ok := auditedHere[info.FullMethod]
		if err != nil || !ok {
			return resp, err
		}
		actorID, _ := UserIDFromContext(ctx)
		var details []byte
		subject := ""
		if m, isMsg := req.(proto.Message); isMsg {
			details, _ = protojson.Marshal(m)
			subject = subjectOf(m)
		}
		if rerr := record(ctx, actorID, action, subject, details); rerr != nil {
			// the action already happened; the failure must be loud, not silent
			logger.Error("AUDIT ROW NOT WRITTEN", "action", action, "actor", actorID, "subject", subject, "error", rerr)
		}
		return resp, err
	}
}

// subjectOf picks the request's first "id" / "*_id" string field (the thing acted on).
func subjectOf(m proto.Message) string {
	fields := m.ProtoReflect().Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		name := string(f.Name())
		if f.Kind() == protoreflect.StringKind && !f.IsList() && (name == "id" || strings.HasSuffix(name, "_id")) {
			if v := m.ProtoReflect().Get(f).String(); v != "" {
				return v
			}
		}
	}
	return ""
}
