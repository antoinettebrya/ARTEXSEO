-- Zero denotes an unknown unit price on a quality/completion policy.
-- Request history and its frozen model stay immutable.
ALTER TABLE seo.image_attempts
    DROP CONSTRAINT image_attempts_reserved_micros_check,
    ADD CONSTRAINT image_attempts_reserved_micros_check CHECK (reserved_micros >= 0);
