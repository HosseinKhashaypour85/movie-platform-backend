ALTER TABLE submissions
    DROP INDEX idx_submissions_series_ep,
    DROP COLUMN episode_number,
    DROP COLUMN season_number,
    DROP COLUMN series_key;
