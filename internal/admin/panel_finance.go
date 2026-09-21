package admin

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
)

func (h *Handler) ListPaymentsAdmin(ctx context.Context, req *socialv1.ListPaymentsAdminRequest) (*socialv1.ListPaymentsAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	q := strings.TrimSpace(req.GetQuery())
	rows, err := h.pool.Query(ctx, `
		SELECT p.id, p.order_id, o.booking_id, b.user_id, u.email, p.amount_minor,
		       COALESCE((SELECT sum(r.amount_minor) FROM refunds r WHERE r.payment_id = p.id AND r.status <> 'failed'), 0),
		       p.status::text, COALESCE(p.gateway_payment_id,''), p.created_at
		FROM payments p JOIN orders o ON o.id = p.order_id JOIN bookings b ON b.id = o.booking_id JOIN users u ON u.id = b.user_id
		WHERE ($1 = '' OR u.email ILIKE $2 OR o.id::text = $1 OR p.id::text = $1 OR p.gateway_payment_id = $1) AND ($3 = '' OR p.status::text = $3)
		ORDER BY p.created_at DESC, p.id LIMIT $4 OFFSET $5`, q, likePattern(q), req.GetStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list payments")
	}
	defer rows.Close()
	var out []*socialv1.AdminPayment
	for rows.Next() {
		var p socialv1.AdminPayment
		var created time.Time
		if err := rows.Scan(&p.Id, &p.OrderId, &p.BookingId, &p.UserId, &p.UserEmail, &p.AmountMinor, &p.RefundedMinor, &p.Status, &p.GatewayPaymentId, &created); err != nil {
			return nil, internal(err, "list payments")
		}
		p.CreatedAt = ts(created)
		out = append(out, &p)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListPaymentsAdminResponse{Payments: out, Page: page}, internal(rows.Err(), "list payments")
}

func (h *Handler) ListRefundsAdmin(ctx context.Context, req *socialv1.ListRefundsAdminRequest) (*socialv1.ListRefundsAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT id, payment_id, amount_minor, COALESCE(reason,''), status::text, COALESCE(gateway_refund_id,''), created_at
		FROM refunds WHERE $1 = '' OR status::text = $1 ORDER BY created_at DESC, id LIMIT $2 OFFSET $3`, req.GetStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list refunds")
	}
	defer rows.Close()
	var out []*socialv1.AdminRefund
	for rows.Next() {
		var r socialv1.AdminRefund
		var created time.Time
		if err := rows.Scan(&r.Id, &r.PaymentId, &r.AmountMinor, &r.Reason, &r.Status, &r.GatewayRefundId, &created); err != nil {
			return nil, internal(err, "list refunds")
		}
		r.CreatedAt = ts(created)
		out = append(out, &r)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListRefundsAdminResponse{Refunds: out, Page: page}, internal(rows.Err(), "list refunds")
}

func (h *Handler) ListPayoutsAdmin(ctx context.Context, req *socialv1.ListPayoutsAdminRequest) (*socialv1.ListPayoutsAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT po.id, pa.host_id, COALESCE(p.display_name,''), u.email, po.amount_minor, po.status::text, pa.bank_last4, pa.ifsc,
		       po.failure_reason, COALESCE(po.gateway_transfer_id,''), po.created_at
		FROM payouts po JOIN payout_accounts pa ON pa.id = po.payout_account_id JOIN users u ON u.id = pa.host_id LEFT JOIN user_profiles p ON p.user_id = pa.host_id
		WHERE $1 = '' OR po.status::text = $1
		ORDER BY (po.status = 'pending') DESC, po.created_at DESC, po.id LIMIT $2 OFFSET $3`, req.GetStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list payouts")
	}
	defer rows.Close()
	var out []*socialv1.AdminPayout
	for rows.Next() {
		var p socialv1.AdminPayout
		var created time.Time
		if err := rows.Scan(&p.Id, &p.HostId, &p.HostName, &p.HostEmail, &p.AmountMinor, &p.Status, &p.BankLast4, &p.Ifsc, &p.FailureReason, &p.GatewayTransferId, &created); err != nil {
			return nil, internal(err, "list payouts")
		}
		p.CreatedAt = ts(created)
		out = append(out, &p)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListPayoutsAdminResponse{Payouts: out, Page: page}, internal(rows.Err(), "list payouts")
}

// MarkPayoutFailed closes a pending payout that will not be paid; its amount becomes payable to the host again.
func (h *Handler) MarkPayoutFailed(ctx context.Context, req *socialv1.MarkPayoutFailedRequest) (*socialv1.MarkPayoutFailedResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required"); err != nil {
		return nil, err
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE payouts SET status = 'failed', failure_reason = $2, updated_at = now() WHERE id = $1 AND status = 'pending'`, req.GetPayoutId(), req.GetReason())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return status.Error(codes.FailedPrecondition, "this payout doesn't exist or is not pending")
		}
		return auditTx(ctx, tx, actorID, "mark_payout_failed", "payout", req.GetPayoutId(), map[string]any{"reason": req.GetReason()})
	})
	return &socialv1.MarkPayoutFailedResponse{}, internal(err, "mark the payout failed")
}

func (h *Handler) ListDisputesAdmin(ctx context.Context, req *socialv1.ListDisputesAdminRequest) (*socialv1.ListDisputesAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT id, gateway_dispute_id, COALESCE(payment_id::text,''), status, amount_minor, reason, due_by, created_at
		FROM disputes WHERE $1 = '' OR status = $1 ORDER BY created_at DESC, id LIMIT $2 OFFSET $3`, req.GetStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list disputes")
	}
	defer rows.Close()
	var out []*socialv1.AdminDispute
	for rows.Next() {
		var d socialv1.AdminDispute
		var due *time.Time
		var created time.Time
		if err := rows.Scan(&d.Id, &d.GatewayDisputeId, &d.PaymentId, &d.Status, &d.AmountMinor, &d.Reason, &due, &created); err != nil {
			return nil, internal(err, "list disputes")
		}
		d.DueBy, d.CreatedAt = tsp(due), ts(created)
		out = append(out, &d)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListDisputesAdminResponse{Disputes: out, Page: page}, internal(rows.Err(), "list disputes")
}

// ReconciliationSummary compares, per day, what the payment/refund/payout tables say with what the append-only
// reconciliation ledger says. Any non-zero drift is a discrepancy to investigate.
func (h *Handler) ReconciliationSummary(ctx context.Context, req *socialv1.ReconciliationSummaryRequest) (*socialv1.ReconciliationSummaryResponse, error) {
	days := int(req.GetDays())
	if days <= 0 {
		days = 14
	}
	if days > 90 {
		days = 90
	}
	rows, err := h.pool.Query(ctx, `
		WITH d AS (SELECT generate_series(current_date - ($1::int - 1), current_date, interval '1 day')::date AS day)
		SELECT d.day::text,
		  COALESCE((SELECT sum(amount_minor) FROM payments WHERE status = 'captured' AND created_at::date = d.day), 0),
		  COALESCE((SELECT sum(amount_minor) FROM refunds WHERE status <> 'failed' AND created_at::date = d.day), 0),
		  COALESCE((SELECT sum(amount_minor) FROM payouts WHERE status = 'processed' AND updated_at::date = d.day), 0),
		  COALESCE((SELECT sum(CASE entry_type WHEN 'payment' THEN amount_minor WHEN 'refund' THEN -amount_minor WHEN 'payout' THEN -amount_minor ELSE 0 END)
		            FROM reconciliation_entries WHERE created_at::date = d.day), 0)
		FROM d ORDER BY d.day`, days)
	if err != nil {
		return nil, internal(err, "summarise reconciliation")
	}
	defer rows.Close()
	out := &socialv1.ReconciliationSummaryResponse{}
	for rows.Next() {
		var r socialv1.ReconciliationDay
		if err := rows.Scan(&r.Date, &r.CapturedMinor, &r.RefundedMinor, &r.PaidOutMinor, &r.LedgerMinor); err != nil {
			return nil, internal(err, "summarise reconciliation")
		}
		r.DriftMinor = r.LedgerMinor - (r.CapturedMinor - r.RefundedMinor - r.PaidOutMinor)
		out.DriftMinor += r.DriftMinor
		out.Days = append(out.Days, &r)
	}
	return out, internal(rows.Err(), "summarise reconciliation")
}
