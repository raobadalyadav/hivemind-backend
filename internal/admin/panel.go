package admin

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
	"github.com/hivemind/backend/internal/notifications"
	"github.com/hivemind/backend/pkg/grpcmiddleware"
)

// The panel RPCs live on Handler and read the database directly through this pool; the permission each one
// needs is in pkg/grpcmiddleware/staff.go and is checked before any of them runs.

// Hooks into other domains, wired in cmd/api so this package doesn't import them.
type (
	// PlanCanceller cancels a plan the way the host would (bookings refunded, attendees told).
	PlanCanceller func(ctx context.Context, planID, actorID, reason string) error
	// UserExporter returns everything held about a person as JSON.
	UserExporter func(ctx context.Context, userID string) ([]byte, error)
)

// WithPanel gives the panel its database and the two cross-domain actions.
func (h *Handler) WithPanel(pool *pgxpool.Pool, cancel PlanCanceller, export UserExporter) *Handler {
	h.pool, h.cancelPlan, h.exportUser = pool, cancel, export
	return h
}

const (
	defaultPage = 25
	maxPage     = 100
)

// pageParams reads an opaque page token (an offset) and asks for one row more than the page, so has_more is exact.
func pageParams(p *socialv1.PageRequest) (limit, offset int) {
	limit = int(p.GetPageSize())
	if limit <= 0 {
		limit = defaultPage
	}
	if limit > maxPage {
		limit = maxPage
	}
	offset, _ = strconv.Atoi(p.GetPageToken())
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// pageResp trims the extra row and builds the response cursor.
func pageResp[T any](rows []T, limit, offset int) ([]T, *socialv1.PageResponse) {
	if len(rows) > limit {
		return rows[:limit], &socialv1.PageResponse{HasMore: true, NextPageToken: strconv.Itoa(offset + limit)}
	}
	return rows, &socialv1.PageResponse{}
}

// likePattern turns search text into an ILIKE pattern with wildcards escaped ("" = no filter).
func likePattern(q string) string {
	q = strings.TrimSpace(q)
	if q == "" {
		return ""
	}
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

func ts(t time.Time) *timestamppb.Timestamp { return timestamppb.New(t) }

func tsp(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// auditTx records who did what, in the same transaction as the action.
func auditTx(ctx context.Context, tx pgx.Tx, actorID, action, subjectType, subjectID string, details map[string]any) error {
	raw, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_logs (actor_id, action, subject_type, subject_id, details)
		VALUES (NULLIF($1,'')::uuid, $2, $3, NULLIF($4,'')::uuid, $5)`, actorID, action, subjectType, subjectID, raw)
	return err
}

func actor(ctx context.Context) (id, role string) {
	id, _ = grpcmiddleware.UserIDFromContext(ctx)
	role, _ = grpcmiddleware.RoleFromContext(ctx)
	return id, role
}

func need(cond bool, msg string) error {
	if cond {
		return nil
	}
	return status.Error(codes.InvalidArgument, msg)
}

func internal(err error, what string) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	return status.Error(codes.Internal, "failed to "+what)
}

// canActOn refuses acting on yourself, and on other staff unless you are super_admin.
func canActOn(ctx context.Context, tx pgx.Tx, targetID string) error {
	actorID, actorRole := actor(ctx)
	if targetID == actorID {
		return status.Error(codes.FailedPrecondition, "you can't do this to your own account")
	}
	var targetRole, targetStatus string
	if err := tx.QueryRow(ctx, `SELECT role::text, status FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&targetRole, &targetStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return status.Error(codes.NotFound, "user not found")
		}
		return err
	}
	if targetStatus == "deleted" {
		return status.Error(codes.FailedPrecondition, "this account was deleted")
	}
	if grpcmiddleware.IsStaffRole(targetRole) && actorRole != "super_admin" {
		return status.Error(codes.PermissionDenied, "only a super admin can change another staff account")
	}
	return nil
}

// tellUser sends an in-app notice (silently skipped if the person is not active or muted it).
func tellUser(ctx context.Context, db notifications.DB, userID, kind, title, body, link string) {
	_, _ = notifications.Emit(ctx, db, notifications.Event{UserID: userID, Type: kind, Title: title, Body: body, DeepLink: link})
}
