package plans

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPaidPlansFromUnapprovedHostsWaitForReview(t *testing.T) {
	pool := typesPool(t)
	defer pool.Close()
	ctx := context.Background()
	svc, bk := newTypesServices(t, pool, fakeEnt{})
	newbie := typesUser(t, pool, "newbie")
	approved := typesUser(t, pool, "approved")
	guest := typesUser(t, pool, "guest")
	pool.Exec(ctx, `UPDATE users SET role = 'host' WHERE id = $1`, approved)

	mk := func(host string, price int64) *Plan {
		t.Helper()
		p, err := svc.CreatePlan(ctx, &Plan{Title: "Review test " + host[:6], HostID: host, StartsAt: time.Now().Add(72 * time.Hour), EndsAt: time.Now().Add(74 * time.Hour), Capacity: 5, PriceMinor: price, Currency: "INR"}, "")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	free, paidNew, paidApproved := mk(newbie, 0), mk(newbie, 30000), mk(approved, 30000)
	if free.ReviewStatus != "approved" || paidApproved.ReviewStatus != "approved" || paidNew.ReviewStatus != "pending" {
		t.Fatalf("free and approved-host plans go live, a new host's paid plan waits: %s %s %s", free.ReviewStatus, paidApproved.ReviewStatus, paidNew.ReviewStatus)
	}

	// invisible to everyone else — detail, discovery view, booking — but the host still sees it
	if _, err := svc.GetPlanAsUser(ctx, paidNew.ID, guest, "user"); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("a plan in review is not found by other people: %v", err)
	}
	if p, err := svc.GetPlanAsUser(ctx, paidNew.ID, newbie, "user"); err != nil || p.ReviewStatus != "pending" {
		t.Fatalf("the host sees their own pending plan: %v", err)
	}
	var visible int
	pool.QueryRow(ctx, `SELECT count(*) FROM plans_discoverable WHERE id = $1`, paidNew.ID).Scan(&visible)
	if visible != 0 {
		t.Fatal("a plan in review must not be discoverable")
	}
	if _, err := bk.CreateBookingForPlan(ctx, paidNew.ID, guest, "rev-"+paidNew.ID); err == nil {
		t.Fatal("a plan in review can't be booked, even with its link")
	}

	// approval makes it real
	pool.Exec(ctx, `UPDATE plans SET review_status = 'approved' WHERE id = $1`, paidNew.ID)
	pool.QueryRow(ctx, `SELECT count(*) FROM plans_discoverable WHERE id = $1`, paidNew.ID).Scan(&visible)
	if visible != 1 {
		t.Fatal("an approved plan is discoverable")
	}
	if _, err := svc.GetPlanAsUser(ctx, paidNew.ID, guest, "user"); err != nil {
		t.Fatalf("visible after approval: %v", err)
	}
}
