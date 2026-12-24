DROP TABLE IF EXISTS sms_logs;
DROP TABLE IF EXISTS sms_otps;
DROP INDEX ux_users_phone ON users;
ALTER TABLE users
  DROP COLUMN phone_verified_at,
  DROP COLUMN phone;
