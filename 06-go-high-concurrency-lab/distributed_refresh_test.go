package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fencedTestLease struct {
	owner string
	fence uint64
	expires time.Time
}

type fencedTestCoordinator struct {
	mu sync.Mutex
	cache map[string]cacheEntry
	fences map[string]uint64
	leases map[string]fencedTestLease
}

func newFencedTestCoordinator() *fencedTestCoordinator {
	return &fencedTestCoordinator{cache:make(map[string]cacheEntry), fences:make(map[string]uint64), leases:make(map[string]fencedTestLease)}
}

func (s *fencedTestCoordinator) Get(_ context.Context, key string) (cacheEntry, bool, error) {
	s.mu.Lock(); defer s.mu.Unlock()
	e, ok := s.cache[key]
	e.header = e.header.Clone()
	e.body = append([]byte(nil), e.body...)
	return e, ok, nil
}

func (s *fencedTestCoordinator) Set(_ context.Context, key string, e cacheEntry, _ time.Duration) error {
	s.mu.Lock(); defer s.mu.Unlock()
	s.cache[key] = e
	return nil
}

func (s *fencedTestCoordinator) SetFenced(_ context.Context, key string, e cacheEntry, _ time.Duration, fence uint64) error {
	s.mu.Lock(); defer s.mu.Unlock()
	if s.fences[key] != fence { return errors.New("stale fencing token") }
	e.fence = fence
	s.cache[key] = e
	return nil
}

func (s *fencedTestCoordinator) Delete(_ context.Context, key string) error {
	s.mu.Lock(); defer s.mu.Unlock()
	delete(s.cache, key)
	return nil
}

func (s *fencedTestCoordinator) Purge(_ context.Context, target string, prefix bool) (int, error) {
	s.mu.Lock(); defer s.mu.Unlock()
	base := strings.TrimSuffix(strings.SplitN(target, "?", 2)[0], "/")
	matches := func(key string) bool {
		if !prefix { return key == target }
		path := strings.SplitN(key, "?", 2)[0]
		return path == base || strings.HasPrefix(path, base+"/")
	}
	removed := 0
	for key := range s.cache { if matches(key) { delete(s.cache, key); removed++ } }
	for key := range s.fences { if matches(key) { s.fences[key]++ } }
	for key := range s.leases { if matches(key) { delete(s.leases, key); s.fences[key]++ } }
	if _, ok := s.fences[target]; !ok && !prefix { s.fences[target]++ }
	return removed, nil
}

func (s *fencedTestCoordinator) AcquireFenced(_ context.Context, key, owner string, ttl time.Duration) (uint64, bool, error) {
	s.mu.Lock(); defer s.mu.Unlock()
	if lease, ok := s.leases[key]; ok && time.Now().Before(lease.expires) { return 0, false, nil }
	s.fences[key]++
	fence := s.fences[key]
	s.leases[key] = fencedTestLease{owner:owner, fence:fence, expires:time.Now().Add(ttl)}
	return fence, true, nil
}


func (s *fencedTestCoordinator) RenewFencedIfOwner(_ context.Context, key, owner string, fence uint64, ttl time.Duration) (bool, error) {
	s.mu.Lock(); defer s.mu.Unlock()
	lease, ok := s.leases[key]
	if !ok || lease.owner != owner || lease.fence != fence || time.Now().After(lease.expires) { return false, nil }
	lease.expires = time.Now().Add(ttl)
	s.leases[key] = lease
	return true, nil
}

func (s *fencedTestCoordinator) ReleaseFencedIfOwner(_ context.Context, key, owner string, fence uint64) (bool, error) {
	s.mu.Lock(); defer s.mu.Unlock()
	lease, ok := s.leases[key]
	if !ok || lease.owner != owner || lease.fence != fence { return false, nil }
	delete(s.leases, key)
	return true, nil
}

func TestTwoCDNInstancesColdMissUsesOneDistributedRefresh(t *testing.T) {
	var originCalls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originCalls.Add(1)
		time.Sleep(150*time.Millisecond)
		w.Header().Set("Cache-Control", "public, max-age=30")
		w.Write([]byte("single-origin-fetch"))
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	shared := newFencedTestCoordinator()
	a := NewCDNProxyWithCoordination(pool, time.Minute, shared, shared)
	b := NewCDNProxyWithCoordination(pool, time.Minute, shared, shared)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, instance := range []*CDNProxy{a,b} {
		go func(c *CDNProxy) {
			<-start
			rec := httptest.NewRecorder()
			c.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/hot-key", nil))
			results <- rec
		}(instance)
	}
	close(start)
	first, second := <-results, <-results
	for _, rec := range []*httptest.ResponseRecorder{first,second} {
		if rec.Code != http.StatusOK || rec.Body.String() != "single-origin-fetch" {
			t.Fatalf("unexpected response: status=%d body=%q", rec.Code, rec.Body.String())
		}
	}
	if got := originCalls.Load(); got != 1 { t.Fatalf("expected one origin fetch across instances, got %d", got) }
}

func TestFencingTokenRejectsLateWriteAfterPurge(t *testing.T) {
	shared := newFencedTestCoordinator()
	fence, acquired, err := shared.AcquireFenced(context.Background(), "/cdn/item", "old-owner", time.Second)
	if err != nil || !acquired { t.Fatalf("old owner acquire: acquired=%v err=%v", acquired, err) }
	if _, err := shared.Purge(context.Background(), "/cdn/item", false); err != nil { t.Fatal(err) }
	entry := cacheEntry{status:http.StatusOK, header:make(http.Header), body:[]byte("old"), storedAt:time.Now(), freshness:time.Minute}
	if err := shared.SetFenced(context.Background(), "/cdn/item", entry, time.Minute, fence); err == nil {
		t.Fatal("late write with pre-purge fencing token must be rejected")
	}
	newFence, acquired, err := shared.AcquireFenced(context.Background(), "/cdn/item", "new-owner", time.Second)
	if err != nil || !acquired { t.Fatalf("new owner acquire: acquired=%v err=%v", acquired, err) }
	entry.body = []byte("new")
	if err := shared.SetFenced(context.Background(), "/cdn/item", entry, time.Minute, newFence); err != nil { t.Fatalf("new fenced write rejected: %v", err) }
	got, ok, err := shared.Get(context.Background(), "/cdn/item")
	if err != nil || !ok || string(got.body) != "new" { t.Fatalf("expected new value, got ok=%v body=%q err=%v", ok, got.body, err) }
}

func TestExpiredRefreshOwnerCannotReleaseNewLease(t *testing.T) {
	shared := newFencedTestCoordinator()
	oldFence, ok, err := shared.AcquireFenced(context.Background(), "k", "old", 10*time.Millisecond)
	if err != nil || !ok { t.Fatalf("old acquire failed: %v", err) }
	time.Sleep(15*time.Millisecond)
	newFence, ok, err := shared.AcquireFenced(context.Background(), "k", "new", time.Second)
	if err != nil || !ok || newFence <= oldFence { t.Fatalf("new acquire failed: fence=%d old=%d err=%v", newFence, oldFence, err) }
	released, err := shared.ReleaseFencedIfOwner(context.Background(), "k", "old", oldFence)
	if err != nil || released { t.Fatalf("expired owner released newer lease: released=%v err=%v", released, err) }
}

func TestFencedLeaseRenewalExtendsOwnership(t *testing.T) {
	shared := newFencedTestCoordinator()
	fence, ok, err := shared.AcquireFenced(context.Background(), "renew", "owner", 60*time.Millisecond)
	if err != nil || !ok { t.Fatalf("acquire: ok=%v err=%v", ok, err) }
	time.Sleep(35*time.Millisecond)
	renewed, err := shared.RenewFencedIfOwner(context.Background(), "renew", "owner", fence, 120*time.Millisecond)
	if err != nil || !renewed { t.Fatalf("renew: renewed=%v err=%v", renewed, err) }
	time.Sleep(45*time.Millisecond)
	if _, acquired, err := shared.AcquireFenced(context.Background(), "renew", "peer", time.Second); err != nil || acquired {
		t.Fatalf("peer acquired a renewed lease: acquired=%v err=%v", acquired, err)
	}
}

func TestExpiredOwnerCannotRenewAfterTakeover(t *testing.T) {
	shared := newFencedTestCoordinator()
	oldFence, ok, err := shared.AcquireFenced(context.Background(), "takeover", "old", 20*time.Millisecond)
	if err != nil || !ok { t.Fatalf("old acquire: %v", err) }
	time.Sleep(30*time.Millisecond)
	newFence, ok, err := shared.AcquireFenced(context.Background(), "takeover", "new", time.Second)
	if err != nil || !ok || newFence <= oldFence { t.Fatalf("new acquire: fence=%d old=%d err=%v", newFence, oldFence, err) }
	renewed, err := shared.RenewFencedIfOwner(context.Background(), "takeover", "old", oldFence, time.Second)
	if err != nil || renewed { t.Fatalf("expired owner renewed new lease: renewed=%v err=%v", renewed, err) }
}

func TestLongOriginFetchKeepsDistributedLeaseRenewed(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(450*time.Millisecond)
		w.Header().Set("Cache-Control", "public, max-age=30")
		_, _ = w.Write([]byte("long-fetch"))
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	shared := newFencedTestCoordinator()
	a := NewCDNProxyWithCoordination(pool, time.Minute, shared, shared)
	b := NewCDNProxyWithCoordination(pool, time.Minute, shared, shared)
	a.leaseTTL = 120*time.Millisecond
	b.leaseTTL = 120*time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/cdn/slow", nil))
	}()
	time.Sleep(250*time.Millisecond)
	rec := httptest.NewRecorder()
	b.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/slow", nil))
	<-done
	if calls.Load() != 1 { t.Fatalf("expected lease renewal to prevent duplicate origin fetch, got %d", calls.Load()) }
	if rec.Code != http.StatusOK || rec.Body.String() != "long-fetch" { t.Fatalf("unexpected peer response: %d %q", rec.Code, rec.Body.String()) }
}

func TestAbandonedLeaseExpiresAndAllowsRecovery(t *testing.T) {
	shared := newFencedTestCoordinator()
	oldFence, ok, err := shared.AcquireFenced(context.Background(), "crash", "crashed-owner", 40*time.Millisecond)
	if err != nil || !ok { t.Fatalf("initial acquire: %v", err) }
	time.Sleep(60*time.Millisecond)
	newFence, ok, err := shared.AcquireFenced(context.Background(), "crash", "recovery-owner", time.Second)
	if err != nil || !ok || newFence <= oldFence { t.Fatalf("recovery acquire: fence=%d old=%d ok=%v err=%v", newFence, oldFence, ok, err) }
}
