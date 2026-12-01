ALTER TABLE seo.platform_connections ADD COLUMN communication_verification JSONB;

CREATE TABLE seo.model_runtime_ids (
    runtime_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind TEXT GENERATED ALWAYS AS ('model'::text) STORED,
    connection_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    UNIQUE (connection_id, revision),
    FOREIGN KEY (kind, connection_id, revision)
        REFERENCES seo.platform_connections(kind, id, revision)
);

INSERT INTO seo.model_runtime_ids (connection_id, revision)
SELECT id, revision FROM seo.platform_connections
WHERE kind='model' ORDER BY id, revision;
