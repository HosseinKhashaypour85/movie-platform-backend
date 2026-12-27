ALTER TABLE submissions
    DROP INDEX idx_submissions_featured,
    DROP COLUMN is_featured;
