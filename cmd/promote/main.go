// Command promote gives an existing account a staff role — the way the first super admin is created (there is
// deliberately no RPC that can do it for the first one). The person must already have signed in once with Google.
//
//	go run ./cmd/promote -email you@example.com -role super_admin
//
// It needs DATABASE_URL (from .env) and writes an audit row. Later role changes happen in the admin panel
// (Staff → change role, super admins only).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hivemind/backend/config"
	"github.com/hivemind/backend/pkg/grpcmiddleware"
)

func main() {
	email := flag.String("email", "", "the account's e-mail (required)")
	role := flag.String("role", "super_admin", "moderator | support | finance | city_ops | admin | super_admin")
	flag.Parse()
	if *email == "" || !grpcmiddleware.IsStaffRole(*role) {
		fmt.Fprintln(os.Stderr, "usage: promote -email <address> -role <moderator|support|finance|city_ops|admin|super_admin>")
		os.Exit(2)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, config.Load().DatabaseURL)
	if err != nil {
		fatal(err)
	}
	defer pool.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		fatal(err)
	}
	defer tx.Rollback(ctx)
	var id, old string
	if err := tx.QueryRow(ctx, `SELECT id::text, role::text FROM users WHERE lower(email) = lower($1) AND status = 'active' FOR UPDATE`, *email).Scan(&id, &old); err != nil {
		fatal(fmt.Errorf("no active account with e-mail %q: sign in with it once first (%w)", *email, err))
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET role = $2::user_role, updated_at = now() WHERE id = $1`, id, *role); err != nil {
		fatal(err)
	}
	details, _ := json.Marshal(map[string]string{"from": old, "to": *role, "via": "cmd/promote"})
	if _, err := tx.Exec(ctx, `INSERT INTO audit_logs (actor_id, action, subject_type, subject_id, details) VALUES (NULL, 'set_user_role', 'user', $1::uuid, $2)`, id, details); err != nil {
		fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		fatal(err)
	}
	fmt.Printf("%s (%s): %s → %s\n", *email, id, old, *role)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "promote:", err)
	os.Exit(1)
}
