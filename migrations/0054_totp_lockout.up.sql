-- Five wrong authenticator codes in a row lock two-factor for 15 minutes (a 6-digit code must not be guessable).
ALTER TABLE staff_totp ADD COLUMN failed_attempts INT NOT NULL DEFAULT 0;
ALTER TABLE staff_totp ADD COLUMN locked_until TIMESTAMPTZ;
