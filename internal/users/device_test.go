package users

import (
	"context"
	"testing"
	"time"
)

func TestUpsertDevice_ATokenBelongsToOnePerson_AndSignOutClearsIt(t *testing.T) {
	pool := testPool(t)
	defer pool.Close()
	ctx := context.Background()
	repo := NewRepository(pool)
	sfx := time.Now().Format("150405.000000000")
	var a, b string
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "dev-a-"+sfx+"@example.com").Scan(&a)
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "dev-b-"+sfx+"@example.com").Scan(&b)
	tokens := func(u string) (n int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM devices WHERE user_id = $1 AND push_token IS NOT NULL`, u).Scan(&n)
		return
	}
	tok := "tok-" + sfx

	if err := repo.UpsertDevice(ctx, a, "phone-a", tok, "android"); err != nil || tokens(a) != 1 {
		t.Fatalf("a registers: %v", err)
	}
	// b signs in on the same phone install: a must stop receiving its pushes
	if err := repo.UpsertDevice(ctx, b, "phone-b", tok, "android"); err != nil {
		t.Fatal(err)
	}
	if tokens(a) != 0 || tokens(b) != 1 {
		t.Fatalf("the token moves to the new person: a=%d b=%d", tokens(a), tokens(b))
	}
	// the same person re-registering (token refresh) keeps exactly one row
	repo.UpsertDevice(ctx, b, "phone-b", tok, "android")
	var rows int
	pool.QueryRow(ctx, `SELECT count(*) FROM devices WHERE push_token = $1`, tok).Scan(&rows)
	if rows != 1 {
		t.Fatalf("one row per token, got %d", rows)
	}
	// sign-out: the app registers the device with an empty token
	repo.UpsertDevice(ctx, b, "phone-b", "", "android")
	if tokens(b) != 0 {
		t.Fatal("after sign-out nothing is pushed to that phone")
	}
}
