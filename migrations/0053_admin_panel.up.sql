-- Staff two-factor: one TOTP secret per staff account (sealed with STAFF_TOTP_KEY), replay-protected by last_used_step.
CREATE TABLE staff_totp (
    user_id        UUID PRIMARY KEY REFERENCES users(id),
    secret_enc     TEXT NOT NULL,
    confirmed_at   TIMESTAMPTZ,
    last_used_step BIGINT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Plans that charge money wait for a moderator unless the host is approved.
ALTER TABLE plans ADD COLUMN review_status TEXT NOT NULL DEFAULT 'approved' CHECK (review_status IN ('approved','pending','rejected'));
ALTER TABLE plans ADD COLUMN review_note TEXT NOT NULL DEFAULT '';
CREATE INDEX plans_review_pending_idx ON plans (created_at) WHERE review_status = 'pending';

-- Sanctions can expire (a 7-day suspension lifts itself); appeals carry the reviewer's decision.
ALTER TABLE sanctions ADD COLUMN reason TEXT NOT NULL DEFAULT '';
ALTER TABLE sanctions ADD COLUMN issued_by UUID REFERENCES users(id);
ALTER TABLE sanctions ADD COLUMN expires_at TIMESTAMPTZ;
ALTER TABLE sanctions ADD COLUMN revoked_at TIMESTAMPTZ;
ALTER TABLE appeals ADD COLUMN decided_by UUID REFERENCES users(id);
ALTER TABLE appeals ADD COLUMN decision_note TEXT NOT NULL DEFAULT '';
ALTER TABLE appeals ADD COLUMN decided_at TIMESTAMPTZ;

-- Host payouts: bank details are stored sealed (bank_details = {"enc": "..."}); last4 is kept for display.
ALTER TABLE payout_accounts ADD COLUMN bank_last4 TEXT NOT NULL DEFAULT '';
ALTER TABLE payout_accounts ADD COLUMN ifsc TEXT NOT NULL DEFAULT '';
ALTER TABLE payout_accounts ADD COLUMN pan_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE payout_accounts ADD COLUMN reject_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE payouts ADD COLUMN gateway_transfer_id TEXT;
ALTER TABLE payouts ADD COLUMN failure_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE payouts ADD COLUMN updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- Chargebacks / disputes reported by the gateway.
CREATE TABLE disputes (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    gateway_dispute_id TEXT NOT NULL UNIQUE,
    payment_id         UUID REFERENCES payments(id),
    gateway_order_id   TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL,
    amount_minor       BIGINT NOT NULL DEFAULT 0,
    reason             TEXT NOT NULL DEFAULT '',
    due_by             TIMESTAMPTZ,
    raw                JSONB NOT NULL DEFAULT '{}',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Push tokens: know when a device last registered so stale ones can be pruned.
ALTER TABLE devices ADD COLUMN updated_at TIMESTAMPTZ NOT NULL DEFAULT now();
