package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testSharedCacheStore struct {
	mu sync.Mutex
	items map[string]cacheEntry
}

func newTestSharedCacheStore() *testSharedCacheStore {
	return &testSharedCacheStore{items: make(map[string]cacheEntry)}
}

func (s *testSharedCacheStore) Get(_ context.Context, key string) (cacheEntry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.items[key]
	entry.header = entry.header.Clone()
	entry.body = append([]byte(nil), entry.body...)
	return entry, ok, nil
}

func (s *testSharedCacheStore) Set(_ context.Context, key string, entry cacheEntry, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry.header = entry.header.Clone()
	entry.body = append([]byte(nil), entry.body...)
	s.items[key] = entry
	return nil
}

func (s *testSharedCacheStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, key)
	return nil
}

func (s *testSharedCacheStore) Purge(_ context.Context, target string, prefix bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	for key := range s.items {
		path := strings.SplitN(key, "?", 2)[0]
		match := key == target
		if prefix {
			base := strings.TrimSuffix(target, "/")
			match = path == base || strings.HasPrefix(path, base+"/")
		}
		if match { delete(s.items, key); removed++ }
	}
	return removed, nil
}

func TestTwoCDNInstancesReadSharedCache(t *testing.T) {
	var originCalls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originCalls.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=30")
		w.Write([]byte("shared-body"))
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	shared := newTestSharedCacheStore()
	instanceA := NewCDNProxyWithCacheStore(pool, time.Minute, shared)
	instanceB := NewCDNProxyWithCacheStore(pool, time.Minute, shared)

	first := httptest.NewRecorder()
	instanceA.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/shared-object", nil))
	second := httptest.NewRecorder()
	instanceB.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/cdn/shared-object", nil))

	if first.Code != http.StatusOK || second.Code != http.StatusOK ||
		first.Body.String() != "shared-body" || second.Body.String() != "shared-body" {
		t.Fatalf("unexpected responses: A=%d %q B=%d %q", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	if got := originCalls.Load(); got != 1 {
		t.Fatalf("second instance should hit shared cache, origin calls=%d", got)
	}
}

func TestRemainingStorageLifetimeIncludesStaleWindows(t *testing.T) {
	entry := cacheEntry{
		storedAt: time.Now(), freshness: 2*time.Second,
		staleWhileRevalidate: 10*time.Second, staleIfError: 5*time.Second,
	}
	got := RemainingStorageLifetime(entry)
	if got < 11*time.Second || got > 12*time.Second {
		t.Fatalf("storage lifetime should include freshness + longest stale window, got %v", got)
	}
}
