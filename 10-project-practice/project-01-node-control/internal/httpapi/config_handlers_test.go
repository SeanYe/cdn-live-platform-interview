
package httpapi

import (
 "bytes"
 "context"
 "encoding/json"
 "net/http"
 "net/http/httptest"
 "path/filepath"
 "strconv"
 "testing"
 "time"
 sqliterepo "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository/sqlite"
 "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

func TestConfigHTTPClosedLoopAndSessionFencing(t *testing.T) {
 ctx:=context.Background()
 store,err:=sqliterepo.Open(ctx,filepath.Join(t.TempDir(),"control.db"));if err!=nil{t.Fatal(err)};defer store.Close()
 nodeToken:="agent-token-012345678901234567890123456789"
 adminToken:="admin-token-012345678901234567890123456789"
 reg,err:=store.RegisterNode(ctx,repository.RegisterNodeParams{NodeID:"edge-http-config",Region:"tw-central",AgentVersion:"0.1.0",RegistrationID:"123e4567-e89b-42d3-a456-426614174000",Now:time.Now().UTC()})
 if err!=nil{t.Fatal(err)}
 h:=New(store,Config{AgentTokens:map[string]string{"edge-http-config":nodeToken},AdminToken:adminToken})

 createBody,_:=json.Marshal(map[string]any{
  "schema_version":"1","description":"HTTP config test",
  "content":map[string]any{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"https://origin.example.com","purge_on_update":true},
 })
 call:=func(method,path string,body []byte,token string,session string)*httptest.ResponseRecorder{
  req:=httptest.NewRequest(method,path,bytes.NewReader(body));req.Header.Set("Content-Type","application/json");req.Header.Set("Authorization","Bearer "+token);if session!=""{req.Header.Set("X-Agent-Session-ID",session)}
  response:=httptest.NewRecorder();h.ServeHTTP(response,req);return response
 }
 created:=call(http.MethodPost,"/api/v1/configs",createBody,adminToken,"")
 if created.Code!=http.StatusCreated{t.Fatalf("create config: status=%d body=%s",created.Code,created.Body.String())}
 var snapshot struct{Version int64 `json:"version"`;Status string `json:"status"`}
 if err:=json.Unmarshal(created.Body.Bytes(),&snapshot);err!=nil{t.Fatal(err)}
 if snapshot.Version<=0||snapshot.Status!="Draft"{t.Fatalf("unexpected draft snapshot: %+v",snapshot)}

 validated:=call(http.MethodPost,"/api/v1/configs/"+itoa64(snapshot.Version)+"/validate",nil,adminToken,"")
 if validated.Code!=http.StatusOK||!bytes.Contains(validated.Body.Bytes(),[]byte("Validated")){t.Fatalf("validate config: %d %s",validated.Code,validated.Body.String())}
 publishBody,_:=json.Marshal(map[string]any{"target_node_ids":[]string{"edge-http-config"},"batch_size":1})
 published:=call(http.MethodPost,"/api/v1/configs/"+itoa64(snapshot.Version)+"/publish",publishBody,adminToken,"")
 if published.Code!=http.StatusCreated{t.Fatalf("publish config: %d %s",published.Code,published.Body.String())}
 var rollout struct{ID string `json:"rollout_id"`;Status string `json:"status"`}
 if err:=json.Unmarshal(published.Body.Bytes(),&rollout);err!=nil{t.Fatal(err)}
 if rollout.ID==""||rollout.Status!="Running"{t.Fatalf("unexpected rollout: %+v",rollout)}

 pulled:=call(http.MethodGet,"/api/v1/nodes/edge-http-config/config",nil,nodeToken,reg.SessionID)
 if pulled.Code!=http.StatusOK{t.Fatalf("pull config: %d %s",pulled.Code,pulled.Body.String())}
 var remote struct{Version int64 `json:"version"`;Checksum string `json:"checksum"`}
 if err:=json.Unmarshal(pulled.Body.Bytes(),&remote);err!=nil{t.Fatal(err)}
 if remote.Version!=snapshot.Version||len(remote.Checksum)!=64{t.Fatalf("bad pulled config: %+v",remote)}

 applyBody,_:=json.Marshal(map[string]any{
  "agent_session_id":reg.SessionID,"attempt_id":"123e4567-e89b-42d3-a456-426614174111",
  "config_version":snapshot.Version,"checksum":remote.Checksum,"status":"Applied",
 })
 applied:=call(http.MethodPost,"/api/v1/nodes/edge-http-config/config-applications",applyBody,nodeToken,"")
 if applied.Code!=http.StatusOK||!bytes.Contains(applied.Body.Bytes(),[]byte("Applied")){t.Fatalf("apply ack: %d %s",applied.Code,applied.Body.String())}
 status:=call(http.MethodGet,"/api/v1/rollouts/"+rollout.ID,nil,adminToken,"")
 if status.Code!=http.StatusOK||!bytes.Contains(status.Body.Bytes(),[]byte("Completed")){t.Fatalf("rollout status: %d %s",status.Code,status.Body.String())}
 apps:=call(http.MethodGet,"/api/v1/configs/"+itoa64(snapshot.Version)+"/applications",nil,adminToken,"")
 if apps.Code!=http.StatusOK||!bytes.Contains(apps.Body.Bytes(),[]byte("edge-http-config")){t.Fatalf("application query: %d %s",apps.Code,apps.Body.String())}

 next,err:=store.RegisterNode(ctx,repository.RegisterNodeParams{NodeID:"edge-http-config",Region:"tw-central",AgentVersion:"0.2.0",RegistrationID:"123e4567-e89b-42d3-a456-426614174001",Now:time.Now().UTC()})
 if err!=nil{t.Fatal(err)}
 stale:=call(http.MethodGet,"/api/v1/nodes/edge-http-config/config",nil,nodeToken,reg.SessionID)
 if stale.Code!=http.StatusConflict||!bytes.Contains(stale.Body.Bytes(),[]byte("stale_session")){t.Fatalf("stale session was accepted: %d %s (new=%s)",stale.Code,stale.Body.String(),next.SessionID)}
}

func itoa64(v int64)string{return strconv.FormatInt(v,10)}
