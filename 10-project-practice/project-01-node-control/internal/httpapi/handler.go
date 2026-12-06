package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/domain"
	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

type Config struct {
	AgentTokens          map[string]string
	AdminToken           string
	HeartbeatInterval    time.Duration
	OfflineAfter          time.Duration
	RecoveryWindow       time.Duration
	RecoveryHeartbeatGap time.Duration
}

type Handler struct {
 repo repository.Repository
 configRepo repository.ConfigRepository
 cfg Config
 mux *http.ServeMux
}

type registerRequest struct {
	NodeID         string `json:"node_id"`
	Region         string `json:"region"`
	ISP            string `json:"isp"`
	AgentVersion   string `json:"agent_version"`
	RegistrationID string `json:"registration_id"`
}

type heartbeatRequest struct {
	SessionID            string        `json:"agent_session_id"`
	Sequence             int64         `json:"sequence"`
	AgentVersion         string        `json:"agent_version"`
	AppliedConfigVersion int64         `json:"applied_config_version"`
	Health               heartbeatHealth `json:"health"`
}

type heartbeatHealth struct {
	Status            string   `json:"status"`
	CPUUtilization    *float64 `json:"cpu_utilization,omitempty"`
	ActiveConnections *int64   `json:"active_connections,omitempty"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorEnvelope struct {
	Error apiError `json:"error"`
}

type listResponse struct {
	Items  []domain.Node `json:"items"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

func New(repo repository.Repository, cfg Config) http.Handler {
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 5 * time.Second
	}
	if cfg.OfflineAfter <= 0 {
		cfg.OfflineAfter = 6 * cfg.HeartbeatInterval
	}
	if cfg.RecoveryWindow <= 0 {
		cfg.RecoveryWindow = 20 * time.Second
	}
	if cfg.RecoveryHeartbeatGap <= 0 {
		cfg.RecoveryHeartbeatGap = 15 * time.Second
	}
	cfg.AgentTokens = cloneTokens(cfg.AgentTokens)
	h := &Handler{repo: repo, configRepo: configRepository(repo), cfg: cfg, mux: http.NewServeMux()}
	h.mux.HandleFunc("GET /healthz", h.health)
	h.mux.HandleFunc("GET /readyz", h.ready)
	h.mux.HandleFunc("POST /api/v1/nodes/register", h.register)
	h.mux.HandleFunc("POST /api/v1/nodes/{node_id}/heartbeat", h.heartbeat)
	h.mux.HandleFunc("GET /api/v1/nodes", h.listNodes)
	h.mux.HandleFunc("GET /api/v1/nodes/{node_id}", h.getNode)
 h.mux.HandleFunc("POST /api/v1/configs", h.createConfig)
 h.mux.HandleFunc("POST /api/v1/configs/{version}/validate", h.validateConfig)
 h.mux.HandleFunc("POST /api/v1/configs/{version}/publish", h.publishConfig)
 h.mux.HandleFunc("POST /api/v1/configs/{version}/rollback", h.rollbackConfig)
 h.mux.HandleFunc("GET /api/v1/configs/{version}/applications", h.listConfigApplications)
 h.mux.HandleFunc("GET /api/v1/rollouts/{rollout_id}", h.getConfigRollout)
 h.mux.HandleFunc("POST /api/v1/rollouts/{rollout_id}/pause", h.pauseConfigRollout)
 h.mux.HandleFunc("GET /api/v1/nodes/{node_id}/config", h.getNodeConfig)
 h.mux.HandleFunc("POST /api/v1/nodes/{node_id}/config-applications", h.applyNodeConfig)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := h.repo.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_ready", "database is not ready")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if !validNodeID(req.NodeID) || strings.TrimSpace(req.Region) == "" || len(req.Region) > 64 ||
		len(req.ISP) > 64 || len(req.AgentVersion) > 64 || !validUUID(req.RegistrationID) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "node or registration fields are invalid")
		return
	}
	expected, ok := h.cfg.AgentTokens[req.NodeID]
	if !ok || !tokenMatches(expected, r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "valid node credentials are required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	result, err := h.repo.RegisterNode(ctx, repository.RegisterNodeParams{
		NodeID: req.NodeID, Region: strings.TrimSpace(req.Region), ISP: strings.TrimSpace(req.ISP),
		AgentVersion: strings.TrimSpace(req.AgentVersion), RegistrationID: strings.ToLower(req.RegistrationID), Now: time.Now().UTC(),
	})
	if err != nil {
		writeRepoError(w, err)
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{
		"node_id": result.Node.ID,
		"agent_session_id": result.SessionID,
		"heartbeat_interval_seconds": int(h.cfg.HeartbeatInterval / time.Second),
	})
}

func (h *Handler) heartbeat(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("node_id")
	if !validNodeID(nodeID) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "node_id is invalid")
		return
	}
	expected, ok := h.cfg.AgentTokens[nodeID]
	if !ok || !tokenMatches(expected, r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "valid node credentials are required")
		return
	}
	var req heartbeatRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if strings.TrimSpace(req.SessionID) == "" || len(req.SessionID) > 128 ||
		req.Sequence <= 0 || len(req.AgentVersion) > 64 || req.AppliedConfigVersion < 0 {
		writeError(w, http.StatusBadRequest, "invalid_argument", "session, sequence, agent_version or applied_config_version is invalid")
		return
	}
	switch req.Health.Status {
	case domain.HealthHealthy, domain.HealthUnhealthy, domain.HealthUnknown:
	default:
		writeError(w, http.StatusBadRequest, "invalid_health_status", "health.status must be healthy, unhealthy or unknown")
		return
	}
	if req.Health.CPUUtilization != nil && (math.IsNaN(*req.Health.CPUUtilization) || math.IsInf(*req.Health.CPUUtilization, 0) || *req.Health.CPUUtilization < 0 || *req.Health.CPUUtilization > 1) {
		writeError(w, http.StatusBadRequest, "invalid_health_metric", "health.cpu_utilization must be between 0 and 1")
		return
	}
	if req.Health.ActiveConnections != nil && *req.Health.ActiveConnections < 0 {
		writeError(w, http.StatusBadRequest, "invalid_health_metric", "health.active_connections must be non-negative")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	result, err := h.repo.Heartbeat(ctx, repository.HeartbeatParams{
		NodeID: nodeID, SessionID: req.SessionID, Sequence: req.Sequence,
		AgentVersion: strings.TrimSpace(req.AgentVersion), AppliedConfigVersion: req.AppliedConfigVersion,
		HealthStatus: req.Health.Status, CPUUtilization: req.Health.CPUUtilization, ActiveConnections: req.Health.ActiveConnections, Now: time.Now().UTC(), OfflineAfter: h.cfg.OfflineAfter,
		RecoveryWindow: h.cfg.RecoveryWindow, RecoveryHeartbeatGap: h.cfg.RecoveryHeartbeatGap,
	})
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"server_time": time.Now().UTC(),
		"lifecycle_state": result.Node.LifecycleState,
		"health_status": result.Node.HealthStatus,
		"desired_config_version": result.Node.DesiredConfigVersion,
		"applied_config_version": result.Node.AppliedConfigVersion,
		"heartbeat_interval_seconds": int(h.cfg.HeartbeatInterval / time.Second),
	})
}

func (h *Handler) getNode(w http.ResponseWriter, r *http.Request) {
	if !adminAuthorized(h.cfg.AdminToken, r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "administrator credentials are required")
		return
	}
	id := r.PathValue("node_id")
	if !validNodeID(id) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "node_id is invalid")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	node, err := h.repo.GetNode(ctx, id)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (h *Handler) listNodes(w http.ResponseWriter, r *http.Request) {
	if !adminAuthorized(h.cfg.AdminToken, r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "administrator credentials are required")
		return
	}
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100 {
			writeError(w, http.StatusBadRequest, "invalid_argument", "limit must be between 1 and 100")
			return
		}
		limit = v
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_argument", "offset must be non-negative")
			return
		}
		offset = v
	}
	state, region := q.Get("state"), q.Get("region")
	if state != "" && state != domain.StateOnline && state != domain.StateSuspect &&
		state != domain.StateOffline && state != domain.StateRecovering {
		writeError(w, http.StatusBadRequest, "invalid_argument", "state is invalid")
		return
	}
	if len(region) > 64 {
		writeError(w, http.StatusBadRequest, "invalid_argument", "region is too long")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	nodes, total, err := h.repo.ListNodes(ctx, repository.ListNodesParams{Limit: limit, Offset: offset, State: state, Region: region})
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listResponse{Items: nodes, Total: total, Limit: limit, Offset: offset})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errors.New("content-type must be application/json")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return err
	}
	return nil
}

func tokenMatches(expected string, r *http.Request) bool {
	provided, ok := bearerToken(r)
	if !ok || expected == "" {
		return false
	}
	a, b := sha256.Sum256([]byte(expected)), sha256.Sum256([]byte(provided))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func bearerToken(r *http.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
		return "", false
	}
	token := header[7:]
	if token == "" || strings.IndexFunc(token, func(c rune) bool {
		return c == ' ' || c == 9 || c == 10 || c == 13
	}) >= 0 {
		return "", false
	}
	return token, true
}

func adminAuthorized(expected string, r *http.Request) bool { return tokenMatches(expected, r) }

func validNodeID(s string) bool {
	if len(s) < 1 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._:-", c)) {
			return false
		}
	}
	return true
}

func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return s[14] == '4' && (s[19] == '8' || s[19] == '9' || s[19] == 'a' || s[19] == 'b' || s[19] == 'A' || s[19] == 'B')
}

func cloneTokens(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func writeRepoError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repository.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "node was not found")
	case errors.Is(err, repository.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "registration_id belongs to another node")
	case errors.Is(err, repository.ErrSessionMismatch):
		writeError(w, http.StatusConflict, "stale_session", "agent session is no longer current")
	case errors.Is(err, repository.ErrStaleHeartbeat):
		writeError(w, http.StatusConflict, "stale_heartbeat", "heartbeat sequence must be greater than the last accepted sequence")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "request could not be completed")
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{Error: apiError{Code: code, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
