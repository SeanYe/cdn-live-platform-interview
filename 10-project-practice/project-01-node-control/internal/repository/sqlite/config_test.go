
package sqlite

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "testing"
 "time"
 "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

func configTestPayload() json.RawMessage {
 return json.RawMessage([]byte("{\"cache_ttl_seconds\":600,\"max_connections\":50000,\"origin_base_url\":\"https://origin.example.com\",\"purge_on_update\":true}"))
}
func registerConfigNode(t *testing.T,s *Store,nodeID string,idx int,now time.Time) string {
 t.Helper()
 registrationID:=fmt.Sprintf("123e4567-e89b-42d3-a456-%012d",idx)
 result,err:=s.RegisterNode(context.Background(),params(nodeID,registrationID,now))
 if err!=nil{t.Fatalf("register %s: %v",nodeID,err)}
 return result.SessionID
}
func createValidatedConfig(t *testing.T,s *Store,now time.Time) int64 {
 t.Helper()
 snapshot,err:=s.CreateConfigSnapshot(context.Background(),repository.CreateConfigSnapshotParams{
  SchemaVersion:"1",Content:configTestPayload(),Description:"test edge configuration",CreatedBy:"test",Now:now,
 })
 if err!=nil{t.Fatalf("create snapshot: %v",err)}
 validated,err:=s.ValidateConfigSnapshot(context.Background(),snapshot.Version,now.Add(time.Second))
 if err!=nil{t.Fatalf("validate snapshot: %v",err)}
 if validated.Status!="Validated"||validated.Checksum==""{t.Fatalf("snapshot not validated: %+v",validated)}
 return snapshot.Version
}
func applyConfigTest(t *testing.T,s *Store,nodeID,session string,version int64,attemptID,checksum string,status string,now time.Time) repository.ApplyConfigResult {
 t.Helper()
 result,err:=s.ApplyConfig(context.Background(),repository.ApplyConfigParams{
  NodeID:nodeID,SessionID:session,Version:version,Checksum:checksum,AttemptID:attemptID,
  Status:status,ErrorCode:map[bool]string{true:"apply_failed"}[status=="Rejected"],
  ErrorMessage:map[bool]string{true:"agent rejected test config"}[status=="Rejected"],Now:now,
 })
 if err!=nil{t.Fatalf("apply config for %s: %v",nodeID,err)}
 return result
}

func TestConfigSnapshotValidationAndBatchedRollout(t *testing.T) {
 ctx:=context.Background()
 s,_:=openTestStore(t);defer s.Close()
 now:=time.Date(2026,12,6,6,0,0,0,time.UTC)
 sessions:=map[string]string{}
 for i,id:=range []string{"edge-config-1","edge-config-2","edge-config-3"}{sessions[id]=registerConfigNode(t,s,id,200+i,now)}

 version:=createValidatedConfig(t,s,now)
 snap,err:=s.GetConfigSnapshot(ctx,version);if err!=nil{t.Fatal(err)}
 if snap.Checksum!=checksum(snap.Content){t.Fatalf("checksum mismatch: %s",snap.Checksum)}
 rollout,err:=s.PublishConfigSnapshot(ctx,repository.PublishConfigParams{Version:version,TargetNodeIDs:[]string{"edge-config-1","edge-config-2","edge-config-3"},BatchSize:1,Now:now.Add(2*time.Second)})
 if err!=nil{t.Fatalf("publish config: %v",err)}
 if rollout.Status!="Running"||rollout.AssignedCount!=1||len(rollout.Targets)!=3||rollout.Targets[0].Status!="Assigned"||rollout.Targets[1].Status!="Pending"{
  t.Fatalf("unexpected initial rollout state: %+v",rollout)
 }
 desired,err:=s.GetDesiredConfig(ctx,"edge-config-1",sessions["edge-config-1"])
 if err!=nil||desired.Version!=version{t.Fatalf("desired config=%+v err=%v",desired,err)}
 if _,err:=s.GetDesiredConfig(ctx,"edge-config-1","old-session");!errors.Is(err,repository.ErrSessionMismatch){t.Fatalf("stale session error=%v",err)}

 attempt1:="123e4567-e89b-42d3-a456-426614174101"
 first:=applyConfigTest(t,s,"edge-config-1",sessions["edge-config-1"],version,attempt1,snap.Checksum,"Applied",now.Add(3*time.Second))
 if first.Application.Status!="Applied"||first.Replayed{t.Fatalf("unexpected first application: %+v",first)}
 replay:=applyConfigTest(t,s,"edge-config-1",sessions["edge-config-1"],version,attempt1,snap.Checksum,"Applied",now.Add(4*time.Second))
 if !replay.Replayed{t.Fatalf("duplicate attempt was not idempotent: %+v",replay)}
 conflict,err:=s.ApplyConfig(ctx,repository.ApplyConfigParams{NodeID:"edge-config-1",SessionID:sessions["edge-config-1"],Version:version,Checksum:snap.Checksum,AttemptID:attempt1,Status:"Rejected",ErrorCode:"different",Now:now.Add(5*time.Second)})
 if !errors.Is(err,repository.ErrConflict){t.Fatalf("attempt ID payload conflict=%v result=%+v",err,conflict)}

 secondRollout,err:=s.GetConfigRollout(ctx,rollout.ID);if err!=nil{t.Fatal(err)}
 if secondRollout.Targets[1].Status!="Assigned"{t.Fatalf("second batch was not assigned: %+v",secondRollout.Targets)}
 for i,id:=range []string{"edge-config-2","edge-config-3"}{
  desired,err:=s.GetDesiredConfig(ctx,id,sessions[id]);if err!=nil||desired.Version!=version{t.Fatalf("%s desired=%+v err=%v",id,desired,err)}
  attempt:=fmt.Sprintf("123e4567-e89b-42d3-a456-%012d",411+i)
  applyConfigTest(t,s,id,sessions[id],version,attempt,snap.Checksum,"Applied",now.Add(time.Duration(6+i)*time.Second))
  secondRollout,err=s.GetConfigRollout(ctx,rollout.ID);if err!=nil{t.Fatal(err)}
 }
 if secondRollout.Status!="Completed"||secondRollout.AppliedCount!=3||secondRollout.AssignedCount!=0{
  t.Fatalf("rollout did not complete after all batches: %+v",secondRollout)
 }
 nodes,_,err:=s.ListNodes(ctx,repository.ListNodesParams{Limit:10})
 if err!=nil{t.Fatal(err)}
 for _,node:=range nodes{if node.DesiredConfigVersion!=version||node.AppliedConfigVersion!=version{t.Fatalf("node config versions not reconciled: %+v",node)}}
}

func TestRejectedRolloutReleasesUnappliedTargetsForNewRollbackVersion(t *testing.T) {
 ctx:=context.Background()
 s,_:=openTestStore(t);defer s.Close()
 now:=time.Date(2026,12,6,7,0,0,0,time.UTC)
 a:=registerConfigNode(t,s,"edge-reject-1",301,now)
 b:=registerConfigNode(t,s,"edge-reject-2",302,now)
 v1:=createValidatedConfig(t,s,now)
 snap,_:=s.GetConfigSnapshot(ctx,v1)
 rollout,err:=s.PublishConfigSnapshot(ctx,repository.PublishConfigParams{Version:v1,TargetNodeIDs:[]string{"edge-reject-1","edge-reject-2"},BatchSize:2,Now:now.Add(time.Second)})
 if err!=nil{t.Fatal(err)}
 rejected,err:=s.ApplyConfig(ctx,repository.ApplyConfigParams{
  NodeID:"edge-reject-1",SessionID:a,Version:v1,Checksum:snap.Checksum,AttemptID:"123e4567-e89b-42d3-a456-426614174201",
  Status:"Rejected",ErrorCode:"schema_error",ErrorMessage:"agent validation failed",Now:now.Add(2*time.Second),
 })
 if err!=nil||rejected.Application.Status!="Rejected"{t.Fatalf("rejected application=%+v err=%v",rejected,err)}
 replay,err:=s.ApplyConfig(ctx,repository.ApplyConfigParams{NodeID:"edge-reject-1",SessionID:a,Version:v1,Checksum:snap.Checksum,AttemptID:"123e4567-e89b-42d3-a456-426614174201",Status:"Rejected",ErrorCode:"schema_error",ErrorMessage:"agent validation failed",Now:now.Add(3*time.Second)})
 if err!=nil||!replay.Replayed{t.Fatalf("rejected attempt replay was not idempotent: result=%+v err=%v",replay,err)}
 failed,err:=s.GetConfigRollout(ctx,rollout.ID);if err!=nil{t.Fatal(err)}
 if failed.Status!="Failed"||failed.RejectedCount!=1{t.Fatalf("rollout not failed: %+v",failed)}
 for _,id:=range []string{"edge-reject-1","edge-reject-2"}{
  n,err:=s.GetNode(ctx,id);if err!=nil{t.Fatal(err)}
  if n.DesiredConfigVersion!=n.AppliedConfigVersion{t.Fatalf("failed rollout left target stuck on rejected desired version: %+v",n)}
 }
 source,err:=s.GetConfigSnapshot(ctx,v1);if err!=nil{t.Fatal(err)}
 rollback,err:=s.CreateConfigSnapshot(ctx,repository.CreateConfigSnapshotParams{SchemaVersion:source.SchemaVersion,Content:source.Content,Description:"rollback to previous content",CreatedBy:"test",Now:now.Add(3*time.Second)})
 if err!=nil{t.Fatal(err)}
 if _,err=s.ValidateConfigSnapshot(ctx,rollback.Version,now.Add(4*time.Second));err!=nil{t.Fatal(err)}
 newRollout,err:=s.PublishConfigSnapshot(ctx,repository.PublishConfigParams{Version:rollback.Version,TargetNodeIDs:[]string{"edge-reject-1","edge-reject-2"},BatchSize:2,Now:now.Add(5*time.Second)})
 if err!=nil{t.Fatalf("publish rollback as new version: %v",err)}
 if newRollout.ConfigVersion<=v1||newRollout.Status!="Running"{t.Fatalf("rollback did not allocate a higher version: %+v",newRollout)}
 desired,err:=s.GetDesiredConfig(ctx,"edge-reject-1",a)
 if err!=nil||desired.Version!=rollback.Version{t.Fatalf("rollback desired=%+v err=%v",desired,err)}
 _=b
}

func TestConfigSchemaValidationAndRolloutPause(t *testing.T) {
 ctx:=context.Background()
 s,_:=openTestStore(t);defer s.Close()
 now:=time.Date(2026,12,6,8,0,0,0,time.UTC)
 session1:=registerConfigNode(t,s,"edge-pause-1",401,now)
 session2:=registerConfigNode(t,s,"edge-pause-2",402,now)
 bad,err:=s.CreateConfigSnapshot(ctx,repository.CreateConfigSnapshotParams{SchemaVersion:"1",Content:json.RawMessage([]byte("{\"cache_ttl_seconds\":0,\"max_connections\":5,\"origin_base_url\":\"http://origin.example.com\"}")),CreatedBy:"test",Now:now})
 if err!=nil{t.Fatal(err)}
 if _,err=s.ValidateConfigSnapshot(ctx,bad.Version,now.Add(time.Second));!errors.Is(err,repository.ErrInvalidConfig){t.Fatalf("invalid schema validation error=%v",err)}
 version:=createValidatedConfig(t,s,now.Add(2*time.Second))
 rollout,err:=s.PublishConfigSnapshot(ctx,repository.PublishConfigParams{Version:version,TargetNodeIDs:[]string{"edge-pause-1","edge-pause-2"},BatchSize:1,Now:now.Add(3*time.Second)})
 if err!=nil{t.Fatal(err)}
 paused,err:=s.PauseConfigRollout(ctx,rollout.ID,now.Add(4*time.Second));if err!=nil{t.Fatal(err)}
 if paused.Status!="Paused"{t.Fatalf("rollout status=%s",paused.Status)}
 snap,_:=s.GetConfigSnapshot(ctx,version)
 applyConfigTest(t,s,"edge-pause-1",session1,version,"123e4567-e89b-42d3-a456-426614174301",snap.Checksum,"Applied",now.Add(5*time.Second))
 paused,err=s.GetConfigRollout(ctx,rollout.ID);if err!=nil{t.Fatal(err)}
 if paused.Status!="Paused"||paused.Targets[1].Status!="Pending"{t.Fatalf("paused rollout advanced the next batch: %+v",paused)}
 n,_:=s.GetNode(ctx,"edge-pause-2");if n.DesiredConfigVersion!=0{t.Fatalf("paused pending target got config assigned: %+v session=%s",n,session2)}
}
