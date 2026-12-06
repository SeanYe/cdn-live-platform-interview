package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
var _ = errors.Is
var _ = time.Second
