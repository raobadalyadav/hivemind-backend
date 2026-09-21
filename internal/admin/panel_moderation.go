package admin

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
)

// ---- cases ------------------------------------------------------------------------------------------------

const caseSelect = `
	SELECT mc.id, mc.status::text, mc.severity::text, mc.auto_flagged, mc.resolution, r.subject_type, r.subject_id::text,
	       COALESCE(CASE r.subject_type
	         WHEN 'user'      THEN (SELECT display_name FROM user_profiles WHERE user_id = r.subject_id)
	         WHEN 'post'      THEN (SELECT left(body, 140) FROM posts WHERE id = r.subject_id)
	         WHEN 'comment'   THEN (SELECT left(body, 140) FROM comments WHERE id = r.subject_id)
	         WHEN 'plan'      THEN (SELECT title FROM plans WHERE id = r.subject_id)
	         WHEN 'community' THEN (SELECT name FROM communities WHERE id = r.subject_id)
	         WHEN 'message'   THEN (SELECT left(body, 140) FROM messages WHERE id = r.subject_id)
	         WHEN 'story'     THEN (SELECT left(caption, 140) FROM stories WHERE id = r.subject_id)
	       END, ''),
	       r.reason, r.reporter_id::text, COALESCE(rp.display_name, ''), mc.created_at
	FROM moderation_cases mc JOIN reports r ON r.id = mc.report_id LEFT JOIN user_profiles rp ON rp.user_id = r.reporter_id`

func collectCases(rows pgx.Rows) ([]*socialv1.AdminCase, error) {
	defer rows.Close()
	var out []*socialv1.AdminCase
	for rows.Next() {
		var c socialv1.AdminCase
		var created time.Time
		if err := rows.Scan(&c.Id, &c.Status, &c.Severity, &c.AutoFlagged, &c.Resolution, &c.SubjectType, &c.SubjectId, &c.SubjectPreview, &c.Reason, &c.ReporterId, &c.ReporterName, &created); err != nil {
			return nil, err
		}
		c.CreatedAt = ts(created)
		out = append(out, &c)
	}
	return out, rows.Err()
}

func (h *Handler) ListCasesAdmin(ctx context.Context, req *socialv1.ListCasesAdminRequest) (*socialv1.ListCasesAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, caseSelect+`
		WHERE ($1 = '' OR mc.status::text = $1) AND ($2 = '' OR mc.severity::text = $2)
		ORDER BY (mc.status IN ('open','appealed')) DESC, (mc.severity = 'severe') DESC, mc.created_at DESC, mc.id LIMIT $3 OFFSET $4`,
		req.GetStatus(), req.GetSeverity(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list cases")
	}
	out, err := collectCases(rows)
	if err != nil {
		return nil, internal(err, "list cases")
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListCasesAdminResponse{Cases: out, Page: page}, nil
}

// ---- sanctions --------------------------------------------------------------------------------------------

const sanctionSelect = `
	SELECT s.id, s.user_id::text, COALESCE(p.display_name, ''), COALESCE(s.case_id::text, ''), s.sanction_type, s.reason,
	       COALESCE(s.issued_by::text, ''), s.expires_at, s.revoked_at, s.created_at
	FROM sanctions s LEFT JOIN user_profiles p ON p.user_id = s.user_id`

func collectSanctions(rows pgx.Rows) ([]*socialv1.AdminSanction, error) {
	defer rows.Close()
	var out []*socialv1.AdminSanction
	for rows.Next() {
		var s socialv1.AdminSanction
		var expires, revoked *time.Time
		var created time.Time
		if err := rows.Scan(&s.Id, &s.UserId, &s.UserName, &s.CaseId, &s.Type, &s.Reason, &s.IssuedBy, &expires, &revoked, &created); err != nil {
			return nil, err
		}
		s.ExpiresAt, s.RevokedAt, s.CreatedAt = tsp(expires), tsp(revoked), ts(created)
		out = append(out, &s)
	}
	return out, rows.Err()
}

// reinstateIfClear puts a suspended/banned account back to active once no sanction (unrevoked, unexpired
// suspension or ban) still holds it. Accounts suspended directly (SetUserStatus) have no sanction row and are
// only reinstated by staff through SetUserStatus, never by this.
func reinstateIfClear(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE users SET status = 'active', updated_at = now()
		WHERE id = $1 AND status IN ('suspended','banned')
		  AND EXISTS (SELECT 1 FROM sanctions WHERE user_id = $1 AND sanction_type IN ('suspension','ban') AND revoked_at IS NOT NULL)
		  AND NOT EXISTS (SELECT 1 FROM sanctions WHERE user_id = $1 AND sanction_type IN ('suspension','ban') AND revoked_at IS NULL
		                  AND (expires_at IS NULL OR expires_at > now()))`, userID)
	return err
}

func (h *Handler) IssueSanction(ctx context.Context, req *socialv1.IssueSanctionRequest) (*socialv1.IssueSanctionResponse, error) {
	actorID, _ := actor(ctx)
	typ := req.GetType()
	if err := need(typ == "warning" || typ == "suspension" || typ == "ban", "type must be warning, suspension or ban"); err != nil {
		return nil, err
	}
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required: the person is told"); err != nil {
		return nil, err
	}
	if err := need(req.GetDurationDays() >= 0 && req.GetDurationDays() <= 365, "duration must be 0–365 days"); err != nil {
		return nil, err
	}
	var id string
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		if err := canActOn(ctx, tx, req.GetUserId()); err != nil {
			return err
		}
		var expires *time.Time
		if typ == "suspension" && req.GetDurationDays() > 0 {
			t := time.Now().Add(time.Duration(req.GetDurationDays()) * 24 * time.Hour)
			expires = &t
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO sanctions (user_id, case_id, sanction_type, reason, issued_by, expires_at)
			VALUES ($1, NULLIF($2,'')::uuid, $3, $4, $5, $6) RETURNING id`,
			req.GetUserId(), req.GetCaseId(), typ, req.GetReason(), actorID, expires).Scan(&id); err != nil {
			return err
		}
		title := map[string]string{"warning": "A warning about your account", "suspension": "Your account was suspended", "ban": "Your account was banned"}[typ]
		tellUser(ctx, tx, req.GetUserId(), "SANCTION", title, req.GetReason(), "") // before the status flips: only active accounts get in-app notices
		if typ != "warning" {
			st := map[string]string{"suspension": "suspended", "ban": "banned"}[typ]
			if _, err := tx.Exec(ctx, `UPDATE users SET status = $2, updated_at = now() WHERE id = $1`, req.GetUserId(), st); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, req.GetUserId()); err != nil {
				return err
			}
		}
		return auditTx(ctx, tx, actorID, "issue_sanction", "user", req.GetUserId(), map[string]any{"type": typ, "reason": req.GetReason(), "sanction_id": id, "case_id": req.GetCaseId()})
	})
	if err != nil {
		return nil, internal(err, "issue the sanction")
	}
	rows, err := h.pool.Query(ctx, sanctionSelect+` WHERE s.id = $1`, id)
	if err != nil {
		return nil, internal(err, "load the sanction")
	}
	list, err := collectSanctions(rows)
	if err != nil || len(list) != 1 {
		return nil, internal(err, "load the sanction")
	}
	return &socialv1.IssueSanctionResponse{Sanction: list[0]}, nil
}

func (h *Handler) RevokeSanction(ctx context.Context, req *socialv1.RevokeSanctionRequest) (*socialv1.RevokeSanctionResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required"); err != nil {
		return nil, err
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		var userID string
		err := tx.QueryRow(ctx, `UPDATE sanctions SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL RETURNING user_id::text`, req.GetSanctionId()).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return status.Error(codes.FailedPrecondition, "this sanction doesn't exist or was already revoked")
		}
		if err != nil {
			return err
		}
		if err := reinstateIfClear(ctx, tx, userID); err != nil {
			return err
		}
		return auditTx(ctx, tx, actorID, "revoke_sanction", "user", userID, map[string]any{"sanction_id": req.GetSanctionId(), "reason": req.GetReason()})
	})
	return &socialv1.RevokeSanctionResponse{}, internal(err, "revoke the sanction")
}

// LiftExpiredSanctions ends suspensions whose time is up and reinstates those people (worker job).
func LiftExpiredSanctions(ctx context.Context, pool *pgxpool.Pool, _ time.Time) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `UPDATE sanctions SET revoked_at = now() WHERE revoked_at IS NULL AND expires_at IS NOT NULL AND expires_at <= now() RETURNING user_id::text`)
	if err != nil {
		return 0, err
	}
	var users []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return 0, err
		}
		users = append(users, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, u := range users {
		if err := reinstateIfClear(ctx, tx, u); err != nil {
			return 0, err
		}
	}
	return len(users), tx.Commit(ctx)
}

// ---- appeals ----------------------------------------------------------------------------------------------

func (h *Handler) ListAppeals(ctx context.Context, req *socialv1.ListAppealsRequest) (*socialv1.ListAppealsResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT a.id, COALESCE(a.case_id::text,''), a.user_id::text, COALESCE(p.display_name,''), a.statement, a.status, a.decision_note,
		       COALESCE(mc.resolution,''), a.created_at, a.decided_at
		FROM appeals a LEFT JOIN user_profiles p ON p.user_id = a.user_id LEFT JOIN moderation_cases mc ON mc.id = a.case_id
		WHERE $1 = '' OR a.status = $1
		ORDER BY (a.status = 'pending') DESC, a.created_at DESC, a.id LIMIT $2 OFFSET $3`, req.GetStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list appeals")
	}
	defer rows.Close()
	var out []*socialv1.AdminAppeal
	for rows.Next() {
		var a socialv1.AdminAppeal
		var created time.Time
		var decided *time.Time
		if err := rows.Scan(&a.Id, &a.CaseId, &a.UserId, &a.UserName, &a.Statement, &a.Status, &a.DecisionNote, &a.CaseResolution, &created, &decided); err != nil {
			return nil, internal(err, "list appeals")
		}
		a.CreatedAt, a.DecidedAt = ts(created), tsp(decided)
		out = append(out, &a)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListAppealsResponse{Appeals: out, Page: page}, internal(rows.Err(), "list appeals")
}

// DecideAppeal upholds the decision or overturns it (lifting the sanctions that came from that case).
func (h *Handler) DecideAppeal(ctx context.Context, req *socialv1.DecideAppealRequest) (*socialv1.DecideAppealResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetNote()) != "", "write a short note: the person sees it"); err != nil {
		return nil, err
	}
	result := "upheld"
	if req.GetOverturn() {
		result = "overturned"
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		var userID, caseID string
		err := tx.QueryRow(ctx, `
			UPDATE appeals SET status = $2, decision_note = $3, decided_by = $4, decided_at = now()
			WHERE id = $1 AND status = 'pending' RETURNING user_id::text, COALESCE(case_id::text,'')`, req.GetAppealId(), result, req.GetNote(), actorID).Scan(&userID, &caseID)
		if errors.Is(err, pgx.ErrNoRows) {
			return status.Error(codes.FailedPrecondition, "this appeal doesn't exist or was already decided")
		}
		if err != nil {
			return err
		}
		if caseID != "" {
			if _, err := tx.Exec(ctx, `UPDATE moderation_cases SET status = 'resolved', updated_at = now() WHERE id = $1`, caseID); err != nil {
				return err
			}
		}
		if req.GetOverturn() && caseID != "" {
			if _, err := tx.Exec(ctx, `UPDATE sanctions SET revoked_at = now() WHERE case_id = $1 AND revoked_at IS NULL`, caseID); err != nil {
				return err
			}
			if err := reinstateIfClear(ctx, tx, userID); err != nil {
				return err
			}
		}
		title := "Your appeal was upheld"
		if req.GetOverturn() {
			title = "Your appeal succeeded"
		}
		tellUser(ctx, tx, userID, "APPEAL_DECISION", title, req.GetNote(), "")
		return auditTx(ctx, tx, actorID, "decide_appeal", "user", userID, map[string]any{"appeal_id": req.GetAppealId(), "result": result, "note": req.GetNote()})
	})
	return &socialv1.DecideAppealResponse{}, internal(err, "decide the appeal")
}

// ---- audit log --------------------------------------------------------------------------------------------

func (h *Handler) ListAuditLogs(ctx context.Context, req *socialv1.ListAuditLogsRequest) (*socialv1.ListAuditLogsResponse, error) {
	limit, offset := pageParams(req.GetPage())
	var from, to *time.Time
	if req.GetFrom() != nil {
		t := req.GetFrom().AsTime()
		from = &t
	}
	if req.GetTo() != nil {
		t := req.GetTo().AsTime()
		to = &t
	}
	rows, err := h.pool.Query(ctx, `
		SELECT a.id, COALESCE(a.actor_id::text,''), COALESCE(u.email,''), a.action, a.subject_type, COALESCE(a.subject_id::text,''), a.details::text, a.created_at
		FROM audit_logs a LEFT JOIN users u ON u.id = a.actor_id
		WHERE ($1 = '' OR a.actor_id::text = $1) AND ($2 = '' OR a.action = $2) AND ($3 = '' OR a.subject_id::text = $3)
		  AND ($4::timestamptz IS NULL OR a.created_at >= $4) AND ($5::timestamptz IS NULL OR a.created_at < $5)
		ORDER BY a.created_at DESC, a.id LIMIT $6 OFFSET $7`, req.GetActorId(), req.GetAction(), req.GetSubjectId(), from, to, limit+1, offset)
	if err != nil {
		return nil, internal(err, "list the audit log")
	}
	defer rows.Close()
	var out []*socialv1.AdminAuditLog
	for rows.Next() {
		var l socialv1.AdminAuditLog
		var created time.Time
		if err := rows.Scan(&l.Id, &l.ActorId, &l.ActorEmail, &l.Action, &l.SubjectType, &l.SubjectId, &l.DetailsJson, &created); err != nil {
			return nil, internal(err, "list the audit log")
		}
		l.CreatedAt = ts(created)
		out = append(out, &l)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListAuditLogsResponse{Logs: out, Page: page}, internal(rows.Err(), "list the audit log")
}
