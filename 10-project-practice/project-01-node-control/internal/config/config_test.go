package config

import (\n\t"testing"\n\t"time"\n)

func TestValidateLoopbackAddress(t *testing.T) {
	valid := []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"}
	for _, address := range valid {
		if err := validateLoopbackAddress(address); err != nil {
			t.Errorf("validateLoopbackAddress(%q): %v", address, err)
		}
	}
	invalid := []string{"0.0.0.0:8080", ":8080", "192.0.2.1:8080", "not-an-address"}
	for _, address := range invalid {
		if err := validateLoopbackAddress(address); err == nil {
			t.Errorf("validateLoopbackAddress(%q) unexpectedly succeeded", address)
		}
	}
}


func setValidEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("HTTP_ADDR", "127.0.0.1:8080")
	t.Setenv("DATABASE_PATH", "./data/test.db")
	t.Setenv("ADMIN_TOKEN", "admin-token-012345678901234567890123456789")
	t.Setenv("AGENT_TOKENS_JSON", "{\"edge-001\":\"agent-token-012345678901234567890123456789\"}")
}

func TestLoadLifecycleDefaults(t *testing.T) {
	setValidEnvironment(t)
	cfg, err := Load()
	if err != nil { t.Fatal(err) }
	if cfg.HeartbeatInterval != 5*time.Second ||
		cfg.SuspectAfter != 15*time.Second ||
		cfg.OfflineAfter != 30*time.Second ||
		cfg.RecoveryWindow != 20*time.Second ||
		cfg.RecoveryHeartbeatGap != 15*time.Second ||
		cfg.ScanInterval != time.Second ||
		cfg.ScanBatchSize != 100 {
		t.Fatalf("unexpected lifecycle defaults: %+v", cfg)
	}
}

func TestLoadRejectsInvalidLifecycleThresholds(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("HEARTBEAT_INTERVAL", "5s")
	t.Setenv("NODE_SUSPECT_AFTER", "10s")
	t.Setenv("NODE_OFFLINE_AFTER", "10s")
	if _, err := Load(); err == nil {
		t.Fatal("offline threshold equal to suspect threshold should be rejected")
	}

	t.Setenv("NODE_OFFLINE_AFTER", "30s")
	t.Setenv("NODE_RECOVERY_HEARTBEAT_GAP", "1s")
	if _, err := Load(); err == nil {
		t.Fatal("recovery heartbeat gap shorter than heartbeat interval should be rejected")
	}

	t.Setenv("NODE_RECOVERY_HEARTBEAT_GAP", "15s")
	t.Setenv("NODE_SCAN_BATCH_SIZE", "1001")
	if _, err := Load(); err == nil {
		t.Fatal("scan batch size over 1000 should be rejected")
	}
}
