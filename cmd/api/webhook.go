// Cashfree webhooks are plain HTTP POSTs (Cashfree's servers calling ours),
// not gRPC — this is the one place in cmd/api that isn't a gRPC handler,
// served on a separate port (config.WebhookPort) alongside the gRPC server.
package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/hivemind/backend/internal/payments"
	"github.com/hivemind/backend/internal/promotions"
	"github.com/hivemind/backend/pkg/cashfree"
)

const (
	webhookHandlerTimeout = 10 * time.Second
	// webhookMaxClockSkew bounds how old (or how far in the future) a
	// webhook's timestamp may be before it's rejected as a possible replay
	// — a valid signed payload captured once shouldn't be replayable
	// indefinitely. Cashfree's timestamp is milliseconds since epoch.
	webhookMaxClockSkew = 5 * time.Minute
)

func cashfreeWebhookHandler(paymentsSvc *payments.Service, promotionsSvc *promotions.Service, cfClient *cashfree.Client, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfClient == nil {
			http.Error(w, "payment gateway not configured", http.StatusServiceUnavailable)
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20)) // webhook payloads are a few KB
		if err != nil {
			http.Error(w, "failed to read body", http.StatusRequestEntityTooLarge)
			return
		}

		signature := r.Header.Get("x-webhook-signature")
		timestamp := r.Header.Get("x-webhook-timestamp")
		if !cfClient.VerifyWebhookSignature(body, signature, timestamp) {
			logger.Warn("cashfree webhook signature verification failed")
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}

		timestampMS, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil {
			http.Error(w, "invalid timestamp", http.StatusBadRequest)
			return
		}
		age := time.Since(time.UnixMilli(timestampMS))
		if age < 0 {
			age = -age
		}
		if age > webhookMaxClockSkew {
			// A validly-signed payload captured once (e.g. from a proxy
			// log, a MITM before TLS, or a compromised intermediary) and
			// replayed later is otherwise indistinguishable from a live
			// Cashfree callback — MarkCaptured's UNIQUE constraint on
			// gateway_payment_id (migration 0022) is the second, DB-level
			// layer of the same defense, for a replay within this window.
			logger.Warn("cashfree webhook timestamp outside allowed skew", "age", age)
			http.Error(w, "stale webhook", http.StatusUnauthorized)
			return
		}

		event, err := cashfree.ParseWebhookEvent(body)
		if err != nil {
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}

		if event.Type == cashfree.EventRefundStatus {
			ctx, cancel := context.WithTimeout(context.Background(), webhookHandlerTimeout)
			defer cancel()
			if err := paymentsSvc.RecordRefundResult(ctx, event.RefundID, event.RefundStatus); err != nil {
				logger.Error("record refund result", "error", err, "refund_id", event.RefundID)
				http.Error(w, "failed to process webhook", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if cashfree.IsDispute(event.Type) && event.Dispute != nil {
			ctx, cancel := context.WithTimeout(context.Background(), webhookHandlerTimeout)
			defer cancel()
			if err := paymentsSvc.RecordDispute(ctx, payments.Dispute{
				GatewayID: event.Dispute.ID, OrderID: event.OrderID, Status: event.Dispute.Status,
				AmountMinor: event.Dispute.AmountMinor, Reason: event.Dispute.Reason, DueBy: event.Dispute.RespondBy, Raw: body,
			}); err != nil {
				logger.Error("record dispute", "error", err, "dispute_id", event.Dispute.ID)
				http.Error(w, "failed to process webhook", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if event.Type != cashfree.EventPaymentSuccess {
			// Other event types (PAYMENT_FAILED_WEBHOOK, refund webhooks,
			// etc.) are acknowledged but not acted on yet — TODO(phase3+):
			// handle failed-payment and refund-confirmation webhooks too.
			logger.Info("cashfree webhook received (no handler for this type)", "type", event.Type)
			w.WriteHeader(http.StatusOK)
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), webhookHandlerTimeout)
		defer cancel()
		if _, err := paymentsSvc.MarkCaptured(ctx, event.OrderID, event.CFPaymentID, event.AmountMinor); err != nil {
			if errors.Is(err, payments.ErrPlanFullAfterPay) {
				logger.Warn("payment arrived after the seat was taken; refunded", "order_id", event.OrderID)
				w.WriteHeader(http.StatusOK) // handled — don't have Cashfree redeliver it
				return
			}
			if !errors.Is(err, payments.ErrPaymentNotFound) {
				logger.Error("mark payment captured", "error", err, "order_id", event.OrderID)
				http.Error(w, "failed to process webhook", http.StatusInternalServerError)
				return
			}
			// Not a booking-payment order — try a promoted-listing purchase
			// (its own row-is-the-order table, see internal/promotions)
			// before giving up.
			if err := promotionsSvc.MarkCaptured(ctx, event.OrderID, event.CFPaymentID, event.AmountMinor); err != nil {
				logger.Error("mark promotion captured", "error", err, "order_id", event.OrderID)
				http.Error(w, "failed to process webhook", http.StatusInternalServerError)
				return
			}
		}

		w.WriteHeader(http.StatusOK)
	}
}
