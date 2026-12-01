package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestRedisFencedRefreshAndPurgeIntegration(t *testing.T) {
	address := os.Getenv("REDIS_ADDR")
	if address == "" { t.Skip("REDIS_ADDR is not set; run with Redis service to execute integration test") }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prefix := fmt.Sprintf("it:cdn:%d:", time.Now().UnixNano())
	client := RedisRefreshLocker{Address:address, KeyPrefix:prefix}
	store := RedisCacheStore{Client:client, KeyPrefix:prefix}
	key := "/fenced-item?version=1"
	defer store.Purge(context.Background(), "/", true)

	oldFence, acquired, err := client.AcquireFenced(ctx, key, "old-owner", 2*time.Second)
	if err != nil || !acquired { t.Fatalf("first acquire: acquired=%v err=%v", acquired, err) }
	if _, acquired, err := client.AcquireFenced(ctx, key, "peer-owner", time.Second); err != nil || acquired {
		t.Fatalf("concurrent owner should not acquire: acquired=%v err=%v", acquired, err)
	}
	entry := cacheEntry{status:http.StatusOK, header:make(http.Header), body:[]byte("old"), storedAt:time.Now(), freshness:time.Minute}
	if err := store.SetFenced(ctx, key, entry, time.Minute, oldFence); err != nil { t.Fatalf("first fenced set: %v", err) }
	if got, ok, err := store.Get(ctx, key); err != nil || !ok || string(got.body) != "old" || got.fence != oldFence {
		t.Fatalf("first cache read: ok=%v body=%q fence=%d err=%v", ok, got.body, got.fence, err)
	}
	if _, err := store.Purge(ctx, key, false); err != nil { t.Fatalf("purge: %v", err) }
	if err := store.SetFenced(ctx, key, entry, time.Minute, oldFence); err == nil {
		t.Fatal("purge must invalidate a lease holder's late write")
	}
	newFence, acquired, err := client.AcquireFenced(ctx, key, "new-owner", 2*time.Second)
	if err != nil || !acquired || newFence <= oldFence {
		t.Fatalf("new acquire after purge: fence=%d old=%d acquired=%v err=%v", newFence, oldFence, acquired, err)
	}
	entry.body = []byte("new")
	if err := store.SetFenced(ctx, key, entry, time.Minute, newFence); err != nil { t.Fatalf("new fenced set: %v", err) }
	if released, err := client.ReleaseFencedIfOwner(ctx, key, "old-owner", oldFence); err != nil || released {
		t.Fatalf("old owner must not release new lease: released=%v err=%v", released, err)
	}
	if released, err := client.ReleaseFencedIfOwner(ctx, key, "new-owner", newFence); err != nil || !released {
		t.Fatalf("new owner release: released=%v err=%v", released, err)
	}
	if got, ok, err := store.Get(ctx, key); err != nil || !ok || string(got.body) != "new" {
		t.Fatalf("new cache read: ok=%v body=%q err=%v", ok, got.body, err)
	}
}

func TestRedisPrefixPurgePreservesSiblingPathsIntegration(t *testing.T) {
	address := os.Getenv("REDIS_ADDR")
	if address == "" { t.Skip("REDIS_ADDR is not set; run with Redis service to execute integration test") }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prefix := fmt.Sprintf("it:cdn:%d:", time.Now().UnixNano())
	client := RedisRefreshLocker{Address:address, KeyPrefix:prefix}
	store := RedisCacheStore{Client:client, KeyPrefix:prefix}
	for _, key := range []string{"/assets/a.js?v=1", "/assets/sub/b.js", "/assets-old/c.js"} {
		entry := cacheEntry{status:http.StatusOK, header:make(http.Header), body:[]byte(key), storedAt:time.Now(), freshness:time.Minute}
		if err := store.Set(ctx, key, entry, time.Minute); err != nil { t.Fatal(err) }
	}
	if _, err := store.Purge(ctx, "/assets", true); err != nil { t.Fatal(err) }
	for _, key := range []string{"/assets/a.js?v=1", "/assets/sub/b.js"} {
		if _, ok, err := store.Get(ctx, key); err != nil || ok { t.Fatalf("expected %s to be purged: ok=%v err=%v", key, ok, err) }
	}
	if _, ok, err := store.Get(ctx, "/assets-old/c.js"); err != nil || !ok { t.Fatalf("sibling path should remain: ok=%v err=%v", ok, err) }
	defer store.Purge(context.Background(), "/", true)
}

func TestRedisFencedLeaseRenewalAndCrashRecoveryIntegration(t *testing.T) {
	address := os.Getenv("REDIS_ADDR")
	if address == "" { t.Skip("REDIS_ADDR is not set; run with Redis service to execute integration test") }
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	prefix := fmt.Sprintf("it:renew:%d:", time.Now().UnixNano())
	client := RedisRefreshLocker{Address:address, KeyPrefix:prefix}
	key := "/renew"
	oldFence, ok, err := client.AcquireFenced(ctx, key, "old", 2*time.Second)
	if err != nil || !ok { t.Fatalf("acquire: ok=%v err=%v", ok, err) }
	time.Sleep(200*time.Millisecond)
	renewed, err := client.RenewFencedIfOwner(ctx, key, "old", oldFence, 2*time.Second)
	if err != nil || !renewed { t.Fatalf("renew: renewed=%v err=%v", renewed, err) }
	time.Sleep(1 * time.Second)
	if _, acquired, err := client.AcquireFenced(ctx, key, "peer", time.Second); err != nil || acquired {
		t.Fatalf("peer acquired renewed lease: acquired=%v err=%v", acquired, err)
	}
	time.Sleep(1200 * time.Millisecond)
	newFence, acquired, err := client.AcquireFenced(ctx, key, "recovery", time.Second)
	if err != nil || !acquired || newFence <= oldFence { t.Fatalf("recovery after expiry: fence=%d old=%d acquired=%v err=%v", newFence, oldFence, acquired, err) }
	if renewed, err := client.RenewFencedIfOwner(ctx, key, "old", oldFence, time.Second); err != nil || renewed {
		t.Fatalf("expired owner renewed replacement lease: renewed=%v err=%v", renewed, err)
	}
	_, _ = client.ReleaseFencedIfOwner(ctx, key, "recovery", newFence)
}
