package admin

import (
	"context"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
)

// fillDashboard adds what staff need first thing: how many things wait for a human, and the last 14 days.
func (h *Handler) fillDashboard(ctx context.Context, out *socialv1.GetDashboardStatsResponse) error {
	q := &socialv1.DashboardQueues{}
	if err := h.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM users WHERE created_at >= current_date),
		       (SELECT count(*) FROM payout_accounts WHERE status = 'pending'),
		       (SELECT count(*) FROM plans WHERE review_status = 'pending'),
		       (SELECT count(*) FROM verification_requests WHERE status = 'pending'),
		       (SELECT count(*) FROM moderation_cases WHERE status IN ('open','appealed')),
		       (SELECT count(*) FROM appeals WHERE status = 'pending'),
		       (SELECT count(*) FROM payouts WHERE status = 'pending'),
		       (SELECT count(*) FROM disputes WHERE status NOT IN ('closed','won','lost','resolved')),
		       (SELECT count(*) FROM sos_events WHERE acknowledged_at IS NULL)`).
		Scan(&out.NewUsersToday, &q.PendingHosts, &q.PendingPlans, &q.PendingVerifications, &q.OpenCases, &q.PendingAppeals, &q.PendingPayouts, &q.OpenDisputes, &q.UnacknowledgedSos); err != nil {
		return err
	}
	out.Queues = q
	rows, err := h.pool.Query(ctx, `
		WITH d AS (SELECT generate_series(current_date - 13, current_date, interval '1 day')::date AS day)
		SELECT d.day::text,
		  (SELECT count(*) FROM users WHERE created_at::date = d.day),
		  (SELECT count(*) FROM bookings WHERE created_at::date = d.day AND status IN ('confirmed','attended','no_show')),
		  COALESCE((SELECT sum(amount_minor) FROM payments WHERE status = 'captured' AND created_at::date = d.day), 0)
		FROM d ORDER BY d.day`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var day socialv1.DashboardDay
		if err := rows.Scan(&day.Date, &day.NewUsers, &day.Bookings, &day.GmvMinor); err != nil {
			return err
		}
		out.Last_14Days = append(out.Last_14Days, &day)
	}
	return rows.Err()
}
