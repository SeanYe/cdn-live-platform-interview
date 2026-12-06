CREATE TABLE IF NOT EXISTS config_snapshots (
    version INTEGER PRIMARY KEY AUTOINCREMENT,
    schema_version TEXT NOT NULL,
    content TEXT NOT NULL CHECK (json_valid(content)),
    checksum TEXT NOT NULL CHECK (length(checksum) = 64),
    description TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('Draft', 'Validated', 'Published')),
    created_at TEXT NOT NULL,
    created_by TEXT NOT NULL,
    validated_at TEXT,
    published_at TEXT
);

CREATE TABLE IF NOT EXISTS config_rollouts (
    rollout_id TEXT PRIMARY KEY,
    config_version INTEGER NOT NULL REFERENCES config_snapshots(version),
    status TEXT NOT NULL CHECK (status IN ('Running', 'Paused', 'Completed', 'Failed', 'Cancelled')),
    batch_size INTEGER NOT NULL CHECK (batch_size > 0),
    target_count INTEGER NOT NULL CHECK (target_count > 0),
    created_at TEXT NOT NULL,
    started_at TEXT NOT NULL,
    finished_at TEXT
);

CREATE INDEX IF NOT EXISTS idx_config_rollouts_version
    ON config_rollouts(config_version, created_at DESC);

CREATE TABLE IF NOT EXISTS config_rollout_targets (
    rollout_id TEXT NOT NULL REFERENCES config_rollouts(rollout_id) ON DELETE CASCADE,
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    status TEXT NOT NULL CHECK (status IN ('Pending', 'Assigned', 'Applied', 'Rejected')),
    assigned_at TEXT,
    applied_at TEXT,
    error_code TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (rollout_id, node_id),
    UNIQUE (rollout_id, ordinal)
);

CREATE INDEX IF NOT EXISTS idx_config_rollout_targets_progress
    ON config_rollout_targets(rollout_id, status, ordinal);

CREATE TABLE IF NOT EXISTS config_applications (
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    config_version INTEGER NOT NULL REFERENCES config_snapshots(version),
    status TEXT NOT NULL CHECK (status IN ('Pending', 'Applied', 'Rejected')),
    checksum TEXT NOT NULL,
    applied_at TEXT,
    error_code TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    PRIMARY KEY (node_id, config_version)
);

CREATE TABLE IF NOT EXISTS config_application_attempts (
    attempt_id TEXT PRIMARY KEY,
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    config_version INTEGER NOT NULL REFERENCES config_snapshots(version),
    status TEXT NOT NULL CHECK (status IN ('Applied', 'Rejected')),
    checksum TEXT NOT NULL,
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL,
    error_code TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_config_application_attempts_node_version
    ON config_application_attempts(node_id, config_version, finished_at DESC);
