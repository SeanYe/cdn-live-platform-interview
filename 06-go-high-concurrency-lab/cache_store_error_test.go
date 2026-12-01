package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type purgeFailureStore struct {
	*testSharedCacheStore
	err error
}

func (s *purgeFailureStore) Purge(context.Context, string, bool) (int, error) {
	return 0, s.err
}

type blockingPurgeStore struct {
	*testSharedCacheStore
	started chan struct{}
	release chan struct{}
}

func (s *blockingPurgeStore) Purge(context.Context, string, bool) (int, error) {
	close(s.started)
	<-s.release
	return 1, nil
}

type blockingGetStore struct {
	*testSharedCacheStore
	started chan struct{}
	release chan struct{}
}

func (s *blockingGetStore) Get(ctx context.Context, key string) (cacheEntry, bool, error) {
	close(s.started)
	select {
	case <-s.release:
		return cacheEntry{}, false, nil
	case <-ctx.Done():
		return cacheEntry{}, false, ctx.Err()
	}
}

func assertProxyMutexAvailable(t *testing.T, c *CDNProxy) {
	t.Helper()
	acquired := make(chan struct{})
	go func() {
		c.mu.Lock()
		c.mu.Unlock()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("shared-store network IO is holding CDNProxy.mu")
	}
}

func TestPurgeHandlerSurfacesSharedStoreError(t *testing.T) {
	store := &purgeFailureStore{testSharedCacheStore:newTestSharedCacheStore(), err:errors.New("redis unavailable")}
	cdn := NewCDNProxyWithCacheStore(nil, time.Minute, store)
	rec := httptest.NewRecorder()
	cdn.ServeHTTP(rec, httptest.NewRequest("PURGE", "/cdn/item", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when shared purge fails, got %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestSharedPurgeDoesNotHoldProxyMutexDuringNetworkIO(t *testing.T) {
	store := &blockingPurgeStore{
		testSharedCacheStore:newTestSharedCacheStore(),
		started:make(chan struct{}), release:make(chan struct{}),
	}
	cdn := NewCDNProxyWithCacheStore(nil, time.Minute, store)
	done := make(chan struct{})
	go func() {
		_, _ = cdn.PurgeWithError("/cdn/item", false)
		close(done)
	}()
	<-store.started
	assertProxyMutexAvailable(t, cdn)
	close(store.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("purge did not finish")
	}
}

func TestSharedCacheReadDoesNotHoldProxyMutexDuringNetworkIO(t *testing.T) {
	store := &blockingGetStore{
		testSharedCacheStore:newTestSharedCacheStore(),
		started:make(chan struct{}), release:make(chan struct{}),
	}
	cdn := NewCDNProxyWithCacheStore(nil, time.Minute, store)
	done := make(chan struct{})
	go func() {
		_, _, _ = cdn.getCache(context.Background(), "/cdn/item")
		close(done)
	}()
	<-store.started
	assertProxyMutexAvailable(t, cdn)
	close(store.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cache read did not finish")
	}
}
