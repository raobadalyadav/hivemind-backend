package cashfree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Cashfree Payouts (bank transfers to hosts) is a separate product from the Payment Gateway, with its own
// credentials and host. The request shapes below follow Cashfree's "Standard Transfer" v2 API; check them against
// your account in the sandbox before setting CASHFREE_PAYOUT_* in production.
const payoutsAPIVersion = "2024-01-01"

var ErrPayoutsNotConfigured = errors.New("cashfree: payouts are not configured (CASHFREE_PAYOUT_CLIENT_ID / CASHFREE_PAYOUT_SECRET)")

type PayoutsClient struct {
	httpClient   *http.Client
	baseURL      string
	clientID     string
	clientSecret string
}

func NewPayoutsClient(clientID, clientSecret string, sandbox bool) *PayoutsClient {
	base := "https://api.cashfree.com/payout"
	if sandbox {
		base = "https://sandbox.cashfree.com/payout"
	}
	return &PayoutsClient{httpClient: &http.Client{Timeout: 25 * time.Second}, baseURL: base, clientID: clientID, clientSecret: clientSecret}
}

// TransferState is the gateway's answer, reduced to what the worker acts on.
type TransferState string

const (
	TransferPending TransferState = "PENDING" // accepted or still moving: check again later
	TransferSuccess TransferState = "SUCCESS"
	TransferFailed  TransferState = "FAILED" // failed, rejected or reversed: the money did not arrive
)

func normalizeState(s string) TransferState {
	switch strings.ToUpper(s) {
	case "SUCCESS":
		return TransferSuccess
	case "FAILED", "REJECTED", "REVERSED", "CANCELLED":
		return TransferFailed
	default: // RECEIVED, PENDING, PROCESSING, APPROVAL_PENDING …
		return TransferPending
	}
}

type transferResponse struct {
	Status       string `json:"status"`
	StatusCode   string `json:"status_code"`
	StatusDesc   string `json:"status_description"`
	Message      string `json:"message"`
	TransferID   string `json:"transfer_id"`
	FailedReason string `json:"failure_reason"`
}

func (r transferResponse) reason() string {
	for _, s := range []string{r.FailedReason, r.StatusDesc, r.Message, r.StatusCode} {
		if s != "" {
			return s
		}
	}
	return ""
}

func (c *PayoutsClient) do(ctx context.Context, method, path string, body any) (*transferResponse, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-client-id", c.clientID)
	req.Header.Set("x-client-secret", c.clientSecret)
	req.Header.Set("x-api-version", payoutsAPIVersion)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var out transferResponse
	_ = json.Unmarshal(raw, &out)
	if res.StatusCode >= 300 {
		return &out, fmt.Errorf("cashfree payouts: HTTP %d: %s", res.StatusCode, out.reason())
	}
	return &out, nil
}

// Transfer asks Cashfree to pay amountMinor (paise) to a bank account. transferID is our payouts.id, which makes
// the call idempotent: submitting the same id twice never pays twice.
func (c *PayoutsClient) Transfer(ctx context.Context, transferID string, amountMinor int64, name, account, ifsc string) (TransferState, error) {
	if c == nil {
		return "", ErrPayoutsNotConfigured
	}
	res, err := c.do(ctx, http.MethodPost, "/transfers", map[string]any{
		"transfer_id":       transferID,
		"transfer_amount":   float64(amountMinor) / 100.0,
		"transfer_currency": "INR",
		"transfer_mode":     "banktransfer",
		"beneficiary_details": map[string]any{
			"beneficiary_name": name,
			"beneficiary_instrument_details": map[string]string{
				"bank_account_number": account,
				"bank_ifsc":           ifsc,
			},
		},
	})
	if err != nil {
		return "", err
	}
	return normalizeState(res.Status), nil
}

// TransferStatus asks how a transfer we submitted earlier is doing; reason is set when it failed.
func (c *PayoutsClient) TransferStatus(ctx context.Context, transferID string) (state TransferState, reason string, err error) {
	if c == nil {
		return "", "", ErrPayoutsNotConfigured
	}
	res, err := c.do(ctx, http.MethodGet, "/transfers?transfer_id="+url.QueryEscape(transferID), nil)
	if err != nil {
		return "", "", err
	}
	state = normalizeState(res.Status)
	if state == TransferFailed {
		reason = res.reason()
	}
	return state, reason, nil
}
