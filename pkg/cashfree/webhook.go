package cashfree

import (
	"encoding/json"
	"math"
	"time"
)

const (
	EventPaymentSuccess = "PAYMENT_SUCCESS_WEBHOOK"
	EventPaymentFailed  = "PAYMENT_FAILED_WEBHOOK"
	EventRefundStatus   = "REFUND_STATUS_WEBHOOK"
	// Chargebacks. The payload keys below (data.dispute.*, data.order_details.order_id) follow Cashfree's dispute
	// webhooks; confirm them against a sandbox delivery from your account before relying on them.
	EventDisputeCreated = "DISPUTE_CREATED"
	EventDisputeUpdated = "DISPUTE_UPDATED"
	EventDisputeClosed  = "DISPUTE_CLOSED"
)

// IsDispute reports whether a webhook type is one of the chargeback events.
func IsDispute(t string) bool {
	return t == EventDisputeCreated || t == EventDisputeUpdated || t == EventDisputeClosed
}

type webhookPayload struct {
	Type string `json:"type"`
	Data struct {
		Order struct {
			OrderID string `json:"order_id"`
		} `json:"order"`
		Payment struct {
			CFPaymentID   string  `json:"cf_payment_id"`
			PaymentStatus string  `json:"payment_status"`
			PaymentAmount float64 `json:"payment_amount"`
		} `json:"payment"`
		Refund struct {
			RefundID     string `json:"refund_id"`
			RefundStatus string `json:"refund_status"`
		} `json:"refund"`
		Dispute struct {
			DisputeID  string  `json:"dispute_id"`
			Status     string  `json:"dispute_status"`
			Type       string  `json:"dispute_type"`
			Amount     float64 `json:"dispute_amount"`
			Reason     string  `json:"reason_description"`
			ReasonCode string  `json:"reason_code"`
			RespondBy  string  `json:"respond_by"`
		} `json:"dispute"`
		OrderDetails struct {
			OrderID string `json:"order_id"`
		} `json:"order_details"`
	} `json:"data"`
}

// WebhookEvent is the subset of a Cashfree webhook payload internal/payments
// actually needs — deliberately not the raw Cashfree struct, so that
// package doesn't need to know Cashfree's JSON shape.
type WebhookEvent struct {
	Type         string
	OrderID      string
	CFPaymentID  string
	AmountMinor  int64
	RefundID     string   // our refunds.id (only for refund events)
	RefundStatus string   // SUCCESS | FAILED | CANCELLED | PENDING
	Dispute      *Dispute // only for chargeback events
}

// Dispute is a chargeback the gateway raised against a captured payment.
type Dispute struct {
	ID          string
	Status      string
	AmountMinor int64
	Reason      string
	RespondBy   *time.Time
}

// ParseWebhookEvent does not verify the signature — call
// Client.VerifyWebhookSignature on the same rawBody first.
func ParseWebhookEvent(rawBody []byte) (*WebhookEvent, error) {
	var p webhookPayload
	if err := json.Unmarshal(rawBody, &p); err != nil {
		return nil, err
	}
	ev := &WebhookEvent{
		Type:         p.Type,
		OrderID:      p.Data.Order.OrderID,
		CFPaymentID:  p.Data.Payment.CFPaymentID,
		AmountMinor:  int64(math.Round(p.Data.Payment.PaymentAmount * 100)), // rupees→paise: round, don't truncate (0.29×100 = 28.999…)
		RefundID:     p.Data.Refund.RefundID,
		RefundStatus: p.Data.Refund.RefundStatus,
	}
	if IsDispute(p.Type) {
		d := p.Data.Dispute
		if ev.OrderID == "" {
			ev.OrderID = p.Data.OrderDetails.OrderID
		}
		reason := d.Reason
		if reason == "" {
			reason = d.ReasonCode
		}
		ev.Dispute = &Dispute{ID: d.DisputeID, Status: d.Status, AmountMinor: int64(math.Round(d.Amount * 100)), Reason: reason}
		if t, err := time.Parse(time.RFC3339, d.RespondBy); err == nil {
			ev.Dispute.RespondBy = &t
		}
	}
	return ev, nil
}
