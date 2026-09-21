package admin

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
	"github.com/hivemind/backend/pkg/grpcmiddleware"
)

const userSelect = `
	SELECT u.id, u.email, COALESCE(p.display_name,''), u.role::text, u.status, COALESCE(u.city_id::text,''), COALESCE(c.name,''),
	       u.age_verified, COALESCE(p.verification_status::text,''), u.created_at,
	       (SELECT count(*) FROM bookings b WHERE b.user_id = u.id),
	       (SELECT count(*) FROM reports r WHERE r.subject_type = 'user' AND r.subject_id = u.id)
	FROM users u LEFT JOIN user_profiles p ON p.user_id = u.id LEFT JOIN cities c ON c.id = u.city_id`

func scanUser(row pgx.Row) (*socialv1.AdminUser, error) {
	var u socialv1.AdminUser
	var created time.Time
	if err := row.Scan(&u.Id, &u.Email, &u.DisplayName, &u.Role, &u.Status, &u.CityId, &u.CityName, &u.AgeVerified, &u.VerificationStatus, &created, &u.BookingsCount, &u.ReportsAgainst); err != nil {
		return nil, err
	}
	u.CreatedAt = ts(created)
	return &u, nil
}

func (h *Handler) ListUsersAdmin(ctx context.Context, req *socialv1.ListUsersAdminRequest) (*socialv1.ListUsersAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, userSelect+`
		WHERE ($1 = '' OR u.email ILIKE $1 OR p.display_name ILIKE $1) AND ($2 = '' OR u.role::text = $2) AND ($3 = '' OR u.status = $3)
		ORDER BY u.created_at DESC, u.id LIMIT $4 OFFSET $5`, likePattern(req.GetQuery()), req.GetRole(), req.GetStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list users")
	}
	defer rows.Close()
	var out []*socialv1.AdminUser
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, internal(err, "list users")
		}
		out = append(out, u)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListUsersAdminResponse{Users: out, Page: page}, internal(rows.Err(), "list users")
}

func (h *Handler) GetUserAdmin(ctx context.Context, req *socialv1.GetUserAdminRequest) (*socialv1.AdminUserDetail, error) {
	u, err := scanUser(h.pool.QueryRow(ctx, userSelect+` WHERE u.id = $1`, req.GetUserId()))
	if errors.Is(err, pgx.ErrNoRows) || (err != nil && strings.Contains(err.Error(), "invalid input syntax")) {
		return nil, status.Error(codes.NotFound, "user not found")
	}
	if err != nil {
		return nil, internal(err, "load the user")
	}
	d := &socialv1.AdminUserDetail{User: u}
	if err := h.pool.QueryRow(ctx, `SELECT COALESCE(date_of_birth::text,'') FROM users WHERE id = $1`, u.Id).Scan(&d.DateOfBirth); err != nil {
		return nil, internal(err, "load the user")
	}
	if err := h.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(p.amount_minor) FILTER (WHERE p.status = 'captured'), 0),
		       COALESCE((SELECT sum(r.amount_minor) FROM refunds r JOIN payments p2 ON p2.id = r.payment_id JOIN orders o2 ON o2.id = p2.order_id
		                 JOIN bookings b2 ON b2.id = o2.booking_id WHERE b2.user_id = $1 AND r.status <> 'failed'), 0)
		FROM payments p JOIN orders o ON o.id = p.order_id JOIN bookings b ON b.id = o.booking_id WHERE b.user_id = $1`, u.Id).
		Scan(&d.TotalPaidMinor, &d.TotalRefundedMinor); err != nil {
		return nil, internal(err, "load payments")
	}
	rows, err := h.pool.Query(ctx, bookingSelect+` WHERE b.user_id = $1 ORDER BY b.created_at DESC LIMIT 10`, u.Id)
	if err != nil {
		return nil, internal(err, "load bookings")
	}
	if d.RecentBookings, err = collectBookings(rows); err != nil {
		return nil, internal(err, "load bookings")
	}
	crows, err := h.pool.Query(ctx, caseSelect+` WHERE r.subject_type = 'user' AND r.subject_id = $1 ORDER BY r.created_at DESC LIMIT 10`, u.Id)
	if err != nil {
		return nil, internal(err, "load cases")
	}
	if d.CasesAgainst, err = collectCases(crows); err != nil {
		return nil, internal(err, "load cases")
	}
	srows, err := h.pool.Query(ctx, sanctionSelect+` WHERE s.user_id = $1 ORDER BY s.created_at DESC LIMIT 20`, u.Id)
	if err != nil {
		return nil, internal(err, "load sanctions")
	}
	if d.Sanctions, err = collectSanctions(srows); err != nil {
		return nil, internal(err, "load sanctions")
	}
	if err := h.pool.QueryRow(ctx, `SELECT COALESCE(array_agg(consent_type ORDER BY consent_type), '{}') FROM consents WHERE user_id = $1`, u.Id).Scan(&d.Consents); err != nil {
		return nil, internal(err, "load consents")
	}
	return d, nil
}

// SetUserStatus suspends, bans or reinstates an account (the only path that lifts a ban) and closes its sessions.
func (h *Handler) SetUserStatus(ctx context.Context, req *socialv1.SetUserStatusRequest) (*socialv1.SetUserStatusResponse, error) {
	actorID, _ := actor(ctx)
	st := req.GetStatus()
	if err := need(st == "active" || st == "suspended" || st == "banned", "status must be active, suspended or banned"); err != nil {
		return nil, err
	}
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required"); err != nil {
		return nil, err
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		if err := canActOn(ctx, tx, req.GetUserId()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET status = $2, updated_at = now() WHERE id = $1`, req.GetUserId(), st); err != nil {
			return err
		}
		if st != "active" {
			if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, req.GetUserId()); err != nil {
				return err
			}
		}
		return auditTx(ctx, tx, actorID, "set_user_status", "user", req.GetUserId(), map[string]any{"status": st, "reason": req.GetReason()})
	})
	return &socialv1.SetUserStatusResponse{}, internal(err, "change the account status")
}

var assignableRoles = map[string]bool{"user": true, "host": true, "moderator": true, "support": true, "finance": true, "city_ops": true, "admin": true, "super_admin": true}

// SetUserRole (super_admin only): promote or demote. The last super admin can't be removed, and dropping a
// staff role also removes their authenticator.
func (h *Handler) SetUserRole(ctx context.Context, req *socialv1.SetUserRoleRequest) (*socialv1.SetUserRoleResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(assignableRoles[req.GetRole()], "unknown role"); err != nil {
		return nil, err
	}
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required"); err != nil {
		return nil, err
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		if err := canActOn(ctx, tx, req.GetUserId()); err != nil {
			return err
		}
		var old string
		if err := tx.QueryRow(ctx, `SELECT role::text FROM users WHERE id = $1`, req.GetUserId()).Scan(&old); err != nil {
			return err
		}
		if old == "super_admin" && req.GetRole() != "super_admin" {
			var others int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM users WHERE role = 'super_admin' AND status = 'active' AND id <> $1`, req.GetUserId()).Scan(&others); err != nil {
				return err
			}
			if others == 0 {
				return status.Error(codes.FailedPrecondition, "there must be at least one super admin")
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET role = $2::user_role, updated_at = now() WHERE id = $1`, req.GetUserId(), req.GetRole()); err != nil {
			return err
		}
		if !grpcmiddleware.IsStaffRole(req.GetRole()) {
			if _, err := tx.Exec(ctx, `DELETE FROM staff_totp WHERE user_id = $1`, req.GetUserId()); err != nil {
				return err
			}
		}
		return auditTx(ctx, tx, actorID, "set_user_role", "user", req.GetUserId(), map[string]any{"from": old, "to": req.GetRole(), "reason": req.GetReason()})
	})
	return &socialv1.SetUserRoleResponse{}, internal(err, "change the role")
}

func (h *Handler) ListStaff(ctx context.Context, _ *socialv1.ListStaffRequest) (*socialv1.ListStaffResponse, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT u.id, u.email, COALESCE(p.display_name,''), u.role::text, u.status,
		       EXISTS (SELECT 1 FROM staff_totp t WHERE t.user_id = u.id AND t.confirmed_at IS NOT NULL)
		FROM users u LEFT JOIN user_profiles p ON p.user_id = u.id
		WHERE u.role IN ('moderator','support','finance','city_ops','admin','super_admin')
		ORDER BY u.role, u.email`)
	if err != nil {
		return nil, internal(err, "list staff")
	}
	defer rows.Close()
	out := &socialv1.ListStaffResponse{}
	for rows.Next() {
		var m socialv1.StaffMember
		if err := rows.Scan(&m.UserId, &m.Email, &m.DisplayName, &m.Role, &m.Status, &m.TotpEnrolled); err != nil {
			return nil, internal(err, "list staff")
		}
		out.Staff = append(out.Staff, &m)
	}
	return out, internal(rows.Err(), "list staff")
}

func (h *Handler) ResetStaffTotp(ctx context.Context, req *socialv1.ResetStaffTotpRequest) (*socialv1.ResetStaffTotpResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required"); err != nil {
		return nil, err
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `SELECT role::text FROM users WHERE id = $1`, req.GetUserId()).Scan(&role); err != nil {
			return status.Error(codes.NotFound, "user not found")
		}
		if !grpcmiddleware.IsStaffRole(role) {
			return status.Error(codes.FailedPrecondition, "not a staff account")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM staff_totp WHERE user_id = $1`, req.GetUserId()); err != nil {
			return err
		}
		return auditTx(ctx, tx, actorID, "reset_staff_totp", "user", req.GetUserId(), map[string]any{"reason": req.GetReason()})
	})
	return &socialv1.ResetStaffTotpResponse{}, internal(err, "reset two-factor")
}

// ExportUserData answers a person's data-access request; who asked for it, and why, is audited.
func (h *Handler) ExportUserData(ctx context.Context, req *socialv1.ExportUserDataRequest) (*socialv1.ExportUserDataResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason (the request reference) is required"); err != nil {
		return nil, err
	}
	if h.exportUser == nil {
		return nil, status.Error(codes.Unimplemented, "export is not configured")
	}
	data, err := h.exportUser(ctx, req.GetUserId())
	if err != nil {
		return nil, internal(err, "export the data")
	}
	err = h.inTx(ctx, func(tx pgx.Tx) error {
		return auditTx(ctx, tx, actorID, "export_user_data", "user", req.GetUserId(), map[string]any{"reason": req.GetReason()})
	})
	return &socialv1.ExportUserDataResponse{Json: string(data), Filename: "hivemind-user-" + req.GetUserId() + ".json"}, internal(err, "record the export")
}

// inTx runs fn in a transaction (committed when it returns nil).
func (h *Handler) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
