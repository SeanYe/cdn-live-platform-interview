package main

import (
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "os"
 "path/filepath"
 "testing"
)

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


func TestLoadConfigUsesNodeSpecificConfigPath(t *testing.T) {
 setAgentEnvironment(t)
 t.Setenv("AGENT_CONFIG_PATH","")
 cfg,err:=loadConfig()
 if err!=nil{t.Fatal(err)}
 if cfg.ConfigPath!="data/agent-config-edge-001.json"{t.Fatalf("unexpected config path %q",cfg.ConfigPath)}
}

func TestAgentConfigValidationAndChecksum(t *testing.T) {
 good:=[]byte(`{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"https://origin.example.com","purge_on_update":true}`)
 if err:=validateAgentConfig(good);err!=nil{t.Fatalf("valid config rejected: %v",err)}
 sum:=sha256.Sum256(good)
 digest:=hex.EncodeToString(sum[:])
 if !validConfigChecksum(good,digest){t.Fatal("correct checksum rejected")}
 if validConfigChecksum(good,"not-a-checksum"){t.Fatal("invalid checksum accepted")}
 invalid:=[][]byte{
  []byte(`{"cache_ttl_seconds":0,"max_connections":50000,"origin_base_url":"https://origin.example.com"}`),
  []byte(`{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"http://origin.example.com"}`),
  []byte(`{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"https://user:pass@origin.example.com"}`),
  []byte(`{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"https://origin.example.com","unexpected":true}`),
 }
 for i,raw:=range invalid{if err:=validateAgentConfig(raw);err==nil{t.Errorf("invalid config case %d was accepted",i)}}
}

func TestLocalConfigAtomicPersistenceAndAttemptIdempotency(t *testing.T) {
 path:=filepath.Join(t.TempDir(),"agent","config.json")
 content:=json.RawMessage(`{"cache_ttl_seconds":300,"max_connections":1000,"origin_base_url":"https://origin.example.com","purge_on_update":false}`)
 sum:=sha256.Sum256(content)
 digest:=hex.EncodeToString(sum[:])
 state:=localConfigState{Version:7,Checksum:digest,Content:content}
 if err:=writeLocalConfigAtomically(path,state);err!=nil{t.Fatalf("write local config: %v",err)}
 loaded,err:=loadAppliedConfig(path)
 if err!=nil{t.Fatalf("read local config: %v",err)}
 if loaded.Version!=state.Version||loaded.Checksum!=state.Checksum||string(loaded.Content)!=string(content){t.Fatalf("persisted config mismatch: %+v",loaded)}
 first:=configAttemptID("edge-001",7,digest)
 if first!=configAttemptID("edge-001",7,digest){t.Fatal("attempt ID is not deterministic")}
 if first==configAttemptID("edge-001",8,digest)||first==configAttemptID("edge-002",7,digest){t.Fatal("attempt IDs collide across node/version")}
 if !validUUID(first){t.Fatalf("attempt ID is not a UUIDv4: %s",first)}
 if err:=os.WriteFile(path,[]byte(`{"version":7,"checksum":"bad","content":{}}`),0o600);err!=nil{t.Fatal(err)}
 if _,err:=loadAppliedConfig(path);err==nil{t.Fatal("corrupt local config state was accepted")}
}
