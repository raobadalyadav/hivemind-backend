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
)

// ---- plans ------------------------------------------------------------------------------------------------

func (h *Handler) ListPlansAdmin(ctx context.Context, req *socialv1.ListPlansAdminRequest) (*socialv1.ListPlansAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT p.id, p.title, p.host_id, COALESCE(hp.display_name,''), COALESCE(p.city_id::text,''), p.status::text, p.review_status, p.review_note,
		       p.price_minor, p.currency, p.capacity, p.confirmed_count, p.starts_at, p.created_at
		FROM plans p LEFT JOIN user_profiles hp ON hp.user_id = p.host_id
		WHERE ($1 = '' OR p.title ILIKE $1 OR hp.display_name ILIKE $1) AND ($2 = '' OR p.status::text = $2) AND ($3 = '' OR p.review_status = $3)
		ORDER BY (p.review_status = 'pending') DESC, p.created_at DESC, p.id LIMIT $4 OFFSET $5`,
		likePattern(req.GetQuery()), req.GetStatus(), req.GetReviewStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list plans")
	}
	defer rows.Close()
	var out []*socialv1.AdminPlan
	for rows.Next() {
		var p socialv1.AdminPlan
		var starts, created time.Time
		if err := rows.Scan(&p.Id, &p.Title, &p.HostId, &p.HostName, &p.CityId, &p.Status, &p.ReviewStatus, &p.ReviewNote, &p.PriceMinor, &p.Currency, &p.Capacity, &p.Booked, &starts, &created); err != nil {
			return nil, internal(err, "list plans")
		}
		p.StartsAt, p.CreatedAt = ts(starts), ts(created)
		out = append(out, &p)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListPlansAdminResponse{Plans: out, Page: page}, internal(rows.Err(), "list plans")
}

// ReviewPlan approves or rejects a plan waiting in the review queue and tells the host.
func (h *Handler) ReviewPlan(ctx context.Context, req *socialv1.ReviewPlanRequest) (*socialv1.ReviewPlanResponse, error) {
	actorID, _ := actor(ctx)
	if !req.GetApprove() {
		if err := need(strings.TrimSpace(req.GetNote()) != "", "say why the plan is rejected: the host sees it"); err != nil {
			return nil, err
		}
	}
	newStatus := "rejected"
	if req.GetApprove() {
		newStatus = "approved"
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		var hostID, title string
		err := tx.QueryRow(ctx, `
			UPDATE plans SET review_status = $2, review_note = $3, updated_at = now()
			WHERE id = $1 AND review_status = 'pending' RETURNING host_id, title`, req.GetPlanId(), newStatus, req.GetNote()).Scan(&hostID, &title)
		if errors.Is(err, pgx.ErrNoRows) {
			return status.Error(codes.FailedPrecondition, "this plan is not waiting for review")
		}
		if err != nil {
			return err
		}
		if err := auditTx(ctx, tx, actorID, "review_plan", "plan", req.GetPlanId(), map[string]any{"result": newStatus, "note": req.GetNote()}); err != nil {
			return err
		}
		if req.GetApprove() {
			tellUser(ctx, tx, hostID, "PLAN_REVIEW", "Your plan is live", "“"+title+"” was approved and is now visible.", "hivemind://plans/"+req.GetPlanId())
		} else {
			tellUser(ctx, tx, hostID, "PLAN_REVIEW", "Your plan wasn't approved", "“"+title+"”: "+req.GetNote(), "hivemind://plans/"+req.GetPlanId())
		}
		return nil
	})
	return &socialv1.ReviewPlanResponse{}, internal(err, "review the plan")
}

// CancelPlanAdmin cancels a plan through the same path a host would use, so bookings are refunded and people told.
func (h *Handler) CancelPlanAdmin(ctx context.Context, req *socialv1.CancelPlanAdminRequest) (*socialv1.CancelPlanAdminResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required"); err != nil {
		return nil, err
	}
	if h.cancelPlan == nil {
		return nil, status.Error(codes.Unimplemented, "plan cancellation is not configured")
	}
	if err := h.cancelPlan(ctx, req.GetPlanId(), actorID, req.GetReason()); err != nil {
		return nil, internal(err, "cancel the plan")
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		return auditTx(ctx, tx, actorID, "cancel_plan", "plan", req.GetPlanId(), map[string]any{"reason": req.GetReason()})
	})
	return &socialv1.CancelPlanAdminResponse{}, internal(err, "record the cancellation")
}

// ---- bookings ---------------------------------------------------------------------------------------------

const bookingSelect = `
	SELECT b.id, b.plan_id, COALESCE(pl.title,''), b.user_id, COALESCE(up.display_name, u.email), b.status::text, b.price_minor, b.currency, b.created_at
	FROM bookings b JOIN users u ON u.id = b.user_id LEFT JOIN user_profiles up ON up.user_id = b.user_id LEFT JOIN plans pl ON pl.id = b.plan_id`

func collectBookings(rows pgx.Rows) ([]*socialv1.AdminBooking, error) {
	defer rows.Close()
	var out []*socialv1.AdminBooking
	for rows.Next() {
		var b socialv1.AdminBooking
		var created time.Time
		if err := rows.Scan(&b.Id, &b.PlanId, &b.PlanTitle, &b.UserId, &b.UserName, &b.Status, &b.PriceMinor, &b.Currency, &created); err != nil {
			return nil, err
		}
		b.CreatedAt = ts(created)
		out = append(out, &b)
	}
	return out, rows.Err()
}

func (h *Handler) ListBookingsAdmin(ctx context.Context, req *socialv1.ListBookingsAdminRequest) (*socialv1.ListBookingsAdminResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, bookingSelect+`
		WHERE ($1 = '' OR pl.title ILIKE $1 OR u.email ILIKE $1) AND ($2 = '' OR b.status::text = $2)
		  AND ($3 = '' OR b.plan_id::text = $3) AND ($4 = '' OR b.user_id::text = $4)
		ORDER BY b.created_at DESC, b.id LIMIT $5 OFFSET $6`,
		likePattern(req.GetQuery()), req.GetStatus(), req.GetPlanId(), req.GetUserId(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list bookings")
	}
	out, err := collectBookings(rows)
	if err != nil {
		return nil, internal(err, "list bookings")
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListBookingsAdminResponse{Bookings: out, Page: page}, nil
}

// ---- host applications ------------------------------------------------------------------------------------

func (h *Handler) ListHostApplications(ctx context.Context, req *socialv1.ListHostApplicationsRequest) (*socialv1.ListHostApplicationsResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT pa.host_id, COALESCE(p.display_name,''), u.email, pa.status::text, pa.bank_last4, pa.ifsc, pa.id_document_url, pa.reject_reason
		FROM payout_accounts pa JOIN users u ON u.id = pa.host_id LEFT JOIN user_profiles p ON p.user_id = pa.host_id
		WHERE $1 = '' OR pa.status::text = $1
		ORDER BY (pa.status = 'pending') DESC, u.created_at DESC, pa.id LIMIT $2 OFFSET $3`, req.GetStatus(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list host applications")
	}
	defer rows.Close()
	var out []*socialv1.AdminHostApplication
	for rows.Next() {
		var a socialv1.AdminHostApplication
		if err := rows.Scan(&a.UserId, &a.DisplayName, &a.Email, &a.Status, &a.BankLast4, &a.Ifsc, &a.IdDocumentUrl, &a.RejectReason); err != nil {
			return nil, internal(err, "list host applications")
		}
		out = append(out, &a)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.ListHostApplicationsResponse{Applications: out, Page: page}, internal(rows.Err(), "list host applications")
}

func (h *Handler) RejectHost(ctx context.Context, req *socialv1.RejectHostRequest) (*socialv1.RejectHostResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetReason()) != "", "say why: the applicant sees it"); err != nil {
		return nil, err
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE payout_accounts SET status = 'rejected', reject_reason = $2 WHERE host_id = $1 AND status = 'pending'`, req.GetUserId(), req.GetReason())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return status.Error(codes.FailedPrecondition, "there is no pending application for this person")
		}
		if err := auditTx(ctx, tx, actorID, "reject_host", "user", req.GetUserId(), map[string]any{"reason": req.GetReason()}); err != nil {
			return err
		}
		tellUser(ctx, tx, req.GetUserId(), "HOST_REVIEW", "Your host application wasn't approved", req.GetReason(), "")
		return nil
	})
	return &socialv1.RejectHostResponse{}, internal(err, "reject the application")
}

// ---- cities, external events, venues ----------------------------------------------------------------------

func (h *Handler) AdminListCities(ctx context.Context, _ *socialv1.AdminListCitiesRequest) (*socialv1.AdminListCitiesResponse, error) {
	rows, err := h.pool.Query(ctx, `SELECT id, name, COALESCE(state,''), country::text, status::text, active FROM cities ORDER BY name`)
	if err != nil {
		return nil, internal(err, "list cities")
	}
	defer rows.Close()
	out := &socialv1.AdminListCitiesResponse{}
	for rows.Next() {
		var c socialv1.AdminCity
		if err := rows.Scan(&c.Id, &c.Name, &c.State, &c.Country, &c.Status, &c.Active); err != nil {
			return nil, internal(err, "list cities")
		}
		out.Cities = append(out.Cities, &c)
	}
	return out, internal(rows.Err(), "list cities")
}

func (h *Handler) AdminListExternalEvents(ctx context.Context, req *socialv1.AdminListExternalEventsRequest) (*socialv1.AdminListExternalEventsResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT id, city_id::text, title, source, COALESCE(source_url,''), COALESCE(venue_name,''), active, starts_at, ends_at
		FROM external_events
		WHERE ($1 = '' OR city_id::text = $1) AND ($2 OR active)
		ORDER BY starts_at DESC, id LIMIT $3 OFFSET $4`, req.GetCityId(), req.GetIncludeInactive(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list events")
	}
	defer rows.Close()
	var out []*socialv1.AdminExternalEvent
	for rows.Next() {
		var e socialv1.AdminExternalEvent
		var starts time.Time
		var ends *time.Time
		if err := rows.Scan(&e.Id, &e.CityId, &e.Title, &e.Source, &e.SourceUrl, &e.VenueName, &e.Active, &starts, &ends); err != nil {
			return nil, internal(err, "list events")
		}
		e.StartsAt, e.EndsAt = ts(starts), tsp(ends)
		out = append(out, &e)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.AdminListExternalEventsResponse{Events: out, Page: page}, internal(rows.Err(), "list events")
}

func (h *Handler) AdminListVenues(ctx context.Context, req *socialv1.AdminListVenuesRequest) (*socialv1.AdminListVenuesResponse, error) {
	limit, offset := pageParams(req.GetPage())
	rows, err := h.pool.Query(ctx, `
		SELECT v.id, v.name, v.city_id::text, COALESCE(c.name,''), COALESCE(v.address,''), COALESCE(v.capacity,0), COALESCE(v.owner_host_id::text,'')
		FROM venues v LEFT JOIN cities c ON c.id = v.city_id
		WHERE v.active AND ($1 = '' OR v.name ILIKE $1 OR v.address ILIKE $1) AND ($2 = '' OR v.city_id::text = $2)
		ORDER BY v.name, v.id LIMIT $3 OFFSET $4`, likePattern(req.GetQuery()), req.GetCityId(), limit+1, offset)
	if err != nil {
		return nil, internal(err, "list venues")
	}
	defer rows.Close()
	var out []*socialv1.AdminVenue
	for rows.Next() {
		var v socialv1.AdminVenue
		if err := rows.Scan(&v.Id, &v.Name, &v.CityId, &v.CityName, &v.Address, &v.Capacity, &v.OwnerHostId); err != nil {
			return nil, internal(err, "list venues")
		}
		out = append(out, &v)
	}
	out, page := pageResp(out, limit, offset)
	return &socialv1.AdminListVenuesResponse{Venues: out, Page: page}, internal(rows.Err(), "list venues")
}

func (h *Handler) DeactivateVenue(ctx context.Context, req *socialv1.DeactivateVenueRequest) (*socialv1.DeactivateVenueResponse, error) {
	actorID, _ := actor(ctx)
	if err := need(strings.TrimSpace(req.GetReason()) != "", "a reason is required"); err != nil {
		return nil, err
	}
	err := h.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE venues SET active = false WHERE id = $1 AND active`, req.GetVenueId())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return status.Error(codes.NotFound, "venue not found")
		}
		return auditTx(ctx, tx, actorID, "deactivate_venue", "venue", req.GetVenueId(), map[string]any{"reason": req.GetReason()})
	})
	return &socialv1.DeactivateVenueResponse{}, internal(err, "deactivate the venue")
}
