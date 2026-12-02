ALTER TABLE seo.release_operations
    DROP CONSTRAINT release_operations_target_path_check,
    ADD CHECK (length(target_path)<=161 AND target_path ~ '^/[a-z0-9]+([a-z0-9-]*[a-z0-9])?(/[a-z0-9]+([a-z0-9-]*[a-z0-9])?)*/?$');
