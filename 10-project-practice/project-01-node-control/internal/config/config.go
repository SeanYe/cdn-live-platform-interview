package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var configuredNodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

type Config struct {
	HTTPAddr          string
	DatabasePath      string
	AdminToken        string
	AgentTokens       map[string]string
	HeartbeatInterval time.Duration
}

func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:          envOrDefault("HTTP_ADDR", "127.0.0.1:8080"),
		DatabasePath:      envOrDefault("DATABASE_PATH", "./data/control.db"),
		AdminToken:        strings.TrimSpace(os.Getenv("ADMIN_TOKEN")),
		HeartbeatInterval: 5 * time.Second,
	}
	if err := validateLoopbackAddress(cfg.HTTPAddr); err != nil {
		return Config{}, err
	}
	if strings.TrimSpace(cfg.DatabasePath) == "" {
		return Config{}, errors.New("DATABASE_PATH must not be empty")
	}
	if len(cfg.AdminToken) < 32 {
		return Config{}, errors.New("ADMIN_TOKEN must contain at least 32 characters")
	}

	rawTokens := strings.TrimSpace(os.Getenv("AGENT_TOKENS_JSON"))
	if rawTokens == "" {
		return Config{}, errors.New("AGENT_TOKENS_JSON is required")
	}
	if err := json.Unmarshal([]byte(rawTokens), &cfg.AgentTokens); err != nil {
		return Config{}, fmt.Errorf("parse AGENT_TOKENS_JSON: %w", err)
	}
	if len(cfg.AgentTokens) == 0 {
		return Config{}, errors.New("AGENT_TOKENS_JSON must contain at least one node token")
	}
	for nodeID, token := range cfg.AgentTokens {
		if !configuredNodeIDPattern.MatchString(nodeID) {
			return Config{}, errors.New("AGENT_TOKENS_JSON contains an invalid node_id")
		}
		if len(token) < 32 {
			return Config{}, fmt.Errorf("agent token for node %q must contain at least 32 characters", nodeID)
		}
	}

	if raw := strings.TrimSpace(os.Getenv("HEARTBEAT_INTERVAL")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil {
			return Config{}, fmt.Errorf("parse HEARTBEAT_INTERVAL: %w", err)
		}
		if interval < time.Second || interval > time.Minute {
			return Config{}, errors.New("HEARTBEAT_INTERVAL must be between 1s and 1m")
		}
		cfg.HeartbeatInterval = interval
	}
	return cfg, nil
}

func validateLoopbackAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("HTTP_ADDR must be host:port: %w", err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return errors.New("HTTP_ADDR port must be between 1 and 65535")
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("HTTP_ADDR must bind to localhost or a loopback IP; remote access requires TLS termination")
	}
	return nil
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getent(key)); value != "" {
		return value
	}
	return fallback
}
