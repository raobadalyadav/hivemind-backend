package admin

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
	"github.com/hivemind/backend/pkg/grpcmiddleware"
)

type panelEnv struct {
	t     *testing.T
	pool  *pgxpool.Pool
	h     *Handler
	sfx   string
	admin string // an admin acting
	super string // a super_admin acting
}

func newPanel(t *testing.T) *panelEnv {
	t.Helper()
	pool := testPool(t)
	t.Cleanup(pool.Close)
	e := &panelEnv{t: t, pool: pool, sfx: time.Now().Format("150405.000000000")}
	e.h = NewHandler(NewService(NewRepository(pool))).WithPanel(pool, nil, nil)
	e.admin = e.user("admin", "admin")
	e.super = e.user("super", "super_admin")
	return e
}

func (e *panelEnv) user(label, role string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO users (email, role) VALUES ($1, $2::user_role) RETURNING id`, "pnl-"+label+"-"+e.sfx+"@example.com", role).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	e.pool.Exec(context.Background(), `INSERT INTO user_profiles (user_id, display_name) VALUES ($1, $2)`, id, "Pnl "+label)
	// test accounts must not keep a staff role in a shared development database
	e.t.Cleanup(func() { e.pool.Exec(context.Background(), `UPDATE users SET role = 'user' WHERE id = $1`, id) })
	return id
}

func (e *panelEnv) as(id, role string) context.Context {
	return grpcmiddleware.WithIdentity(context.Background(), id, role, true)
}

func (e *panelEnv) audits(action, subject string) int {
	var n int
	e.pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_logs WHERE action = $1 AND subject_id = $2`, action, subject).Scan(&n)
	return n
}

func (e *panelEnv) userStatus(id string) string {
	var s string
	e.pool.QueryRow(context.Background(), `SELECT status FROM users WHERE id = $1`, id).Scan(&s)
	return s
}

func wantCode(t *testing.T, err error, c codes.Code, what string) {
	t.Helper()
	if status.Code(err) != c {
		t.Fatalf("%s: want %v, got %v", what, c, err)
	}
}

func TestPanel_UsersListFilterPageAndDetail(t *testing.T) {
	e := newPanel(t)
	ctx := e.as(e.admin, "admin")
	for i := 0; i < 3; i++ {
		e.user("pg"+string(rune('a'+i)), "user")
	}
	// this run created 5 users (admin, super, pga, pgb, pgc), all carrying the run's suffix
	r, err := e.h.ListUsersAdmin(ctx, &socialv1.ListUsersAdminRequest{Query: e.sfx, Page: &socialv1.PageRequest{PageSize: 2}})
	if err != nil || len(r.Users) != 2 || !r.Page.HasMore || r.Page.NextPageToken != "2" {
		t.Fatalf("first page: %v %+v", err, r)
	}
	r2, _ := e.h.ListUsersAdmin(ctx, &socialv1.ListUsersAdminRequest{Query: e.sfx, Page: &socialv1.PageRequest{PageSize: 2, PageToken: "2"}})
	r3, _ := e.h.ListUsersAdmin(ctx, &socialv1.ListUsersAdminRequest{Query: e.sfx, Page: &socialv1.PageRequest{PageSize: 2, PageToken: "4"}})
	if len(r2.Users) != 2 || !r2.Page.HasMore || len(r3.Users) != 1 || r3.Page.HasMore {
		t.Fatalf("pages 2 and 3: %+v %+v", r2, r3)
	}
	seen := map[string]bool{}
	for _, u := range append(append(r.Users, r2.Users...), r3.Users...) {
		if seen[u.Id] {
			t.Fatal("pages must not overlap")
		}
		seen[u.Id] = true
	}
	f, _ := e.h.ListUsersAdmin(ctx, &socialv1.ListUsersAdminRequest{Query: e.sfx, Role: "super_admin"})
	if len(f.Users) != 1 || f.Users[0].Id != e.super {
		t.Fatalf("role filter: %+v", f.Users)
	}
	d, err := e.h.GetUserAdmin(ctx, &socialv1.GetUserAdminRequest{UserId: e.admin})
	if err != nil || d.User.Role != "admin" || d.User.DisplayName != "Pnl admin" {
		t.Fatalf("detail: %v %+v", err, d)
	}
	_, err = e.h.GetUserAdmin(ctx, &socialv1.GetUserAdminRequest{UserId: "not-a-uuid"})
	wantCode(t, err, codes.NotFound, "bad id")
}

func TestPanel_StatusChangesAreGuardedAudited_AndCloseSessions(t *testing.T) {
	e := newPanel(t)
	victim := e.user("victim", "user")
	otherStaff := e.user("mod", "moderator")
	e.pool.Exec(context.Background(), `INSERT INTO refresh_tokens (user_id, token_hash, expires_at) VALUES ($1, $2, now() + interval '1 day')`, victim, "h-"+e.sfx)

	adminCtx := e.as(e.admin, "admin")
	if _, err := e.h.SetUserStatus(adminCtx, &socialv1.SetUserStatusRequest{UserId: victim, Status: "suspended"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a reason is required: %v", err)
	}
	if _, err := e.h.SetUserStatus(adminCtx, &socialv1.SetUserStatusRequest{UserId: e.admin, Status: "suspended", Reason: "x"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("nobody suspends themselves: %v", err)
	}
	if _, err := e.h.SetUserStatus(adminCtx, &socialv1.SetUserStatusRequest{UserId: otherStaff, Status: "suspended", Reason: "x"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("an admin can't touch other staff: %v", err)
	}
	if _, err := e.h.SetUserStatus(e.as(e.super, "super_admin"), &socialv1.SetUserStatusRequest{UserId: otherStaff, Status: "suspended", Reason: "left the team"}); err != nil {
		t.Fatalf("a super admin can: %v", err)
	}

	if _, err := e.h.SetUserStatus(adminCtx, &socialv1.SetUserStatusRequest{UserId: victim, Status: "banned", Reason: "fraud"}); err != nil {
		t.Fatal(err)
	}
	var live int
	e.pool.QueryRow(context.Background(), `SELECT count(*) FROM refresh_tokens WHERE user_id = $1 AND revoked_at IS NULL`, victim).Scan(&live)
	if e.userStatus(victim) != "banned" || live != 0 || e.audits("set_user_status", victim) != 1 {
		t.Fatalf("banned, sessions closed, audited once: status=%s live=%d", e.userStatus(victim), live)
	}
	if _, err := e.h.SetUserStatus(adminCtx, &socialv1.SetUserStatusRequest{UserId: victim, Status: "active", Reason: "appeal accepted"}); err != nil || e.userStatus(victim) != "active" {
		t.Fatalf("reinstated: %v", err)
	}
}

func TestPanel_RolesOnlyForSuperAdmins_LastSuperAdminProtected(t *testing.T) {
	e := newPanel(t)
	target := e.user("promote", "user")
	ctx := e.as(e.super, "super_admin")
	if _, err := e.h.SetUserRole(ctx, &socialv1.SetUserRoleRequest{UserId: target, Role: "wizard", Reason: "x"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown role: %v", err)
	}
	if _, err := e.h.SetUserRole(ctx, &socialv1.SetUserRoleRequest{UserId: target, Role: "finance", Reason: "joins finance"}); err != nil {
		t.Fatal(err)
	}
	e.pool.Exec(context.Background(), `INSERT INTO staff_totp (user_id, secret_enc, confirmed_at) VALUES ($1, 'x', now())`, target)
	staff, _ := e.h.ListStaff(ctx, &socialv1.ListStaffRequest{})
	seen := false
	for _, m := range staff.Staff {
		if m.UserId == target {
			seen = m.Role == "finance" && m.TotpEnrolled
		}
	}
	if !seen {
		t.Fatal("the new finance member is listed with their authenticator")
	}
	if _, err := e.h.SetUserRole(ctx, &socialv1.SetUserRoleRequest{UserId: target, Role: "user", Reason: "left"}); err != nil {
		t.Fatal(err)
	}
	var totp int
	e.pool.QueryRow(context.Background(), `SELECT count(*) FROM staff_totp WHERE user_id = $1`, target).Scan(&totp)
	if totp != 0 {
		t.Fatal("dropping a staff role removes the authenticator")
	}
	if e.audits("set_user_role", target) != 2 {
		t.Fatal("both role changes are audited")
	}
	if _, err := e.h.SetUserRole(ctx, &socialv1.SetUserRoleRequest{UserId: e.super, Role: "admin", Reason: "x"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("you can't change yourself: %v", err)
	}
}

func TestPanel_PlanReviewQueue(t *testing.T) {
	e := newPanel(t)
	ctx := e.as(e.admin, "admin")
	host := e.user("host", "host")
	var plan string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO plans (title, host_id, starts_at, ends_at, capacity, price_minor, currency, status, review_status)
		VALUES ('Review me', $1, now() + interval '3 days', now() + interval '3 days 2 hours', 5, 30000, 'INR', 'published', 'pending') RETURNING id`, host).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	q, err := e.h.ListPlansAdmin(ctx, &socialv1.ListPlansAdminRequest{ReviewStatus: "pending", Query: "Review me"})
	if err != nil || len(q.Plans) != 1 || q.Plans[0].HostName != "Pnl host" {
		t.Fatalf("queue: %v %+v", err, q)
	}
	if _, err := e.h.ReviewPlan(ctx, &socialv1.ReviewPlanRequest{PlanId: plan, Approve: false}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a rejection needs a reason: %v", err)
	}
	if _, err := e.h.ReviewPlan(ctx, &socialv1.ReviewPlanRequest{PlanId: plan, Approve: false, Note: "Price looks wrong"}); err != nil {
		t.Fatal(err)
	}
	var rs, note string
	var told int
	e.pool.QueryRow(context.Background(), `SELECT review_status, review_note FROM plans WHERE id = $1`, plan).Scan(&rs, &note)
	e.pool.QueryRow(context.Background(), `SELECT count(*) FROM notifications WHERE user_id = $1 AND body LIKE '%Price looks wrong%'`, host).Scan(&told)
	if rs != "rejected" || note != "Price looks wrong" || told != 1 || e.audits("review_plan", plan) != 1 {
		t.Fatalf("rejected + host told + audited: %s %q told=%d", rs, note, told)
	}
	if _, err := e.h.ReviewPlan(ctx, &socialv1.ReviewPlanRequest{PlanId: plan, Approve: true}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("only pending plans can be reviewed: %v", err)
	}
}

func TestPanel_SanctionsAppealsAndExpiry(t *testing.T) {
	e := newPanel(t)
	ctx := e.as(e.admin, "admin")
	person := e.user("sanctioned", "user")

	if _, err := e.h.IssueSanction(ctx, &socialv1.IssueSanctionRequest{UserId: person, Type: "ban"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a reason is required: %v", err)
	}
	warn, err := e.h.IssueSanction(ctx, &socialv1.IssueSanctionRequest{UserId: person, Type: "warning", Reason: "Please keep chats respectful"})
	if err != nil || e.userStatus(person) != "active" || warn.Sanction.Type != "warning" {
		t.Fatalf("a warning doesn't suspend: %v", err)
	}
	sus, err := e.h.IssueSanction(ctx, &socialv1.IssueSanctionRequest{UserId: person, Type: "suspension", Reason: "Harassment", DurationDays: 7})
	if err != nil || e.userStatus(person) != "suspended" || sus.Sanction.ExpiresAt == nil {
		t.Fatalf("suspension: %v", err)
	}
	// time passes: the worker lifts it
	e.pool.Exec(context.Background(), `UPDATE sanctions SET expires_at = now() - interval '1 minute' WHERE id = $1`, sus.Sanction.Id)
	n, err := LiftExpiredSanctions(context.Background(), e.pool, time.Now())
	if err != nil || n < 1 || e.userStatus(person) != "active" {
		t.Fatalf("expired suspension lifted and the person reinstated: n=%d err=%v status=%s", n, err, e.userStatus(person))
	}

	// a ban that is revoked; a second, still-active ban keeps the account closed
	ban1, _ := e.h.IssueSanction(ctx, &socialv1.IssueSanctionRequest{UserId: person, Type: "ban", Reason: "Fraud"})
	ban2, _ := e.h.IssueSanction(ctx, &socialv1.IssueSanctionRequest{UserId: person, Type: "ban", Reason: "More fraud"})
	e.h.RevokeSanction(ctx, &socialv1.RevokeSanctionRequest{SanctionId: ban1.Sanction.Id, Reason: "mistake"})
	if e.userStatus(person) != "banned" {
		t.Fatal("one ban is still in force")
	}
	if _, err := e.h.RevokeSanction(ctx, &socialv1.RevokeSanctionRequest{SanctionId: ban1.Sanction.Id, Reason: "again"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("double revoke: %v", err)
	}

	// appeal against a case: overturning lifts what came from it
	var report, cse, appeal string
	e.pool.QueryRow(context.Background(), `INSERT INTO reports (reporter_id, subject_type, subject_id, reason) VALUES ($1,'user',$2,'spam') RETURNING id`, e.admin, person).Scan(&report)
	e.pool.QueryRow(context.Background(), `INSERT INTO moderation_cases (report_id, status) VALUES ($1,'resolved') RETURNING id`, report).Scan(&cse)
	e.pool.Exec(context.Background(), `UPDATE sanctions SET case_id = $2 WHERE id = $1`, ban2.Sanction.Id, cse)
	e.pool.QueryRow(context.Background(), `INSERT INTO appeals (case_id, user_id, statement) VALUES ($1,$2,'I did nothing wrong') RETURNING id`, cse, person).Scan(&appeal)
	list, _ := e.h.ListAppeals(ctx, &socialv1.ListAppealsRequest{Status: "pending"})
	found := false
	for _, a := range list.Appeals {
		found = found || (a.Id == appeal && a.UserName == "Pnl sanctioned")
	}
	if !found {
		t.Fatal("the appeal is in the queue")
	}
	if _, err := e.h.DecideAppeal(ctx, &socialv1.DecideAppealRequest{AppealId: appeal, Overturn: true, Note: "Evidence didn't hold up"}); err != nil {
		t.Fatal(err)
	}
	if e.userStatus(person) != "active" {
		t.Fatalf("overturned appeal reinstates the person, status=%s", e.userStatus(person))
	}
	if _, err := e.h.DecideAppeal(ctx, &socialv1.DecideAppealRequest{AppealId: appeal, Note: "again"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("decided once: %v", err)
	}
}

func TestPanel_PayoutsFinanceAndAudit(t *testing.T) {
	e := newPanel(t)
	ctx := e.as(e.admin, "admin")
	host := e.user("payhost", "host")
	var acct, p1, p2 string
	e.pool.QueryRow(context.Background(), `INSERT INTO payout_accounts (host_id, status, bank_last4, ifsc) VALUES ($1,'active','4321','HDFC0001234') RETURNING id`, host).Scan(&acct)
	e.pool.QueryRow(context.Background(), `INSERT INTO payouts (payout_account_id, amount_minor) VALUES ($1, 250000) RETURNING id`, acct).Scan(&p1)
	e.pool.QueryRow(context.Background(), `INSERT INTO payouts (payout_account_id, amount_minor) VALUES ($1, 100000) RETURNING id`, acct).Scan(&p2)

	l, err := e.h.ListPayoutsAdmin(ctx, &socialv1.ListPayoutsAdminRequest{Status: "pending"})
	seen := 0
	for _, p := range l.Payouts {
		if p.Id == p1 || p.Id == p2 {
			seen++
			if p.BankLast4 != "4321" || p.HostName != "Pnl payhost" {
				t.Fatalf("payout details: %+v", p)
			}
		}
	}
	if err != nil || seen != 2 {
		t.Fatalf("both pending payouts listed: %v %d", err, seen)
	}
	if _, err := e.h.MarkPayoutFailed(ctx, &socialv1.MarkPayoutFailedRequest{PayoutId: p2}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a reason is required: %v", err)
	}
	if _, err := e.h.MarkPayoutFailed(ctx, &socialv1.MarkPayoutFailedRequest{PayoutId: p2, Reason: "Account closed"}); err != nil {
		t.Fatal(err)
	}
	// settling p1 books the money leaving in the ledger; a second settle or settling a failed one is refused
	if _, err := e.h.MarkPayoutProcessed(ctx, &socialv1.MarkPayoutProcessedRequest{PayoutId: p1}); err != nil {
		t.Fatal(err)
	}
	var entries int
	e.pool.QueryRow(context.Background(), `SELECT count(*) FROM reconciliation_entries WHERE entry_type = 'payout' AND reference_id = $1`, p1).Scan(&entries)
	if entries != 1 {
		t.Fatalf("one payout ledger entry, got %d", entries)
	}
	for _, id := range []string{p1, p2} {
		if _, err := e.h.MarkPayoutProcessed(ctx, &socialv1.MarkPayoutProcessedRequest{PayoutId: id}); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("only pending payouts can be settled: %v", err)
		}
	}
	rec, err := e.h.ReconciliationSummary(ctx, &socialv1.ReconciliationSummaryRequest{Days: 3})
	if err != nil || len(rec.Days) != 3 {
		t.Fatalf("reconciliation: %v %+v", err, rec)
	}

	logs, err := e.h.ListAuditLogs(ctx, &socialv1.ListAuditLogsRequest{Action: "mark_payout_failed", SubjectId: p2})
	if err != nil || len(logs.Logs) != 1 || logs.Logs[0].ActorId != e.admin || !strings.Contains(logs.Logs[0].DetailsJson, "Account closed") {
		t.Fatalf("audit log: %v %+v", err, logs)
	}

	dash := &socialv1.GetDashboardStatsResponse{}
	if err := e.h.fillDashboard(context.Background(), dash); err != nil || dash.Queues == nil || len(dash.Last_14Days) != 14 {
		t.Fatalf("dashboard: %v %+v", err, dash)
	}
}

func TestPanel_HostApplicationsAndVenues(t *testing.T) {
	e := newPanel(t)
	ctx := e.as(e.admin, "admin")
	applicant := e.user("applicant", "user")
	e.pool.Exec(context.Background(), `INSERT INTO payout_accounts (host_id, status) VALUES ($1, 'pending')`, applicant)
	apps, err := e.h.ListHostApplications(ctx, &socialv1.ListHostApplicationsRequest{Status: "pending"})
	found := false
	for _, a := range apps.Applications {
		found = found || a.UserId == applicant
	}
	if err != nil || !found {
		t.Fatalf("application listed: %v", err)
	}
	if _, err := e.h.RejectHost(ctx, &socialv1.RejectHostRequest{UserId: applicant, Reason: "ID photo unreadable"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.RejectHost(ctx, &socialv1.RejectHostRequest{UserId: applicant, Reason: "again"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("already decided: %v", err)
	}

	var city, venue string
	e.pool.QueryRow(context.Background(), `INSERT INTO cities (name) VALUES ($1) RETURNING id`, "Venue City "+e.sfx).Scan(&city)
	e.pool.QueryRow(context.Background(), `INSERT INTO venues (city_id, name, address, capacity, location) VALUES ($1,'Takedown Cafe','1 Main',20, ST_SetSRID(ST_MakePoint(77,12),4326)::geography) RETURNING id`, city).Scan(&venue)
	vs, _ := e.h.AdminListVenues(ctx, &socialv1.AdminListVenuesRequest{CityId: city})
	if len(vs.Venues) != 1 {
		t.Fatalf("venue listed: %+v", vs)
	}
	if _, err := e.h.DeactivateVenue(ctx, &socialv1.DeactivateVenueRequest{VenueId: venue, Reason: "closed down"}); err != nil {
		t.Fatal(err)
	}
	vs, _ = e.h.AdminListVenues(ctx, &socialv1.AdminListVenuesRequest{CityId: city})
	if len(vs.Venues) != 0 || e.audits("deactivate_venue", venue) != 1 {
		t.Fatal("a deactivated venue disappears and is audited")
	}
}

// TestPanel_CouponsListIsPaged proves ListCoupons' OFFSET actually moves the page window. Before the fix,
// every page (regardless of page_token) returned the same first N rows — this creates three coupons and
// checks page 0/1/2 each return a distinct, correctly-ordered row, which only holds if OFFSET is honored.
func TestPanel_CouponsListIsPaged(t *testing.T) {
	e := newPanel(t)
	ctx := e.as(e.admin, "admin")
	var codes3 [3]string
	for i := range codes3 {
		codes3[i] = "PG" + e.sfx + string(rune('A'+i))
		if _, err := e.h.CreateCoupon(ctx, &socialv1.CreateCouponRequest{Code: codes3[i], DiscountType: "fixed", DiscountValue: 100}); err != nil {
			t.Fatalf("create coupon %d: %v", i, err)
		}
	}
	// newest first: the 3rd created coupon is the single most recent row in the whole table, then the 2nd, then the 1st
	for i, want := range []string{codes3[2], codes3[1], codes3[0]} {
		token := ""
		if i > 0 {
			token = string(rune('0' + i))
		}
		r, err := e.h.ListCoupons(ctx, &socialv1.ListCouponsRequest{Page: &socialv1.PageRequest{PageSize: 1, PageToken: token}})
		if err != nil || len(r.Coupons) != 1 || r.Coupons[0].Code != want {
			t.Fatalf("page %d (token %q): want %q, got %v (err %v)", i, token, want, r.GetCoupons(), err)
		}
	}
}
