package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

type fakeMetricsSource struct {
	snapshot repository.MetricsSnapshot
	err      error
}

func (f fakeMetricsSource) CollectMetrics(context.Context, time.Time) (repository.MetricsSnapshot, error) {
	return f.snapshot, f.err
}

func TestMetricsUseFixedLabelsAndExposeDurableAndProcessMetrics(t *testing.T) {
	source := fakeMetricsSource{snapshot: repository.MetricsSnapshot{
		Lifecycle: []repository.LifecycleMetric{
			{State: "Online", NodeCount: 3, HeartbeatAgeSumSeconds: 9, HeartbeatAgeCount: 3, CPUUtilizationSum: 0.9, CPUUtilizationCount: 3, ActiveConnections: 120},
			{State: "Suspect", NodeCount: 1, HeartbeatAgeSumSeconds: 11, HeartbeatAgeCount: 1},
		},
		Transitions: []repository.StateTransitionMetric{
			{FromState: "Online", ToState: "Suspect", Reason: "heartbeat_suspect_timeout", Count: 2},
		},
		ConfigAttempts: []repository.ConfigApplyMetric{{Status: "Applied", Count: 4}, {Status: "Rejected", Count: 1}},
		RolloutTargets: []repository.RolloutTargetMetric{{Status: "Running", Count: 2}, {Status: "Failed", Count: 1}},
	}}

	api := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/heartbeat") {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	handler := NewHandler(source, api)

	for _, request := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/nodes/edge-secret-001/heartbeat"},
		{http.MethodPost, "/api/v1/nodes/another-private-id/config-applications"},
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(request.method, request.path, nil))
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, expected := range []string{
		"node_lifecycle_nodes{lifecycle_state=\"Online\"} 3",
		"node_heartbeat_age_seconds{lifecycle_state=\"Suspect\"} 11",
		"node_cpu_utilization_ratio{lifecycle_state=\"Online\"} 0.3",
		"node_state_transitions_total{from_state=\"Online\",to_state=\"Suspect\",reason=\"heartbeat_suspect_timeout\"} 2",
		"node_config_apply_total{result=\"applied\"} 4",
		"node_config_apply_total{result=\"rejected\"} 1",
		"config_rollout_nodes{rollout_status=\"Running\"} 2",
		"node_heartbeat_requests_total{result=\"conflict\"} 1",
		"control_api_requests_total{method=\"POST\",route=\"/api/v1/nodes/{node_id}/heartbeat\",status_class=\"4xx\"} 1",
		"control_api_request_duration_seconds_count{method=\"POST\",route=\"/api/v1/nodes/{node_id}/heartbeat\"} 1",
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("metrics output does not contain %q:\n%s", expected, body)
		}
	}
	if strings.Contains(body, "edge-secret-001") || strings.Contains(body, "another-private-id") {
		t.Fatalf("node identifier leaked into metric labels:\n%s", body)
	}
}

func TestMetricsCollectionFailureIsNotReportedAsSuccess(t *testing.T) {
	handler := NewHandler(fakeMetricsSource{err: context.DeadlineExceeded}, http.NotFoundHandler())
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("metrics failure status=%d, want 503", recorder.Code)
	}
}
