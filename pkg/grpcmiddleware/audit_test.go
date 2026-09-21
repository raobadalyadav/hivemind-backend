package grpcmiddleware

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"google.golang.org/grpc"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
)

func TestStaffAudit_RecordsSuccessfulMoneyAndModerationActions(t *testing.T) {
	var gotAction, gotSubject, gotActor string
	itc := StaffAuditInterceptor(func(_ context.Context, actor, action, subject string, _ []byte) error {
		gotActor, gotAction, gotSubject = actor, action, subject
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := WithIdentity(context.Background(), "admin-1", "finance", true)
	ok := func(context.Context, any) (any, error) { return "ok", nil }

	itc(ctx, &socialv1.RefundPaymentRequest{PaymentId: "pay-9", Reason: "duplicate"}, &grpc.UnaryServerInfo{FullMethod: "/social.v1.PaymentService/RefundPayment"}, ok)
	if gotAction != "refund_payment" || gotSubject != "pay-9" || gotActor != "admin-1" {
		t.Fatalf("refund must be audited with the payment as the subject: %s %s %s", gotAction, gotSubject, gotActor)
	}

	gotAction = ""
	itc(ctx, &socialv1.RefundPaymentRequest{PaymentId: "pay-9"}, &grpc.UnaryServerInfo{FullMethod: "/social.v1.PaymentService/RefundPayment"},
		func(context.Context, any) (any, error) { return nil, errors.New("gateway down") })
	if gotAction != "" {
		t.Fatal("a failed action leaves no audit row")
	}
	itc(ctx, &socialv1.RefundPaymentRequest{}, &grpc.UnaryServerInfo{FullMethod: "/social.v1.PlanService/GetPlan"}, ok)
	if gotAction != "" {
		t.Fatal("only the listed staff actions are audited here")
	}
}
