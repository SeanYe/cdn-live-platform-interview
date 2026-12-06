package domain

import "time"

const (
	StateOnline     = "Online"
	StateSuspect    = "Suspect"
	StateOffline    = "Offline"
	StateRecovering = "Recovering"

	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
	HealthUnknown   = "unknown"
)

type Node struct {
	ID                     string     `json:"node_id"`
	Region                 string     `json:"region"`
	ISP                    string     `json:"isp,omitempty"`
	AgentVersion           string     `json:"agent_version,omitempty"`
	AgentSessionID         string     `json:"agent_session_id"`
	LastHeartbeatSequence int64      `json:"last_heartbeat_sequence"`
	LifecycleState         string     `json:"lifecycle_state"`
	HealthStatus           string     `json:"health_status"`
	CPUUtilization         *float64   `json:"cpu_utilization,omitempty"`
	ActiveConnections      *int64     `json:"active_connections,omitempty"`
	LastHeartbeatAt        *time.Time `json:"last_heartbeat_at,omitempty"`
	RecoveryHealthySince   *time.Time `json:"recovery_healthy_since,omitempty"`
	RegisteredAt           time.Time  `json:"registered_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
	DesiredConfigVersion   int64      `json:"desired_config_version"`
	AppliedConfigVersion   int64      `json:"applied_config_version"`
}
