ALTER TABLE staff_totp DROP COLUMN IF EXISTS locked_until, DROP COLUMN IF EXISTS failed_attempts;
