CREATE TABLE IF NOT EXISTS watch_rooms (
  id CHAR(36) NOT NULL,
  host_id BIGINT UNSIGNED NOT NULL,
  asset_id BIGINT UNSIGNED NOT NULL,
  asset_kind ENUM('movie','episode') NOT NULL,
  invite_code VARCHAR(16) NOT NULL,
  status ENUM('open','closed','expired') NOT NULL DEFAULT 'open',
  is_private BOOLEAN NOT NULL DEFAULT TRUE,
  max_members SMALLINT UNSIGNED NOT NULL DEFAULT 10,
  created_at DATETIME(3) NOT NULL,
  updated_at DATETIME(3) NOT NULL,
  expires_at DATETIME(3) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY ux_watch_rooms_invite_code (invite_code),
  KEY idx_watch_rooms_host (host_id),
  KEY idx_watch_rooms_asset (asset_id, asset_kind),
  KEY idx_watch_rooms_status (status),
  KEY idx_watch_rooms_expires (expires_at),
  CONSTRAINT fk_watch_rooms_host FOREIGN KEY (host_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS watch_room_members (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  room_id CHAR(36) NOT NULL,
  user_id BIGINT UNSIGNED NOT NULL,
  role ENUM('host','member') NOT NULL DEFAULT 'member',
  joined_at DATETIME(3) NOT NULL,
  last_seen_at DATETIME(3) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY ux_watch_room_members_room_user (room_id, user_id),
  KEY idx_watch_room_members_user (user_id),
  KEY idx_watch_room_members_room (room_id),
  CONSTRAINT fk_watch_room_members_room FOREIGN KEY (room_id) REFERENCES watch_rooms(id) ON DELETE CASCADE,
  CONSTRAINT fk_watch_room_members_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS watch_room_states (
  room_id CHAR(36) NOT NULL,
  is_playing BOOLEAN NOT NULL DEFAULT FALSE,
  position_seconds INT UNSIGNED NOT NULL DEFAULT 0,
  playback_rate DECIMAL(3,2) NOT NULL DEFAULT 1.00,
  updated_at DATETIME(3) NOT NULL,
  updated_by BIGINT UNSIGNED NOT NULL,
  PRIMARY KEY (room_id),
  CONSTRAINT fk_watch_room_states_room FOREIGN KEY (room_id) REFERENCES watch_rooms(id) ON DELETE CASCADE,
  CONSTRAINT fk_watch_room_states_updated_by FOREIGN KEY (updated_by) REFERENCES users(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
