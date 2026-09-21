package main

import (
	"context"
	"time"

	"github.com/hivemind/backend/internal/admin"
)

// Scheduled jobs run on their own ticker, separate from the 2s outbox
// drain loop — a slow job must never delay event publishing. Every job takes
// an injectable `now` (testable) and is safe to run on several worker
// replicas at once because each is a single claiming SQL statement
// (UPDATE...RETURNING, INSERT...ON CONFLICT DO NOTHING, or FOR UPDATE SKIP
// LOCKED), not an in-process lock.
const jobsTickInterval = time.Minute

type job struct {
	name  string
	every time.Duration
	run   func(ctx context.Context, now time.Time) (int, error)
}

func (d *deps) jobs() []job {
	js := []job{
		{"complete_plans", time.Minute, d.bookingsSvc.CompleteEndedPlans},
		{"mark_no_shows", time.Minute, d.bookingsSvc.MarkNoShows},
		{"sweep_waitlist", time.Minute, d.bookingsSvc.SweepWaitlist},
		{"reconcile_payments", 2 * time.Minute, d.paymentsSvc.ReconcileOrders},          // paid but nobody heard: before holds expire
		{"expire_pending_bookings", time.Minute, d.bookingsSvc.ExpirePendingBookings},   // seats whose payment never came
		{"release_abandoned_orders", time.Minute, d.paymentsSvc.ReleaseAbandonedOrders}, // …and the credits their unpaid orders took
		{"send_reminders", time.Minute, d.notificationsSvc.SendDueReminders},
		{"extend_series", time.Hour, d.plansSvc.ExtendAllSeries},
		{"purge_stories", time.Hour, d.storiesSvc.PurgeExpired},
		{"purge_stale_rows", time.Hour, d.purgeStale},
		{"lift_expired_sanctions", time.Minute, func(ctx context.Context, now time.Time) (int, error) {
			return admin.LiftExpiredSanctions(ctx, d.pool, now)
		}},
	}
	if d.hostSvc != nil { // automatic payouts, only when Cashfree Payouts credentials are configured
		js = append(js, job{"execute_payouts", time.Minute, d.hostSvc.ExecutePayouts})
	}
	if d.mediaSvc != nil { // uploads nothing references (abandoned drafts, expired stories)
		js = append(js, job{"media_gc", time.Hour, d.mediaSvc.GC})
	}
	return js
}

// runDueJobs runs every job whose interval has elapsed since it last ran.
func (d *deps) runDueJobs(ctx context.Context, now time.Time, last map[string]time.Time) {
	for _, j := range d.jobs() {
		if now.Sub(last[j.name]) < j.every {
			continue
		}
		last[j.name] = now
		n, err := j.run(ctx, now)
		if err != nil {
			d.logger.Error("job failed", "job", j.name, "error", err)
			continue
		}
		if n > 0 {
			d.logger.Info("job done", "job", j.name, "affected", n)
		}
	}
}

func (d *deps) runJobs(ctx context.Context) {
	last := map[string]time.Time{}
	ticker := time.NewTicker(jobsTickInterval)
	defer ticker.Stop()
	d.runDueJobs(ctx, time.Now(), last)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			d.runDueJobs(ctx, now, last)
		}
	}
}
