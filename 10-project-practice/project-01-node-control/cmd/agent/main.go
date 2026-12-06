package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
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
	HealthStatus   string `json:"health_status"`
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
			"applied_config_version": 0,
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
		HeartbeatPeriod: 5 * time.Second,
		HealthStatus: envOrDefault("AGENT_HEALTH_STATUS", "healthy"),
	}
	if !nodeIDPattern.MatchString(cfg.NodeID) {
		return agentConfig{}, errors.New("NODE_ID is required and must contain only letters, digits, dot, underscore, colon or hyphen")
	}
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
