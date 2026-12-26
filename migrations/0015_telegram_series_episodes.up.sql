ALTER TABLE submissions
    ADD COLUMN series_key VARCHAR(200) NOT NULL DEFAULT '' AFTER kind,
    ADD COLUMN season_number INT NOT NULL DEFAULT 1 AFTER series_key,
    ADD COLUMN episode_number INT NOT NULL DEFAULT 1 AFTER season_number,
    ADD INDEX idx_submissions_series_ep (series_key, season_number, episode_number);
