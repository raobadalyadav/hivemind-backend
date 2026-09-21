package host

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivemind/backend/pkg/security"
)

func TestApplyForHost_BankDetailsAreSealedAndValidated(t *testing.T) {
	pool := testPool(t)
	defer pool.Close()
	ctx := context.Background()
	sealer := security.NewSealer("payout-key-of-at-least-32-characters!")
	svc := NewService(NewRepository(pool).WithSealer(sealer), nil)
	var hostID string
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "seal-"+time.Now().Format("150405.000000000")+"@example.com").Scan(&hostID)

	for _, bad := range []struct{ acct, ifsc, pan, field string }{
		{"12345", "HDFC0001234", "", "bank account number"},
		{"123456789012", "HDFC1001234", "", "IFSC code"}, // the fifth character must be 0
		{"123456789012", "HDFC0001234", "NOTAPAN", "PAN"},
	} {
		_, err := svc.ApplyForHost(ctx, hostID, "doc.jpg", bad.acct, bad.ifsc, bad.pan)
		var e ErrBadBankDetails
		if !errors.As(err, &e) || e.Field != bad.field {
			t.Fatalf("%+v: want a %q error, got %v", bad, bad.field, err)
		}
	}

	a, err := svc.ApplyForHost(ctx, hostID, "doc.jpg", " 1234 5678 9012 ", "hdfc0001234", "abcde1234f")
	if err != nil || a.Status != "pending" {
		t.Fatalf("apply: %v", err)
	}
	var stored, last4, ifsc, panEnc string
	pool.QueryRow(ctx, `SELECT bank_details::text, bank_last4, ifsc, pan_enc FROM payout_accounts WHERE host_id = $1`, hostID).Scan(&stored, &last4, &ifsc, &panEnc)
	if strings.Contains(stored, "123456789012") || strings.Contains(stored, "HDFC0001234") || strings.Contains(panEnc, "ABCDE1234F") {
		t.Fatalf("bank details and PAN must never be stored in the clear: %s / %s", stored, panEnc)
	}
	if last4 != "9012" || ifsc != "HDFC0001234" {
		t.Fatalf("what the admin panel shows: %s %s", last4, ifsc)
	}

	// the sealed value opens only for this host, and holds what was entered
	var wrapper struct{ Enc string }
	if err := jsonUnmarshalLower(stored, &wrapper); err != nil {
		t.Fatal(err)
	}
	plain, err := sealer.Open(wrapper.Enc, hostID)
	if err != nil || !strings.Contains(plain, "123456789012") {
		t.Fatalf("open: %v %q", err, plain)
	}
	if _, err := sealer.Open(wrapper.Enc, "someone-else"); err == nil {
		t.Fatal("a sealed record copied to another host must not open")
	}

	// a rejected application goes back to the queue when the host fixes it
	pool.Exec(ctx, `UPDATE payout_accounts SET status = 'rejected', reject_reason = 'blurry ID' WHERE host_id = $1`, hostID)
	a, err = svc.ApplyForHost(ctx, hostID, "doc2.jpg", "123456789012", "HDFC0001234", "")
	var reason string
	pool.QueryRow(ctx, `SELECT reject_reason FROM payout_accounts WHERE host_id = $1`, hostID).Scan(&reason)
	if err != nil || a.Status != "pending" || reason != "" {
		t.Fatalf("re-applying after a rejection: %v %s %q", err, a.Status, reason)
	}

	// without a key nothing is stored
	if _, err := NewService(NewRepository(pool), nil).ApplyForHost(ctx, hostID, "doc.jpg", "123456789012", "HDFC0001234", ""); !errors.Is(err, ErrNoSealer) {
		t.Fatalf("no key, no storage: %v", err)
	}
}

func jsonUnmarshalLower(s string, v *struct{ Enc string }) error {
	return json.Unmarshal([]byte(s), v)
}
