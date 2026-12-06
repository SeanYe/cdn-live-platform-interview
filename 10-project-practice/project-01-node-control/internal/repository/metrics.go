package repository

import (
	"context"
	"time"
)

// LifecycleMetric is an aggregate over nodes in one lifecycle state. Aggregation
// deliberately avoids node_id and arbitrary region labels in Prometheus.
type LifecycleMetric struct {
	State                  string
	NodeCount              int64
	HeartbeatAgeSumSeconds float64
	HeartbeatAgeCount      int64
	CPUUtilizationSum      float64
	CPUUtilizationCount    int64
	ActiveConnections      int64
}

type StateTransitionMetric struct {
	FromState string
	ToState   string
	Reason    string
	Count     int64
}

type ConfigApplyMetric struct {
	Status string
	Count  int64
}

type RolloutTargetMetric struct {
	Status string
	Count  int64
}

type MetricsSnapshot struct {
	Lifecycle      []LifecycleMetric
	Transitions    []StateTransitionMetric
	ConfigAttempts []ConfigApplyMetric
	RolloutTargets []RolloutTargetMetric
}

// MetricsRepository is an optional read-only capability. It does not expand
// the core Repository contract used by in-memory and non-SQLite adapters.
type MetricsRepository interface {
	CollectMetrics(context.Context, time.Time) (MetricsSnapshot, error)
}
