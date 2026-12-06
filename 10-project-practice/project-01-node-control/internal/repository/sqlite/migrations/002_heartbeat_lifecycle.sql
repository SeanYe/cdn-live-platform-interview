ALTER TABLE nodes
    ADD COLUMN health_status TEXT NOT NULL DEFAULT 'unknown'
    CHECK (health_status IN ('healthy', 'unhealthy', 'unknown'));

CREATE INDEX IF NOT EXISTS idx_nodes_lifecycle_heartbeat
    ON nodes(lifecycle_state, last_heartbeat_at, registered_at);
