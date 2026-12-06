package main

import (
 "context"
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "errors"
 "net/http"
 "net/http/httptest"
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
 if !isUUIDv4(first){t.Fatalf("attempt ID is not a UUIDv4: %s",first)}
 if err:=os.WriteFile(path,[]byte(`{"version":7,"checksum":"bad","content":{}}`),0o600);err!=nil{t.Fatal(err)}
 if _,err:=loadAppliedConfig(path);err==nil{t.Fatal("corrupt local config state was accepted")}
}

func TestLoadConfigFaultInjectionIsExplicitOptIn(t *testing.T) {
 setAgentEnvironment(t)
 t.Setenv("AGENT_FAULT_CONFIG_WRITE", "1")
 cfg, err := loadConfig()
 if err != nil { t.Fatal(err) }
 if !cfg.InjectConfigApplyFailure { t.Fatal("fault injection should be enabled by value 1") }
 t.Setenv("AGENT_FAULT_CONFIG_WRITE", "0")
 cfg, err = loadConfig()
 if err != nil { t.Fatal(err) }
 if cfg.InjectConfigApplyFailure { t.Fatal("fault injection should be disabled by value 0") }
 t.Setenv("AGENT_FAULT_CONFIG_WRITE", "true")
 if _, err := loadConfig(); err == nil { t.Fatal("non-boolean fault injection value should be rejected") }
}

func TestSyncDesiredConfigInjectsLocalWriteFailureAndReportsRejected(t *testing.T) {
 content := []byte("{\"cache_ttl_seconds\":600,\"max_connections\":50000,\"origin_base_url\":\"https://origin.example.com\",\"purge_on_update\":true}")
 sum := sha256.Sum256(content)
 checksum := hex.EncodeToString(sum[:])
 var reported bool
 server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  switch {
  case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/edge-001/config":
   if r.Header.Get("X-Agent-Session-ID") != "session-current" { t.Errorf("unexpected session header: %q", r.Header.Get("X-Agent-Session-ID")) }
   w.Header().Set("Content-Type", "application/json")
   _ = json.NewEncoder(w).Encode(configSnapshotResponse{Version: 2, SchemaVersion: "1", Checksum: checksum, Content: content})
  case r.Method == http.MethodPost && r.URL.Path == "/api/v1/nodes/edge-001/config-applications":
   var payload map[string]any
   if err := json.NewDecoder(r.Body).Decode(&payload); err != nil { t.Errorf("decode application report: %v", err) }
   if payload["status"] != "Rejected" || payload["error_code"] != "local_apply_failed" || payload["error_message"] != "injected local config write failure" {
    t.Errorf("unexpected application report: %#v", payload)
   }
   reported = true
   w.WriteHeader(http.StatusOK)
  default:
   http.NotFound(w, r)
  }
 }))
 defer server.Close()
 path := filepath.Join(t.TempDir(), "config.json")
 cfg := agentConfig{ControlURL: server.URL, NodeID: "edge-001", Token: "agent-token-for-test", ConfigPath: path, InjectConfigApplyFailure: true}
 current := localConfigState{}
 err := syncDesiredConfig(context.Background(), server.Client(), cfg, "session-current", 2, &current)
 if err == nil { t.Fatal("expected injected config application failure") }
 if !reported { t.Fatal("Agent did not report the rejected application") }
 if current.Version != 0 { t.Fatalf("failed application advanced local version to %d", current.Version) }
 if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) { t.Fatalf("failed application unexpectedly wrote a local config file: %v", statErr) }
}
