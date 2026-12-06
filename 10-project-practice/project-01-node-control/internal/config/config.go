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
	HTTPAddr              string
	DatabasePath          string
	AdminToken            string
	AgentTokens           map[string]string
	HeartbeatInterval     time.Duration
	SuspectAfter          time.Duration
	OfflineAfter          time.Duration
	RecoveryWindow        time.Duration
	RecoveryHeartbeatGap  time.Duration
	ScanInterval          time.Duration
	ScanBatchSize         int
}

func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:      envOrDefault("HTTP_ADDR", "127.0.0.1:8080"),
		DatabasePath:  envOrDefault("DATABASE_PATH", "./data/control.db"),
		AdminToken:    strings.TrimSpace(os.Getenv("ADMIN_TOKEN")),
		ScanBatchSize: 100,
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

	var err error
	if cfg.HeartbeatInterval, err = durationEnv("HEARTBEAT_INTERVAL", 5*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.HeartbeatInterval < time.Second || cfg.HeartbeatInterval > time.Minute {
		return Config{}, errors.New("HEARTBEAT_INTERVAL must be between 1s and 1m")
	}
	if cfg.SuspectAfter, err = durationEnv("NODE_SUSPECT_AFTER", 3*cfg.HeartbeatInterval); err != nil {
		return Config{}, err
	}
	if cfg.OfflineAfter, err = durationEnv("NODE_OFFLINE_AFTER", 6*cfg.HeartbeatInterval); err != nil {
		return Config{}, err
	}
	if cfg.RecoveryWindow, err = durationEnv("NODE_RECOVERY_WINDOW", 4*cfg.HeartbeatInterval); err != nil {
		return Config{}, err
	}
	if cfg.RecoveryHeartbeatGap, err = durationEnv("NODE_RECOVERY_HEARTBEAT_GAP", 3*cfg.HeartbeatInterval); err != nil {
		return Config{}, err
	}
	if cfg.ScanInterval, err = durationEnv("NODE_SCAN_INTERVAL", max(time.Second, cfg.HeartbeatInterval/5)); err != nil {
		return Config{}, err
	}
	if raw := strings.TrimSpace(os.Getenv("NODE_SCAN_BATCH_SIZE")); raw != "" {
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil {
			return Config{}, fmt.Errorf("parse NODE_SCAN_BATCH_SIZE: %w", parseErr)
		}
		cfg.ScanBatchSize = value
	}

	if cfg.SuspectAfter < cfg.HeartbeatInterval {
		return Config{}, errors.New("NODE_SUSPECT_AFTER must be >= HEARTBEAT_INTERVAL")
	}
	if cfg.OfflineAfter <= cfg.SuspectAfter {
		return Config{}, errors.New("NODE_OFFLINE_AFTER must be greater than NODE_SUSPECT_AFTER")
	}
	if cfg.RecoveryWindow <= 0 {
		return Config{}, errors.New("NODE_RECOVERY_WINDOW must be positive")
	}
	if cfg.RecoveryHeartbeatGap < cfg.HeartbeatInterval {
		return Config{}, errors.New("NODE_RECOVERY_HEARTBEAT_GAP must be >= HEARTBEAT_INTERVAL")
	}
	if cfg.ScanInterval < 100*time.Millisecond || cfg.ScanInterval > time.Minute {
		return Config{}, errors.New("NODE_SCAN_INTERVAL must be between 100ms and 1m")
	}
	if cfg.ScanBatchSize < 1 || cfg.ScanBatchSize > 1000 {
		return Config{}, errors.New("NODE_SCAN_BATCH_SIZE must be between 1 and 1000")
	}
	return cfg, nil
}

func durationEnv(key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", key, err)
	}
	if value <= 0 {
		return 0, fmt.Errorf("%s must be positive", key)
	}
	return value, nil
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
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
