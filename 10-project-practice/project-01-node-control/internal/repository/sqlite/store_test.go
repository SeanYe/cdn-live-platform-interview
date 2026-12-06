package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

func openTestStore(t *testing.T) (*Store,string) {
	t.Helper()
	path:=filepath.Join(t.TempDir(),"control.db")
	s,err:=Open(context.Background(),path)
	if err!=nil { t.Fatalf("open store: %v",err) }
	return s,path
}

func params(nodeID,registrationID string,now time.Time) repository.RegisterNodeParams {
	return repository.RegisterNodeParams{
		NodeID:nodeID,Region:"tw-central",ISP:"test-isp",AgentVersion:"0.1.0",
		RegistrationID:registrationID,Now:now,
	}
}

func TestRegisterIdempotencySessionRotationAndConflict(t *testing.T) {
	ctx:=context.Background()
	s,_:=openTestStore(t); defer s.Close()
	now:=time.Date(2026,12,6,4,0,0,0,time.UTC)
	p:=params("edge-001","123e4567-e89b-42d3-a456-426614174000",now)
	first,err:=s.RegisterNode(ctx,p)
	if err!=nil { t.Fatalf("first registration: %v",err) }
	if first.Replayed || first.SessionID=="" || first.Node.LifecycleState!=domain.StateOnline {
		t.Fatalf("unexpected first result: %+v",first)
	}

	retry:=p; retry.Region="must-not-overwrite"; retry.Now=now.Add(time.Minute)
	replayed,err:=s.RegisterNode(ctx,retry)
	if err!=nil { t.Fatalf("retry registration: %v",err) }
	if !replayed.Replayed || replayed.SessionID!=first.SessionID || replayed.Node.Region!=p.Region {
		t.Fatalf("registration retry was not idempotent: first=%+v retry=%+v",first,replayed)
	}

	next:=params("edge-001","123e4567-e89b-42d3-a456-426614174001",now.Add(2*time.Minute))
	rotated,err:=s.RegisterNode(ctx,next)
	if err!=nil { t.Fatalf("new process registration: %v",err) }
	if rotated.Replayed || rotated.SessionID==first.SessionID || rotated.Node.RegisteredAt!=first.Node.RegisteredAt {
		t.Fatalf("session was not rotated correctly: first=%+v next=%+v",first,rotated)
	}
	if rotated.Node.LastHeartbeatSequence!=0 || rotated.Node.LastHeartbeatAt!=nil {
		t.Fatalf("new session retained old heartbeat state: %+v",rotated.Node)
	}

	collision:=params("edge-002",p.RegistrationID,now.Add(3*time.Minute))
	if _,err:=s.RegisterNode(ctx,collision); !errors.Is(err,repository.ErrConflict) {
		t.Fatalf("registration ID collision error=%v, want ErrConflict",err)
	}
	if _,err:=s.GetNode(ctx,"edge-002"); !errors.Is(err,repository.ErrNotFound) {
		t.Fatalf("conflicting registration created another node: %v",err)
	}
}

func TestRegistrationIdempotencySurvivesRestartAndListFilters(t *testing.T) {
	ctx:=context.Background()
	s,path:=openTestStore(t)
	now:=time.Date(2026,12,6,4,0,0,0,time.UTC)
	p:=params("edge-durable","123e4567-e89b-42d3-a456-426614174099",now)
	first,err:=s.RegisterNode(ctx,p)
	if err!=nil { t.Fatalf("register: %v",err) }
	if err:=s.Close(); err!=nil { t.Fatalf("close: %v",err) }

	reopened,err:=Open(ctx,path)
	if err!=nil { t.Fatalf("reopen store: %v",err) }
	defer reopened.Close()
	retry:=p; retry.Region="must-not-overwrite"; retry.Now=now.Add(time.Hour)
	second,err:=reopened.RegisterNode(ctx,retry)
	if err!=nil { t.Fatalf("replay after restart: %v",err) }
	if !second.Replayed || second.SessionID!=first.SessionID || second.Node.Region!=first.Node.Region {
		t.Fatalf("idempotency record did not survive restart: first=%+v second=%+v",first,second)
	}

	for i,node:=range []struct{id,region string}{{"edge-002","tw-north"},{"edge-003","tw-central"}} {
		p:=params(node.id,"123e4567-e89b-42d3-a456-42661417400"+string(rune('2'+i)),now.Add(time.Duration(i+1)*time.Minute))
		p.Region=node.region
		if _,err:=reopened.RegisterNode(ctx,p); err!=nil { t.Fatalf("register %s: %v",node.id,err) }
	}
	nodes,total,err:=reopened.ListNodes(ctx,repository.ListNodesParams{Limit:1,Offset:0,Region:"tw-central"})
	if err!=nil { t.Fatalf("list nodes: %v",err) }
	if total!=2 || len(nodes)!=1 || nodes[0].Region!="tw-central" {
		t.Fatalf("unexpected filtered page: total=%d nodes=%+v",total,nodes)
	}
}

func TestMigrationIsSafeToReopen(t *testing.T) {
	ctx:=context.Background()
	s,path:=openTestStore(t)
	if err:=s.Close(); err!=nil { t.Fatal(err) }
	s,err:=Open(ctx,path)
	if err!=nil { t.Fatalf("reopen: %v",err) }
	defer s.Close()
	var version int
	if err:=s.db.QueryRowContext(ctx,"PRAGMA user_version").Scan(&version); err!=nil {
		t.Fatalf("read schema version: %v",err)
	}
	if version!=schemaVersion { t.Fatalf("schema version=%d want %d",version,schemaVersion) }
}


func heartbeatParams(nodeID, sessionID string, sequence int64, status string, now time.Time) repository.HeartbeatParams {
	cpu := 0.32
	connections := int64(120)
	return repository.HeartbeatParams{
		NodeID: nodeID,
		SessionID: sessionID,
		Sequence: sequence,
		AgentVersion: "0.2.0",
		AppliedConfigVersion: 7,
		HealthStatus: status,
		OfflineAfter: 20 * time.Second,
		CPUUtilization: &cpu,
		ActiveConnections: &connections,
		Now: now,
		RecoveryWindow: 10 * time.Second,
		RecoveryHeartbeatGap: 5 * time.Second,
	}
}

func scanParams(now time.Time) repository.ScanLifecycleParams {
	return repository.ScanLifecycleParams{
		Now: now,
		SuspectAfter: 10 * time.Second,
		OfflineAfter: 20 * time.Second,
		RecoveryHeartbeatGap: 5 * time.Second,
		BatchSize: 100,
	}
}

func TestHeartbeatSequenceAndSessionFencing(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	defer s.Close()
	base := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
	registration := params("edge-heartbeat", "123e4567-e89b-42d3-a456-426614174010", base)
	registered, err := s.RegisterNode(ctx, registration)
	if err != nil { t.Fatal(err) }

	firstAt := base.Add(time.Second)
	first, err := s.Heartbeat(ctx, heartbeatParams(registration.NodeID, registered.SessionID, 9, domain.HealthHealthy, firstAt))
	if err != nil { t.Fatalf("accept first heartbeat: %v", err) }
	if first.Node.LastHeartbeatSequence != 9 || first.Node.HealthStatus != domain.HealthHealthy ||
		first.Node.CPUUtilization == nil || *first.Node.CPUUtilization != 0.32 ||
		first.Node.ActiveConnections == nil || *first.Node.ActiveConnections != 120 {
		t.Fatalf("heartbeat fields were not persisted: %+v", first.Node)
	}

	_, err = s.Heartbeat(ctx, heartbeatParams(registration.NodeID, registered.SessionID, 9, domain.HealthHealthy, base.Add(2*time.Second)))
	if !errors.Is(err, repository.ErrStaleHeartbeat) {
		t.Fatalf("duplicate sequence error=%v, want ErrStaleHeartbeat", err)
	}
	afterDuplicate, err := s.GetNode(ctx, registration.NodeID)
	if err != nil { t.Fatal(err) }
	if afterDuplicate.LastHeartbeatAt == nil || !afterDuplicate.LastHeartbeatAt.Equal(firstAt) {
		t.Fatalf("stale heartbeat refreshed last_heartbeat_at: %+v", afterDuplicate)
	}

	nextRegistration := params(registration.NodeID, "123e4567-e89b-42d3-a456-426614174011", base.Add(3*time.Second))
	rotated, err := s.RegisterNode(ctx, nextRegistration)
	if err != nil { t.Fatal(err) }
	if rotated.SessionID == registered.SessionID || rotated.Node.LastHeartbeatSequence != 0 {
		t.Fatalf("registration did not fence old session: %+v", rotated)
	}
	changed, err := s.ScanLifecycle(ctx, scanParams(base.Add(10*time.Second)))
	if err != nil || changed != 0 {
		t.Fatalf("new session was scanned from the node's first-ever registration time: changed=%d err=%v", changed, err)
	}
	_, err = s.Heartbeat(ctx, heartbeatParams(registration.NodeID, registered.SessionID, 10, domain.HealthHealthy, base.Add(4*time.Second)))
	if !errors.Is(err, repository.ErrSessionMismatch) {
		t.Fatalf("old session error=%v, want ErrSessionMismatch", err)
	}
	current, err := s.Heartbeat(ctx, heartbeatParams(registration.NodeID, rotated.SessionID, 1, domain.HealthUnknown, base.Add(5*time.Second)))
	if err != nil { t.Fatalf("accept first heartbeat of new session: %v", err) }
	if current.Node.LastHeartbeatSequence != 1 {
		t.Fatalf("new session sequence did not restart at one: %+v", current.Node)
	}
}

func TestLifecycleTransitionsAndRecoveryWindow(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	defer s.Close()
	base := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
	p := params("edge-lifecycle", "123e4567-e89b-42d3-a456-426614174020", base)
	registered, err := s.RegisterNode(ctx, p)
	if err != nil { t.Fatal(err) }

	changed, err := s.ScanLifecycle(ctx, scanParams(base.Add(11*time.Second)))
	if err != nil || changed != 1 { t.Fatalf("Online to Suspect: changed=%d err=%v", changed, err) }
	node, _ := s.GetNode(ctx, p.NodeID)
	if node.LifecycleState != domain.StateSuspect { t.Fatalf("state=%s want Suspect", node.LifecycleState) }

	_, err = s.Heartbeat(ctx, heartbeatParams(p.NodeID, registered.SessionID, 1, domain.HealthHealthy, base.Add(12*time.Second)))
	if err != nil { t.Fatal(err) }
	node, _ = s.GetNode(ctx, p.NodeID)
	if node.LifecycleState != domain.StateOnline { t.Fatalf("heartbeat did not recover Suspect node: %s", node.LifecycleState) }

	changed, err = s.ScanLifecycle(ctx, scanParams(base.Add(23*time.Second)))
	if err != nil || changed != 1 { t.Fatalf("Online to Suspect after silence: changed=%d err=%v", changed, err) }
	changed, err = s.ScanLifecycle(ctx, scanParams(base.Add(33*time.Second)))
	if err != nil || changed != 1 { t.Fatalf("Suspect to Offline: changed=%d err=%v", changed, err) }
	node, _ = s.GetNode(ctx, p.NodeID)
	if node.LifecycleState != domain.StateOffline { t.Fatalf("state=%s want Offline", node.LifecycleState) }

	steps := []struct {
		seq int64
		after time.Duration
		health string
		state string
		recoveryStarted time.Duration
	}{
		{2, 34*time.Second, domain.HealthHealthy, domain.StateRecovering, 34*time.Second},
		{3, 36*time.Second, domain.HealthUnknown, domain.StateRecovering, 0},
		{4, 38*time.Second, domain.HealthHealthy, domain.StateRecovering, 38*time.Second},
		{5, 42*time.Second, domain.HealthHealthy, domain.StateRecovering, 38*time.Second},
		{6, 47*time.Second, domain.HealthHealthy, domain.StateRecovering, 38*time.Second},
		{7, 48*time.Second, domain.HealthHealthy, domain.StateOnline, 0},
	}
	for _, step := range steps {
		result, err := s.Heartbeat(ctx, heartbeatParams(p.NodeID, registered.SessionID, step.seq, step.health, base.Add(step.after)))
		if err != nil { t.Fatalf("heartbeat sequence %d: %v", step.seq, err) }
		if result.Node.LifecycleState != step.state {
			t.Fatalf("sequence %d state=%s want %s", step.seq, result.Node.LifecycleState, step.state)
		}
		if step.recoveryStarted == 0 && result.Node.RecoveryHealthySince != nil {
			t.Fatalf("sequence %d should clear recovery window: %+v", step.seq, result.Node.RecoveryHealthySince)
		}
		if step.recoveryStarted > 0 && (result.Node.RecoveryHealthySince == nil || !result.Node.RecoveryHealthySince.Equal(base.Add(step.recoveryStarted))) {
			t.Fatalf("sequence %d recovery start=%v want %v", step.seq, result.Node.RecoveryHealthySince, base.Add(step.recoveryStarted))
		}
	}
}

func TestUnhealthyHeartbeatKeepsOfflineNodeOffline(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	defer s.Close()
	base := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
	p := params("edge-unhealthy", "123e4567-e89b-42d3-a456-426614174030", base)
	registered, err := s.RegisterNode(ctx, p)
	if err != nil { t.Fatal(err) }
	if _, err := s.ScanLifecycle(ctx, scanParams(base.Add(21*time.Second))); err != nil { t.Fatal(err) }
	node, err := s.GetNode(ctx, p.NodeID)
	if err != nil { t.Fatal(err) }
	if node.LifecycleState != domain.StateOffline { t.Fatalf("state=%s want Offline", node.LifecycleState) }

	result, err := s.Heartbeat(ctx, heartbeatParams(p.NodeID, registered.SessionID, 1, domain.HealthUnhealthy, base.Add(22*time.Second)))
	if err != nil { t.Fatal(err) }
	if result.Node.LifecycleState != domain.StateOffline || result.Node.RecoveryHealthySince != nil {
		t.Fatalf("unhealthy heartbeat incorrectly started recovery: %+v", result.Node)
	}
}

func TestHeartbeatAndScannerCASRace(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	defer s.Close()
	base := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
	for i := 0; i < 20; i++ {
		nodeID := fmt.Sprintf("edge-race-%02d", i)
		registrationID := fmt.Sprintf("123e4567-e89b-42d3-a456-%012d", i+100)
		p := params(nodeID, registrationID, base)
		registered, err := s.RegisterNode(ctx, p)
		if err != nil { t.Fatal(err) }

		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.Heartbeat(ctx, heartbeatParams(nodeID, registered.SessionID, 1, domain.HealthHealthy, base.Add(11*time.Second)))
			errs <- err
		}()
		go func() {
			defer wg.Done()
			<-start
			_, err := s.ScanLifecycle(ctx, scanParams(base.Add(11*time.Second)))
			errs <- err
		}()
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs { if err != nil { t.Fatalf("race operation failed for %s: %v", nodeID, err) } }
		node, err := s.GetNode(ctx, nodeID)
		if err != nil { t.Fatal(err) }
		if node.LifecycleState != domain.StateOnline || node.LastHeartbeatSequence != 1 {
			t.Fatalf("scanner overwrote fresh heartbeat for %s: %+v", nodeID, node)
		}
	}
}

func TestMigrationUpgradesExistingVersionOneDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "version-one.db")
	db, err := sql.Open("sqlite", path)
	if err != nil { t.Fatal(err) }
	schema, err := migrations.ReadFile("migrations/001_init.sql")
	if err != nil { t.Fatal(err) }
	for _, statement := range strings.Split(string(schema), ";") {
		statement = strings.TrimSpace(statement)
		if statement == "" { continue }
		if _, err := db.ExecContext(ctx, statement); err != nil { t.Fatalf("apply v1 schema: %v", err) }
	}
	if _, err := db.ExecContext(ctx, "PRAGMA user_version=1"); err != nil { t.Fatal(err) }
	if err := db.Close(); err != nil { t.Fatal(err) }

	upgraded, err := Open(ctx, path)
	if err != nil { t.Fatalf("upgrade v1 database: %v", err) }
	defer upgraded.Close()
	var version int
	if err := upgraded.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil { t.Fatal(err) }
	if version != schemaVersion { t.Fatalf("schema version=%d want %d", version, schemaVersion) }
	var healthColumn, cpuColumn, connectionsColumn int
	if err := upgraded.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_table_info('nodes') WHERE name='health_status'").Scan(&healthColumn); err != nil { t.Fatal(err) }
	if err := upgraded.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_table_info('nodes') WHERE name='cpu_utilization'").Scan(&cpuColumn); err != nil { t.Fatal(err) }
	if err := upgraded.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_table_info('nodes') WHERE name='active_connections'").Scan(&connectionsColumn); err != nil { t.Fatal(err) }
	if healthColumn != 1 || cpuColumn != 1 || connectionsColumn != 1 {
		t.Fatalf("migrated columns health=%d cpu=%d active_connections=%d, want all 1", healthColumn, cpuColumn, connectionsColumn)
	}
	var configTables int
	if err := upgraded.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('config_snapshots','config_rollouts','config_rollout_targets','config_applications','config_application_attempts')").Scan(&configTables); err != nil { t.Fatal(err) }
	if configTables != 5 { t.Fatalf("configuration tables=%d want 5", configTables) }
}


func TestSuspectHeartbeatPastOfflineThresholdEntersRecovering(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)
	defer store.Close()
	base := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
	p := params("edge-delayed-scanner", "123e4567-e89b-42d3-a456-426614174055", base)
	registered, err := store.RegisterNode(ctx, p)
	if err != nil { t.Fatal(err) }

	changed, err := store.ScanLifecycle(ctx, scanParams(base.Add(11*time.Second)))
	if err != nil || changed != 1 { t.Fatalf("Online to Suspect: changed=%d err=%v", changed, err) }
	node, err := store.GetNode(ctx, p.NodeID)
	if err != nil { t.Fatal(err) }
	if node.LifecycleState != domain.StateSuspect { t.Fatalf("state=%s want Suspect", node.LifecycleState) }

	// The scanner is deliberately delayed: age exceeds OfflineAfter, but the
	// persisted state is still Suspect when the next valid heartbeat arrives.
	result, err := store.Heartbeat(ctx, heartbeatParams(p.NodeID, registered.SessionID, 1, domain.HealthHealthy, base.Add(21*time.Second)))
	if err != nil { t.Fatal(err) }
	if result.Node.LifecycleState != domain.StateRecovering {
		t.Fatalf("late Suspect heartbeat state=%s want Recovering", result.Node.LifecycleState)
	}
	if result.Node.RecoveryHealthySince == nil || !result.Node.RecoveryHealthySince.Equal(base.Add(21*time.Second)) {
		t.Fatalf("recovery window did not start from late heartbeat: %+v", result.Node.RecoveryHealthySince)
	}
}


func TestLateUnhealthyHeartbeatMovesSuspectNodeOffline(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)
	defer store.Close()
	base := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
	p := params("edge-late-unhealthy", "123e4567-e89b-42d3-a456-426614174056", base)
	registered, err := store.RegisterNode(ctx, p)
	if err != nil { t.Fatal(err) }
	if _, err := store.ScanLifecycle(ctx, scanParams(base.Add(11*time.Second))); err != nil { t.Fatal(err) }

	result, err := store.Heartbeat(ctx, heartbeatParams(p.NodeID, registered.SessionID, 1, domain.HealthUnhealthy, base.Add(21*time.Second)))
	if err != nil { t.Fatal(err) }
	if result.Node.LifecycleState != domain.StateOffline || result.Node.HealthStatus != domain.HealthUnhealthy {
		t.Fatalf("late unhealthy heartbeat state=%s health=%s, want Offline/unhealthy", result.Node.LifecycleState, result.Node.HealthStatus)
	}
	if result.Node.RecoveryHealthySince != nil {
		t.Fatalf("unhealthy late heartbeat must not start recovery window: %+v", result.Node.RecoveryHealthySince)
	}
}
