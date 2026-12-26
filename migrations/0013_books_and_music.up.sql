CREATE TABLE IF NOT EXISTS books (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  title VARCHAR(240) NOT NULL,
  author VARCHAR(160) NOT NULL,
  category VARCHAR(80) NOT NULL DEFAULT 'رمان',
  description TEXT NULL,
  cover_url VARCHAR(2048) NULL,
  file_url VARCHAR(2048) NULL,
  audio_url VARCHAR(2048) NULL,
  pages_or_duration VARCHAR(80) NULL,
  rating FLOAT NOT NULL DEFAULT 4.8,
  is_published BOOLEAN NOT NULL DEFAULT TRUE,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  PRIMARY KEY (id),
  KEY idx_books_published (is_published),
  KEY idx_books_category (category)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS music_tracks (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  title VARCHAR(240) NOT NULL,
  artist VARCHAR(160) NOT NULL,
  album VARCHAR(160) NULL,
  category VARCHAR(80) NOT NULL DEFAULT 'پاپ',
  cover_url VARCHAR(2048) NULL,
  audio_url VARCHAR(2048) NOT NULL,
  duration VARCHAR(40) NULL,
  is_published BOOLEAN NOT NULL DEFAULT TRUE,
  created_at DATETIME(3) NULL,
  updated_at DATETIME(3) NULL,
  PRIMARY KEY (id),
  KEY idx_music_published (is_published),
  KEY idx_music_category (category)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
