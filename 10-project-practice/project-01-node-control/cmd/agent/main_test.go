package main

import "testing"

func setAgentEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("CONTROL_URL", "http://127.0.0.1:8080")
	t.Setenv("NODE_ID", "edge-001")
	t.Setenv("NODE_REGION", "tw-central")
	t.Setenv("NODE_ISP", "test-isp")
	t.Setenv("AGENT_VERSION", "0.2.0")
	t.Setenv("AGENT_TOKEN", "agent-token-012345678901234567890123456789")
	t.Setenv("AGENT_HEALTH_STATUS", "healthy")
}

func TestValidateControlURL(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:8080",
		"http://localhost:8080",
		"https://control.example.com",
	}
	for _, raw := range valid {
		if err := validateControlURL(raw); err != nil {
			t.Errorf("validateControlURL(%q): %v", raw, err)
		}
	}
	invalid := []string{
		"http://control.example.com",
		"ftp://127.0.0.1:21",
		"http://user:password@127.0.0.1:8080",
	}
	for _, raw := range invalid {
		if err := validateControlURL(raw); err == nil {
			t.Errorf("validateControlURL(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestLoadConfigOptionalHeartbeatMetrics(t *testing.T) {
	setAgentEnvironment(t)
	t.Setenv("AGENT_CPU_UTILIZATION", "0.32")
	t.Setenv("AGENT_ACTIVE_CONNECTIONS", "120")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CPUUtilization == nil || *cfg.CPUUtilization != 0.32 {
		t.Fatalf("CPU utilization was not parsed: %+v", cfg.CPUUtilization)
	}
	if cfg.ActiveConnections == nil || *cfg.ActiveConnections != 120 {
		t.Fatalf("active connections were not parsed: %+v", cfg.ActiveConnections)
	}
}

func TestLoadConfigRejectsInvalidHeartbeatMetrics(t *testing.T) {
	setAgentEnvironment(t)
	t.Setenv("AGENT_CPU_UTILIZATION", "NaN")
	if _, err := loadConfig(); err == nil {
		t.Fatal("NaN CPU utilization should be rejected")
	}
	t.Setenv("AGENT_CPU_UTILIZATION", "0.32")
	t.Setenv("AGENT_ACTIVE_CONNECTIONS", "-1")
	if _, err := loadConfig(); err == nil {
		t.Fatal("negative active connections should be rejected")
	}
}
