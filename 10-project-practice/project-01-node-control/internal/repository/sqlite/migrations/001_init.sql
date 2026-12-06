CREATE TABLE IF NOT EXISTS nodes (
    node_id TEXT PRIMARY KEY,
    region TEXT NOT NULL,
    isp TEXT NOT NULL DEFAULT '',
    agent_version TEXT NOT NULL DEFAULT '',
    agent_session_id TEXT NOT NULL UNIQUE,
    last_heartbeat_sequence INTEGER NOT NULL DEFAULT 0 CHECK (last_heartbeat_sequence >= 0),
    lifecycle_state TEXT NOT NULL CHECK (lifecycle_state IN ('Online', 'Suspect', 'Offline', 'Recovering')),
    last_heartbeat_at TEXT,
    recovery_healthy_since TEXT,
    registered_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    desired_config_version INTEGER NOT NULL DEFAULT 0 CHECK (desired_config_version >= 0),
    applied_config_version INTEGER NOT NULL DEFAULT 0 CHECK (applied_config_version >= 0)
);

CREATE TABLE IF NOT EXISTS registration_requests (
    registration_id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    session_id TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_nodes_updated_at ON nodes(updated_at DESC, node_id ASC);
CREATE INDEX IF NOT EXISTS idx_nodes_lifecycle_state ON nodes(lifecycle_state);

CREATE TABLE IF NOT EXISTS node_events (
    event_id INTEGER PRIMARY KEY AUTOINCREMENT,
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    event_type TEXT NOT NULL,
    from_state TEXT,
    to_state TEXT NOT NULL,
    observed_at TEXT NOT NULL,
    reason TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_node_events_node_time
    ON node_events(node_id, observed_at DESC);
