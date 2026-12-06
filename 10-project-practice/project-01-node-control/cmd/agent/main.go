package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"path/filepath"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var nodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

type agentConfig struct {
	ControlURL      string
	NodeID          string
	Region          string
	ISP             string
	AgentVersion    string
	Token           string
	HeartbeatPeriod time.Duration
	HealthStatus    string
	CPUUtilization *float64
	ActiveConnections *int64
	ConfigPath string
	InjectConfigApplyFailure bool
}

type registerResponse struct {
	NodeID          string `json:"node_id"`
	SessionID       string `json:"agent_session_id"`
	HeartbeatPeriod int    `json:"heartbeat_interval_seconds"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type heartbeatResponse struct {
	LifecycleState string `json:"lifecycle_state"`
	HealthStatus string `json:"health_status"`
	DesiredConfigVersion int64 `json:"desired_config_version"`
	AppliedConfigVersion int64 `json:"applied_config_version"`
}

func main() {
	if err := run(); err != nil {
		slog.Error("agent stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := &http.Client{Timeout: 3 * time.Second}
	localConfig, err := loadAppliedConfig(cfg.ConfigPath)
	if err != nil { return fmt.Errorf("load local configuration: %w", err) }

	registrationID, err := newUUID()
	if err != nil {
		return fmt.Errorf("generate registration ID: %w", err)
	}
	var registered registerResponse
	registerBody := map[string]string{
		"node_id": cfg.NodeID,
		"region": cfg.Region,
		"isp": cfg.ISP,
		"agent_version": cfg.AgentVersion,
		"registration_id": registrationID,
	}
	if err := postJSON(ctx, client, cfg, "/api/v1/nodes/register", registerBody, &registered); err != nil {
		return fmt.Errorf("register node: %w", err)
	}
	if registered.SessionID == "" {
		return errors.New("registration response did not contain agent_session_id")
	}
	if registered.HeartbeatPeriod > 0 {
		cfg.HeartbeatPeriod = time.Duration(registered.HeartbeatPeriod) * time.Second
	}
	slog.Info("agent registered",
		"node_id", cfg.NodeID,
		"region", cfg.Region,
		"agent_version", cfg.AgentVersion,
		"heartbeat_interval", cfg.HeartbeatPeriod,
	)

	var sequence int64 = 1
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		var response heartbeatResponse
		attemptedSequence := sequence
		health := map[string]any{"status": cfg.HealthStatus}
		if cfg.CPUUtilization != nil { health["cpu_utilization"] = *cfg.CPUUtilization }
		if cfg.ActiveConnections != nil { health["active_connections"] = *cfg.ActiveConnections }
		request := map[string]any{
			"agent_session_id": registered.SessionID,
			"sequence": attemptedSequence,
			"agent_version": cfg.AgentVersion,
			"applied_config_version": localConfig.Version,
			"health": health,
		}
		err := postJSON(ctx, client, cfg, "/api/v1/nodes/"+url.PathEscape(cfg.NodeID)+"/heartbeat", request, &response)
		switch {
		case err == nil:
			slog.Info("heartbeat accepted",
				"node_id", cfg.NodeID,
				"sequence", attemptedSequence,
				"lifecycle_state", response.LifecycleState,
				"health_status", response.HealthStatus,
			)
			if response.DesiredConfigVersion > 0 {
				if syncErr := syncDesiredConfig(ctx, client, cfg, registered.SessionID, response.DesiredConfigVersion, &localConfig); syncErr != nil {
					slog.Warn("configuration sync failed", "node_id", cfg.NodeID, "desired_config_version", response.DesiredConfigVersion, "error", syncErr)
				}
			}
			sequence++
		default:
			var remoteErr *remoteAPIError
			if errors.As(err, &remoteErr) {
				if remoteErr.Code == "stale_session" {
					return fmt.Errorf("agent session was replaced; stop this process and register a new agent: %w", err)
				}
				if remoteErr.Code == "stale_heartbeat" {
					// The previous request may have committed but its response was lost.
					// Advance once after the server confirms the sequence is already used.
					sequence++
				}
			}
			slog.Warn("heartbeat failed; will retry", "node_id", cfg.NodeID, "sequence", attemptedSequence, "error", err)
		}

		timer := time.NewTimer(cfg.HeartbeatPeriod)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func loadConfig() (agentConfig, error) {
	cfg := agentConfig{
		ControlURL: strings.TrimRight(envOrDefault("CONTROL_URL", "http://127.0.0.1:8080"), "/"),
		NodeID: strings.TrimSpace(os.Getenv("NODE_ID")),
		Region: strings.TrimSpace(os.Getenv("NODE_REGION")),
		ISP: strings.TrimSpace(os.Getenv("NODE_ISP")),
		AgentVersion: envOrDefault("AGENT_VERSION", "0.1.0"),
		Token: strings.TrimSpace(os.Getenv("AGENT_TOKEN")),
		ConfigPath: strings.TrimSpace(os.Getenv("AGENT_CONFIG_PATH")),
		HeartbeatPeriod: 5 * time.Second,
		HealthStatus: envOrDefault("AGENT_HEALTH_STATUS", "healthy"),
	}
	if raw := strings.TrimSpace(os.Getenv("AGENT_FAULT_CONFIG_WRITE")); raw != "" {
		if raw != "0" && raw != "1" {
			return agentConfig{}, errors.New("AGENT_FAULT_CONFIG_WRITE must be 0 or 1")
		}
		cfg.InjectConfigApplyFailure = raw == "1"
	}
	if !nodeIDPattern.MatchString(cfg.NodeID) {
		return agentConfig{}, errors.New("NODE_ID is required and must contain only letters, digits, dot, underscore, colon or hyphen")
	}
	if cfg.ConfigPath == "" { cfg.ConfigPath = filepath.Join("data", "agent-config-"+cfg.NodeID+".json") }
	if cfg.Region == "" || len(cfg.Region) > 64 || len(cfg.ISP) > 64 || len(cfg.AgentVersion) > 64 {
		return agentConfig{}, errors.New("NODE_REGION is required; NODE_ISP and AGENT_VERSION must be at most 64 characters")
	}
	if len(cfg.Token) < 32 {
		return agentConfig{}, errors.New("AGENT_TOKEN must contain at least 32 characters")
	}
	switch cfg.HealthStatus {
	case "healthy", "unhealthy", "unknown":
	default:
		return agentConfig{}, errors.New("AGENT_HEALTH_STATUS must be healthy, unhealthy or unknown")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENT_CPU_UTILIZATION")); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 1 {
			return agentConfig{}, errors.New("AGENT_CPU_UTILIZATION must be between 0 and 1")
		}
		cfg.CPUUtilization = &value
	}
	if raw := strings.TrimSpace(os.Getenv("AGENT_ACTIVE_CONNECTIONS")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 {
			return agentConfig{}, errors.New("AGENT_ACTIVE_CONNECTIONS must be a non-negative integer")
		}
		cfg.ActiveConnections = &value
	}
	if raw := strings.TrimSpace(os.Getenv("HEARTBEAT_INTERVAL")); raw != "" {
		period, err := time.ParseDuration(raw)
		if err != nil {
			return agentConfig{}, fmt.Errorf("parse HEARTBEAT_INTERVAL: %w", err)
		}
		if period < time.Second || period > time.Minute {
			return agentConfig{}, errors.New("HEARTBEAT_INTERVAL must be between 1s and 1m")
		}
		cfg.HeartbeatPeriod = period
	}
	if err := validateControlURL(cfg.ControlURL); err != nil {
		return agentConfig{}, err
	}
	return cfg, nil
}

func validateControlURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("CONTROL_URL must be an http or https URL without embedded credentials")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	isLoopback := strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	if u.Scheme == "http" && !isLoopback {
		return errors.New("non-loopback CONTROL_URL requires https")
	}
	return nil
}

func postJSON(ctx context.Context, client *http.Client, cfg agentConfig, path string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.ControlURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer res.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var detail apiError
		_ = json.Unmarshal(responseBody, &struct {
			Error *apiError `json:"error"`
		}{Error: &detail})
		return &remoteAPIError{StatusCode: res.StatusCode, Code: detail.Code, Message: detail.Message}
	}
	if output == nil || len(responseBody) == 0 {
		return nil
	}
	if err := json.Unmarshal(responseBody, output); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

type remoteAPIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *remoteAPIError) Error() string {
	return fmt.Sprintf("control API returned HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
}

func newUUID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	hexValue := hex.EncodeToString(value[:])
	return hexValue[:8] + "-" + hexValue[8:12] + "-" + hexValue[12:16] + "-" + hexValue[16:20] + "-" + hexValue[20:], nil
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}


type configSnapshotResponse struct {
	Version int64 `json:"version"`
	SchemaVersion string `json:"schema_version"`
	Checksum string `json:"checksum"`
	Content json.RawMessage `json:"content"`
}
type localConfigState struct {
	Version int64 `json:"version"`
	Checksum string `json:"checksum"`
	Content json.RawMessage `json:"content"`
}

type agentConfigV1 struct {
	CacheTTLSeconds *int `json:"cache_ttl_seconds"`
	MaxConnections *int `json:"max_connections"`
	OriginBaseURL string `json:"origin_base_url"`
	PurgeOnUpdate bool `json:"purge_on_update"`
}

func loadAppliedConfig(path string) (localConfigState, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) { return localConfigState{}, nil }
	if err != nil { return localConfigState{}, err }
	var state localConfigState
	if err := json.Unmarshal(raw, &state); err != nil { return localConfigState{}, fmt.Errorf("decode local config state: %w", err) }
	if state.Version <= 0 || len(state.Content) == 0 || !validConfigChecksum(state.Content, state.Checksum) {
		return localConfigState{}, errors.New("local config state has an invalid version or checksum")
	}
	return state, nil
}

func syncDesiredConfig(ctx context.Context, client *http.Client, cfg agentConfig, sessionID string, desiredVersion int64, current *localConfigState) error {
	if desiredVersion <= 0 { return nil }
	var snapshot configSnapshotResponse
	hasConfig, err := getConfigJSON(ctx, client, cfg, sessionID,
		"/api/v1/nodes/"+url.PathEscape(cfg.NodeID)+"/config", &snapshot)
	if err != nil { return err }
	if !hasConfig { return nil }
	if snapshot.Version != desiredVersion || snapshot.SchemaVersion != "1" {
		return errors.New("control plane returned an unexpected config version or schema")
	}

	status, errorCode, errorMessage := "Applied", "", ""
	if !validConfigChecksum(snapshot.Content, snapshot.Checksum) {
		status, errorCode, errorMessage = "Rejected", "checksum_mismatch", "downloaded configuration checksum did not match"
	} else if err := validateAgentConfig(snapshot.Content); err != nil {
		status, errorCode, errorMessage = "Rejected", "schema_validation_failed", err.Error()
	} else if current.Version > snapshot.Version {
		return fmt.Errorf("refuse config downgrade from version %d to %d", current.Version, snapshot.Version)
	} else if current.Version == snapshot.Version && current.Checksum != snapshot.Checksum {
		status, errorCode, errorMessage = "Rejected", "version_checksum_conflict", "same version was already applied with a different checksum"
	} else if current.Version < snapshot.Version {
		next := localConfigState{Version: snapshot.Version, Checksum: snapshot.Checksum, Content: append(json.RawMessage(nil), snapshot.Content...)}
		var applyErr error
		if cfg.InjectConfigApplyFailure {
			applyErr = errors.New("injected local config write failure")
		} else {
			applyErr = writeLocalConfigAtomically(cfg.ConfigPath, next)
		}
		if applyErr != nil {
			status, errorCode, errorMessage = "Rejected", "local_apply_failed", applyErr.Error()
		} else {
			*current = next
		}
	}

	attemptID := configAttemptID(cfg.NodeID, snapshot.Version, snapshot.Checksum)
	report := map[string]any{
		"agent_session_id": sessionID,
		"attempt_id": attemptID,
		"config_version": snapshot.Version,
		"checksum": snapshot.Checksum,
		"status": status,
	}
	if status == "Rejected" {
		if len(errorMessage) > 512 { errorMessage = errorMessage[:512] }
		report["error_code"] = errorCode
		report["error_message"] = errorMessage
	}
	if err := postJSON(ctx, client, cfg,
		"/api/v1/nodes/"+url.PathEscape(cfg.NodeID)+"/config-applications", report, nil); err != nil {
		return fmt.Errorf("report config application: %w", err)
	}
	if status == "Rejected" { return fmt.Errorf("configuration rejected (%s): %s", errorCode, errorMessage) }
	slog.Info("configuration applied", "node_id", cfg.NodeID, "config_version", snapshot.Version, "checksum", snapshot.Checksum)
	return nil
}

func getConfigJSON(ctx context.Context, client *http.Client, cfg agentConfig, sessionID, path string, output any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.ControlURL+path, nil)
	if err != nil { return false, fmt.Errorf("create config request: %w", err) }
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("X-Agent-Session-ID", sessionID)
	res, err := client.Do(req)
	if err != nil { return false, fmt.Errorf("fetch config: %w", err) }
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil { return false, fmt.Errorf("read config response: %w", err) }
	if res.StatusCode == http.StatusNoContent { return false, nil }
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var envelope struct { Error apiError `json:"error"` }
		_ = json.Unmarshal(body, &envelope)
		return false, &remoteAPIError{StatusCode: res.StatusCode, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	if err := json.Unmarshal(body, output); err != nil { return false, fmt.Errorf("decode config response: %w", err) }
	return true, nil
}

func validateAgentConfig(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cfg agentConfigV1
	if err := decoder.Decode(&cfg); err != nil { return err }
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF { return errors.New("configuration must contain one JSON value") }
	if cfg.CacheTTLSeconds == nil || *cfg.CacheTTLSeconds < 1 || *cfg.CacheTTLSeconds > 86400 ||
		cfg.MaxConnections == nil || *cfg.MaxConnections < 1 || *cfg.MaxConnections > 1000000 {
		return errors.New("cache_ttl_seconds or max_connections is outside the supported range")
	}
	origin, err := url.Parse(cfg.OriginBaseURL)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil || origin.Fragment != "" {
		return errors.New("origin_base_url must be an absolute HTTPS URL without credentials or fragment")
	}
	return nil
}

func validConfigChecksum(content []byte, expected string) bool {
	if len(expected) != 64 { return false }
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]) == expected
}

func configAttemptID(nodeID string, version int64, checksum string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", nodeID, version, checksum)))
	value := sum[:16]
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(value)
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}

func writeLocalConfigAtomically(path string, state localConfigState) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil { return fmt.Errorf("create config directory: %w", err) }
	raw, err := json.Marshal(state)
	if err != nil { return fmt.Errorf("encode local config: %w", err) }
	file, err := os.CreateTemp(dir, ".agent-config-*")
	if err != nil { return fmt.Errorf("create temporary config: %w", err) }
	temp := file.Name()
	defer os.Remove(temp)
	if err := file.Chmod(0o600); err != nil { _ = file.Close(); return fmt.Errorf("set config permissions: %w", err) }
	if _, err := file.Write(raw); err != nil { _ = file.Close(); return fmt.Errorf("write temporary config: %w", err) }
	if err := file.Sync(); err != nil { _ = file.Close(); return fmt.Errorf("sync temporary config: %w", err) }
	if err := file.Close(); err != nil { return fmt.Errorf("close temporary config: %w", err) }
	if err := os.Rename(temp, path); err != nil { return fmt.Errorf("atomically replace local config: %w", err) }
	directory, err := os.Open(dir)
	if err == nil { _ = directory.Sync(); _ = directory.Close() }
	return nil
}

func isUUIDv4(value string) bool {
 if len(value)!=36{return false}
 for i,c:=range value{
  switch i{
  case 8,13,18,23: if c!='-'{return false}
  default: if !(c>='0'&&c<='9'||c>='a'&&c<='f'||c>='A'&&c<='F'){return false}
  }
 }
 variant:=value[19]
 return value[14]=='4'&&(variant=='8'||variant=='9'||variant=='a'||variant=='b'||variant=='A'||variant=='B')
}
