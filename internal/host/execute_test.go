package host

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/hivemind/backend/pkg/cashfree"
	"github.com/hivemind/backend/pkg/security"
)

type fakePayouts struct {
	submitted map[string]int64
	state     cashfree.TransferState // what Transfer and TransferStatus answer
	reason    string
	err       error
}

func (f *fakePayouts) Transfer(_ context.Context, id string, amount int64, _, account, ifsc string) (cashfree.TransferState, error) {
	if f.err != nil {
		return "", f.err
	}
	if account != "123456789012" || ifsc != "HDFC0001234" {
		return "", errors.New("the worker must pay the details the host entered")
	}
	f.submitted[id] = amount
	return f.state, nil
}
func (f *fakePayouts) TransferStatus(context.Context, string) (cashfree.TransferState, string, error) {
	return f.state, f.reason, f.err
}

func TestExecutePayouts_PaysOnceRetriesErrorsAndFreesFailures(t *testing.T) {
	pool := testPool(t)
	defer pool.Close()
	ctx := context.Background()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := NewRepository(pool).WithSealer(security.NewSealer("payout-key-of-at-least-32-characters!"))
	base := NewService(repo, nil)
	var hostID string
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "exec-"+time.Now().Format("150405.000000000")+"@example.com").Scan(&hostID)
	pool.Exec(ctx, `INSERT INTO user_profiles (user_id, display_name) VALUES ($1, 'Asha Host')`, hostID)
	if _, err := base.ApplyForHost(ctx, hostID, "doc.jpg", "123456789012", "HDFC0001234", ""); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE payout_accounts SET status = 'active' WHERE host_id = $1`, hostID)
	var acct, pay string
	pool.QueryRow(ctx, `SELECT id FROM payout_accounts WHERE host_id = $1`, hostID).Scan(&acct)
	pool.QueryRow(ctx, `INSERT INTO payouts (payout_account_id, amount_minor) VALUES ($1, 275000) RETURNING id`, acct).Scan(&pay)
	status := func() (s, transfer string) {
		pool.QueryRow(ctx, `SELECT status::text, COALESCE(gateway_transfer_id,'') FROM payouts WHERE id = $1`, pay).Scan(&s, &transfer)
		return
	}

	gw := &fakePayouts{submitted: map[string]int64{}, err: errors.New("bank API timeout")}
	svc := NewService(repo, nil).WithPayouts(gw, quiet)
	if _, err := svc.ExecutePayouts(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if s, tr := status(); s != "pending" || tr != "" || len(gw.submitted) != 0 {
		t.Fatalf("a gateway error must leave the payout pending and unsubmitted: %s %q", s, tr)
	}

	// accepted but not final: submitted once (idempotent id = payout id), still pending
	gw.err, gw.state = nil, cashfree.TransferPending
	svc.ExecutePayouts(ctx, time.Now())
	svc.ExecutePayouts(ctx, time.Now())
	if s, tr := status(); s != "pending" || tr != pay || gw.submitted[pay] != 275000 {
		t.Fatalf("submitted with the payout id as the transfer id: %s %q %v", s, tr, gw.submitted)
	}

	// the gateway says SUCCESS: processed, one ledger entry, audited
	gw.state = cashfree.TransferSuccess
	n, err := svc.ExecutePayouts(ctx, time.Now())
	var entries int
	pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_entries WHERE entry_type = 'payout' AND reference_id = $1`, pay).Scan(&entries)
	if s, _ := status(); err != nil || n < 1 || s != "processed" || entries != 1 { // n may include leftovers of earlier runs
		t.Fatalf("settled: n=%d %v %s entries=%d", n, err, s, entries)
	}
	svc.ExecutePayouts(ctx, time.Now())
	pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_entries WHERE entry_type = 'payout' AND reference_id = $1`, pay).Scan(&entries)
	if entries != 1 {
		t.Fatal("running again must not book the payout twice")
	}

	// an explicit FAILED frees the payout with the reason
	var pay2 string
	pool.QueryRow(ctx, `INSERT INTO payouts (payout_account_id, amount_minor) VALUES ($1, 5000) RETURNING id`, acct).Scan(&pay2)
	gw.state, gw.reason = cashfree.TransferFailed, "invalid account"
	svc.ExecutePayouts(ctx, time.Now())
	var st2, why string
	pool.QueryRow(ctx, `SELECT status::text, failure_reason FROM payouts WHERE id = $1`, pay2).Scan(&st2, &why)
	if st2 != "failed" || why == "" {
		t.Fatalf("a rejected transfer is failed with a reason: %s %q", st2, why)
	}

	// without a gateway nothing happens, and manual settlement keeps working
	if n, err := NewService(repo, nil).ExecutePayouts(ctx, time.Now()); n != 0 || err != nil {
		t.Fatalf("no gateway configured: %d %v", n, err)
	}
}
