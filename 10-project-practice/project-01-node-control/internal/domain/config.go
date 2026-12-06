package domain

import (
	"encoding/json"
	"time"
)

type ConfigSnapshot struct {
	Version      int64           `json:"version"`
	SchemaVersion string         `json:"schema_version"`
	Content      json.RawMessage `json:"content"`
	Checksum     string          `json:"checksum"`
	Description  string          `json:"description,omitempty"`
	Status       string          `json:"status"`
	CreatedAt    time.Time       `json:"created_at"`
	CreatedBy    string          `json:"created_by"`
	ValidatedAt  *time.Time      `json:"validated_at,omitempty"`
	PublishedAt  *time.Time      `json:"published_at,omitempty"`
}

type RolloutTarget struct {
	NodeID    string     `json:"node_id"`
	Ordinal   int        `json:"ordinal"`
	Status    string     `json:"status"`
	AssignedAt *time.Time `json:"assigned_at,omitempty"`
	AppliedAt  *time.Time `json:"applied_at,omitempty"`
	ErrorCode  string     `json:"error_code,omitempty"`
}

type ConfigRollout struct {
	ID            string          `json:"rollout_id"`
	ConfigVersion int64           `json:"config_version"`
	Status        string          `json:"status"`
	BatchSize     int             `json:"batch_size"`
	TargetCount   int             `json:"target_count"`
	AssignedCount int             `json:"assigned_count"`
	AppliedCount  int             `json:"applied_count"`
	RejectedCount int             `json:"rejected_count"`
	CreatedAt     time.Time       `json:"created_at"`
	StartedAt     time.Time       `json:"started_at"`
	FinishedAt    *time.Time      `json:"finished_at,omitempty"`
	Targets       []RolloutTarget `json:"targets,omitempty"`
}

type ConfigApplication struct {
	NodeID       string     `json:"node_id"`
	ConfigVersion int64     `json:"config_version"`
	Status       string     `json:"status"`
	Checksum     string     `json:"checksum"`
	AppliedAt    *time.Time `json:"applied_at,omitempty"`
	ErrorCode    string     `json:"error_code,omitempty"`
	ErrorMessage string     `json:"error_message,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
}
