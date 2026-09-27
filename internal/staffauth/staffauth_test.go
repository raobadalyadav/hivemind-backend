package staffauth

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hivemind/backend/pkg/security"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		url = "postgres://hivemind:hivemind@localhost:5432/hivemind?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil || pool.Ping(context.Background()) != nil {
		t.Skip("postgres not reachable")
	}
	t.Cleanup(pool.Close)
	return pool
}

// codeFor computes the current code for a secret the test learned from Enroll (as an authenticator app would).
func codeFor(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	return security.TOTPCode(secret, at)
}

func TestTwoFactor_EnrollConfirmVerifyReplayAndLockout(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tokens := security.NewTokenIssuer("test-secret-test-secret-test-secret", time.Hour)
	svc := NewService(pool, security.NewSealer("totp-key-of-at-least-32-characters!!"), tokens)
	clock := time.Now()
	svc.now = func() time.Time { return clock }

	var staff, plain string
	sfx := time.Now().Format("150405.000000000")
	pool.QueryRow(ctx, `INSERT INTO users (email, role) VALUES ($1, 'finance') RETURNING id`, "tfa-"+sfx+"@example.com").Scan(&staff)
	t.Cleanup(func() { pool.Exec(ctx, `UPDATE users SET role = 'user' WHERE id = $1`, staff) })
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "tfa-user-"+sfx+"@example.com").Scan(&plain)

	if _, _, _, err := svc.Enroll(ctx, plain); !errors.Is(err, ErrNotStaff) {
		t.Fatalf("a normal user can't enrol: %v", err)
	}
	if _, err := svc.Verify(ctx, staff, "123456"); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("verify before enrolling: %v", err)
	}
	secret, uri, devCode, err := svc.Enroll(ctx, staff)
	if err != nil || secret == "" || uri == "" {
		t.Fatalf("enroll: %v", err)
	}
	if devCode != "" {
		t.Fatalf("dev codes are off by default: %q", devCode)
	}
	var stored string
	pool.QueryRow(ctx, `SELECT secret_enc FROM staff_totp WHERE user_id=$1`, staff).Scan(&stored)
	if stored == secret {
		t.Fatal("the secret must be stored sealed, not in the clear")
	}

	sess, err := svc.Confirm(ctx, staff, codeFor(t, secret, clock))
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	claims, err := tokens.Verify(sess.AccessToken)
	if err != nil || !claims.MFA || claims.Role != "finance" {
		t.Fatalf("the session token must carry the mfa claim: %+v %v", claims, err)
	}
	if _, _, _, err := svc.Enroll(ctx, staff); !errors.Is(err, ErrAlreadyEnrol) {
		t.Fatalf("a confirmed authenticator can't be replaced by the user: %v", err)
	}

	// the same code can't be used twice, the next one can
	if _, err := svc.Verify(ctx, staff, codeFor(t, secret, clock)); !errors.Is(err, ErrBadCode) {
		t.Fatalf("replay must fail: %v", err)
	}
	clock = clock.Add(31 * time.Second)
	if _, err := svc.Verify(ctx, staff, codeFor(t, secret, clock)); err != nil {
		t.Fatalf("the next code works: %v", err)
	}

	// five wrong codes lock it, even for the right code
	for i := 0; i < 5; i++ {
		clock = clock.Add(31 * time.Second)
		if _, err := svc.Verify(ctx, staff, "000000"); !errors.Is(err, ErrBadCode) {
			t.Fatalf("wrong code %d: %v", i, err)
		}
	}
	if _, err := svc.Verify(ctx, staff, codeFor(t, secret, clock)); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked after five failures: %v", err)
	}
	clock = clock.Add(16 * time.Minute)
	if _, err := svc.Verify(ctx, staff, codeFor(t, secret, clock)); err != nil {
		t.Fatalf("unlocked after 15 minutes: %v", err)
	}

	// a demoted account can no longer mint a staff token
	pool.Exec(ctx, `UPDATE users SET role = 'user' WHERE id = $1`, staff)
	clock = clock.Add(31 * time.Second)
	if _, err := svc.Verify(ctx, staff, codeFor(t, secret, clock)); !errors.Is(err, ErrNotStaff) {
		t.Fatalf("demoted: %v", err)
	}
}

type fakeGoogle map[string]string // id token → google user id

func (f fakeGoogle) Verify(tok string) (string, string, error) {
	if id, ok := f[tok]; ok {
		return id, id + "@example.com", nil
	}
	return "", "", errors.New("bad token")
}

func TestSignIn_OnlyExistingActiveStaff_NeverCreatesAccounts(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tokens := security.NewTokenIssuer("test-secret-test-secret-test-secret", time.Hour)
	sfx := time.Now().Format("150405.000000000")
	var staff, normal, suspended string
	pool.QueryRow(ctx, `INSERT INTO users (email, role) VALUES ($1,'moderator') RETURNING id`, "si-staff-"+sfx+"@example.com").Scan(&staff)
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "si-user-"+sfx+"@example.com").Scan(&normal)
	pool.QueryRow(ctx, `INSERT INTO users (email, role, status) VALUES ($1,'admin','suspended') RETURNING id`, "si-susp-"+sfx+"@example.com").Scan(&suspended)
	t.Cleanup(func() { pool.Exec(ctx, `UPDATE users SET role = 'user' WHERE id IN ($1, $2)`, staff, suspended) })
	for id, g := range map[string]string{staff: "g-staff-" + sfx, normal: "g-user-" + sfx, suspended: "g-susp-" + sfx} {
		pool.Exec(ctx, `INSERT INTO oauth_identities (user_id, provider, provider_user_id) VALUES ($1,'google',$2)`, id, g)
	}
	svc := NewService(pool, security.NewSealer("totp-key-of-at-least-32-characters!!"), tokens).WithGoogle(fakeGoogle{
		"t-staff": "g-staff-" + sfx, "t-user": "g-user-" + sfx, "t-susp": "g-susp-" + sfx, "t-stranger": "g-nobody-" + sfx,
	})

	s, err := svc.SignIn(ctx, "t-staff")
	if err != nil || s.UserId != staff || s.Role != "moderator" {
		t.Fatalf("a staff member signs in: %v", err)
	}
	if c, _ := tokens.Verify(s.AccessToken); c == nil || c.MFA {
		t.Fatal("the first-step token must NOT carry the two-factor claim")
	}
	for _, tok := range []string{"t-user", "t-susp", "t-stranger", "garbage", ""} {
		if _, err := svc.SignIn(ctx, tok); !errors.Is(err, ErrSignInFailed) {
			t.Fatalf("%q must be refused with the same answer: %v", tok, err)
		}
	}
	var created int
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM oauth_identities WHERE provider_user_id = $1) + (SELECT count(*) FROM users WHERE email = $2)`,
		"g-nobody-"+sfx, "g-nobody-"+sfx+"@example.com").Scan(&created)
	if created != 0 {
		t.Fatal("staff sign-in must never create an account for a stranger")
	}
	if _, err := NewService(pool, security.NewSealer("totp-key-of-at-least-32-characters!!"), tokens).SignIn(ctx, "t-staff"); !errors.Is(err, ErrSignInFailed) {
		t.Fatalf("without a Google verifier nothing signs in: %v", err)
	}
}

func TestWithDevCodes_PrintsTheCurrentCodeOnlyWhenTurnedOn(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tokens := security.NewTokenIssuer("test-secret-test-secret-test-secret", time.Hour)
	sealer := security.NewSealer("totp-key-of-at-least-32-characters!!")
	clock := time.Now()

	sfx := time.Now().Format("150405.000000000")
	var staff string
	pool.QueryRow(ctx, `INSERT INTO users (email, role) VALUES ($1, 'finance') RETURNING id`, "dev-"+sfx+"@example.com").Scan(&staff)
	t.Cleanup(func() { pool.Exec(ctx, `UPDATE users SET role = 'user' WHERE id = $1`, staff) })

	// off by default (production): EnrollTotp/GetTotpStatus never print a code
	off := NewService(pool, sealer, tokens)
	off.now = func() time.Time { return clock }
	secret, _, devCode, err := off.Enroll(ctx, staff)
	if err != nil || devCode != "" {
		t.Fatalf("dev codes off: enroll must not print a code: %q %v", devCode, err)
	}
	if _, err := off.Confirm(ctx, staff, codeFor(t, secret, clock)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, gotCode, err := off.Status(ctx, staff); err != nil || gotCode != "" {
		t.Fatalf("dev codes off: status must not print a code: %q %v", gotCode, err)
	}

	// on (dev mode): status prints a code that actually verifies right now (advance past the step Confirm
	// already used above, or the printed code would be rejected as a replay of that same step)
	clock = clock.Add(31 * time.Second)
	on := NewService(pool, sealer, tokens).WithDevCodes(true)
	on.now = func() time.Time { return clock }
	_, _, _, printed, err := on.Status(ctx, staff)
	if err != nil || printed == "" || len(printed) != 6 {
		t.Fatalf("dev codes on: status should print a 6-digit code: %q %v", printed, err)
	}
	if _, err := on.Verify(ctx, staff, printed); err != nil {
		t.Fatalf("the printed code must be the real current code: %v", err)
	}
}
