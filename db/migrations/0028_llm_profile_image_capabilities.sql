ALTER TABLE public.llm_profiles
    ADD COLUMN image_generation BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN vision_input BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN price_image_micros BIGINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT llm_profile_image_capabilities CHECK (
        (NOT image_generation AND price_image_micros = 0)
        OR (image_generation AND NOT vision_input AND pool_exclude AND NOT is_default
            AND price_image_micros BETWEEN 1 AND 100000000)
    ),
    ADD CONSTRAINT llm_profile_image_transport CHECK (
        (NOT image_generation AND NOT vision_input) OR format = 'openai'
    );
