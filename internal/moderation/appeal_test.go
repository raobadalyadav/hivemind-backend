package moderation

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAppealCase_OnlyTheSubjectOfAResolvedCase_Once(t *testing.T) {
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
	sfx := time.Now().Format("150405.000000000")
	var reporter, subject, stranger string
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "ap-r-"+sfx+"@example.com").Scan(&reporter)
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "ap-s-"+sfx+"@example.com").Scan(&subject)
	pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, "ap-x-"+sfx+"@example.com").Scan(&stranger)
	svc := NewService(NewRepository(pool))
	c, err := svc.SubmitReport(ctx, &Case{ReporterID: reporter, SubjectType: "user", SubjectID: subject, Reason: "spam"})
	if err != nil {
		t.Fatal(err)
	}
	long := "I was not the one spamming, it was a shared phone"

	if _, err := svc.AppealCase(ctx, c.ID, subject, long); !errors.Is(err, ErrNotEligible) {
		t.Fatalf("an unresolved case can't be appealed yet: %v", err)
	}
	if _, err := svc.ResolveCase(ctx, c.ID, "warned"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AppealCase(ctx, c.ID, subject, "too short"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("a real statement is required: %v", err)
	}
	if _, err := svc.AppealCase(ctx, c.ID, stranger, long); !errors.Is(err, ErrNotEligible) {
		t.Fatalf("a stranger can't appeal someone else's case: %v", err)
	}
	if _, err := svc.AppealCase(ctx, c.ID, reporter, long); !errors.Is(err, ErrNotEligible) {
		t.Fatalf("the reporter can't appeal a decision about someone else: %v", err)
	}
	if _, err := svc.AppealCase(ctx, "not-a-uuid", subject, long); !errors.Is(err, ErrNotEligible) {
		t.Fatalf("a malformed id is just not yours: %v", err)
	}
	id, err := svc.AppealCase(ctx, c.ID, subject, long)
	if err != nil || id == "" {
		t.Fatalf("the subject can appeal: %v", err)
	}
	var st, appealStatus string
	pool.QueryRow(ctx, `SELECT status::text FROM moderation_cases WHERE id = $1`, c.ID).Scan(&st)
	pool.QueryRow(ctx, `SELECT status FROM appeals WHERE id = $1`, id).Scan(&appealStatus)
	if st != "appealed" || appealStatus != "pending" {
		t.Fatalf("case reopened for a moderator: %s / %s", st, appealStatus)
	}
	if _, err := svc.AppealCase(ctx, c.ID, subject, strings.Repeat("x", 20)); !errors.Is(err, ErrNotEligible) {
		t.Fatalf("only one appeal per case: %v", err)
	}
}
