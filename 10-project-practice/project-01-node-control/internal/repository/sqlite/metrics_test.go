package sqlite

import (
	"context"
	"testing"
	"time"
)

func TestCollectMetricsAggregatesNodesAndDurableTransitions(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)
	defer store.Close()

	base := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)
	registration := params("edge-metrics", "123e4567-e89b-42d3-a456-426614174099", base)
	if _, err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatalf("register node: %v", err)
	}
	changed, err := store.ScanLifecycle(ctx, scanParams(base.Add(11*time.Second)))
	if err != nil || changed != 1 {
		t.Fatalf("transition to Suspect: changed=%d err=%v", changed, err)
	}

	snapshot, err := store.CollectMetrics(ctx, base.Add(15*time.Second))
	if err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var suspectCount int64
	for _, item := range snapshot.Lifecycle {
		if item.State == "Suspect" {
			suspectCount = item.NodeCount
		}
	}
	if suspectCount != 1 {
		t.Fatalf("Suspect node count=%d, want 1; snapshot=%+v", suspectCount, snapshot.Lifecycle)
	}
	if len(snapshot.Transitions) != 1 {
		t.Fatalf("transition metrics=%+v, want one durable transition", snapshot.Transitions)
	}
	got := snapshot.Transitions[0]
	if got.FromState != "Online" || got.ToState != "Suspect" || got.Count != 1 {
		t.Fatalf("unexpected durable transition metric: %+v", got)
	}
}
