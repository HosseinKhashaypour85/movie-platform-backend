ALTER TABLE users
    ADD COLUMN first_name VARCHAR(60) NULL AFTER name,
    ADD COLUMN last_name VARCHAR(60) NULL AFTER first_name,
    ADD COLUMN username VARCHAR(64) NULL AFTER last_name,
    ADD UNIQUE INDEX idx_users_username (username);
