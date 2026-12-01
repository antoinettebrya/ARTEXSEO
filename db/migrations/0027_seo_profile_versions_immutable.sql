CREATE FUNCTION public.reject_llm_profile_version_mutation() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'LLM Profile versions are append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER llm_profile_versions_append_only
BEFORE UPDATE OR DELETE OR TRUNCATE ON public.llm_profile_versions
FOR EACH STATEMENT EXECUTE FUNCTION public.reject_llm_profile_version_mutation();

ALTER TABLE public.llm_profile_versions ENABLE ALWAYS TRIGGER llm_profile_versions_append_only;
