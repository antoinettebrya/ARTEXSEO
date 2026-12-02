ALTER TABLE public.llm_profiles
    DROP CONSTRAINT llm_profile_image_capabilities,
    ADD CONSTRAINT llm_profile_image_capabilities CHECK (
        (NOT image_generation AND price_image_micros = 0)
        OR (image_generation AND NOT vision_input AND pool_exclude AND NOT is_default
            AND price_image_micros BETWEEN 0 AND 100000000)
    );
