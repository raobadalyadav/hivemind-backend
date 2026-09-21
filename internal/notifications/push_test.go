package notifications

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
)

type deadTokenErr struct{}

func (deadTokenErr) Error() string   { return "registration token is not registered" }
func (deadTokenErr) DeadToken() bool { return true }

type flakyPush struct{ sent []string }

func (f *flakyPush) Send(_ context.Context, token, _, _ string, _ map[string]string) error {
	switch token {
	case "dead-token":
		return deadTokenErr{}
	case "flaky-token":
		return errors.New("FCM temporarily unavailable")
	}
	f.sent = append(f.sent, token)
	return nil
}

func TestPush_DeadTokensAreForgotten_OthersKept(t *testing.T) {
	pool := reminderTestPool(t)
	defer pool.Close()
	ctx := context.Background()
	user := emitUser(t, pool, "push")
	for _, tok := range []string{"dead-token", "flaky-token", "good-token"} {
		if _, err := pool.Exec(ctx, `INSERT INTO devices (user_id, device_id, push_token, platform) VALUES ($1, $2, $2, 'android')`, user, tok); err != nil {
			t.Fatal(err)
		}
	}
	push := &flakyPush{}
	svc := NewService(NewRepository(pool), nil, push, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := svc.SendNotification(ctx, &Notification{UserID: user, Channel: "push", Title: "Hello", Body: "x"}); err != nil {
		t.Fatal(err)
	}
	var left []string
	rows, _ := pool.Query(ctx, `SELECT push_token FROM devices WHERE user_id = $1 ORDER BY push_token`, user)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		left = append(left, s)
	}
	rows.Close()
	if len(left) != 2 || left[0] != "flaky-token" || left[1] != "good-token" {
		t.Fatalf("only the token the provider called dead is dropped (a temporary error is not death): %v", left)
	}
	if len(push.sent) != 1 || push.sent[0] != "good-token" {
		t.Fatalf("delivery to the healthy device still happens: %v", push.sent)
	}
}
