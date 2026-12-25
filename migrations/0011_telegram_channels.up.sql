CREATE TABLE IF NOT EXISTS telegram_channels (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  chat_id BIGINT NOT NULL,
  username VARCHAR(120) NULL,
  title VARCHAR(200) NOT NULL,
  auto_publish BOOLEAN NOT NULL DEFAULT TRUE,
  is_active BOOLEAN NOT NULL DEFAULT TRUE,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  PRIMARY KEY (id),
  UNIQUE KEY ux_telegram_channels_chat_id (chat_id),
  KEY idx_telegram_channels_active (is_active)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
