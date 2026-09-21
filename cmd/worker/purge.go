package main

import (
	"context"
	"time"
)

// purgeStatements delete what nobody needs any more. Deliberately absent: outbox_events, audit_logs and the
// money ledgers, which are append-only by database rule (they are archived, not deleted).
var purgeStatements = []string{
	// long after a refresh token expired or was revoked (replay detection only needs the recent past)
	`DELETE FROM refresh_tokens WHERE COALESCE(revoked_at, expires_at) < now() - interval '30 days'`,
	`DELETE FROM recovery_codes WHERE created_at < now() - interval '7 days' AND (used_at IS NOT NULL OR expires_at < now())`,
	`DELETE FROM notifications WHERE read AND created_at < now() - interval '90 days'`,
	// a device that hasn't registered in 60 days won't get pushes anyway; drop the token, keep nothing personal
	`DELETE FROM devices WHERE updated_at < now() - interval '60 days'`,
}

// purgeStale runs the deletes and reports how many rows went (worker job, hourly).
func (d *deps) purgeStale(ctx context.Context, _ time.Time) (int, error) {
	total := 0
	for _, q := range purgeStatements {
		tag, err := d.pool.Exec(ctx, q)
		if err != nil {
			return total, err
		}
		total += int(tag.RowsAffected())
	}
	return total, nil
}
