package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
)

var (
	ErrInvalidConfig = errors.New("configuration snapshot is invalid")
	ErrStaleConfig   = errors.New("configuration assignment is stale")
)

type CreateConfigSnapshotParams struct {
	SchemaVersion string
	Content       json.RawMessage
	Description   string
	CreatedBy     string
	Now           time.Time
}

type PublishConfigParams struct {
	Version       int64
	TargetNodeIDs []string
	BatchSize     int
	Now           time.Time
}

type ApplyConfigParams struct {
	NodeID       string
	SessionID    string
	Version      int64
	Checksum     string
	AttemptID    string
	Status       string
	ErrorCode    string
	ErrorMessage string
	Now          time.Time
}

type ApplyConfigResult struct {
	Application domain.ConfigApplication
	Replayed    bool
}

// ConfigRepository is deliberately separate from Repository so node-only
// adapters and tests do not need to implement the P2 configuration contract.
type ConfigRepository interface {
	CreateConfigSnapshot(context.Context, CreateConfigSnapshotParams) (domain.ConfigSnapshot, error)
	GetConfigSnapshot(context.Context, int64) (domain.ConfigSnapshot, error)
	ValidateConfigSnapshot(context.Context, int64, time.Time) (domain.ConfigSnapshot, error)
	PublishConfigSnapshot(context.Context, PublishConfigParams) (domain.ConfigRollout, error)
	GetDesiredConfig(context.Context, string, string) (domain.ConfigSnapshot, error)
	ApplyConfig(context.Context, ApplyConfigParams) (ApplyConfigResult, error)
	GetConfigRollout(context.Context, string) (domain.ConfigRollout, error)
	PauseConfigRollout(context.Context, string, time.Time) (domain.ConfigRollout, error)
	ListConfigApplications(context.Context, int64) ([]domain.ConfigApplication, error)
}
