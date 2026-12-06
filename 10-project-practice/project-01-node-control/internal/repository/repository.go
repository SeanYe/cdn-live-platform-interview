package repository

import (
	"context"
	"errors"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
)

var (
	ErrNotFound = errors.New("node not found")
	ErrConflict = errors.New("resource conflict")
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

type ListNodesParams struct {
	Limit  int
	Offset int
	State  string
	Region string
}

type Repository interface {
	RegisterNode(context.Context, RegisterNodeParams) (RegisterNodeResult, error)
	GetNode(context.Context, string) (domain.Node, error)
	ListNodes(context.Context, ListNodesParams) ([]domain.Node, int, error)
	Ping(context.Context) error
	Close() error
}
