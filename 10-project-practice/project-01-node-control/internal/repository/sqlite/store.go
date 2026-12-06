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

const schemaVersion = 1

//go:embed migrations/001_init.sql
var migrations embed.FS

type Store struct{ db *sql.DB }

func Open(ctx context.Context, path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil { return nil, fmt.Errorf("resolve database path: %w", err) }
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme:"file", Path:abs}).String())
	if err != nil { return nil, fmt.Errorf("open sqlite: %w", err) }
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	s := &Store{db:db}
	fail := func(err error) (*Store,error) { _ = db.Close(); return nil,err }
	if err := db.PingContext(ctx); err != nil { return fail(fmt.Errorf("ping sqlite: %w",err)) }
	for _, pragma := range []string{"PRAGMA busy_timeout=5000","PRAGMA foreign_keys=ON","PRAGMA journal_mode=WAL","PRAGMA synchronous=NORMAL"} {
		if _,err := db.ExecContext(ctx,pragma); err != nil { return fail(fmt.Errorf("apply %s: %w",pragma,err)) }
	}
	if err := s.migrate(ctx); err != nil { return fail(err) }
	return s,nil
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx,"PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w",err)
	}
	if version > schemaVersion { return fmt.Errorf("database schema %d is newer than supported %d",version,schemaVersion) }
	if version == schemaVersion { return nil }
	schema,err := migrations.ReadFile("migrations/001_init.sql")
	if err != nil { return fmt.Errorf("read migration: %w",err) }
	tx,err := s.db.BeginTx(ctx,nil)
	if err != nil { return fmt.Errorf("begin migration: %w",err) }
	defer tx.Rollback()
	for _,statement := range strings.Split(string(schema),";") {
		statement = strings.TrimSpace(statement)
		if statement == "" { continue }
		if _,err := tx.ExecContext(ctx,statement); err != nil {
			return fmt.Errorf("apply migration: %w",err)
		}
	}
	if _,err := tx.ExecContext(ctx,fmt.Sprintf("PRAGMA user_version=%d",schemaVersion)); err != nil {
		return fmt.Errorf("set schema version: %w",err)
	}
	if err := tx.Commit(); err != nil { return fmt.Errorf("commit migration: %w",err) }
	return nil
}

func (s *Store) RegisterNode(ctx context.Context,p repository.RegisterNodeParams) (repository.RegisterNodeResult,error) {
	now := p.Now.UTC()
	if now.IsZero() { now = time.Now().UTC() }
	nowText := stamp(now)
	tx,err := s.db.BeginTx(ctx,nil)
	if err != nil { return repository.RegisterNodeResult{},fmt.Errorf("begin registration: %w",err) }
	defer tx.Rollback()

	var oldNode,oldSession string
	err = tx.QueryRowContext(ctx,"SELECT node_id,session_id FROM registration_requests WHERE registration_id=?",p.RegistrationID).Scan(&oldNode,&oldSession)
	if err == nil {
		if oldNode != p.NodeID { return repository.RegisterNodeResult{},repository.ErrConflict }
		n,err := getNode(ctx,tx,p.NodeID)
		if err != nil { return repository.RegisterNodeResult{},err }
		return repository.RegisterNodeResult{Node:n,SessionID:oldSession,Replayed:true},nil
	}
	if !errors.Is(err,sql.ErrNoRows) { return repository.RegisterNodeResult{},fmt.Errorf("lookup registration: %w",err) }

	session,err := uuid()
	if err != nil { return repository.RegisterNodeResult{},fmt.Errorf("generate session: %w",err) }
	var oldState string
	err = tx.QueryRowContext(ctx,"SELECT lifecycle_state FROM nodes WHERE node_id=?",p.NodeID).Scan(&oldState)
	isNew := errors.Is(err,sql.ErrNoRows)
	if err != nil && !isNew { return repository.RegisterNodeResult{},fmt.Errorf("lookup node: %w",err) }
	if isNew {
		_,err = tx.ExecContext(ctx,
			"INSERT INTO nodes (node_id,region,isp,agent_version,agent_session_id,last_heartbeat_sequence,lifecycle_state,registered_at,updated_at) VALUES (?,?,?,?,?,0,?,?,?)",
			p.NodeID,p.Region,p.ISP,p.AgentVersion,session,domain.StateOnline,nowText,nowText)
	} else {
		_,err = tx.ExecContext(ctx,
			"UPDATE nodes SET region=?,isp=?,agent_version=?,agent_session_id=?,last_heartbeat_sequence=0,last_heartbeat_at=NULL,recovery_healthy_since=NULL,updated_at=? WHERE node_id=?",
			p.Region,p.ISP,p.AgentVersion,session,nowText,p.NodeID)
	}
	if err != nil { return repository.RegisterNodeResult{},fmt.Errorf("save node: %w",err) }
	if _,err := tx.ExecContext(ctx,"INSERT INTO registration_requests (registration_id,node_id,session_id,created_at) VALUES (?,?,?,?)",p.RegistrationID,p.NodeID,session,nowText); err != nil {
		return repository.RegisterNodeResult{},fmt.Errorf("save registration idempotency record: %w",err)
	}
	eventType,reason := "Registered","new_node"
	if !isNew { eventType,reason = "AgentSessionRotated","new_agent_session" }
	fromState,toState := any(nil),domain.StateOnline
	if !isNew { fromState,toState = oldState,oldState } // Session rotation does not prove the node is healthy.
	if _,err := tx.ExecContext(ctx,"INSERT INTO node_events (node_id,event_type,from_state,to_state,observed_at,reason) VALUES (?,?,?,?,?,?)",p.NodeID,eventType,fromState,toState,nowText,reason); err != nil {
		return repository.RegisterNodeResult{},fmt.Errorf("record registration event: %w",err)
	}
	n,err := getNode(ctx,tx,p.NodeID)
	if err != nil { return repository.RegisterNodeResult{},err }
	if err := tx.Commit(); err != nil { return repository.RegisterNodeResult{},fmt.Errorf("commit registration: %w",err) }
	return repository.RegisterNodeResult{Node:n,SessionID:session},nil
}

func (s *Store) GetNode(ctx context.Context,id string) (domain.Node,error) {
	return getNode(ctx,s.db,id)
}

func (s *Store) ListNodes(ctx context.Context,p repository.ListNodesParams) ([]domain.Node,int,error) {
	parts := []string{}
	args := []any{}
	if p.State != "" { parts=append(parts,"lifecycle_state=?"); args=append(args,p.State) }
	if p.Region != "" { parts=append(parts,"region=?"); args=append(args,p.Region) }
	where := ""
	if len(parts)>0 { where=" WHERE "+strings.Join(parts," AND ") }
	var total int
	if err:=s.db.QueryRowContext(ctx,"SELECT COUNT(*) FROM nodes"+where,args...).Scan(&total); err!=nil {
		return nil,0,fmt.Errorf("count nodes: %w",err)
	}
	query := "SELECT node_id,region,isp,agent_version,agent_session_id,last_heartbeat_sequence,lifecycle_state,last_heartbeat_at,registered_at,updated_at,desired_config_version,applied_config_version FROM nodes"+where+" ORDER BY updated_at DESC,node_id ASC LIMIT ? OFFSET ?"
	listArgs := append(append([]any{},args...),p.Limit,p.Offset)
	rows,err:=s.db.QueryContext(ctx,query,listArgs...)
	if err!=nil { return nil,0,fmt.Errorf("list nodes: %w",err) }
	defer rows.Close()
	nodes:=make([]domain.Node,0)
	for rows.Next() {
		n,err:=scanNode(rows)
		if err!=nil { return nil,0,err }
		nodes=append(nodes,n)
	}
	if err:=rows.Err(); err!=nil { return nil,0,fmt.Errorf("iterate nodes: %w",err) }
	return nodes,total,nil
}

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *Store) Close() error { return s.db.Close() }

type rowScanner interface { Scan(...any) error }
type rowQuerier interface { QueryRowContext(context.Context,string,...any)*sql.Row }

func getNode(ctx context.Context,q rowQuerier,id string) (domain.Node,error) {
	row:=q.QueryRowContext(ctx,"SELECT node_id,region,isp,agent_version,agent_session_id,last_heartbeat_sequence,lifecycle_state,last_heartbeat_at,registered_at,updated_at,desired_config_version,applied_config_version FROM nodes WHERE node_id=?",id)
	n,err:=scanNode(row)
	if errors.Is(err,sql.ErrNoRows) { return domain.Node{},repository.ErrNotFound }
	if err!=nil { return domain.Node{},fmt.Errorf("get node %q: %w",id,err) }
	return n,nil
}

func scanNode(row rowScanner) (domain.Node,error) {
	var n domain.Node
	var last sql.NullString
	var registered,updated string
	err:=row.Scan(&n.ID,&n.Region,&n.ISP,&n.AgentVersion,&n.AgentSessionID,&n.LastHeartbeatSequence,&n.LifecycleState,&last,&registered,&updated,&n.DesiredConfigVersion,&n.AppliedConfigVersion)
	if err!=nil { return domain.Node{},err }
	n.RegisteredAt,err=time.Parse(time.RFC3339Nano,registered)
	if err!=nil { return domain.Node{},fmt.Errorf("parse registered_at: %w",err) }
	n.UpdatedAt,err=time.Parse(time.RFC3339Nano,updated)
	if err!=nil { return domain.Node{},fmt.Errorf("parse updated_at: %w",err) }
	if last.Valid {
		t,err:=time.Parse(time.RFC3339Nano,last.String)
		if err!=nil { return domain.Node{},fmt.Errorf("parse last_heartbeat_at: %w",err) }
		n.LastHeartbeatAt=&t
	}
	return n,nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func uuid() (string,error) {
	var b [16]byte
	if _,err:=rand.Read(b[:]); err!=nil { return "",err }
	b[6]=(b[6]&0x0f)|0x40
	b[8]=(b[8]&0x3f)|0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",b[0:4],b[4:6],b[6:8],b[8:10],b[10:16]),nil
}
