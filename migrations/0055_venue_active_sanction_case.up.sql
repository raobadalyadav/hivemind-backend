ALTER TABLE venues ADD COLUMN active BOOLEAN NOT NULL DEFAULT true;
-- Staff can sanction someone without a prior report (e.g. after a support escalation).
ALTER TABLE sanctions ALTER COLUMN case_id DROP NOT NULL;
