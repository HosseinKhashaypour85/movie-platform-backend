ALTER TABLE users
    DROP INDEX idx_users_username,
    DROP COLUMN username,
    DROP COLUMN last_name,
    DROP COLUMN first_name;
