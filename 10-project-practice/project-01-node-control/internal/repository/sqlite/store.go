package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
	_ "modernc.org/sqlite"
)

const schemaVersion = 4

//go:embed migrations/*.sql
var migrations embed.FS

var migrationFiles = []string{
	"001_init.sql",
	"002_heartbeat_lifecycle.sql",
	"003_heartbeat_metrics.sql",
	"004_config_rollouts.sql",
}

type Store struct{ db *sql.DB }

func Open(ctx context.Context, path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: abs}).String())
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	store := &Store{db: db}
	fail := func(err error) (*Store, error) {
		_ = db.Close()
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		return fail(fmt.Errorf("ping sqlite: %w", err))
	}
	for _, pragma := range []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			return fail(fmt.Errorf("apply %s: %w", pragma, err))
		}
	}
	if err := store.migrate(ctx); err != nil {
		return fail(err)
	}
	return store, nil
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > schemaVersion {
		return fmt.Errorf("database schema %d is newer than supported %d", version, schemaVersion)
	}
	for version < schemaVersion {
		nextVersion := version + 1
		if nextVersion > len(migrationFiles) {
			return fmt.Errorf("migration file for schema version %d is missing", nextVersion)
		}
		name := migrationFiles[nextVersion-1]
		schema, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", name, err)
		}
		for _, statement := range strings.Split(string(schema), ";") {
			statement = strings.TrimSpace(statement)
			if statement == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("apply migration %s: %w", name, err)
			}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", nextVersion)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("set schema version %d: %w", nextVersion, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", name, err)
		}
		version = nextVersion
	}
	return nil
}

func (s *Store) RegisterNode(ctx context.Context, p repository.RegisterNodeParams) (repository.RegisterNodeResult, error) {
	now := p.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowText := stamp(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return repository.RegisterNodeResult{}, fmt.Errorf("begin registration: %w", err)
	}
	defer tx.Rollback()

	var oldNode, oldSession string
	err = tx.QueryRowContext(ctx, "SELECT node_id,session_id FROM registration_requests WHERE registration_id=?", p.RegistrationID).Scan(&oldNode, &oldSession)
	if err == nil {
		if oldNode != p.NodeID {
			return repository.RegisterNodeResult{}, repository.ErrConflict
		}
		node, err := getNode(ctx, tx, p.NodeID)
		if err != nil {
			return repository.RegisterNodeResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return repository.RegisterNodeResult{}, fmt.Errorf("commit registration replay: %w", err)
		}
		return repository.RegisterNodeResult{Node: node, SessionID: oldSession, Replayed: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return repository.RegisterNodeResult{}, fmt.Errorf("lookup registration: %w", err)
	}

	session, err := uuid()
	if err != nil {
		return repository.RegisterNodeResult{}, fmt.Errorf("generate session: %w", err)
	}
	var oldState string
	err = tx.QueryRowContext(ctx, "SELECT lifecycle_state FROM nodes WHERE node_id=?", p.NodeID).Scan(&oldState)
	isNew := errors.Is(err, sql.ErrNoRows)
	if err != nil && !isNew {
		return repository.RegisterNodeResult{}, fmt.Errorf("lookup node: %w", err)
	}
	if isNew {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO nodes (node_id,region,isp,agent_version,agent_session_id,last_heartbeat_sequence,lifecycle_state,registered_at,updated_at) VALUES (?,?,?,?,?,0,?,?,?)",
			p.NodeID, p.Region, p.ISP, p.AgentVersion, session, domain.StateOnline, nowText, nowText)
	} else {
		_, err = tx.ExecContext(ctx,
			"UPDATE nodes SET region=?,isp=?,agent_version=?,agent_session_id=?,last_heartbeat_sequence=0,last_heartbeat_at=NULL,recovery_healthy_since=NULL,health_status='unknown',cpu_utilization=NULL,active_connections=NULL,updated_at=? WHERE node_id=?",
			p.Region, p.ISP, p.AgentVersion, session, nowText, p.NodeID)
	}
	if err != nil {
		return repository.RegisterNodeResult{}, fmt.Errorf("save node: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO registration_requests (registration_id,node_id,session_id,created_at) VALUES (?,?,?,?)", p.RegistrationID, p.NodeID, session, nowText); err != nil {
		return repository.RegisterNodeResult{}, fmt.Errorf("save registration idempotency record: %w", err)
	}
	eventType, reason := "Registered", "new_node"
	if !isNew {
		eventType, reason = "AgentSessionRotated", "new_agent_session"
	}
	fromState, toState := any(nil), domain.StateOnline
	if !isNew {
		fromState, toState = oldState, oldState
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO node_events (node_id,event_type,from_state,to_state,observed_at,reason) VALUES (?,?,?,?,?,?)", p.NodeID, eventType, fromState, toState, nowText, reason); err != nil {
		return repository.RegisterNodeResult{}, fmt.Errorf("record registration event: %w", err)
	}
	node, err := getNode(ctx, tx, p.NodeID)
	if err != nil {
		return repository.RegisterNodeResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return repository.RegisterNodeResult{}, fmt.Errorf("commit node registration: %w", err)
	}
	return repository.RegisterNodeResult{Node: node, SessionID: session}, nil
}

func (s *Store) Heartbeat(ctx context.Context, p repository.HeartbeatParams) (repository.HeartbeatResult, error) {
	if p.Sequence <= 0 {
		return repository.HeartbeatResult{}, fmt.Errorf("heartbeat sequence must be positive")
	}
	if p.OfflineAfter <= 0 || p.RecoveryWindow <= 0 || p.RecoveryHeartbeatGap <= 0 {
		return repository.HeartbeatResult{}, fmt.Errorf("offline and recovery durations must be positive")
	}
	now := p.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowText := stamp(now)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return repository.HeartbeatResult{}, fmt.Errorf("begin heartbeat: %w", err)
	}
	defer tx.Rollback()

	var currentSession, state string
	var lastSequence int64
	var lastHeartbeat, recoverySince sql.NullString
	var sessionCreatedAt string
	err = tx.QueryRowContext(ctx, `SELECT agent_session_id,lifecycle_state,last_heartbeat_sequence,
		last_heartbeat_at,recovery_healthy_since,
		(SELECT created_at FROM registration_requests WHERE session_id=nodes.agent_session_id)
		FROM nodes WHERE node_id=?`, p.NodeID).Scan(
		&currentSession, &state, &lastSequence, &lastHeartbeat, &recoverySince, &sessionCreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return repository.HeartbeatResult{}, repository.ErrNotFound
	}
	if err != nil {
		return repository.HeartbeatResult{}, fmt.Errorf("read node heartbeat state: %w", err)
	}
	if currentSession != p.SessionID {
		return repository.HeartbeatResult{}, repository.ErrSessionMismatch
	}
	if p.Sequence <= lastSequence {
		return repository.HeartbeatResult{}, repository.ErrStaleHeartbeat
	}

	nextState := state
	var nextRecoverySince any
	if recoverySince.Valid {
		nextRecoverySince = recoverySince.String
	}
	reason := ""
	switch state {
	case domain.StateOnline:
		// A valid heartbeat refreshes liveness but does not override health policy.
	case domain.StateSuspect:
		lastActivity := time.Time{}
		if lastHeartbeat.Valid {
			lastActivity, err = time.Parse(time.RFC3339Nano, lastHeartbeat.String)
			if err != nil {
				return repository.HeartbeatResult{}, fmt.Errorf("parse suspect node last heartbeat: %w", err)
			}
		} else {
			lastActivity, err = time.Parse(time.RFC3339Nano, sessionCreatedAt)
			if err != nil {
				return repository.HeartbeatResult{}, fmt.Errorf("parse current session registration time: %w", err)
			}
		}
		if !now.Before(lastActivity) && now.Sub(lastActivity) >= p.OfflineAfter {
			if p.HealthStatus == domain.HealthUnhealthy {
				nextState = domain.StateOffline
				nextRecoverySince = nil
			} else {
				nextState = domain.StateRecovering
				if p.HealthStatus == domain.HealthHealthy {
					nextRecoverySince = nowText
				} else {
					nextRecoverySince = nil
				}
			}
			reason = "heartbeat_after_offline_threshold"
		} else {
			nextState = domain.StateOnline
			reason = "heartbeat_recovered_before_offline"
		}
	case domain.StateOffline:
		if p.HealthStatus == domain.HealthUnhealthy {
			nextState = domain.StateOffline
			nextRecoverySince = nil
		} else {
			nextState = domain.StateRecovering
			reason = "heartbeat_after_offline"
			if p.HealthStatus == domain.HealthHealthy {
				nextRecoverySince = nowText
			} else {
				nextRecoverySince = nil
			}
		}
	case domain.StateRecovering:
		switch p.HealthStatus {
		case domain.HealthUnhealthy:
			nextState = domain.StateOffline
			nextRecoverySince = nil
			reason = "recovery_health_unhealthy"
		case domain.HealthUnknown:
			nextRecoverySince = nil
		case domain.HealthHealthy:
			var start time.Time
			restartWindow := !recoverySince.Valid || !lastHeartbeat.Valid
			if lastHeartbeat.Valid {
				lastAt, parseErr := time.Parse(time.RFC3339Nano, lastHeartbeat.String)
				if parseErr != nil {
					return repository.HeartbeatResult{}, fmt.Errorf("parse prior heartbeat time: %w", parseErr)
				}
				if now.Before(lastAt) || now.Sub(lastAt) > p.RecoveryHeartbeatGap {
					restartWindow = true
				}
			}
			if restartWindow {
				start = now
			} else {
				start, err = time.Parse(time.RFC3339Nano, recoverySince.String)
				if err != nil {
					return repository.HeartbeatResult{}, fmt.Errorf("parse recovery window start: %w", err)
				}
			}
			if now.Sub(start) >= p.RecoveryWindow {
				nextState = domain.StateOnline
				nextRecoverySince = nil
				reason = "recovery_window_satisfied"
			} else {
				nextRecoverySince = stamp(start)
			}
		}
	default:
		return repository.HeartbeatResult{}, fmt.Errorf("node %q has invalid lifecycle state %q", p.NodeID, state)
	}

	result, err := tx.ExecContext(ctx, `UPDATE nodes SET
		last_heartbeat_sequence=?,
		last_heartbeat_at=?,
		health_status=?,
		cpu_utilization=COALESCE(?,cpu_utilization),
		active_connections=COALESCE(?,active_connections),
		recovery_healthy_since=?,
		lifecycle_state=?,
		agent_version=CASE WHEN ?='' THEN agent_version ELSE ? END,
		applied_config_version=MAX(applied_config_version, ?),
		updated_at=?
		WHERE node_id=? AND agent_session_id=? AND last_heartbeat_sequence < ?`,
		p.Sequence, nowText, p.HealthStatus, p.CPUUtilization, p.ActiveConnections, nextRecoverySince, nextState,
		p.AgentVersion, p.AgentVersion, p.AppliedConfigVersion, nowText,
		p.NodeID, p.SessionID, p.Sequence,
	)
	if err != nil {
		return repository.HeartbeatResult{}, fmt.Errorf("update node heartbeat: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return repository.HeartbeatResult{}, fmt.Errorf("read heartbeat update count: %w", err)
	}
	if affected != 1 {
		return repository.HeartbeatResult{}, repository.ErrStaleHeartbeat
	}
	if nextState != state {
		if _, err := tx.ExecContext(ctx, "INSERT INTO node_events (node_id,event_type,from_state,to_state,observed_at,reason) VALUES (?,?,?,?,?,?)",
			p.NodeID, "LifecycleTransition", state, nextState, nowText, reason); err != nil {
			return repository.HeartbeatResult{}, fmt.Errorf("record heartbeat state transition: %w", err)
		}
	}
	node, err := getNode(ctx, tx, p.NodeID)
	if err != nil {
		return repository.HeartbeatResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return repository.HeartbeatResult{}, fmt.Errorf("commit heartbeat: %w", err)
	}
	return repository.HeartbeatResult{Node: node}, nil
}

type lifecycleCandidate struct {
	nodeID string
	state  string
}

func (s *Store) ScanLifecycle(ctx context.Context, p repository.ScanLifecycleParams) (int, error) {
	if p.SuspectAfter <= 0 || p.OfflineAfter <= p.SuspectAfter || p.RecoveryHeartbeatGap <= 0 {
		return 0, fmt.Errorf("invalid lifecycle timeout configuration")
	}
	if p.BatchSize < 1 || p.BatchSize > 1000 {
		return 0, fmt.Errorf("lifecycle scan batch size must be between 1 and 1000")
	}
	now := p.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin lifecycle scan: %w", err)
	}
	defer tx.Rollback()

	rules := []struct {
		state   string
		next    string
		timeout time.Duration
		reason  string
	}{
		{domain.StateOnline, domain.StateSuspect, p.SuspectAfter, "heartbeat_suspect_timeout"},
		{domain.StateSuspect, domain.StateOffline, p.OfflineAfter, "heartbeat_offline_timeout"},
		{domain.StateRecovering, domain.StateOffline, p.RecoveryHeartbeatGap, "recovery_heartbeat_timeout"},
	}
	transitioned := 0
	for _, rule := range rules {
		remaining := p.BatchSize - transitioned
		if remaining <= 0 {
			break
		}
		cutoff := stamp(now.Add(-rule.timeout))
		rows, err := tx.QueryContext(ctx, `SELECT node_id FROM nodes
			WHERE lifecycle_state=? AND COALESCE(last_heartbeat_at,(SELECT created_at FROM registration_requests WHERE session_id=nodes.agent_session_id),registered_at) <= ?
			ORDER BY COALESCE(last_heartbeat_at,(SELECT created_at FROM registration_requests WHERE session_id=nodes.agent_session_id),registered_at) ASC,node_id ASC LIMIT ?`,
			rule.state, cutoff, remaining,
		)
		if err != nil {
			return 0, fmt.Errorf("select %s lifecycle candidates: %w", rule.state, err)
		}
		candidates := make([]lifecycleCandidate, 0, remaining)
		for rows.Next() {
			var candidate lifecycleCandidate
			candidate.state = rule.state
			if err := rows.Scan(&candidate.nodeID); err != nil {
				_ = rows.Close()
				return 0, fmt.Errorf("scan lifecycle candidate: %w", err)
			}
			candidates = append(candidates, candidate)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("iterate lifecycle candidates: %w", err)
		}
		if err := rows.Close(); err != nil {
			return 0, fmt.Errorf("close lifecycle candidates: %w", err)
		}
		for _, candidate := range candidates {
			result, err := tx.ExecContext(ctx, `UPDATE nodes SET
				lifecycle_state=?, health_status='unknown', recovery_healthy_since=NULL, updated_at=?
				WHERE node_id=? AND lifecycle_state=?
				AND COALESCE(last_heartbeat_at,(SELECT created_at FROM registration_requests WHERE session_id=nodes.agent_session_id),registered_at) <= ?`,
				rule.next, stamp(now), candidate.nodeID, candidate.state, cutoff,
			)
			if err != nil {
				return 0, fmt.Errorf("CAS lifecycle transition for node %q: %w", candidate.nodeID, err)
			}
			affected, err := result.RowsAffected()
			if err != nil {
				return 0, fmt.Errorf("read lifecycle transition count: %w", err)
			}
			if affected != 1 {
				continue
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO node_events (node_id,event_type,from_state,to_state,observed_at,reason) VALUES (?,?,?,?,?,?)",
				candidate.nodeID, "LifecycleTransition", candidate.state, rule.next, stamp(now), rule.reason); err != nil {
				return 0, fmt.Errorf("record lifecycle transition for node %q: %w", candidate.nodeID, err)
			}
			transitioned++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit lifecycle scan: %w", err)
	}
	return transitioned, nil
}

func (s *Store) GetNode(ctx context.Context, id string) (domain.Node, error) {
	return getNode(ctx, s.db, id)
}

func (s *Store) ListNodes(ctx context.Context, p repository.ListNodesParams) ([]domain.Node, int, error) {
	parts := []string{}
	args := []any{}
	if p.State != "" {
		parts = append(parts, "lifecycle_state=?")
		args = append(args, p.State)
	}
	if p.Region != "" {
		parts = append(parts, "region=?")
		args = append(args, p.Region)
	}
	where := ""
	if len(parts) > 0 {
		where = " WHERE " + strings.Join(parts, " AND ")
	}
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM nodes"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count nodes: %w", err)
	}
	query := `SELECT node_id,region,isp,agent_version,agent_session_id,last_heartbeat_sequence,
		lifecycle_state,health_status,last_heartbeat_at,recovery_healthy_since,
		registered_at,updated_at,desired_config_version,applied_config_version,cpu_utilization,active_connections
		FROM nodes` + where + " ORDER BY updated_at DESC,node_id ASC LIMIT ? OFFSET ?"
	listArgs := append(append([]any{}, args...), p.Limit, p.Offset)
	rows, err := s.db.QueryContext(ctx, query, listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list nodes: %w", err)
	}
	defer rows.Close()
	nodes := make([]domain.Node, 0)
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, 0, err
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate nodes: %w", err)
	}
	return nodes, total, nil
}

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *Store) Close() error                  { return s.db.Close() }

type rowScanner interface {
	Scan(...any) error
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func getNode(ctx context.Context, q rowQuerier, id string) (domain.Node, error) {
	row := q.QueryRowContext(ctx, `SELECT node_id,region,isp,agent_version,agent_session_id,
		last_heartbeat_sequence,lifecycle_state,health_status,last_heartbeat_at,
		recovery_healthy_since,registered_at,updated_at,desired_config_version,applied_config_version,cpu_utilization,active_connections
		FROM nodes WHERE node_id=?`, id)
	node, err := scanNode(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Node{}, repository.ErrNotFound
	}
	if err != nil {
		return domain.Node{}, fmt.Errorf("get node %q: %w", id, err)
	}
	return node, nil
}

func scanNode(row rowScanner) (domain.Node, error) {
	var node domain.Node
	var lastHeartbeat, recoverySince sql.NullString
	var registeredAt, updatedAt string
	var cpu sql.NullFloat64
	var activeConnections sql.NullInt64
	err := row.Scan(
		&node.ID, &node.Region, &node.ISP, &node.AgentVersion, &node.AgentSessionID,
		&node.LastHeartbeatSequence, &node.LifecycleState, &node.HealthStatus,
		&lastHeartbeat, &recoverySince, &registeredAt, &updatedAt,
		&node.DesiredConfigVersion, &node.AppliedConfigVersion, &cpu, &activeConnections,
	)
	if err != nil {
		return domain.Node{}, err
	}
	var parseErr error
	node.RegisteredAt, parseErr = time.Parse(time.RFC3339Nano, registeredAt)
	if parseErr != nil {
		return domain.Node{}, fmt.Errorf("parse registered_at: %w", parseErr)
	}
	node.UpdatedAt, parseErr = time.Parse(time.RFC3339Nano, updatedAt)
	if parseErr != nil {
		return domain.Node{}, fmt.Errorf("parse updated_at: %w", parseErr)
	}
	if lastHeartbeat.Valid {
		value, err := time.Parse(time.RFC3339Nano, lastHeartbeat.String)
		if err != nil {
			return domain.Node{}, fmt.Errorf("parse last_heartbeat_at: %w", err)
		}
		node.LastHeartbeatAt = &value
	}
	if cpu.Valid {
		value := cpu.Float64
		node.CPUUtilization = &value
	}
	if activeConnections.Valid {
		value := activeConnections.Int64
		node.ActiveConnections = &value
	}
	if recoverySince.Valid {
		value, err := time.Parse(time.RFC3339Nano, recoverySince.String)
		if err != nil {
			return domain.Node{}, fmt.Errorf("parse recovery_healthy_since: %w", err)
		}
		node.RecoveryHealthySince = &value
	}
	return node, nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func uuid() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
