ALTER TABLE users
  DROP COLUMN totp_enabled,
  DROP COLUMN totp_secret;
