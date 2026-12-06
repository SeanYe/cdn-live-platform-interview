package httpapi
import (
 "context"
 "encoding/json"
 "errors"
 "net/http"
 "strconv"
 "strings"
 "time"
 "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)
type createConfigRequest struct {
 SchemaVersion string `json:"schema_version"`
 Content json.RawMessage `json:"content"`
 Description string `json:"description"`
}
type publishConfigRequest struct {
 TargetNodeIDs []string `json:"target_node_ids"`
 BatchSize int `json:"batch_size"`
}
type rollbackConfigRequest struct {
 TargetNodeIDs []string `json:"target_node_ids"`
 BatchSize int `json:"batch_size"`
 Description string `json:"description"`
}
type applyConfigRequest struct {
 SessionID string `json:"agent_session_id"`
 AttemptID string `json:"attempt_id"`
 Version int64 `json:"config_version"`
 Checksum string `json:"checksum"`
 Status string `json:"status"`
 ErrorCode string `json:"error_code"`
 ErrorMessage string `json:"error_message"`
}
func configRepository(repo repository.Repository) repository.ConfigRepository { value,_:=repo.(repository.ConfigRepository);return value }
func(h *Handler)configStore(w http.ResponseWriter)repository.ConfigRepository{if h.configRepo==nil{writeError(w,http.StatusServiceUnavailable,"config_unavailable","configuration repository is unavailable");return nil};return h.configRepo}
func parseConfigVersion(raw string)(int64,bool){v,err:=strconv.ParseInt(raw,10,64);return v,err==nil&&v>0}
func(h *Handler)createConfig(w http.ResponseWriter,r *http.Request){
 if !adminAuthorized(h.cfg.AdminToken,r){writeError(w,http.StatusUnauthorized,"unauthorized","administrator credentials are required");return};store:=h.configStore(w);if store==nil{return}
 var req createConfigRequest;if err:=decodeJSON(w,r,&req);err!=nil{writeError(w,http.StatusBadRequest,"invalid_json",err.Error());return}
 if req.SchemaVersion!="1"||len(req.Content)==0||len(req.Description)>256{writeError(w,http.StatusBadRequest,"invalid_config","schema_version 1, content and a description up to 256 characters are required");return}
 ctx,cancel:=context.WithTimeout(r.Context(),3*time.Second);defer cancel();snap,err:=store.CreateConfigSnapshot(ctx,repository.CreateConfigSnapshotParams{SchemaVersion:req.SchemaVersion,Content:req.Content,Description:strings.TrimSpace(req.Description),CreatedBy:"admin",Now:time.Now().UTC()})
 if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusCreated,snap)
}
func(h *Handler)validateConfig(w http.ResponseWriter,r *http.Request){
 if !adminAuthorized(h.cfg.AdminToken,r){writeError(w,http.StatusUnauthorized,"unauthorized","administrator credentials are required");return};store:=h.configStore(w);if store==nil{return};v,ok:=parseConfigVersion(r.PathValue("version"));if !ok{writeError(w,http.StatusBadRequest,"invalid_argument","version must be a positive integer");return}
 ctx,cancel:=context.WithTimeout(r.Context(),3*time.Second);defer cancel();snap,err:=store.ValidateConfigSnapshot(ctx,v,time.Now().UTC());if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusOK,snap)
}
func(h *Handler)publishConfig(w http.ResponseWriter,r *http.Request){
 if !adminAuthorized(h.cfg.AdminToken,r){writeError(w,http.StatusUnauthorized,"unauthorized","administrator credentials are required");return};store:=h.configStore(w);if store==nil{return};v,ok:=parseConfigVersion(r.PathValue("version"));if !ok{writeError(w,http.StatusBadRequest,"invalid_argument","version must be a positive integer");return}
 var req publishConfigRequest;if err:=decodeJSON(w,r,&req);err!=nil{writeError(w,http.StatusBadRequest,"invalid_json",err.Error());return}
 ctx,cancel:=context.WithTimeout(r.Context(),5*time.Second);defer cancel();rollout,err:=store.PublishConfigSnapshot(ctx,repository.PublishConfigParams{Version:v,TargetNodeIDs:req.TargetNodeIDs,BatchSize:req.BatchSize,Now:time.Now().UTC()});if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusCreated,rollout)
}
func(h *Handler)rollbackConfig(w http.ResponseWriter,r *http.Request){
 if !adminAuthorized(h.cfg.AdminToken,r){writeError(w,http.StatusUnauthorized,"unauthorized","administrator credentials are required");return};store:=h.configStore(w);if store==nil{return};v,ok:=parseConfigVersion(r.PathValue("version"));if !ok{writeError(w,http.StatusBadRequest,"invalid_argument","version must be a positive integer");return}
 var req rollbackConfigRequest;if err:=decodeJSON(w,r,&req);err!=nil{writeError(w,http.StatusBadRequest,"invalid_json",err.Error());return}
 ctx,cancel:=context.WithTimeout(r.Context(),8*time.Second);defer cancel();source,err:=store.GetConfigSnapshot(ctx,v);if err!=nil{writeConfigError(w,err);return};if source.Status!="Published"{writeError(w,http.StatusConflict,"invalid_rollback_source","rollback source must be a published snapshot");return}
 description:=strings.TrimSpace(req.Description);if description==""{description="rollback from config version "+strconv.FormatInt(v,10)}
 next,err:=store.CreateConfigSnapshot(ctx,repository.CreateConfigSnapshotParams{SchemaVersion:source.SchemaVersion,Content:source.Content,Description:description,CreatedBy:"admin",Now:time.Now().UTC()});if err!=nil{writeConfigError(w,err);return}
 next,err=store.ValidateConfigSnapshot(ctx,next.Version,time.Now().UTC());if err!=nil{writeConfigError(w,err);return}
 rollout,err:=store.PublishConfigSnapshot(ctx,repository.PublishConfigParams{Version:next.Version,TargetNodeIDs:req.TargetNodeIDs,BatchSize:req.BatchSize,Now:time.Now().UTC()});if err!=nil{writeConfigError(w,err);return}
 next,err=store.GetConfigSnapshot(ctx,next.Version);if err!=nil{writeConfigError(w,err);return}
 writeJSON(w,http.StatusCreated,map[string]any{"snapshot":next,"rollout":rollout,"rollback_source_version":v})
}
func(h *Handler)listConfigApplications(w http.ResponseWriter,r *http.Request){
 if !adminAuthorized(h.cfg.AdminToken,r){writeError(w,http.StatusUnauthorized,"unauthorized","administrator credentials are required");return};store:=h.configStore(w);if store==nil{return};v,ok:=parseConfigVersion(r.PathValue("version"));if !ok{writeError(w,http.StatusBadRequest,"invalid_argument","version must be a positive integer");return}
 ctx,cancel:=context.WithTimeout(r.Context(),3*time.Second);defer cancel();items,err:=store.ListConfigApplications(ctx,v);if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusOK,map[string]any{"items":items,"total":len(items)})
}
func(h *Handler)getConfigRollout(w http.ResponseWriter,r *http.Request){
 if !adminAuthorized(h.cfg.AdminToken,r){writeError(w,http.StatusUnauthorized,"unauthorized","administrator credentials are required");return};store:=h.configStore(w);if store==nil{return};id:=r.PathValue("rollout_id");if !validUUID(id){writeError(w,http.StatusBadRequest,"invalid_argument","rollout_id must be a UUID");return}
 ctx,cancel:=context.WithTimeout(r.Context(),3*time.Second);defer cancel();out,err:=store.GetConfigRollout(ctx,id);if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusOK,out)
}
func(h *Handler)pauseConfigRollout(w http.ResponseWriter,r *http.Request){
 if !adminAuthorized(h.cfg.AdminToken,r){writeError(w,http.StatusUnauthorized,"unauthorized","administrator credentials are required");return};store:=h.configStore(w);if store==nil{return};id:=r.PathValue("rollout_id");if !validUUID(id){writeError(w,http.StatusBadRequest,"invalid_argument","rollout_id must be a UUID");return}
 ctx,cancel:=context.WithTimeout(r.Context(),3*time.Second);defer cancel();out,err:=store.PauseConfigRollout(ctx,id,time.Now().UTC());if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusOK,out)
}
func(h *Handler)agentNodeAuthorized(w http.ResponseWriter,r *http.Request,id string)bool{expected,ok:=h.cfg.AgentTokens[id];if !ok||!tokenMatches(expected,r){writeError(w,http.StatusUnauthorized,"unauthorized","valid node credentials are required");return false};return true}
func(h *Handler)getNodeConfig(w http.ResponseWriter,r *http.Request){
 id:=r.PathValue("node_id");if !validNodeID(id){writeError(w,http.StatusBadRequest,"invalid_argument","node_id is invalid");return};if !h.agentNodeAuthorized(w,r,id){return};store:=h.configStore(w);if store==nil{return}
 session:=strings.TrimSpace(r.Header.Get("X-Agent-Session-ID"));if session==""||len(session)>128{writeError(w,http.StatusBadRequest,"invalid_argument","X-Agent-Session-ID is required");return}
 ctx,cancel:=context.WithTimeout(r.Context(),3*time.Second);defer cancel();if _,err:=h.repo.GetNode(ctx,id);err!=nil{writeConfigError(w,err);return};snap,err:=store.GetDesiredConfig(ctx,id,session)
 if errors.Is(err,repository.ErrNotFound){w.WriteHeader(http.StatusNoContent);return};if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusOK,map[string]any{"version":snap.Version,"schema_version":snap.SchemaVersion,"checksum":snap.Checksum,"content":snap.Content})
}
func(h *Handler)applyNodeConfig(w http.ResponseWriter,r *http.Request){
 id:=r.PathValue("node_id");if !validNodeID(id){writeError(w,http.StatusBadRequest,"invalid_argument","node_id is invalid");return};if !h.agentNodeAuthorized(w,r,id){return};store:=h.configStore(w);if store==nil{return}
 var req applyConfigRequest;if err:=decodeJSON(w,r,&req);err!=nil{writeError(w,http.StatusBadRequest,"invalid_json",err.Error());return}
 if strings.TrimSpace(req.SessionID)==""||!validUUID(req.AttemptID)||req.Version<=0||(req.Status!="Applied"&&req.Status!="Rejected")||len(req.ErrorCode)>64||len(req.ErrorMessage)>512{writeError(w,http.StatusBadRequest,"invalid_argument","session, attempt_id, version, status or error fields are invalid");return}
 ctx,cancel:=context.WithTimeout(r.Context(),5*time.Second);defer cancel();out,err:=store.ApplyConfig(ctx,repository.ApplyConfigParams{NodeID:id,SessionID:req.SessionID,Version:req.Version,Checksum:req.Checksum,AttemptID:req.AttemptID,Status:req.Status,ErrorCode:req.ErrorCode,ErrorMessage:req.ErrorMessage,Now:time.Now().UTC()})
 if err!=nil{writeConfigError(w,err);return};writeJSON(w,http.StatusOK,out)
}
func writeConfigError(w http.ResponseWriter,err error){switch{
 case errors.Is(err,repository.ErrNotFound):writeError(w,http.StatusNotFound,"not_found","configuration resource was not found")
 case errors.Is(err,repository.ErrSessionMismatch):writeError(w,http.StatusConflict,"stale_session","agent session is no longer current")
 case errors.Is(err,repository.ErrStaleConfig):writeError(w,http.StatusConflict,"stale_config","configuration assignment is no longer current")
 case errors.Is(err,repository.ErrInvalidConfig):writeError(w,http.StatusBadRequest,"invalid_config","configuration schema, checksum or application request is invalid")
 case errors.Is(err,repository.ErrConflict):writeError(w,http.StatusConflict,"conflict","configuration rollout conflicts with the current node or rollout state")
 default:writeError(w,http.StatusInternalServerError,"internal_error","configuration request could not be completed")
}}
