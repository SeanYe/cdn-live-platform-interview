package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

// CollectMetrics returns aggregate data for the Prometheus endpoint. Node IDs,
// arbitrary region values, and error messages are intentionally excluded.
func (s *Store) CollectMetrics(ctx context.Context, now time.Time) (repository.MetricsSnapshot, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()

	var snapshot repository.MetricsSnapshot

	query := "SELECT lifecycle_state, COUNT(*), " +
		"COALESCE(SUM(CASE WHEN last_heartbeat_at IS NOT NULL " +
		"THEN MAX(0.0, (julianday(?) - julianday(last_heartbeat_at)) * 86400.0) " +
		"ELSE 0.0 END), 0.0), COUNT(last_heartbeat_at), " +
		"COALESCE(SUM(cpu_utilization), 0.0), COUNT(cpu_utilization), " +
		"COALESCE(SUM(active_connections), 0) " +
		"FROM nodes GROUP BY lifecycle_state ORDER BY lifecycle_state"
	rows, err := s.db.QueryContext(ctx, query, stamp(now))
	if err != nil {
		return snapshot, fmt.Errorf("query lifecycle metrics: %w", err)
	}
	for rows.Next() {
		var item repository.LifecycleMetric
		if err := rows.Scan(
			&item.State,
			&item.NodeCount,
			&item.HeartbeatAgeSumSeconds,
			&item.HeartbeatAgeCount,
			&item.CPUUtilizationSum,
			&item.CPUUtilizationCount,
			&item.ActiveConnections,
		); err != nil {
			_ = rows.Close()
			return snapshot, fmt.Errorf("scan lifecycle metrics: %w", err)
		}
		snapshot.Lifecycle = append(snapshot.Lifecycle, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return snapshot, fmt.Errorf("iterate lifecycle metrics: %w", err)
	}
	if err := rows.Close(); err != nil {
		return snapshot, fmt.Errorf("close lifecycle metrics: %w", err)
	}

	rows, err = s.db.QueryContext(ctx, "SELECT from_state, to_state, reason, COUNT(*) "+
		"FROM node_events WHERE event_type = 'LifecycleTransition' AND from_state IS NOT NULL "+
		"GROUP BY from_state, to_state, reason ORDER BY from_state, to_state, reason")
	if err != nil {
		return snapshot, fmt.Errorf("query lifecycle transition metrics: %w", err)
	}
	for rows.Next() {
		var item repository.StateTransitionMetric
		if err := rows.Scan(&item.FromState, &item.ToState, &item.Reason, &item.Count); err != nil {
			_ = rows.Close()
			return snapshot, fmt.Errorf("scan lifecycle transition metrics: %w", err)
		}
		snapshot.Transitions = append(snapshot.Transitions, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return snapshot, fmt.Errorf("iterate lifecycle transition metrics: %w", err)
	}
	if err := rows.Close(); err != nil {
		return snapshot, fmt.Errorf("close lifecycle transition metrics: %w", err)
	}

	rows, err = s.db.QueryContext(ctx, "SELECT status, COUNT(*) "+
		"FROM config_application_attempts GROUP BY status ORDER BY status")
	if err != nil {
		return snapshot, fmt.Errorf("query config application metrics: %w", err)
	}
	for rows.Next() {
		var item repository.ConfigApplyMetric
		if err := rows.Scan(&item.Status, &item.Count); err != nil {
			_ = rows.Close()
			return snapshot, fmt.Errorf("scan config application metrics: %w", err)
		}
		snapshot.ConfigAttempts = append(snapshot.ConfigAttempts, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return snapshot, fmt.Errorf("iterate config application metrics: %w", err)
	}
	if err := rows.Close(); err != nil {
		return snapshot, fmt.Errorf("close config application metrics: %w", err)
	}

	rows, err = s.db.QueryContext(ctx, "SELECT r.status, COUNT(*) "+
		"FROM config_rollout_targets AS t "+
		"JOIN config_rollouts AS r ON r.rollout_id = t.rollout_id "+
		"GROUP BY r.status ORDER BY r.status")
	if err != nil {
		return snapshot, fmt.Errorf("query rollout target metrics: %w", err)
	}
	for rows.Next() {
		var item repository.RolloutTargetMetric
		if err := rows.Scan(&item.Status, &item.Count); err != nil {
			_ = rows.Close()
			return snapshot, fmt.Errorf("scan rollout target metrics: %w", err)
		}
		snapshot.RolloutTargets = append(snapshot.RolloutTargets, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return snapshot, fmt.Errorf("iterate rollout target metrics: %w", err)
	}
	if err := rows.Close(); err != nil {
		return snapshot, fmt.Errorf("close rollout target metrics: %w", err)
	}

	return snapshot, nil
}
