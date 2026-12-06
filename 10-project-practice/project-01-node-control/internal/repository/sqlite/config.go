
package sqlite
import (
 "bytes"
 "context"
 "crypto/sha256"
 "database/sql"
 "encoding/hex"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "net/url"
 "strings"
 "time"
 "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
 "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)
type edgeConfigV1 struct {
 CacheTTLSeconds *int `json:"cache_ttl_seconds"`
 MaxConnections *int `json:"max_connections"`
 OriginBaseURL string `json:"origin_base_url"`
 PurgeOnUpdate bool `json:"purge_on_update"`
}
func (s *Store) CreateConfigSnapshot(ctx context.Context,p repository.CreateConfigSnapshotParams)(domain.ConfigSnapshot,error){
 if p.SchemaVersion!="1"||len(p.Content)==0||len(p.Content)>256<<10||len(p.Description)>256||strings.TrimSpace(p.CreatedBy)==""{return domain.ConfigSnapshot{},repository.ErrInvalidConfig}
 canonical,err:=canonicalJSON(p.Content);if err!=nil{return domain.ConfigSnapshot{},repository.ErrInvalidConfig}
 now:=p.Now.UTC();if now.IsZero(){now=time.Now().UTC()}
 result,err:=s.db.ExecContext(ctx,"INSERT INTO config_snapshots (schema_version,content,checksum,description,status,created_at,created_by) VALUES (?,?,?,?,'Draft',?,?)",p.SchemaVersion,string(canonical),checksum(canonical),strings.TrimSpace(p.Description),stamp(now),strings.TrimSpace(p.CreatedBy))
 if err!=nil{return domain.ConfigSnapshot{},fmt.Errorf("create config snapshot: %w",err)}
 version,err:=result.LastInsertId();if err!=nil{return domain.ConfigSnapshot{},fmt.Errorf("read config version: %w",err)}
 return getConfigSnapshot(ctx,s.db,version)
}
func(s *Store)GetConfigSnapshot(ctx context.Context,version int64)(domain.ConfigSnapshot,error){return getConfigSnapshot(ctx,s.db,version)}
func(s *Store)ValidateConfigSnapshot(ctx context.Context,version int64,now time.Time)(domain.ConfigSnapshot,error){
 snap,err:=getConfigSnapshot(ctx,s.db,version);if err!=nil{return domain.ConfigSnapshot{},err}
 if snap.SchemaVersion!="1"||validateEdgeConfig(snap.Content)!=nil||checksum(snap.Content)!=snap.Checksum{return domain.ConfigSnapshot{},repository.ErrInvalidConfig}
 if snap.Status=="Draft"{if now.IsZero(){now=time.Now().UTC()};_,err=s.db.ExecContext(ctx,"UPDATE config_snapshots SET status='Validated',validated_at=? WHERE version=? AND status='Draft'",stamp(now),version);if err!=nil{return domain.ConfigSnapshot{},fmt.Errorf("mark config validated: %w",err)}}
 return getConfigSnapshot(ctx,s.db,version)
}
func(s *Store)PublishConfigSnapshot(ctx context.Context,p repository.PublishConfigParams)(domain.ConfigRollout,error){
 if p.Version<=0||len(p.TargetNodeIDs)==0||len(p.TargetNodeIDs)>1000||p.BatchSize<1||p.BatchSize>len(p.TargetNodeIDs){return domain.ConfigRollout{},repository.ErrInvalidConfig}
 seen:=map[string]struct{}{};for _,id:=range p.TargetNodeIDs{if strings.TrimSpace(id)==""||len(id)>128{return domain.ConfigRollout{},repository.ErrInvalidConfig};if _,ok:=seen[id];ok{return domain.ConfigRollout{},repository.ErrInvalidConfig};seen[id]=struct{}{}}
 now:=p.Now.UTC();if now.IsZero(){now=time.Now().UTC()}
 tx,err:=s.db.BeginTx(ctx,nil);if err!=nil{return domain.ConfigRollout{},fmt.Errorf("begin config rollout: %w",err)};defer tx.Rollback()
 var snapshotStatus string;err=tx.QueryRowContext(ctx,"SELECT status FROM config_snapshots WHERE version=?",p.Version).Scan(&snapshotStatus)
 if errors.Is(err,sql.ErrNoRows){return domain.ConfigRollout{},repository.ErrNotFound};if err!=nil{return domain.ConfigRollout{},fmt.Errorf("read config snapshot status: %w",err)}
 if snapshotStatus!="Validated"&&snapshotStatus!="Published"{return domain.ConfigRollout{},repository.ErrInvalidConfig}
 for _,nodeID:=range p.TargetNodeIDs{var state string;var desired,applied int64;err=tx.QueryRowContext(ctx,"SELECT lifecycle_state,desired_config_version,applied_config_version FROM nodes WHERE node_id=?",nodeID).Scan(&state,&desired,&applied)
  if errors.Is(err,sql.ErrNoRows){return domain.ConfigRollout{},repository.ErrNotFound};if err!=nil{return domain.ConfigRollout{},fmt.Errorf("validate rollout node: %w",err)}
  if state!=domain.StateOnline||desired>applied||p.Version<=desired||p.Version<=applied{return domain.ConfigRollout{},repository.ErrConflict}
 }
 rolloutID,err:=uuid();if err!=nil{return domain.ConfigRollout{},fmt.Errorf("generate rollout ID: %w",err)}
 if _,err=tx.ExecContext(ctx,"UPDATE config_snapshots SET status='Published',published_at=COALESCE(published_at,?) WHERE version=?",stamp(now),p.Version);err!=nil{return domain.ConfigRollout{},fmt.Errorf("publish config snapshot: %w",err)}
 if _,err=tx.ExecContext(ctx,"INSERT INTO config_rollouts (rollout_id,config_version,status,batch_size,target_count,created_at,started_at) VALUES (?,?,'Running',?,?,?,?)",rolloutID,p.Version,p.BatchSize,len(p.TargetNodeIDs),stamp(now),stamp(now));err!=nil{return domain.ConfigRollout{},fmt.Errorf("create config rollout: %w",err)}
 for i,nodeID:=range p.TargetNodeIDs{status:="Pending";var assigned any;if i<p.BatchSize{status="Assigned";assigned=stamp(now);if _,err=tx.ExecContext(ctx,"UPDATE nodes SET desired_config_version=?,updated_at=? WHERE node_id=?",p.Version,stamp(now),nodeID);err!=nil{return domain.ConfigRollout{},fmt.Errorf("assign config to node: %w",err)}}
  if _,err=tx.ExecContext(ctx,"INSERT INTO config_rollout_targets (rollout_id,node_id,ordinal,status,assigned_at) VALUES (?,?,?,?,?)",rolloutID,nodeID,i,status,assigned);err!=nil{return domain.ConfigRollout{},fmt.Errorf("save rollout target: %w",err)}
 }
 if err=tx.Commit();err!=nil{return domain.ConfigRollout{},fmt.Errorf("commit config rollout: %w",err)}
 return s.GetConfigRollout(ctx,rolloutID)
}
func(s *Store)GetDesiredConfig(ctx context.Context,nodeID,sessionID string)(domain.ConfigSnapshot,error){
 var current string;var desired int64;err:=s.db.QueryRowContext(ctx,"SELECT agent_session_id,desired_config_version FROM nodes WHERE node_id=?",nodeID).Scan(&current,&desired)
 if errors.Is(err,sql.ErrNoRows){return domain.ConfigSnapshot{},repository.ErrNotFound};if err!=nil{return domain.ConfigSnapshot{},fmt.Errorf("read node desired config: %w",err)}
 if current!=sessionID{return domain.ConfigSnapshot{},repository.ErrSessionMismatch};if desired<=0{return domain.ConfigSnapshot{},repository.ErrNotFound}
 snap,err:=getConfigSnapshot(ctx,s.db,desired);if err!=nil{return domain.ConfigSnapshot{},err};if snap.Status!="Published"{return domain.ConfigSnapshot{},repository.ErrStaleConfig};return snap,nil
}
func(s *Store)ApplyConfig(ctx context.Context,p repository.ApplyConfigParams)(repository.ApplyConfigResult,error){
 if !validUUID(p.AttemptID)||p.Version<=0||len(p.Checksum)!=64||(p.Status!="Applied"&&p.Status!="Rejected")||len(p.ErrorCode)>64||len(p.ErrorMessage)>512{return repository.ApplyConfigResult{},repository.ErrInvalidConfig}
 now:=p.Now.UTC();if now.IsZero(){now=time.Now().UTC()}
 tx,err:=s.db.BeginTx(ctx,nil);if err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("begin config application: %w",err)};defer tx.Rollback()
 var session string;var desired int64;err=tx.QueryRowContext(ctx,"SELECT agent_session_id,desired_config_version FROM nodes WHERE node_id=?",p.NodeID).Scan(&session,&desired)
 if errors.Is(err,sql.ErrNoRows){return repository.ApplyConfigResult{},repository.ErrNotFound};if err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("read config application node: %w",err)}
 if session!=p.SessionID{return repository.ApplyConfigResult{},repository.ErrSessionMismatch}
 var expected string;err=tx.QueryRowContext(ctx,"SELECT checksum FROM config_snapshots WHERE version=? AND status='Published'",p.Version).Scan(&expected)
 if errors.Is(err,sql.ErrNoRows){return repository.ApplyConfigResult{},repository.ErrNotFound};if err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("read published checksum: %w",err)};if expected!=p.Checksum{return repository.ApplyConfigResult{},repository.ErrInvalidConfig}
 code,message:=strings.TrimSpace(p.ErrorCode),strings.TrimSpace(p.ErrorMessage)
 var oldNode,oldStatus,oldChecksum,oldCode,oldMessage string;var oldVersion int64
 err=tx.QueryRowContext(ctx,"SELECT node_id,config_version,status,checksum,error_code,error_message FROM config_application_attempts WHERE attempt_id=?",p.AttemptID).Scan(&oldNode,&oldVersion,&oldStatus,&oldChecksum,&oldCode,&oldMessage)
 if err==nil{if oldNode!=p.NodeID||oldVersion!=p.Version||oldStatus!=p.Status||oldChecksum!=p.Checksum||oldCode!=code||oldMessage!=message{return repository.ApplyConfigResult{},repository.ErrConflict}
  app,e:=getConfigApplication(ctx,tx,p.NodeID,p.Version);if e!=nil{return repository.ApplyConfigResult{},e};if e=tx.Commit();e!=nil{return repository.ApplyConfigResult{},e};return repository.ApplyConfigResult{Application:app,Replayed:true},nil
 };if !errors.Is(err,sql.ErrNoRows){return repository.ApplyConfigResult{},fmt.Errorf("lookup config attempt: %w",err)}
 if desired!=p.Version{return repository.ApplyConfigResult{},repository.ErrStaleConfig}
 var rolloutID,rolloutStatus string;err=tx.QueryRowContext(ctx,"SELECT r.rollout_id,r.status FROM config_rollout_targets t JOIN config_rollouts r ON r.rollout_id=t.rollout_id WHERE t.node_id=? AND r.config_version=? AND t.status='Assigned' AND r.status IN ('Running','Paused') ORDER BY r.created_at DESC LIMIT 1",p.NodeID,p.Version).Scan(&rolloutID,&rolloutStatus)
 if errors.Is(err,sql.ErrNoRows){return repository.ApplyConfigResult{},repository.ErrStaleConfig};if err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("find active rollout target: %w",err)}
 if p.Status=="Applied"&&(code!=""||message!=""){return repository.ApplyConfigResult{},repository.ErrInvalidConfig};if p.Status=="Rejected"&&code==""{return repository.ApplyConfigResult{},repository.ErrInvalidConfig}
 if _,err=tx.ExecContext(ctx,"INSERT INTO config_application_attempts (attempt_id,node_id,config_version,status,checksum,started_at,finished_at,error_code,error_message) VALUES (?,?,?,?,?,?,?,?,?)",p.AttemptID,p.NodeID,p.Version,p.Status,p.Checksum,stamp(now),stamp(now),code,message);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("save config attempt: %w",err)}
 var appliedAt any;if p.Status=="Applied"{appliedAt=stamp(now)}
 if _,err=tx.ExecContext(ctx,"INSERT INTO config_applications (node_id,config_version,status,checksum,applied_at,error_code,error_message,updated_at) VALUES (?,?,?,?,?,?,?,?) ON CONFLICT(node_id,config_version) DO UPDATE SET status=excluded.status,checksum=excluded.checksum,applied_at=excluded.applied_at,error_code=excluded.error_code,error_message=excluded.error_message,updated_at=excluded.updated_at",p.NodeID,p.Version,p.Status,p.Checksum,appliedAt,code,message,stamp(now));err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("update config application summary: %w",err)}
 if p.Status=="Rejected"{
  if _,err=tx.ExecContext(ctx,"UPDATE config_rollout_targets SET status='Rejected',error_code=? WHERE rollout_id=? AND node_id=? AND status='Assigned'",code,rolloutID,p.NodeID);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("reject rollout target: %w",err)}
  if _,err=tx.ExecContext(ctx,"UPDATE nodes SET desired_config_version=applied_config_version,updated_at=? WHERE desired_config_version=? AND applied_config_version<? AND node_id IN (SELECT node_id FROM config_rollout_targets WHERE rollout_id=?)",stamp(now),p.Version,p.Version,rolloutID);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("clear failed rollout assignments: %w",err)}
  if _,err=tx.ExecContext(ctx,"UPDATE config_rollouts SET status='Failed',finished_at=? WHERE rollout_id=? AND status IN ('Running','Paused')",stamp(now),rolloutID);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("fail config rollout: %w",err)}
 }else{
  if _,err=tx.ExecContext(ctx,"UPDATE nodes SET applied_config_version=MAX(applied_config_version,?),updated_at=? WHERE node_id=?",p.Version,stamp(now),p.NodeID);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("advance applied config: %w",err)}
  if _,err=tx.ExecContext(ctx,"UPDATE config_rollout_targets SET status='Applied',applied_at=? WHERE rollout_id=? AND node_id=? AND status='Assigned'",stamp(now),rolloutID,p.NodeID);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("mark target applied: %w",err)}
  if rolloutStatus=="Running"{var inflight int;if err=tx.QueryRowContext(ctx,"SELECT COUNT(*) FROM config_rollout_targets WHERE rollout_id=? AND status='Assigned'",rolloutID).Scan(&inflight);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("count assigned targets: %w",err)}
   if inflight==0{var batch int;if err=tx.QueryRowContext(ctx,"SELECT batch_size FROM config_rollouts WHERE rollout_id=?",rolloutID).Scan(&batch);err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("read batch size: %w",err)}
    rows,e:=tx.QueryContext(ctx,"SELECT node_id FROM config_rollout_targets WHERE rollout_id=? AND status='Pending' ORDER BY ordinal LIMIT ?",rolloutID,batch);if e!=nil{return repository.ApplyConfigResult{},fmt.Errorf("select next batch: %w",e)}
    next:=[]string{};for rows.Next(){var id string;if e=rows.Scan(&id);e!=nil{_ = rows.Close();return repository.ApplyConfigResult{},e};next=append(next,id)}
    if e=rows.Err();e!=nil{_ = rows.Close();return repository.ApplyConfigResult{},e};if e=rows.Close();e!=nil{return repository.ApplyConfigResult{},e}
    for _,id:=range next{if _,e=tx.ExecContext(ctx,"UPDATE config_rollout_targets SET status='Assigned',assigned_at=? WHERE rollout_id=? AND node_id=? AND status='Pending'",stamp(now),rolloutID,id);e!=nil{return repository.ApplyConfigResult{},e};if _,e=tx.ExecContext(ctx,"UPDATE nodes SET desired_config_version=?,updated_at=? WHERE node_id=?",p.Version,stamp(now),id);e!=nil{return repository.ApplyConfigResult{},e}}
    if len(next)==0{if _,e=tx.ExecContext(ctx,"UPDATE config_rollouts SET status='Completed',finished_at=? WHERE rollout_id=? AND status='Running'",stamp(now),rolloutID);e!=nil{return repository.ApplyConfigResult{},e}}
   }
  }
 }
 app,err:=getConfigApplication(ctx,tx,p.NodeID,p.Version);if err!=nil{return repository.ApplyConfigResult{},err};if err=tx.Commit();err!=nil{return repository.ApplyConfigResult{},fmt.Errorf("commit config application: %w",err)}
 return repository.ApplyConfigResult{Application:app},nil
}
func(s *Store)GetConfigRollout(ctx context.Context,id string)(domain.ConfigRollout,error){
 var out domain.ConfigRollout;var created,started string;var finished sql.NullString
 err:=s.db.QueryRowContext(ctx,"SELECT rollout_id,config_version,status,batch_size,target_count,created_at,started_at,finished_at FROM config_rollouts WHERE rollout_id=?",id).Scan(&out.ID,&out.ConfigVersion,&out.Status,&out.BatchSize,&out.TargetCount,&created,&started,&finished)
 if errors.Is(err,sql.ErrNoRows){return out,repository.ErrNotFound};if err!=nil{return out,fmt.Errorf("get rollout: %w",err)}
 out.CreatedAt,err=time.Parse(time.RFC3339Nano,created);if err!=nil{return out,err};out.StartedAt,err=time.Parse(time.RFC3339Nano,started);if err!=nil{return out,err}
 if finished.Valid{v,e:=time.Parse(time.RFC3339Nano,finished.String);if e!=nil{return out,e};out.FinishedAt=&v}
 if err=s.db.QueryRowContext(ctx,"SELECT SUM(CASE WHEN status='Assigned' THEN 1 ELSE 0 END),SUM(CASE WHEN status='Applied' THEN 1 ELSE 0 END),SUM(CASE WHEN status='Rejected' THEN 1 ELSE 0 END) FROM config_rollout_targets WHERE rollout_id=?",id).Scan(&out.AssignedCount,&out.AppliedCount,&out.RejectedCount);err!=nil{return out,fmt.Errorf("count rollout targets: %w",err)}
 rows,err:=s.db.QueryContext(ctx,"SELECT node_id,ordinal,status,assigned_at,applied_at,error_code FROM config_rollout_targets WHERE rollout_id=? ORDER BY ordinal",id);if err!=nil{return out,err};defer rows.Close()
 out.Targets=make([]domain.RolloutTarget,0,out.TargetCount)
 for rows.Next(){var t domain.RolloutTarget;var a,b sql.NullString;if err=rows.Scan(&t.NodeID,&t.Ordinal,&t.Status,&a,&b,&t.ErrorCode);err!=nil{return out,err}
  if a.Valid{v,e:=time.Parse(time.RFC3339Nano,a.String);if e!=nil{return out,e};t.AssignedAt=&v};if b.Valid{v,e:=time.Parse(time.RFC3339Nano,b.String);if e!=nil{return out,e};t.AppliedAt=&v};out.Targets=append(out.Targets,t)
 };if err=rows.Err();err!=nil{return out,err};return out,nil
}
func(s *Store)PauseConfigRollout(ctx context.Context,id string,now time.Time)(domain.ConfigRollout,error){
 if now.IsZero(){now=time.Now().UTC()};result,err:=s.db.ExecContext(ctx,"UPDATE config_rollouts SET status='Paused' WHERE rollout_id=? AND status='Running'",id);if err!=nil{return domain.ConfigRollout{},err}
 affected,err:=result.RowsAffected();if err!=nil{return domain.ConfigRollout{},err};if affected==0{current,e:=s.GetConfigRollout(ctx,id);if e!=nil{return domain.ConfigRollout{},e};if current.Status!="Paused"{return domain.ConfigRollout{},repository.ErrConflict};return current,nil};return s.GetConfigRollout(ctx,id)
}
func(s *Store)ListConfigApplications(ctx context.Context,version int64)([]domain.ConfigApplication,error){
 rows,err:=s.db.QueryContext(ctx,"SELECT node_id,config_version,status,checksum,applied_at,error_code,error_message,updated_at FROM config_applications WHERE config_version=? ORDER BY node_id",version);if err!=nil{return nil,fmt.Errorf("list applications: %w",err)};defer rows.Close()
 out:=[]domain.ConfigApplication{};for rows.Next(){var a domain.ConfigApplication;var applied sql.NullString;var updated string;if err=rows.Scan(&a.NodeID,&a.ConfigVersion,&a.Status,&a.Checksum,&applied,&a.ErrorCode,&a.ErrorMessage,&updated);err!=nil{return nil,err}
  if applied.Valid{v,e:=time.Parse(time.RFC3339Nano,applied.String);if e!=nil{return nil,e};a.AppliedAt=&v};a.UpdatedAt,err=time.Parse(time.RFC3339Nano,updated);if err!=nil{return nil,err};out=append(out,a)
 };if err=rows.Err();err!=nil{return nil,err};return out,nil
}
type configRowQuerier interface{QueryRowContext(context.Context,string,...any)*sql.Row}
func getConfigSnapshot(ctx context.Context,q configRowQuerier,version int64)(domain.ConfigSnapshot,error){
 var o domain.ConfigSnapshot;var created,content string;var validated,published sql.NullString
 err:=q.QueryRowContext(ctx,"SELECT version,schema_version,content,checksum,description,status,created_at,created_by,validated_at,published_at FROM config_snapshots WHERE version=?",version).Scan(&o.Version,&o.SchemaVersion,&content,&o.Checksum,&o.Description,&o.Status,&created,&o.CreatedBy,&validated,&published)
 if errors.Is(err,sql.ErrNoRows){return o,repository.ErrNotFound};if err!=nil{return o,fmt.Errorf("get snapshot: %w",err)}
 o.Content=json.RawMessage([]byte(content));o.CreatedAt,err=time.Parse(time.RFC3339Nano,created);if err!=nil{return o,err};if validated.Valid{v,e:=time.Parse(time.RFC3339Nano,validated.String);if e!=nil{return o,e};o.ValidatedAt=&v};if published.Valid{v,e:=time.Parse(time.RFC3339Nano,published.String);if e!=nil{return o,e};o.PublishedAt=&v};return o,nil
}
func getConfigApplication(ctx context.Context,q configRowQuerier,nodeID string,version int64)(domain.ConfigApplication,error){
 var o domain.ConfigApplication;var applied sql.NullString;var updated string
 err:=q.QueryRowContext(ctx,"SELECT node_id,config_version,status,checksum,applied_at,error_code,error_message,updated_at FROM config_applications WHERE node_id=? AND config_version=?",nodeID,version).Scan(&o.NodeID,&o.ConfigVersion,&o.Status,&o.Checksum,&applied,&o.ErrorCode,&o.ErrorMessage,&updated);if err!=nil{return o,fmt.Errorf("get application: %w",err)}
 if applied.Valid{v,e:=time.Parse(time.RFC3339Nano,applied.String);if e!=nil{return o,e};o.AppliedAt=&v};o.UpdatedAt,err=time.Parse(time.RFC3339Nano,updated);if err!=nil{return o,err};return o,nil
}
func canonicalJSON(raw []byte)([]byte,error){
 d:=json.NewDecoder(bytes.NewReader(raw));d.UseNumber();var v any;if err:=d.Decode(&v);err!=nil{return nil,err};var extra any;if err:=d.Decode(&extra);!errors.Is(err,io.EOF){return nil,errors.New("multiple JSON values")};if _,ok:=v.(map[string]any);!ok{return nil,errors.New("configuration must be a JSON object")};return json.Marshal(v)
}
func validateEdgeConfig(raw []byte)error{
 d:=json.NewDecoder(bytes.NewReader(raw));d.DisallowUnknownFields();var c edgeConfigV1;if err:=d.Decode(&c);err!=nil{return err};var extra any;if err:=d.Decode(&extra);!errors.Is(err,io.EOF){return errors.New("multiple JSON values")}
 if c.CacheTTLSeconds==nil||*c.CacheTTLSeconds<1||*c.CacheTTLSeconds>86400||c.MaxConnections==nil||*c.MaxConnections<1||*c.MaxConnections>1000000{return errors.New("cache_ttl_seconds and max_connections are outside the supported range")}
 u,err:=url.Parse(c.OriginBaseURL);if err!=nil||u.Scheme!="https"||u.Host==""||u.User!=nil||u.Fragment!=""{return errors.New("origin_base_url must be an absolute HTTPS URL without credentials or fragment")};return nil
}
func checksum(v []byte)string{sum:=sha256.Sum256(v);return hex.EncodeToString(sum[:])}
func validUUID(v string)bool{if len(v)!=36{return false};for i,c:=range v{switch i{case 8,13,18,23:if c!='-'{return false};default:if !(c>='0'&&c<='9'||c>='a'&&c<='f'||c>='A'&&c<='F'){return false}}};return v[14]=='4'&&(v[19]=='8'||v[19]=='9'||v[19]=='a'||v[19]=='b'||v[19]=='A'||v[19]=='B')}
