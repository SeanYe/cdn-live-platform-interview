package sqlite

import (
	"context"
	"errors"
	"path/filepath"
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
