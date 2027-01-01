DROP TABLE IF EXISTS cloud_watch_progress;

ALTER TABLE submissions
    DROP COLUMN subtitle_url,
    DROP COLUMN genres,
    DROP COLUMN release_year,
    DROP COLUMN imdb_rating;
