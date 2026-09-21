// Package sms sends text messages through Twilio's REST API (hand-rolled: one POST). India also needs the
// sender and message template registered with DLT before operators deliver anything; that is an account step,
// not code.
package sms

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct {
	http       *http.Client
	baseURL    string
	sid, token string
	from       string
}

func NewClient(accountSID, authToken, from string) *Client {
	return &Client{http: &http.Client{Timeout: 15 * time.Second}, baseURL: "https://api.twilio.com", sid: accountSID, token: authToken, from: from}
}

// Send texts body to a phone number in international format (+91…).
func (c *Client) Send(ctx context.Context, to, body string) error {
	form := url.Values{"To": {to}, "From": {c.from}, "Body": {body}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/2010-04-01/Accounts/%s/Messages.json", c.baseURL, c.sid), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.sid, c.token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("sms: HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
