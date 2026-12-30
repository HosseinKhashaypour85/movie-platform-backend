ALTER TABLE submissions
    ADD COLUMN quality VARCHAR(20) NOT NULL DEFAULT '' AFTER episode_number,
    ADD COLUMN age_rating VARCHAR(16) NOT NULL DEFAULT '16+' AFTER quality;
