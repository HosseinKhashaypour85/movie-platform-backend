ALTER TABLE users
  ADD COLUMN IF NOT EXISTS phone VARCHAR(15) NULL AFTER email,
  ADD COLUMN IF NOT EXISTS phone_verified_at DATETIME(3) NULL AFTER phone;

CREATE UNIQUE INDEX ux_users_phone ON users (phone);

CREATE TABLE IF NOT EXISTS sms_otps (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  phone VARCHAR(11) NOT NULL,
  purpose VARCHAR(32) NOT NULL,
  code_hash CHAR(64) NOT NULL,
  expires_at DATETIME(3) NOT NULL,
  verified_at DATETIME(3) NULL,
  consumed_at DATETIME(3) NULL,
  attempts INT NOT NULL DEFAULT 0,
  created_at DATETIME(3) NULL,
  PRIMARY KEY (id),
  KEY idx_sms_otps_phone_purpose (phone, purpose),
  KEY idx_sms_otps_expires_at (expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS sms_logs (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  phone VARCHAR(11) NOT NULL,
  type VARCHAR(32) NOT NULL,
  status VARCHAR(20) NOT NULL,
  message_id VARCHAR(128) NULL,
  error VARCHAR(500) NULL,
  created_at DATETIME(3) NULL,
  PRIMARY KEY (id),
  KEY idx_sms_logs_phone (phone),
  KEY idx_sms_logs_type (type),
  KEY idx_sms_logs_status (status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
