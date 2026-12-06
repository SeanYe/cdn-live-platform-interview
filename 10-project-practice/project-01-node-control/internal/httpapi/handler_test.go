package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

type memoryRepository struct {
	nodes map[string]domain.Node
	registrations map[string]string
	nextSession int
}
func newMemoryRepository() *memoryRepository {
	return &memoryRepository{nodes:map[string]domain.Node{},registrations:map[string]string{}}
}
func (m *memoryRepository) RegisterNode(_ context.Context,p repository.RegisterNodeParams) (repository.RegisterNodeResult,error) {
	if session,ok:=m.registrations[p.RegistrationID]; ok {
		if old:=m.nodes[p.NodeID]; old.ID=="" { return repository.RegisterNodeResult{},repository.ErrConflict }
		return repository.RegisterNodeResult{Node:m.nodes[p.NodeID],SessionID:session,Replayed:true},nil
	}
	if old,ok:=m.nodes[p.NodeID]; ok {
		old.Region=p.Region; old.ISP=p.ISP; old.AgentVersion=p.AgentVersion
		m.nextSession++; old.AgentSessionID="session-"+itoa(m.nextSession); old.LastHeartbeatSequence=0; old.LastHeartbeatAt=nil
		old.UpdatedAt=p.Now; m.nodes[p.NodeID]=old
	} else {
		m.nextSession++
		n:=domain.Node{ID:p.NodeID,Region:p.Region,ISP:p.ISP,AgentVersion:p.AgentVersion,
			AgentSessionID:"session-"+itoa(m.nextSession),LifecycleState:domain.StateOnline,
			RegisteredAt:p.Now,UpdatedAt:p.Now}
		m.nodes[p.NodeID]=n
	}
	session:=m.nodes[p.NodeID].AgentSessionID
	m.registrations[p.RegistrationID]=session
	return repository.RegisterNodeResult{Node:m.nodes[p.NodeID],SessionID:session},nil
}
func (m *memoryRepository) GetNode(_ context.Context,id string) (domain.Node,error) {
	n,ok:=m.nodes[id]; if !ok { return domain.Node{},repository.ErrNotFound }; return n,nil
}
func (m *memoryRepository) ListNodes(_ context.Context,p repository.ListNodesParams) ([]domain.Node,int,error) {
	all:=make([]domain.Node,0)
	for _,n:=range m.nodes {
		if p.State!="" && n.LifecycleState!=p.State { continue }
		if p.Region!="" && n.Region!=p.Region { continue }
		all=append(all,n)
	}
	start:=p.Offset; if start>len(all) { start=len(all) }
	end:=start+p.Limit; if end>len(all) { end=len(all) }
	return all[start:end],len(all),nil
}
func (m *memoryRepository) Heartbeat(_ context.Context, p repository.HeartbeatParams) (repository.HeartbeatResult, error) {
	n, ok := m.nodes[p.NodeID]
	if !ok { return repository.HeartbeatResult{}, repository.ErrNotFound }
	if n.AgentSessionID != p.SessionID { return repository.HeartbeatResult{}, repository.ErrSessionMismatch }
	if p.Sequence <= n.LastHeartbeatSequence { return repository.HeartbeatResult{}, repository.ErrStaleHeartbeat }
	now := p.Now
	n.LastHeartbeatSequence = p.Sequence
	n.LastHeartbeatAt = &now
	n.HealthStatus = p.HealthStatus
	if p.CPUUtilization != nil { value := *p.CPUUtilization; n.CPUUtilization = &value }
	if p.ActiveConnections != nil { value := *p.ActiveConnections; n.ActiveConnections = &value }
	if p.AgentVersion != "" { n.AgentVersion = p.AgentVersion }
	if p.AppliedConfigVersion > n.AppliedConfigVersion { n.AppliedConfigVersion = p.AppliedConfigVersion }
	if n.LifecycleState == domain.StateSuspect {
		age := time.Duration(0)
		if n.LastHeartbeatAt != nil && !now.Before(*n.LastHeartbeatAt) {
			age = now.Sub(*n.LastHeartbeatAt)
		} else if n.LastHeartbeatAt == nil {
			age = p.OfflineAfter
		}
		if p.OfflineAfter > 0 && age >= p.OfflineAfter {
			if p.HealthStatus == domain.HealthUnhealthy {
				n.LifecycleState = domain.StateOffline
			} else {
				n.LifecycleState = domain.StateRecovering
				if p.HealthStatus == domain.HealthHealthy { n.RecoveryHealthySince = &now }
			}
		} else {
			n.LifecycleState = domain.StateOnline
		}
	}
	if n.LifecycleState == domain.StateOffline && p.HealthStatus != domain.HealthUnhealthy {
		n.LifecycleState = domain.StateRecovering
		if p.HealthStatus == domain.HealthHealthy { n.RecoveryHealthySince = &now }
	}
	if n.LifecycleState == domain.StateRecovering {
		switch p.HealthStatus {
		case domain.HealthUnhealthy:
			n.LifecycleState = domain.StateOffline
			n.RecoveryHealthySince = nil
		case domain.HealthUnknown:
			n.RecoveryHealthySince = nil
		case domain.HealthHealthy:
			if n.RecoveryHealthySince == nil { n.RecoveryHealthySince = &now }
			if now.Sub(*n.RecoveryHealthySince) >= p.RecoveryWindow {
				n.LifecycleState = domain.StateOnline
				n.RecoveryHealthySince = nil
			}
		}
	}
	n.UpdatedAt = now
	m.nodes[p.NodeID] = n
	return repository.HeartbeatResult{Node:n}, nil
}
func (m *memoryRepository) ScanLifecycle(context.Context, repository.ScanLifecycleParams) (int, error) {
	return 0, nil
}
func (m *memoryRepository) Ping(context.Context) error { return nil }
func (m *memoryRepository) Close() error { return nil }

func itoa(i int) string {
	if i==0 { return "0" }
	var b [20]byte; n:=len(b)
	for i>0 { n--; b[n]=byte('0'+i%10); i/=10 }
	return string(b[n:])
}

func TestRegistrationAndAdminAuthentication(t *testing.T) {
	repo:=newMemoryRepository()
	agentToken:="agent-token-012345678901234567890123456789"
	adminToken:="admin-token-012345678901234567890123456789"
	h:=New(repo,Config{AgentTokens:map[string]string{"edge-001":agentToken},AdminToken:adminToken})
	body:=`{"node_id":"edge-001","region":"tw-central","isp":"example","agent_version":"0.1.0","registration_id":"123e4567-e89b-42d3-a456-426614174000"}`

	request:=httptest.NewRequest(http.MethodPost,"/api/v1/nodes/register",strings.NewReader(body))
	request.Header.Set("Content-Type","application/json")
	request.Header.Set("Authorization","Bearer "+agentToken)
	response:=httptest.NewRecorder(); h.ServeHTTP(response,request)
	if response.Code!=http.StatusCreated { t.Fatalf("register status=%d body=%s",response.Code,response.Body.String()) }
	var first map[string]any
	if err:=json.Unmarshal(response.Body.Bytes(),&first); err!=nil { t.Fatal(err) }
	session,ok:=first["agent_session_id"].(string)
	if !ok || session=="" { t.Fatalf("missing session ID in response: %v",first) }

	retry:=httptest.NewRequest(http.MethodPost,"/api/v1/nodes/register",strings.NewReader(body))
	retry.Header.Set("Content-Type","application/json")
	retry.Header.Set("Authorization","Bearer "+agentToken)
	retryResponse:=httptest.NewRecorder(); h.ServeHTTP(retryResponse,retry)
	if retryResponse.Code!=http.StatusOK { t.Fatalf("retry status=%d body=%s",retryResponse.Code,retryResponse.Body.String()) }

	unauthorized:=httptest.NewRequest(http.MethodGet,"/api/v1/nodes",nil)
	unauthorized.Header.Set("Authorization","Bearer "+agentToken)
	unauthorizedResponse:=httptest.NewRecorder(); h.ServeHTTP(unauthorizedResponse,unauthorized)
	if unauthorizedResponse.Code!=http.StatusUnauthorized { t.Fatalf("agent token must not access admin API: %d",unauthorizedResponse.Code) }

	admin:=httptest.NewRequest(http.MethodGet,"/api/v1/nodes?region=tw-central",nil)
	admin.Header.Set("Authorization","Bearer "+adminToken)
	adminResponse:=httptest.NewRecorder(); h.ServeHTTP(adminResponse,admin)
	if adminResponse.Code!=http.StatusOK { t.Fatalf("admin list status=%d body=%s",adminResponse.Code,adminResponse.Body.String()) }
}

func TestRegisterRejectsUnknownFieldsAndBadUUID(t *testing.T) {
	token:="agent-token-012345678901234567890123456789"
	h:=New(newMemoryRepository(),Config{AgentTokens:map[string]string{"edge-001":token}})
	cases:=[]string{
		`{"node_id":"edge-001","region":"r","registration_id":"123e4567-e89b-42d3-a456-426614174000","unexpected":true}`,
		`{"node_id":"edge-001","region":"r","registration_id":"not-a-uuid"}`,
	}
	for _,body:=range cases {
		r:=httptest.NewRequest(http.MethodPost,"/api/v1/nodes/register",strings.NewReader(body))
		r.Header.Set("Content-Type","application/json"); r.Header.Set("Authorization","Bearer "+token)
		w:=httptest.NewRecorder(); h.ServeHTTP(w,r)
		if w.Code!=http.StatusBadRequest { t.Fatalf("body %s returned %d, want 400",body,w.Code) }
	}
}

func TestHealthAndReadiness(t *testing.T) {
	h:=New(newMemoryRepository(),Config{})
	for path,want:=range map[string]int{"/healthz":http.StatusOK,"/readyz":http.StatusOK} {
		r:=httptest.NewRequest(http.MethodGet,path,nil); w:=httptest.NewRecorder()
		h.ServeHTTP(w,r); if w.Code!=want { t.Fatalf("%s status=%d",path,w.Code) }
	}
}

var _ repository.Repository = (*memoryRepository)(nil)


func TestHeartbeatEndpointRejectsStaleSequenceAndSession(t *testing.T) {
	repo := newMemoryRepository()
	token := "agent-token-012345678901234567890123456789"
	handler := New(repo, Config{
		AgentTokens: map[string]string{"edge-001": token},
		RecoveryWindow: 10 * time.Second,
		RecoveryHeartbeatGap: 5 * time.Second,
	})
	registerBody := "{\"node_id\":\"edge-001\",\"region\":\"tw-central\",\"registration_id\":\"123e4567-e89b-42d3-a456-426614174000\"}"
	register := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/register", strings.NewReader(registerBody))
	register.Header.Set("Content-Type", "application/json")
	register.Header.Set("Authorization", "Bearer "+token)
	registerResponse := httptest.NewRecorder()
	handler.ServeHTTP(registerResponse, register)
	if registerResponse.Code != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", registerResponse.Code, registerResponse.Body.String())
	}
	var registered map[string]any
	if err := json.Unmarshal(registerResponse.Body.Bytes(), &registered); err != nil { t.Fatal(err) }
	session, _ := registered["agent_session_id"].(string)

	send := func(session string, sequence int64) *httptest.ResponseRecorder {
		body := "{\"agent_session_id\":\"" + session + "\",\"sequence\":" + strconv.FormatInt(sequence, 10) + ",\"agent_version\":\"0.2.0\",\"applied_config_version\":7,\"health\":{\"status\":\"healthy\",\"cpu_utilization\":0.32,\"active_connections\":120}}"
		r := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/edge-001/heartbeat", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	first := send(session, 1)
	if first.Code != http.StatusOK { t.Fatalf("first heartbeat status=%d body=%s", first.Code, first.Body.String()) }
	stale := send(session, 1)
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "stale_heartbeat") {
		t.Fatalf("duplicate heartbeat response=%d %s", stale.Code, stale.Body.String())
	}
	wrongSession := send("older-session", 2)
	if wrongSession.Code != http.StatusConflict || !strings.Contains(wrongSession.Body.String(), "stale_session") {
		t.Fatalf("old session response=%d %s", wrongSession.Code, wrongSession.Body.String())
	}
	node := repo.nodes["edge-001"]
	if node.LastHeartbeatSequence != 1 || node.AppliedConfigVersion != 7 ||
		node.CPUUtilization == nil || *node.CPUUtilization != 0.32 ||
		node.ActiveConnections == nil || *node.ActiveConnections != 120 {
		t.Fatalf("heartbeat metrics were not persisted or stale heartbeat modified node: %+v", node)
	}
}

func TestHeartbeatRejectsInvalidHealthStatus(t *testing.T) {
	repo := newMemoryRepository()
	token := "agent-token-012345678901234567890123456789"
	node := domain.Node{ID:"edge-001",AgentSessionID:"current-session",LifecycleState:domain.StateOnline}
	repo.nodes[node.ID] = node
	h := New(repo, Config{AgentTokens:map[string]string{node.ID:token}})
	body := "{\"agent_session_id\":\"current-session\",\"sequence\":1,\"health\":{\"status\":\"green\"}}"
	r := httptest.NewRequest(http.MethodPost,"/api/v1/nodes/edge-001/heartbeat",strings.NewReader(body))
	r.Header.Set("Content-Type","application/json")
	r.Header.Set("Authorization","Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w,r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(),"invalid_health_status") {
		t.Fatalf("invalid health response=%d body=%s",w.Code,w.Body.String())
	}
}


func TestHeartbeatRejectsOutOfRangeMetrics(t *testing.T) {
	repo := newMemoryRepository()
	token := "agent-token-012345678901234567890123456789"
	repo.nodes["edge-001"] = domain.Node{ID:"edge-001",AgentSessionID:"current-session",LifecycleState:domain.StateOnline}
	h := New(repo, Config{AgentTokens:map[string]string{"edge-001":token}})
	cases := []string{
		"{\"agent_session_id\":\"current-session\",\"sequence\":1,\"health\":{\"status\":\"healthy\",\"cpu_utilization\":1.1}}",
		"{\"agent_session_id\":\"current-session\",\"sequence\":1,\"health\":{\"status\":\"healthy\",\"active_connections\":-1}}",
	}
	for _, body := range cases {
		r := httptest.NewRequest(http.MethodPost,"/api/v1/nodes/edge-001/heartbeat",strings.NewReader(body))
		r.Header.Set("Content-Type","application/json")
		r.Header.Set("Authorization","Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w,r)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(),"invalid_health_metric") {
			t.Fatalf("invalid metric response=%d body=%s",w.Code,w.Body.String())
		}
	}
}
