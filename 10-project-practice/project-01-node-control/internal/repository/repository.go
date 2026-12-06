package repository

import (
	"context"
	"errors"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
)

var (
	ErrNotFound          = errors.New("node not found")
	ErrConflict          = errors.New("resource conflict")
	ErrStaleHeartbeat   = errors.New("heartbeat sequence is stale")
	ErrSessionMismatch  = errors.New("agent session does not match current node session")
)

type RegisterNodeParams struct {
	NodeID         string
	Region         string
	ISP            string
	AgentVersion   string
	RegistrationID string
	Now            time.Time
}

type RegisterNodeResult struct {
	Node      domain.Node
	SessionID string
	Replayed  bool
}

type HeartbeatParams struct {
	NodeID               string
	SessionID            string
	Sequence             int64
	AgentVersion         string
	AppliedConfigVersion int64
	HealthStatus         string
	CPUUtilization       *float64
	ActiveConnections    *int64
	Now                  time.Time
	OfflineAfter         time.Duration
	RecoveryWindow       time.Duration
	RecoveryHeartbeatGap time.Duration
}

type HeartbeatResult struct {
	Node domain.Node
}

type ScanLifecycleParams struct {
	Now                  time.Time
	SuspectAfter         time.Duration
	OfflineAfter         time.Duration
	RecoveryHeartbeatGap time.Duration
	BatchSize            int
}

type ListNodesParams struct {
	Limit  int
	Offset int
	State  string
	Region string
}

type Repository interface {
	RegisterNode(context.Context, RegisterNodeParams) (RegisterNodeResult, error)
	Heartbeat(context.Context, HeartbeatParams) (HeartbeatResult, error)
	ScanLifecycle(context.Context, ScanLifecycleParams) (int, error)
	GetNode(context.Context, string) (domain.Node, error)
	ListNodes(context.Context, ListNodesParams) ([]domain.Node, int, error)
	Ping(context.Context) error
	Close() error
}
