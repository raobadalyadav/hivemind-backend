package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPurgeStale_DropsOldRowsAndKeepsTheRest(t *testing.T) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		url = "postgres://hivemind:hivemind@localhost:5432/hivemind?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil || pool.Ping(context.Background()) != nil {
		t.Skip("postgres not reachable")
	}
	defer pool.Close()
	ctx := context.Background()
	var u string
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "purge-"+time.Now().Format("150405.000000000")+"@example.com").Scan(&u)
	mustExec := func(q string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO refresh_tokens (user_id, token_hash, expires_at) VALUES ($1,'old-'||gen_random_uuid()::text, now() - interval '40 days')`, u)
	mustExec(`INSERT INTO refresh_tokens (user_id, token_hash, expires_at, revoked_at) VALUES ($1,'rev-'||gen_random_uuid()::text, now() + interval '5 days', now() - interval '40 days')`, u)
	mustExec(`INSERT INTO refresh_tokens (user_id, token_hash, expires_at) VALUES ($1,'live-'||gen_random_uuid()::text, now() + interval '20 days')`, u)
	mustExec(`INSERT INTO notifications (user_id, channel, title, body, read, created_at) VALUES ($1,'in_app','old','b', true, now() - interval '100 days')`, u)
	mustExec(`INSERT INTO notifications (user_id, channel, title, body, read, created_at) VALUES ($1,'in_app','unread-old','b', false, now() - interval '100 days')`, u)
	mustExec(`INSERT INTO notifications (user_id, channel, title, body, read) VALUES ($1,'in_app','fresh','b', true)`, u)
	mustExec(`INSERT INTO devices (user_id, device_id, push_token, platform, updated_at) VALUES ($1,'stale','tok','android', now() - interval '90 days')`, u)
	mustExec(`INSERT INTO devices (user_id, device_id, push_token, platform) VALUES ($1,'fresh','tok2','android')`, u)

	d := &deps{pool: pool}
	if _, err := d.purgeStale(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	count := func(q string) int {
		var n int
		pool.QueryRow(ctx, q, u).Scan(&n)
		return n
	}
	if n := count(`SELECT count(*) FROM refresh_tokens WHERE user_id = $1`); n != 1 {
		t.Fatalf("only the live refresh token stays, got %d", n)
	}
	if n := count(`SELECT count(*) FROM notifications WHERE user_id = $1`); n != 2 {
		t.Fatalf("old READ notifications go; unread and fresh stay, got %d", n)
	}
	if n := count(`SELECT count(*) FROM devices WHERE user_id = $1`); n != 1 {
		t.Fatalf("the stale device goes, got %d", n)
	}
	var protected int
	pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events`).Scan(&protected)
	if protected == 0 {
		t.Log("outbox is empty in this database (nothing to prove it survives)")
	}
}
