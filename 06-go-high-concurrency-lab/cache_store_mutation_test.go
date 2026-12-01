package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

type blockingMutationStore struct {
	*testSharedCacheStore
	started chan string
	release chan struct{}
	setErr error
}

func (s *blockingMutationStore) Set(ctx context.Context, key string, entry cacheEntry, ttl time.Duration) error {
	s.started <- "set"
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.setErr != nil { return s.setErr }
	return s.testSharedCacheStore.Set(ctx, key, entry, ttl)
}

func (s *blockingMutationStore) Delete(ctx context.Context, key string) error {
	s.started <- "delete"
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.testSharedCacheStore.Delete(ctx, key)
}

func TestSharedCacheSetDoesNotHoldProxyMutexDuringNetworkIO(t *testing.T) {
	store := &blockingMutationStore{testSharedCacheStore:newTestSharedCacheStore(), started:make(chan string, 1), release:make(chan struct{})}
	cdn := NewCDNProxyWithCacheStore(nil, time.Minute, store)
	done := make(chan struct{})
	go func() {
		cdn.mu.Lock()
		_ = cdn.setCacheLocked(context.Background(), "/cdn/key", cacheEntry{storedAt:time.Now(), freshness:time.Minute}, cdn.generation)
		cdn.mu.Unlock()
		close(done)
	}()
	if op := <-store.started; op != "set" { t.Fatalf("expected set, got %s", op) }
	assertProxyMutexAvailable(t, cdn)
	close(store.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shared cache set did not finish")
	}
}

func TestSharedCacheDeleteDoesNotHoldProxyMutexDuringNetworkIO(t *testing.T) {
	store := &blockingMutationStore{testSharedCacheStore:newTestSharedCacheStore(), started:make(chan string, 1), release:make(chan struct{})}
	cdn := NewCDNProxyWithCacheStore(nil, time.Minute, store)
	done := make(chan struct{})
	go func() {
		cdn.mu.Lock()
		_ = cdn.deleteCacheLocked(context.Background(), "/cdn/key", cdn.generation)
		cdn.mu.Unlock()
		close(done)
	}()
	if op := <-store.started; op != "delete" { t.Fatalf("expected delete, got %s", op) }
	assertProxyMutexAvailable(t, cdn)
	close(store.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shared cache delete did not finish")
	}
}

func TestPurgeGenerationPreventsQueuedSharedWrite(t *testing.T) {
	store := &blockingMutationStore{testSharedCacheStore:newTestSharedCacheStore(), started:make(chan string, 1), release:make(chan struct{})}
	cdn := NewCDNProxyWithCacheStore(nil, time.Minute, store)
	writeDone := make(chan struct{})
	go func() {
		cdn.mu.Lock()
		_ = cdn.setCacheLocked(context.Background(), "/cdn/key", cacheEntry{storedAt:time.Now(), freshness:time.Minute}, cdn.generation)
		cdn.mu.Unlock()
		close(writeDone)
	}()
	<-store.started
	purgeDone := make(chan struct{})
	go func() {
		_, _ = cdn.PurgeWithError("/cdn/key", false)
		close(purgeDone)
	}()
	// Wait until Purge advances the local generation before releasing the blocked write.
	deadline := time.Now().Add(time.Second)
	for {
		cdn.mu.Lock()
		advanced := cdn.generation > 0
		cdn.mu.Unlock()
		if advanced { break }
		if time.Now().After(deadline) { t.Fatal("purge did not advance generation") }
		time.Sleep(time.Millisecond)
	}
	close(store.release)
	select {
	case <-writeDone:
	case <-time.After(time.Second):
		t.Fatal("queued write did not finish")
	}
	select {
	case <-purgeDone:
	case <-time.After(time.Second):
		t.Fatal("purge did not finish")
	}
	if _, ok, err := store.Get(context.Background(), "/cdn/key"); err != nil || ok {
		t.Fatalf("purged cache key unexpectedly exists: ok=%v err=%v", ok, err)
	}
}

func TestSharedCacheSetErrorDoesNotDeadlockProxy(t *testing.T) {
	store := &blockingMutationStore{testSharedCacheStore:newTestSharedCacheStore(), started:make(chan string, 1), release:make(chan struct{}), setErr:errors.New("redis write failed")}
	cdn := NewCDNProxyWithCacheStore(nil, time.Minute, store)
	done := make(chan struct{})
	go func() {
		cdn.mu.Lock()
		_ = cdn.setCacheLocked(context.Background(), "/cdn/key", cacheEntry{storedAt:time.Now(), freshness:time.Minute}, cdn.generation)
		cdn.mu.Unlock()
		close(done)
	}()
	<-store.started
	close(store.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("proxy deadlocked after shared cache write error")
	}
}
