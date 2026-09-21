package host

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hivemind/backend/pkg/cashfree"
)

// PayoutGateway pays hosts (Cashfree Payouts). Transfers are idempotent on the payout id, so a retry after a
// timeout never pays twice.
type PayoutGateway interface {
	Transfer(ctx context.Context, transferID string, amountMinor int64, name, account, ifsc string) (cashfree.TransferState, error)
	TransferStatus(ctx context.Context, transferID string) (cashfree.TransferState, string, error)
}

// WithPayouts turns on automatic payouts. Without it payouts stay manual: staff transfer the money and mark the
// payout processed in the admin panel.
func (s *Service) WithPayouts(g PayoutGateway, logger *slog.Logger) *Service {
	s.gateway, s.logger = g, logger
	return s
}

const maxSubmitPerRun = 20

// ExecutePayouts is the worker job: it submits pending payouts of active hosts to the gateway, then settles the
// ones already submitted once the gateway says SUCCESS or FAILED. A gateway error never fails a payout — it stays
// pending and is retried; only an explicit FAILED from the gateway does, which frees the amount for the host.
func (s *Service) ExecutePayouts(ctx context.Context, _ time.Time) (int, error) {
	if s.gateway == nil {
		return 0, nil
	}
	changed := 0
	tried := []string{} // non-nil: a NULL array would make the "not already tried" filter match nothing
	for i := 0; i < maxSubmitPerRun; i++ {
		id, done, err := s.repo.submitNext(ctx, s.gateway, tried, s.logger)
		if err != nil {
			return changed, err
		}
		if id == "" {
			break
		}
		tried = append(tried, id)
		if done {
			changed++
		}
	}
	n, err := s.repo.settleSubmitted(ctx, s.gateway, s.logger)
	return changed + n, err
}

func (r *Repository) finalize(ctx context.Context, tx pgx.Tx, id string, ok bool, reason string) (bool, error) {
	if ok {
		var amount int64
		err := tx.QueryRow(ctx, `UPDATE payouts SET status = 'processed', updated_at = now() WHERE id = $1 AND status = 'pending' RETURNING amount_minor`, id).Scan(&amount)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil // someone settled it by hand in the meantime
		}
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO reconciliation_entries (entry_type, reference_id, amount_minor) VALUES ('payout', $1, $2)`, id, amount); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_logs (actor_id, action, subject_type, subject_id, details) VALUES (NULL, 'payout_paid_by_gateway', 'payout', $1, '{}')`, id)
		return err == nil, err
	}
	tag, err := tx.Exec(ctx, `UPDATE payouts SET status = 'failed', failure_reason = $2, updated_at = now() WHERE id = $1 AND status = 'pending'`, id, reason)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	details, _ := json.Marshal(map[string]string{"reason": reason})
	_, err = tx.Exec(ctx, `INSERT INTO audit_logs (actor_id, action, subject_type, subject_id, details) VALUES (NULL, 'payout_failed_at_gateway', 'payout', $1, $2)`, id, details)
	return err == nil, err
}

// submitNext locks one pending, not-yet-submitted payout (SKIP LOCKED: two workers never take the same one),
// pays it through the gateway and records the transfer id. It returns the id it worked on ("" = nothing left).
func (r *Repository) submitNext(ctx context.Context, gw PayoutGateway, tried []string, logger *slog.Logger) (id string, done bool, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback(ctx)
	var hostID, sealed, name string
	var amount int64
	err = tx.QueryRow(ctx, `
		SELECT po.id, po.amount_minor, pa.host_id::text, pa.bank_details->>'enc', COALESCE(p.display_name, '')
		FROM payouts po JOIN payout_accounts pa ON pa.id = po.payout_account_id LEFT JOIN user_profiles p ON p.user_id = pa.host_id
		WHERE po.status = 'pending' AND po.gateway_transfer_id IS NULL AND pa.status = 'active' AND pa.bank_details ? 'enc'
		  AND po.id::text <> ALL($1::text[])
		ORDER BY po.created_at LIMIT 1 FOR UPDATE OF po SKIP LOCKED`, tried).Scan(&id, &amount, &hostID, &sealed, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if r.sealer == nil {
		return id, false, ErrNoSealer
	}
	plain, err := r.sealer.Open(sealed, hostID)
	if err != nil {
		logger.Error("payout: bank details can't be opened (wrong PAYOUT_ENC_KEY?)", "payout", id)
		return id, false, nil
	}
	var b bankDetails
	if err := json.Unmarshal([]byte(plain), &b); err != nil {
		return id, false, nil
	}
	state, err := gw.Transfer(ctx, id, amount, name, b.AccountNumber, b.IFSC)
	if err != nil {
		logger.Error("payout: gateway call failed, will retry", "payout", id, "error", err) // stays pending
		return id, false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE payouts SET gateway_transfer_id = $1, updated_at = now() WHERE id = $1`, id); err != nil {
		return id, false, err
	}
	switch state {
	case cashfree.TransferSuccess:
		done, err = r.finalize(ctx, tx, id, true, "")
	case cashfree.TransferFailed:
		done, err = r.finalize(ctx, tx, id, false, "the bank transfer was rejected")
	default:
		done = true // submitted; the settle step follows it up
	}
	if err != nil {
		return id, false, err
	}
	return id, done, tx.Commit(ctx)
}

// settleSubmitted follows up transfers that were accepted but not final when submitted.
func (r *Repository) settleSubmitted(ctx context.Context, gw PayoutGateway, logger *slog.Logger) (int, error) {
	rows, err := r.pool.Query(ctx, `SELECT id FROM payouts WHERE status = 'pending' AND gateway_transfer_id IS NOT NULL ORDER BY updated_at LIMIT 50`)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	changed := 0
	for _, id := range ids {
		state, reason, err := gw.TransferStatus(ctx, id)
		if err != nil {
			logger.Error("payout: status check failed, will retry", "payout", id, "error", err)
			continue
		}
		if state == cashfree.TransferPending {
			continue
		}
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			return changed, err
		}
		ok, err := r.finalize(ctx, tx, id, state == cashfree.TransferSuccess, reason)
		if err == nil {
			err = tx.Commit(ctx)
		} else {
			tx.Rollback(ctx)
		}
		if err != nil {
			return changed, err
		}
		if ok {
			changed++
		}
	}
	return changed, nil
}
