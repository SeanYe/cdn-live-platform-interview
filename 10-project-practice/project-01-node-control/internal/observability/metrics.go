package observability

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
)

var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type requestKey struct {
	method string
	route  string
	class  string
}

type histogramKey struct {
	method string
	route  string
}

type histogram struct {
	count   uint64
	sum     float64
	buckets []uint64
}

type registry struct {
	source repository.MetricsRepository

	mu         sync.Mutex
	requests   map[requestKey]uint64
	durations  map[histogramKey]*histogram
	heartbeats map[string]uint64
}

// NewHandler exposes /metrics and instruments the supplied API handler.
// Metrics are rendered in Prometheus text exposition format without adding a
// runtime dependency or exporting unbounded node identifiers as labels.
func NewHandler(source repository.MetricsRepository, next http.Handler) http.Handler {
	r := &registry{
		source:     source,
		requests:   make(map[requestKey]uint64),
		durations:  make(map[histogramKey]*histogram),
		heartbeats: make(map[string]uint64),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", r.serveMetrics)
	mux.Handle("/", r.instrument(next))
	return mux
}

func (r *registry) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, req)
		if recorder.status == 0 {
			recorder.status = http.StatusOK
		}
		if req.URL.Path == "/metrics" {
			return
		}

		method := safeMethod(req.Method)
		route := routeTemplate(req.URL.Path)
		class := statusClass(recorder.status)
		elapsed := time.Since(started).Seconds()

		r.mu.Lock()
		r.requests[requestKey{method: method, route: route, class: class}]++
		key := histogramKey{method: method, route: route}
		h := r.durations[key]
		if h == nil {
			h = &histogram{buckets: make([]uint64, len(durationBuckets))}
			r.durations[key] = h
		}
		h.count++
		h.sum += elapsed
		for i, bound := range durationBuckets {
			if elapsed <= bound {
				h.buckets[i]++
			}
		}
		if route == "/api/v1/nodes/{node_id}/heartbeat" {
			r.heartbeats[heartbeatResult(recorder.status)]++
		}
		r.mu.Unlock()
		slog.Info("http request completed",
			"method", method,
			"route", route,
			"status_class", class,
			"duration_seconds", elapsed,
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (r *registry) serveMetrics(w http.ResponseWriter, req *http.Request) {
	if r.source == nil {
		http.Error(w, "metrics source is unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
	defer cancel()

	snapshot, err := r.source.CollectMetrics(ctx, time.Now().UTC())
	if err != nil {
		http.Error(w, "metrics collection failed", http.StatusServiceUnavailable)
		return
	}

	r.mu.Lock()
	requests := make(map[requestKey]uint64, len(r.requests))
	for key, value := range r.requests {
		requests[key] = value
	}
	durations := make(map[histogramKey]histogram, len(r.durations))
	for key, value := range r.durations {
		copyValue := histogram{count: value.count, sum: value.sum, buckets: append([]uint64(nil), value.buckets...)}
		durations[key] = copyValue
	}
	heartbeats := make(map[string]uint64, len(r.heartbeats))
	for key, value := range r.heartbeats {
		heartbeats[key] = value
	}
	r.mu.Unlock()

	var output strings.Builder
	writeSnapshot(&output, snapshot)
	writeRequestMetrics(&output, requests, durations, heartbeats)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(output.String()))
}

func writeSnapshot(output *strings.Builder, snapshot repository.MetricsSnapshot) {
	output.WriteString("# HELP node_lifecycle_nodes Current node count by lifecycle state.\n")
	output.WriteString("# TYPE node_lifecycle_nodes gauge\n")
	byState := make(map[string]repository.LifecycleMetric, len(snapshot.Lifecycle))
	for _, item := range snapshot.Lifecycle {
		byState[safeState(item.State)] = item
	}
	for _, state := range []string{"Online", "Suspect", "Offline", "Recovering"} {
		item := byState[state]
		fmt.Fprintf(output, "node_lifecycle_nodes{lifecycle_state=%s} %d\n", quote(state), item.NodeCount)
	}

	output.WriteString("# HELP node_heartbeat_age_seconds Mean age of the last accepted heartbeat for nodes in a lifecycle state.\n")
	output.WriteString("# TYPE node_heartbeat_age_seconds gauge\n")
	for _, state := range []string{"Online", "Suspect", "Offline", "Recovering"} {
		item := byState[state]
		if item.HeartbeatAgeCount == 0 {
			continue
		}
		fmt.Fprintf(output, "node_heartbeat_age_seconds{lifecycle_state=%s} %s\n",
			quote(state), number(item.HeartbeatAgeSumSeconds/float64(item.HeartbeatAgeCount)))
	}

	output.WriteString("# HELP node_cpu_utilization_ratio Mean reported CPU utilization ratio by lifecycle state.\n")
	output.WriteString("# TYPE node_cpu_utilization_ratio gauge\n")
	for _, state := range []string{"Online", "Suspect", "Offline", "Recovering"} {
		item := byState[state]
		if item.CPUUtilizationCount == 0 {
			continue
		}
		fmt.Fprintf(output, "node_cpu_utilization_ratio{lifecycle_state=%s} %s\n",
			quote(state), number(item.CPUUtilizationSum/float64(item.CPUUtilizationCount)))
	}

	output.WriteString("# HELP node_active_connections_sum Sum of Agent-reported active connections by lifecycle state.\n")
	output.WriteString("# TYPE node_active_connections_sum gauge\n")
	for _, state := range []string{"Online", "Suspect", "Offline", "Recovering"} {
		fmt.Fprintf(output, "node_active_connections_sum{lifecycle_state=%s} %d\n", quote(state), byState[state].ActiveConnections)
	}

	output.WriteString("# HELP node_state_transitions_total Durable lifecycle transition events recorded in SQLite.\n")
	output.WriteString("# TYPE node_state_transitions_total counter\n")
	transitions := append([]repository.StateTransitionMetric(nil), snapshot.Transitions...)
	sort.Slice(transitions, func(i, j int) bool {
		a, b := transitions[i], transitions[j]
		if a.FromState != b.FromState {
			return a.FromState < b.FromState
		}
		if a.ToState != b.ToState {
			return a.ToState < b.ToState
		}
		return a.Reason < b.Reason
	})
	for _, item := range transitions {
		fmt.Fprintf(output, "node_state_transitions_total{from_state=%s,to_state=%s,reason=%s} %d\n",
			quote(safeState(item.FromState)), quote(safeState(item.ToState)),
			quote(safeReason(item.Reason)), item.Count)
	}

	output.WriteString("# HELP node_config_apply_total Durable Agent configuration application attempts.\n")
	output.WriteString("# TYPE node_config_apply_total counter\n")
	applyCounts := map[string]int64{"applied": 0, "rejected": 0, "other": 0}
	for _, item := range snapshot.ConfigAttempts {
		result := "other"
		switch item.Status {
		case "Applied":
			result = "applied"
		case "Rejected":
			result = "rejected"
		}
		applyCounts[result] += item.Count
	}
	for _, result := range []string{"applied", "rejected", "other"} {
		fmt.Fprintf(output, "node_config_apply_total{result=%s} %d\n", quote(result), applyCounts[result])
	}

	output.WriteString("# HELP config_rollout_nodes Number of frozen rollout targets grouped by rollout status.\n")
	output.WriteString("# TYPE config_rollout_nodes gauge\n")
	rolloutCounts := map[string]int64{"Running": 0, "Paused": 0, "Completed": 0, "Failed": 0, "other": 0}
	for _, item := range snapshot.RolloutTargets {
		status := safeRolloutStatus(item.Status)
		rolloutCounts[status] += item.Count
	}
	for _, status := range []string{"Running", "Paused", "Completed", "Failed", "other"} {
		fmt.Fprintf(output, "config_rollout_nodes{rollout_status=%s} %d\n", quote(status), rolloutCounts[status])
	}
}

func writeRequestMetrics(output *strings.Builder, requests map[requestKey]uint64, durations map[histogramKey]histogram, heartbeats map[string]uint64) {
	output.WriteString("# HELP control_api_requests_total HTTP requests by fixed route and status class; resets on process restart.\n")
	output.WriteString("# TYPE control_api_requests_total counter\n")
	requestKeys := make([]requestKey, 0, len(requests))
	for key := range requests {
		requestKeys = append(requestKeys, key)
	}
	sort.Slice(requestKeys, func(i, j int) bool {
		a, b := requestKeys[i], requestKeys[j]
		if a.method != b.method {
			return a.method < b.method
		}
		if a.route != b.route {
			return a.route < b.route
		}
		return a.class < b.class
	})
	for _, key := range requestKeys {
		fmt.Fprintf(output, "control_api_requests_total{method=%s,route=%s,status_class=%s} %d\n",
			quote(key.method), quote(key.route), quote(key.class), requests[key])
	}

	output.WriteString("# HELP control_api_request_duration_seconds Control-plane HTTP request handling duration.\n")
	output.WriteString("# TYPE control_api_request_duration_seconds histogram\n")
	histogramKeys := make([]histogramKey, 0, len(durations))
	for key := range durations {
		histogramKeys = append(histogramKeys, key)
	}
	sort.Slice(histogramKeys, func(i, j int) bool {
		if histogramKeys[i].method != histogramKeys[j].method {
			return histogramKeys[i].method < histogramKeys[j].method
		}
		return histogramKeys[i].route < histogramKeys[j].route
	})
	for _, key := range histogramKeys {
		item := durations[key]
		base := "method=" + quote(key.method) + ",route=" + quote(key.route)
		for i, bound := range durationBuckets {
			fmt.Fprintf(output, "control_api_request_duration_seconds_bucket{%s,le=%s} %d\n",
				base, quote(number(bound)), item.buckets[i])
		}
		fmt.Fprintf(output, "control_api_request_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", base, item.count)
		fmt.Fprintf(output, "control_api_request_duration_seconds_sum{%s} %s\n", base, number(item.sum))
		fmt.Fprintf(output, "control_api_request_duration_seconds_count{%s} %d\n", base, item.count)
	}

	output.WriteString("# HELP node_heartbeat_requests_total Heartbeat API requests grouped by bounded HTTP result class; resets on process restart.\n")
	output.WriteString("# TYPE node_heartbeat_requests_total counter\n")
	for _, result := range []string{"accepted", "conflict", "rejected", "error"} {
		fmt.Fprintf(output, "node_heartbeat_requests_total{result=%s} %d\n", quote(result), heartbeats[result])
	}
}

func routeTemplate(path string) string {
	switch path {
	case "/healthz", "/readyz", "/api/v1/nodes", "/api/v1/nodes/register":
		return path
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 5 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "nodes" {
		switch parts[4] {
		case "heartbeat":
			return "/api/v1/nodes/{node_id}/heartbeat"
		case "config":
			return "/api/v1/nodes/{node_id}/config"
		case "config-applications":
			return "/api/v1/nodes/{node_id}/config-applications"
		}
	}
	if len(parts) == 4 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "nodes" {
		return "/api/v1/nodes/{node_id}"
	}
	if len(parts) == 5 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "configs" {
		switch parts[4] {
		case "validate", "publish", "rollback", "applications":
			return "/api/v1/configs/{version}/" + parts[4]
		}
	}
	if len(parts) == 4 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "rollouts" {
		return "/api/v1/rollouts/{rollout_id}"
	}
	if len(parts) == 5 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "rollouts" && parts[4] == "pause" {
		return "/api/v1/rollouts/{rollout_id}/pause"
	}
	if len(parts) == 3 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "configs" {
		return "/api/v1/configs"
	}
	return "unmatched"
}

func safeMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return method
	default:
		return "OTHER"
	}
}

func statusClass(status int) string {
	if status < 200 {
		return "1xx"
	}
	if status < 300 {
		return "2xx"
	}
	if status < 400 {
		return "3xx"
	}
	if status < 500 {
		return "4xx"
	}
	return "5xx"
}

func heartbeatResult(status int) string {
	if status >= 200 && status < 300 {
		return "accepted"
	}
	if status == http.StatusConflict {
		return "conflict"
	}
	if status >= 400 && status < 500 {
		return "rejected"
	}
	return "error"
}

func safeState(value string) string {
	switch value {
	case "Online", "Suspect", "Offline", "Recovering":
		return value
	default:
		return "unknown"
	}
}

func safeReason(value string) string {
	switch value {
	case "heartbeat_after_offline_threshold", "heartbeat_recovered_before_offline",
		"heartbeat_after_offline", "recovery_health_unhealthy", "recovery_window_satisfied",
		"heartbeat_suspect_timeout", "heartbeat_offline_timeout", "recovery_heartbeat_timeout":
		return value
	default:
		return "other"
	}
}

func safeRolloutStatus(value string) string {
	switch value {
	case "Running", "Paused", "Completed", "Failed":
		return value
	default:
		return "other"
	}
}

func quote(value string) string {
	return strconv.Quote(value)
}

func number(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
