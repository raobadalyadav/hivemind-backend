package cashfree

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPayoutsClient_TransferAndStatus(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-client-id") != "id" || r.Header.Get("x-client-secret") != "secret" || r.Header.Get("x-api-version") == "" {
			t.Errorf("credentials and API version headers are required: %v", r.Header)
		}
		if r.Method == http.MethodPost {
			json.NewDecoder(r.Body).Decode(&gotBody)
			w.Write([]byte(`{"status":"RECEIVED"}`))
			return
		}
		if r.URL.Query().Get("transfer_id") == "bad" {
			w.Write([]byte(`{"status":"REVERSED","failure_reason":"beneficiary bank rejected"}`))
			return
		}
		w.Write([]byte(`{"status":"SUCCESS"}`))
	}))
	defer srv.Close()
	c := NewPayoutsClient("id", "secret", true)
	c.baseURL = srv.URL

	state, err := c.Transfer(context.Background(), "payout-1", 275050, "Asha", "123456789012", "HDFC0001234")
	if err != nil || state != TransferPending {
		t.Fatalf("accepted transfers are pending until the gateway says otherwise: %v %v", state, err)
	}
	if gotBody["transfer_id"] != "payout-1" || gotBody["transfer_amount"] != 2750.5 || gotBody["transfer_currency"] != "INR" {
		t.Fatalf("idempotent id and rupee amount: %v", gotBody)
	}
	if s, _, err := c.TransferStatus(context.Background(), "ok"); err != nil || s != TransferSuccess {
		t.Fatalf("success: %v %v", s, err)
	}
	if s, why, err := c.TransferStatus(context.Background(), "bad"); err != nil || s != TransferFailed || why != "beneficiary bank rejected" {
		t.Fatalf("a reversed transfer is a failure with its reason: %v %q %v", s, why, err)
	}

	var nilClient *PayoutsClient
	if _, err := nilClient.Transfer(context.Background(), "x", 1, "", "", ""); !errors.Is(err, ErrPayoutsNotConfigured) {
		t.Fatalf("an unconfigured client refuses: %v", err)
	}
}

func TestPayoutsClient_HTTPErrorsAreErrorsNotFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"message":"invalid credentials"}`))
	}))
	defer srv.Close()
	c := NewPayoutsClient("id", "bad", true)
	c.baseURL = srv.URL
	if state, err := c.Transfer(context.Background(), "p", 100, "A", "123456789", "HDFC0001234"); err == nil || state != "" {
		t.Fatalf("a 401 is an error (the worker retries), never a FAILED transfer: %v %v", state, err)
	}
}

func TestParseWebhookEvent_Dispute(t *testing.T) {
	body := []byte(`{"type":"DISPUTE_CREATED","data":{"dispute":{"dispute_id":"d-1","dispute_status":"DISPUTE_CREATED","dispute_amount":525.5,"reason_description":"Fraud","respond_by":"2026-10-01T10:00:00Z"},"order_details":{"order_id":"ord-9"}}}`)
	ev, err := ParseWebhookEvent(body)
	if err != nil || ev.Dispute == nil || ev.OrderID != "ord-9" || ev.Dispute.ID != "d-1" || ev.Dispute.AmountMinor != 52550 || ev.Dispute.RespondBy == nil || ev.Dispute.Reason != "Fraud" {
		t.Fatalf("dispute event: %+v %v", ev, err)
	}
	ev, _ = ParseWebhookEvent([]byte(`{"type":"PAYMENT_SUCCESS_WEBHOOK","data":{"order":{"order_id":"o"}}}`))
	if ev.Dispute != nil {
		t.Fatal("payments aren't disputes")
	}
}
