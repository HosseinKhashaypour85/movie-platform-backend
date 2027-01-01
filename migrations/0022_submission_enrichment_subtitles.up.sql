ALTER TABLE submissions
    ADD COLUMN imdb_rating DECIMAL(3,1) NOT NULL DEFAULT 0.0 AFTER age_rating,
    ADD COLUMN release_year INT NOT NULL DEFAULT 0 AFTER imdb_rating,
    ADD COLUMN genres VARCHAR(255) NOT NULL DEFAULT '' AFTER release_year,
    ADD COLUMN subtitle_url VARCHAR(1000) NOT NULL DEFAULT '' AFTER genres;

CREATE TABLE IF NOT EXISTS cloud_watch_progress (
    id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
    user_id BIGINT UNSIGNED NOT NULL,
    submission_id BIGINT UNSIGNED NOT NULL,
    position_sec INT NOT NULL DEFAULT 0,
    duration_sec INT NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    UNIQUE KEY idx_cloud_progress_user_sub (user_id, submission_id),
    INDEX idx_cloud_progress_user_updated (user_id, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
