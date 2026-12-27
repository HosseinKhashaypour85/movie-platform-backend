ALTER TABLE submissions
    ADD COLUMN is_featured TINYINT(1) NOT NULL DEFAULT 0 AFTER status,
    ADD INDEX idx_submissions_featured (is_featured);
