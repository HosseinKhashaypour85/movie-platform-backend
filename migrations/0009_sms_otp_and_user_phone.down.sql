DROP TABLE IF EXISTS sms_logs;
DROP TABLE IF EXISTS sms_otps;
DROP INDEX ux_users_phone ON users;
ALTER TABLE users
  DROP COLUMN IF EXISTS phone_verified_at,
  DROP COLUMN IF EXISTS phone;
