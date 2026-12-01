package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOriginHealthCheckRunsImmediately(t *testing.T) {
	probed := make(chan struct{}, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("unexpected health path: %s", r.URL.Path)
		}
		select {
		case probed <- struct{}{}:
		default:
		}
		http.Error(w, "unhealthy", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	pool, err := NewOriginPool(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := pool.StartHealthChecks(ctx, 10*time.Millisecond)
	defer func() { cancel(); <-done }()

	for i := 0; i < 2; i++ {
		select {
		case <-probed:
		case <-time.After(time.Second):
			t.Fatal("expected immediate and follow-up health probes")
		}
	}
	deadline := time.Now().Add(time.Second)
	for pool.items[0].healthy.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if pool.items[0].healthy.Load() {
		t.Fatal("origin should be marked unhealthy after consecutive failed probes")
	}
}

func TestOriginHealthHysteresisRequiresConsecutiveResults(t *testing.T) {
	o := &origin{}
	o.healthy.Store(true)

	o.recordHealthResult(false)
	if !o.healthy.Load() {
		t.Fatal("one failure must not mark an origin unhealthy")
	}
	o.recordHealthResult(false)
	if o.healthy.Load() {
		t.Fatal("two consecutive failures should mark an origin unhealthy")
	}

	o.recordHealthResult(true)
	if o.healthy.Load() {
		t.Fatal("one success must not immediately restore an unhealthy origin")
	}
	o.recordHealthResult(false)
	o.recordHealthResult(true)
	if o.healthy.Load() {
		t.Fatal("a failure must reset the consecutive-success counter")
	}
	o.recordHealthResult(true)
	if !o.healthy.Load() {
		t.Fatal("two consecutive successes should restore an origin")
	}
}

func TestOriginPoolConfiguresSharedBoundedTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer server.Close()

	pool, err := NewOriginPool(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if pool.transport == nil {
		t.Fatal("origin transport must be shared and configured")
	}
	if pool.transport.MaxConnsPerHost != originMaxConnsPerHost {
		t.Fatalf("MaxConnsPerHost = %d, want %d", pool.transport.MaxConnsPerHost, originMaxConnsPerHost)
	}
	if pool.transport.MaxIdleConnsPerHost != originMaxIdleConnsPerHost {
		t.Fatalf("MaxIdleConnsPerHost = %d, want %d", pool.transport.MaxIdleConnsPerHost, originMaxIdleConnsPerHost)
	}
	if pool.transport.ResponseHeaderTimeout != originResponseHeaderTimeout {
		t.Fatalf("ResponseHeaderTimeout = %v, want %v", pool.transport.ResponseHeaderTimeout, originResponseHeaderTimeout)
	}
	if pool.transport.TLSHandshakeTimeout != originTLSHandshakeTimeout {
		t.Fatalf("TLSHandshakeTimeout = %v, want %v", pool.transport.TLSHandshakeTimeout, originTLSHandshakeTimeout)
	}
	if pool.transport.IdleConnTimeout != originIdleConnTimeout {
		t.Fatalf("IdleConnTimeout = %v, want %v", pool.transport.IdleConnTimeout, originIdleConnTimeout)
	}
}

func TestCDNProxyClientCancellationDoesNotMarkOriginUnhealthy(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()

	pool, err := NewOriginPool(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cdn := NewCDNProxy(pool, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/cdn/slow", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cdn.ServeHTTP(httptest.NewRecorder(), req)
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("origin request did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("proxy did not return after downstream cancellation")
	}
	if !pool.items[0].healthy.Load() {
		t.Fatal("downstream cancellation must not mark the origin unhealthy")
	}
}

func TestOriginPoolRoundRobin(t *testing.T) {
	p, err := NewOriginPool("http://127.0.0.1:8001,http://127.0.0.1:8002")
	if err != nil { t.Fatal(err) }
	a, _ := p.Pick()
	b, _ := p.Pick()
	if a.target.Host == b.target.Host { t.Fatal("expected round-robin to select different origins") }
}

func TestCDNProxyCachesGET(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "origin-body")
	}))
	defer origin.Close()
	p, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	cdn := NewCDNProxy(p, time.Minute)
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/object", nil))
		if rec.Code != 200 || rec.Body.String() != "origin-body" { t.Fatalf("unexpected response: %d %q", rec.Code, rec.Body.String()) }
	}
	if calls.Load() != 1 { t.Fatalf("expected one origin request, got %d", calls.Load()) }
}

func TestCDNProxyDoesNotCacheAuthorizedRequest(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, "ok") }))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/cdn/private", nil)
		req.Header.Set("Authorization", "Bearer test")
		cdn.ServeHTTP(httptest.NewRecorder(), req)
	}
	if calls.Load() != 2 { t.Fatalf("authorized requests should bypass cache; calls=%d", calls.Load()) }
}

func TestCDNProxyDoesNotCacheCookieRequests(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, r.Header.Get("Cookie"))
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	for _, cookie := range []string{"session=user-a", "session=user-b"} {
		req := httptest.NewRequest(http.MethodGet, "/cdn/profile", nil)
		req.Header.Set("Cookie", cookie)
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, req)
		if rec.Body.String() != cookie {
			t.Fatalf("cookie-specific response was mixed: got %q want %q", rec.Body.String(), cookie)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("cookie requests must bypass shared cache; origin calls=%d", got)
	}
}

func TestCDNProxyDoesNotCacheRangeOrPartialContent(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-2/10")
			w.WriteHeader(http.StatusPartialContent)
			fmt.Fprint(w, "abc")
			return
		}
		fmt.Fprint(w, "0123456789")
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	rangeReq := httptest.NewRequest(http.MethodGet, "/cdn/file", nil)
	rangeReq.Header.Set("Range", "bytes=0-2")
	rangeResponse := httptest.NewRecorder()
	cdn.ServeHTTP(rangeResponse, rangeReq)
	if rangeResponse.Code != http.StatusPartialContent || rangeResponse.Body.String() != "abc" {
		t.Fatalf("unexpected range response: status=%d body=%q", rangeResponse.Code, rangeResponse.Body.String())
	}

	fullResponse := httptest.NewRecorder()
	cdn.ServeHTTP(fullResponse, httptest.NewRequest(http.MethodGet, "/cdn/file", nil))
	if fullResponse.Code != http.StatusOK || fullResponse.Body.String() != "0123456789" {
		t.Fatalf("partial entity polluted full-object cache: status=%d body=%q", fullResponse.Code, fullResponse.Body.String())
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("range request must bypass cache and partial response must not be cached; origin calls=%d", got)
	}
}

func TestCDNProxySingleflightConcurrentMiss(t *testing.T) {
	var calls atomic.Int64
	originStarted := make(chan struct{})
	releaseOrigin := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select { case <-originStarted: default: close(originStarted) }
		<-releaseOrigin
		fmt.Fprint(w, "shared-body")
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)
	const clients = 20
	var wg sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, clients)
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			responses[i] = httptest.NewRecorder()
			cdn.ServeHTTP(responses[i], httptest.NewRequest(http.MethodGet, "/cdn/hot-key", nil))
		}(i)
	}
	select { case <-originStarted: case <-time.After(2*time.Second): t.Fatal("origin request did not start") }
	time.Sleep(50*time.Millisecond)
	close(releaseOrigin)
	wg.Wait()
	if got := calls.Load(); got != 1 { t.Fatalf("expected one origin request, got %d", got) }
	for i, response := range responses {
		if response.Code != http.StatusOK || response.Body.String() != "shared-body" { t.Fatalf("client %d got %d %q", i, response.Code, response.Body.String()) }
	}
}

func TestCDNProxyStreamsOversizedObjectWithoutCaching(t *testing.T) {
	var calls atomic.Int64
	body := strings.Repeat("x", maxCacheObjectBytes+1)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); _, _ = w.Write([]byte(body)) }))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)
	for i := 0; i < 2; i++ {
		response := httptest.NewRecorder()
		cdn.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/cdn/large", nil))
		if response.Code != http.StatusOK || response.Body.Len() != len(body) { t.Fatalf("oversized response was not fully streamed: status=%d bytes=%d", response.Code, response.Body.Len()) }
	}
	if got := calls.Load(); got != 2 { t.Fatalf("oversized object should bypass cache; origin calls=%d", got) }
}

func TestCacheLifetimeDirectivePrecedence(t *testing.T) {
	now := time.Now()
	cases := []struct { name string; header http.Header; fallback, want time.Duration }{
		{"s-maxage wins", http.Header{"Cache-Control": []string{"max-age=60, s-maxage=120"}}, time.Hour, 120*time.Second},
		{"max-age", http.Header{"Cache-Control": []string{"public, max-age=30"}}, time.Hour, 30*time.Second},
		{"no-cache", http.Header{"Cache-Control": []string{"max-age=30, no-cache"}}, time.Hour, 0},
		{"no-store", http.Header{"Cache-Control": []string{"no-store"}}, time.Hour, 0},
		{"fallback", make(http.Header), 45*time.Second, 45*time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cacheLifetime(tc.header, now, tc.fallback); got != tc.want { t.Fatalf("got %v want %v", got, tc.want) }
		})
	}
}

func TestCacheLifetimeExpires(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	h := make(http.Header)
	h.Set("Date", now.Format(http.TimeFormat))
	h.Set("Expires", now.Add(90*time.Second).Format(http.TimeFormat))
	if got := cacheLifetime(h, now, time.Hour); got != 90*time.Second { t.Fatalf("got %v want 90s", got) }
}

func TestCDNProxyETagConditionalHit(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("ETag", "\"v1\"")
		w.Header().Set("Cache-Control", "public, max-age=60")
		fmt.Fprint(w, "version-one")
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/item", nil))
	if first.Code != http.StatusOK || first.Body.String() != "version-one" { t.Fatalf("unexpected first response: %d %q", first.Code, first.Body.String()) }

	req := httptest.NewRequest(http.MethodGet, "/cdn/item", nil)
	req.Header.Set("If-None-Match", "W/\"v1\"")
	second := httptest.NewRecorder()
	cdn.ServeHTTP(second, req)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 { t.Fatalf("expected 304, got %d body=%q", second.Code, second.Body.String()) }
	if calls.Load() != 1 { t.Fatalf("conditional cache hit should not revalidate origin in this fresh-cache demo; calls=%d", calls.Load()) }
}

func TestCDNProxyRequestNoCacheForcesOriginFetch(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=60")
		fmt.Fprint(w, "body")
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/cdn/revalidate", nil)
		if i == 1 { req.Header.Set("Cache-Control", "no-cache") }
		cdn.ServeHTTP(httptest.NewRecorder(), req)
	}
	if calls.Load() != 2 { t.Fatalf("request no-cache should force origin fetch; calls=%d", calls.Load()) }
}


func TestCDNProxyETagOriginRevalidation304(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("If-None-Match") == "\"v1\"" {
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", "\"v1\"")
		w.Header().Set("Cache-Control", "public, max-age=1")
		fmt.Fprint(w, "stable-body")
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/etag-revalidate", nil))
	if first.Code != http.StatusOK || first.Body.String() != "stable-body" {
		t.Fatalf("unexpected initial response: %d %q", first.Code, first.Body.String())
	}
	time.Sleep(1100 * time.Millisecond)

	second := httptest.NewRecorder()
	cdn.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/cdn/etag-revalidate", nil))
	if second.Code != http.StatusOK || second.Body.String() != "stable-body" {
		t.Fatalf("origin 304 must reuse cached body and return 200: %d %q", second.Code, second.Body.String())
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected initial fetch plus conditional revalidation, got %d", got)
	}
	third := httptest.NewRecorder()
	cdn.ServeHTTP(third, httptest.NewRequest(http.MethodGet, "/cdn/etag-revalidate", nil))
	if third.Body.String() != "stable-body" || calls.Load() != 2 {
		t.Fatalf("304 should refresh freshness; subsequent request should hit cache")
	}
}

func TestCDNProxyLastModifiedOriginRevalidation304(t *testing.T) {
	var calls atomic.Int64
	const modified = "Wed, 21 Oct 2015 07:28:00 GMT"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("If-Modified-Since") != "" {
			if r.Header.Get("If-Modified-Since") != modified {
				t.Errorf("unexpected If-Modified-Since: %q", r.Header.Get("If-Modified-Since"))
			}
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Last-Modified", modified)
		w.Header().Set("Cache-Control", "public, max-age=1")
		fmt.Fprint(w, "last-modified-body")
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/last-modified", nil))
	time.Sleep(1100 * time.Millisecond)
	second := httptest.NewRecorder()
	cdn.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/cdn/last-modified", nil))
	if second.Code != http.StatusOK || second.Body.String() != "last-modified-body" {
		t.Fatalf("expected cached entity after 304, got %d %q", second.Code, second.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("expected one conditional revalidation, got %d origin calls", calls.Load())
	}
}

func TestCDNProxyOrigin200ReplacesStaleEntity(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("ETag", fmt.Sprintf("\"v%d\"", n))
		if n == 1 {
			w.Header().Set("Cache-Control", "public, max-age=1")
			fmt.Fprint(w, "old-body")
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=60")
		fmt.Fprint(w, "new-body")
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/updated", nil))
	time.Sleep(1100 * time.Millisecond)
	second := httptest.NewRecorder()
	cdn.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/cdn/updated", nil))
	if second.Body.String() != "new-body" {
		t.Fatalf("expected updated origin entity, got %q", second.Body.String())
	}
	third := httptest.NewRecorder()
	cdn.ServeHTTP(third, httptest.NewRequest(http.MethodGet, "/cdn/updated", nil))
	if third.Body.String() != "new-body" || calls.Load() != 2 {
		t.Fatalf("new entity should replace stale cache; body=%q calls=%d", third.Body.String(), calls.Load())
	}
}




func seedPurgeEntry(cdn *CDNProxy, key string) {
	h := make(http.Header)
	h.Set("Cache-Control", "public, max-age=60")
	cdn.cache[key] = cacheEntry{
		status: http.StatusOK, header: h, body: []byte("cached"),
		storedAt: time.Now(), freshness: time.Minute,
	}
}

func TestCDNProxyPurgeExactURL(t *testing.T) {
	cdn := NewCDNProxy(nil, time.Minute)
	seedPurgeEntry(cdn, "/cdn/item?v=1")
	seedPurgeEntry(cdn, "/cdn/item?v=2")
	seedPurgeEntry(cdn, "/cdn/other")

	req := httptest.NewRequest("PURGE", "/cdn/item?v=1", nil)
	rec := httptest.NewRecorder()
	cdn.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"removed":1`) {
		t.Fatalf("unexpected purge response: status=%d body=%q", rec.Code, rec.Body.String())
	}
	cdn.mu.Lock()
	defer cdn.mu.Unlock()
	if _, ok := cdn.cache["/cdn/item?v=1"]; ok {
		t.Fatal("exact target should be removed")
	}
	if _, ok := cdn.cache["/cdn/item?v=2"]; !ok {
		t.Fatal("different query variant should remain")
	}
	if _, ok := cdn.cache["/cdn/other"]; !ok {
		t.Fatal("unrelated cache entry should remain")
	}
}

func TestCDNProxyPurgePathPrefix(t *testing.T) {
	cdn := NewCDNProxy(nil, time.Minute)
	for _, key := range []string{
		"/cdn/assets/a.js", "/cdn/assets/css/site.css",
		"/cdn/assets/a.js?v=2", "/cdn/assets-old/a.js", "/cdn/other",
	} {
		seedPurgeEntry(cdn, key)
	}
	req := httptest.NewRequest("PURGE", "/cdn/assets", nil)
	req.Header.Set("X-Purge-Scope", "prefix")
	rec := httptest.NewRecorder()
	cdn.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"removed":3`) {
		t.Fatalf("unexpected prefix purge response: status=%d body=%q", rec.Code, rec.Body.String())
	}
	cdn.mu.Lock()
	defer cdn.mu.Unlock()
	for _, key := range []string{"/cdn/assets/a.js", "/cdn/assets/css/site.css", "/cdn/assets/a.js?v=2"} {
		if _, ok := cdn.cache[key]; ok {
			t.Errorf("prefix target %q was not removed", key)
		}
	}
	for _, key := range []string{"/cdn/assets-old/a.js", "/cdn/other"} {
		if _, ok := cdn.cache[key]; !ok {
			t.Errorf("prefix purge removed unrelated key %q", key)
		}
	}
}

func TestCDNProxyPurgeInvalidScope(t *testing.T) {
	cdn := NewCDNProxy(nil, time.Minute)
	req := httptest.NewRequest("PURGE", "/cdn/item", nil)
	req.Header.Set("X-Purge-Scope", "wildcard")
	rec := httptest.NewRecorder()
	cdn.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid purge scope should return 400, got %d", rec.Code)
	}
}

func TestCDNProxyPurgePreventsInflightRequestFromRefillingCache(t *testing.T) {
	firstStarted := make(chan struct{})
	secondStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Cache-Control", "public, max-age=60")
			fmt.Fprint(w, "old-inflight-response")
		default:
			close(secondStarted)
			w.Header().Set("Cache-Control", "public, max-age=60")
			fmt.Fprint(w, "new-after-purge")
		}
	}))
	defer origin.Close()
	p, err := NewOriginPool(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	cdn := NewCDNProxy(p, time.Minute)

	oldDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/inflight", nil))
		oldDone <- rec
	}()
	<-firstStarted

	purge := httptest.NewRecorder()
	cdn.ServeHTTP(purge, httptest.NewRequest("PURGE", "/cdn/inflight", nil))
	if purge.Code != http.StatusOK {
		t.Fatalf("purge failed: %d %s", purge.Code, purge.Body.String())
	}

	// Purge 后的新请求不能加入 Purge 前的旧 flight，必须重新回源。
	newDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/inflight", nil))
		newDone <- rec
	}()
	<-secondStarted
	newResponse := <-newDone
	if newResponse.Code != http.StatusOK || newResponse.Body.String() != "new-after-purge" {
		t.Fatalf("post-purge request should fetch a new entity: %d %q", newResponse.Code, newResponse.Body.String())
	}

	close(releaseFirst)
	oldResponse := <-oldDone
	if oldResponse.Code != http.StatusOK || oldResponse.Body.String() != "old-inflight-response" {
		t.Fatalf("original in-flight client should still receive its response: %d %q", oldResponse.Code, oldResponse.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("expected old and fresh origin requests, got %d", calls.Load())
	}
	cdn.mu.Lock()
	entry, retained := cdn.cache["/cdn/inflight"]
	cdn.mu.Unlock()
	if !retained || string(entry.body) != "new-after-purge" {
		t.Fatalf("old in-flight response overwrote or removed post-purge cache: retained=%v body=%q", retained, entry.body)
	}
}


func TestCDNProxyNegativeCachesNotFound(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=60")
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer origin.Close()
	p, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	cdn := NewCDNProxy(p, time.Minute)
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/missing-object", nil))
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not found") {
			t.Fatalf("unexpected negative-cache response: %d %q", rec.Code, rec.Body.String())
		}
	}
	if got := calls.Load(); got != 1 { t.Fatalf("expected cached 404 to suppress repeat origin fetch, got %d calls", got) }
	cdn.mu.Lock()
	entry := cdn.cache["/cdn/missing-object"]
	cdn.mu.Unlock()
	if entry.freshness > cdn.negativeTTL { t.Fatalf("negative cache lifetime %v exceeds configured cap %v", entry.freshness, cdn.negativeTTL) }
}

func TestCDNProxyNegativeCacheDoesNotStoreNoStore404(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/private-missing", nil))
		if rec.Code != http.StatusNotFound { t.Fatalf("expected 404, got %d", rec.Code) }
	}
	if got := calls.Load(); got != 2 { t.Fatalf("no-store 404 must bypass cache, got %d origin calls", got) }
}

func TestCDNProxyTTLJitterOnlyShortensLifetime(t *testing.T) {
	cdn := NewCDNProxy(nil, time.Minute)
	const base = 10 * time.Second
	for i := 0; i < 1000; i++ {
		got := cdn.jitteredTTL(base)
		if got < 8*time.Second || got > base { t.Fatalf("jittered TTL out of range: got %v, want [8s, 10s]", got) }
	}
	cdn.ttlJitter = 0
	if got := cdn.jitteredTTL(base); got != base { t.Fatalf("zero jitter should preserve TTL: got %v", got) }
}


func TestCDNProxyNegativeCacheRevalidationKeepsShortLifetime(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n > 1 && r.Header.Get("If-None-Match") == "\"missing-v1\"" {
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", "\"missing-v1\"")
		w.Header().Set("Cache-Control", "public, max-age=1")
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/negative-revalidate", nil))
	if first.Code != http.StatusNotFound { t.Fatalf("expected initial 404, got %d", first.Code) }
	time.Sleep(1100 * time.Millisecond)
	second := httptest.NewRecorder()
	cdn.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/cdn/negative-revalidate", nil))
	if second.Code != http.StatusNotFound { t.Fatalf("expected cached 404 after 304, got %d", second.Code) }
	cdn.mu.Lock()
	entry := cdn.cache["/cdn/negative-revalidate"]
	cdn.mu.Unlock()
	if entry.freshness > cdn.negativeTTL {
		t.Fatalf("revalidated negative cache lifetime %v exceeds cap %v", entry.freshness, cdn.negativeTTL)
	}
	if calls.Load() != 2 { t.Fatalf("expected one conditional revalidation, got %d origin calls", calls.Load()) }
}



type renewalLosingRefreshLocker struct {
	renewed atomic.Int64
	released atomic.Int64
}
func (*renewalLosingRefreshLocker) AcquireFenced(context.Context, string, string, time.Duration) (uint64, bool, error) {
	return 7, true, nil
}
func (l *renewalLosingRefreshLocker) RenewFencedIfOwner(context.Context, string, string, uint64, time.Duration) (bool, error) {
	l.renewed.Add(1)
	return false, nil
}
func (l *renewalLosingRefreshLocker) ReleaseFencedIfOwner(context.Context, string, string, uint64) (bool, error) {
	l.released.Add(1)
	return true, nil
}

type blockingRenewalRefreshLocker struct {
	started atomic.Bool
}

func (*blockingRenewalRefreshLocker) AcquireFenced(context.Context, string, string, time.Duration) (uint64, bool, error) {
	return 1, true, nil
}
func (l *blockingRenewalRefreshLocker) RenewFencedIfOwner(ctx context.Context, _ string, _ string, _ uint64, _ time.Duration) (bool, error) {
	l.started.Store(true)
	<-ctx.Done()
	return false, ctx.Err()
}
func (*blockingRenewalRefreshLocker) ReleaseFencedIfOwner(context.Context, string, string, uint64) (bool, error) {
	return true, nil
}

func TestLeaseRenewalTimeoutIsBoundedByLeaseTTL(t *testing.T) {
	locker := &blockingRenewalRefreshLocker{}
	cdn := &CDNProxy{locker: locker, leaseTTL: 90 * time.Millisecond}
	ctx, stop, leaseLost := cdn.startLeaseRenewal(context.Background(), "/bounded-renewal", "owner", 1)
	defer stop()

	select {
	case <-ctx.Done():
	case <-time.After(300 * time.Millisecond):
		t.Fatal("blocked renewal did not cancel the lease context within a bounded interval")
	}
	if !locker.started.Load() {
		t.Fatal("expected a renewal attempt")
	}
	if !leaseLost() {
		t.Fatal("renewal timeout must mark the lease as lost")
	}
}

func TestCDNProxyColdMissDoesNotPublishAfterLeaseRenewalFailure(t *testing.T) {
	locker := &renewalLosingRefreshLocker{}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		// Simulate an origin handler that finishes despite cancellation. The
		// proxy must still refuse to publish because lease ownership was lost.
		w.Header().Set("Cache-Control", "public, max-age=30")
		fmt.Fprint(w, "late-origin-body")
	}))
	defer origin.Close()

	pool, err := NewOriginPool(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	store := &fencedUnavailableCacheStore{}
	cdn := NewCDNProxyWithCoordination(pool, time.Minute, store, locker)
	cdn.leaseTTL = 30 * time.Millisecond

	response := httptest.NewRecorder()
	cdn.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/cdn/cold-lease-loss", nil))

	if got := locker.renewed.Load(); got == 0 {
		t.Fatal("expected cold-miss lease renewal attempt")
	}
	if got := store.fencedWrites.Load(); got != 0 {
		t.Fatalf("cold miss must not publish after lease loss; fenced writes=%d", got)
	}
	if got := store.plainWrites.Load(); got != 0 {
		t.Fatalf("cold miss must not bypass fencing; plain writes=%d", got)
	}
	if got := locker.released.Load(); got != 1 {
		t.Fatalf("lease must be released after renewal goroutine stops; releases=%d", got)
	}
}

func TestCDNProxySWRDoesNotPublishAfterLeaseRenewalFailure(t *testing.T) {
	locker := &renewalLosingRefreshLocker{}
	var calls atomic.Int64
	refreshCanceled := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Cache-Control", "public, max-age=1, stale-while-revalidate=5")
			fmt.Fprint(w, "old-body")
			return
		}
		<-r.Context().Done()
		close(refreshCanceled)
		// Simulate an origin/handler that attempts to finish after its request was canceled.
		w.Header().Set("Cache-Control", "public, max-age=60")
		fmt.Fprint(w, "unauthorized-new-body")
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	cdn := NewCDNProxyWithCoordination(pool, time.Minute, nil, locker)
	cdn.leaseTTL = 60 * time.Millisecond

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/swr-lease-lost", nil))
	if first.Body.String() != "old-body" { t.Fatalf("initial cache body = %q", first.Body.String()) }
	time.Sleep(1100 * time.Millisecond)
	stale := httptest.NewRecorder()
	cdn.ServeHTTP(stale, httptest.NewRequest(http.MethodGet, "/cdn/swr-lease-lost", nil))
	if stale.Body.String() != "old-body" { t.Fatalf("expected stale response, got %q", stale.Body.String()) }
	select {
	case <-refreshCanceled:
	case <-time.After(time.Second):
		t.Fatal("lease renewal failure did not cancel the origin request")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cdn.mu.Lock()
		_, running := cdn.flights["/cdn/swr-lease-lost"]
		cdn.mu.Unlock()
		if !running { break }
		time.Sleep(5 * time.Millisecond)
	}
	cdn.mu.Lock()
	entry, ok := cdn.cache["/cdn/swr-lease-lost"]
	cdn.mu.Unlock()
	if !ok || string(entry.body) != "old-body" {
		t.Fatalf("lost lease must not publish refreshed content: ok=%v body=%q", ok, entry.body)
	}
	if locker.renewed.Load() == 0 { t.Fatal("expected at least one renewal attempt") }
	if locker.released.Load() != 1 { t.Fatalf("expected exactly one owner-checked release, got %d", locker.released.Load()) }
}

type countingFailingRefreshLocker struct { calls atomic.Int64 }
func (l *countingFailingRefreshLocker) AcquireFenced(context.Context, string, string, time.Duration) (uint64, bool, error) {
	l.calls.Add(1)
	return 0, false, errors.New("redis unavailable")
}
func (*countingFailingRefreshLocker) RenewFencedIfOwner(context.Context, string, string, uint64, time.Duration) (bool, error) {
	return false, errors.New("not acquired")
}
func (*countingFailingRefreshLocker) ReleaseFencedIfOwner(context.Context, string, string, uint64) (bool, error) {
	return false, nil
}

func TestCDNProxySWRLeaseFailureUsesLocalBackoff(t *testing.T) {
	locker := &countingFailingRefreshLocker{}
	var originCalls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originCalls.Add(1)
		fmt.Fprint(w, "origin")
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	cdn := NewCDNProxyWithCoordination(pool, time.Minute, nil, locker)
	cdn.cache["/cdn/swr-lease-failure"] = cacheEntry{
		status: http.StatusOK,
		header: http.Header{"Cache-Control": []string{"public, max-age=1, stale-while-revalidate=10"}},
		body: []byte("stale-body"), storedAt: time.Now().Add(-2*time.Second),
		freshness: time.Second, staleWhileRevalidate: 10*time.Second,
	}
	for i:=0; i<3; i++ {
		rec:=httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/swr-lease-failure", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "stale-body" { t.Fatalf("request %d did not serve stale: %d %q", i, rec.Code, rec.Body.String()) }
	}
	deadline:=time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cdn.mu.Lock(); _, running:=cdn.flights["/cdn/swr-lease-failure"]; cdn.mu.Unlock()
		if !running { break }; time.Sleep(time.Millisecond*5)
	}
	if got:=locker.calls.Load(); got != 1 { t.Fatalf("expected one lease attempt during local backoff, got %d", got) }
	if got:=originCalls.Load(); got != 0 { t.Fatalf("origin must not be fetched without a lease, got %d", got) }
}

func TestCDNProxyStaleWhileRevalidateServesStaleAndRefreshesOnce(t *testing.T) {
	var calls atomic.Int64
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=1, stale-while-revalidate=5")
		if n == 1 {
			fmt.Fprint(w, "old-body")
			return
		}
		select {
		case <-refreshStarted:
		default:
			close(refreshStarted)
		}
		<-releaseRefresh
		fmt.Fprint(w, "new-body")
	}))
	defer origin.Close()
	p, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/swr-hot-key", nil))
	if first.Code != http.StatusOK || first.Body.String() != "old-body" {
		t.Fatalf("unexpected initial response: %d %q", first.Code, first.Body.String())
	}
	time.Sleep(1100 * time.Millisecond)

	staleResponse := httptest.NewRecorder()
	cdn.ServeHTTP(staleResponse, httptest.NewRequest(http.MethodGet, "/cdn/swr-hot-key", nil))
	if staleResponse.Code != http.StatusOK || staleResponse.Body.String() != "old-body" {
		t.Fatalf("SWR should immediately serve stale body: %d %q", staleResponse.Code, staleResponse.Body.String())
	}
	select {
	case <-refreshStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("background refresh did not start")
	}

	// 刷新仍被源站阻塞时，后续热点请求继续快速拿到旧对象，不等待回源。
	secondStale := httptest.NewRecorder()
	cdn.ServeHTTP(secondStale, httptest.NewRequest(http.MethodGet, "/cdn/swr-hot-key", nil))
	if secondStale.Code != http.StatusOK || secondStale.Body.String() != "old-body" {
		t.Fatalf("concurrent SWR request should receive stale body: %d %q", secondStale.Code, secondStale.Body.String())
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected exactly one background refresh, got %d origin calls", got)
	}

	close(releaseRefresh)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cdn.mu.Lock()
		entry, ok := cdn.cache["/cdn/swr-hot-key"]
		cdn.mu.Unlock()
		if ok && string(entry.body) == "new-body" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cdn.mu.Lock()
	entry, ok := cdn.cache["/cdn/swr-hot-key"]
	cdn.mu.Unlock()
	if !ok || string(entry.body) != "new-body" {
		t.Fatalf("background refresh did not replace stale cache: ok=%v body=%q", ok, entry.body)
	}
	final := httptest.NewRecorder()
	cdn.ServeHTTP(final, httptest.NewRequest(http.MethodGet, "/cdn/swr-hot-key", nil))
	if final.Body.String() != "new-body" {
		t.Fatalf("expected refreshed cache body, got %q", final.Body.String())
	}
}


func TestCDNProxySWR304NoStoreEvictsStaleEntry(t *testing.T) {
	var calls atomic.Int64
	refreshed := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("ETag", "\"swr-v1\"")
			w.Header().Set("Cache-Control", "public, max-age=1, stale-while-revalidate=5")
			fmt.Fprint(w, "old-body")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotModified)
		close(refreshed)
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/swr-no-store", nil))
	if first.Code != http.StatusOK { t.Fatalf("expected initial 200, got %d", first.Code) }
	time.Sleep(1100 * time.Millisecond)
	stale := httptest.NewRecorder()
	cdn.ServeHTTP(stale, httptest.NewRequest(http.MethodGet, "/cdn/swr-no-store", nil))
	if stale.Body.String() != "old-body" { t.Fatalf("expected stale body, got %q", stale.Body.String()) }
	select {
	case <-refreshed:
	case <-time.After(2 * time.Second):
		t.Fatal("background conditional refresh did not complete")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cdn.mu.Lock()
		_, exists := cdn.cache["/cdn/swr-no-store"]
		_, refreshing := cdn.flights["/cdn/swr-no-store"]
		cdn.mu.Unlock()
		if !exists && !refreshing { break }
		time.Sleep(10 * time.Millisecond)
	}
	cdn.mu.Lock()
	_, exists := cdn.cache["/cdn/swr-no-store"]
	cdn.mu.Unlock()
	if exists { t.Fatal("304 with no-store must evict the stale shared cache entry") }
}


func TestCDNProxyStaleIfErrorServesStaleOnOriginFailure(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Cache-Control", "public, max-age=1, stale-if-error=10")
			fmt.Fprint(w, "last-known-good")
			return
		}
		http.Error(w, "origin temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer origin.Close()
	p, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	cdn := NewCDNProxy(p, time.Minute)

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/sie-hot-key", nil))
	if first.Code != http.StatusOK || first.Body.String() != "last-known-good" {
		t.Fatalf("unexpected initial response: %d %q", first.Code, first.Body.String())
	}
	time.Sleep(1100 * time.Millisecond)

	fallback := httptest.NewRecorder()
	cdn.ServeHTTP(fallback, httptest.NewRequest(http.MethodGet, "/cdn/sie-hot-key", nil))
	if fallback.Code != http.StatusOK || fallback.Body.String() != "last-known-good" {
		t.Fatalf("SIE should serve last-known-good response: %d %q", fallback.Code, fallback.Body.String())
	}

	// 失败后短暂退避，避免每个后续请求都立即打到故障源站。
	retry := httptest.NewRecorder()
	cdn.ServeHTTP(retry, httptest.NewRequest(http.MethodGet, "/cdn/sie-hot-key", nil))
	if retry.Code != http.StatusOK || retry.Body.String() != "last-known-good" {
		t.Fatalf("retry backoff should keep serving stale response: %d %q", retry.Code, retry.Body.String())
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected one failed revalidation and no immediate retry, got %d origin calls", got)
	}
}

func TestStaleCacheExtensionLifetimes(t *testing.T) {
	h := make(http.Header)
	h.Set("Cache-Control", "public, max-age=30, stale-while-revalidate=5, stale-if-error=15")
	if got := staleWhileRevalidateLifetime(h); got != 5*time.Second {
		t.Fatalf("unexpected SWR lifetime: %v", got)
	}
	if got := staleIfErrorLifetime(h); got != 15*time.Second {
		t.Fatalf("unexpected SIE lifetime: %v", got)
	}
}


func TestCDNProxyRejectsWhenOriginConcurrencyLimitReached(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "unexpected")
	}))
	defer server.Close()

	pool, err := NewOriginPool(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	origin := pool.items[0]
	for i := 0; i < cap(origin.inFlight); i++ {
		origin.inFlight <- struct{}{}
	}
	cdn := NewCDNProxy(pool, time.Minute)
	rec := httptest.NewRecorder()
	cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/saturated", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if calls.Load() != 0 {
		t.Fatalf("saturated origin should not receive requests, calls=%d", calls.Load())
	}
}


func TestOriginPoolSkipsSaturatedOrigin(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "first")
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "second")
	}))
	defer second.Close()

	pool, err := NewOriginPool(first.URL + "," + second.URL)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < cap(pool.items[0].inFlight); i++ {
		pool.items[0].inFlight <- struct{}{}
	}
	cdn := NewCDNProxy(pool, time.Minute)
	rec := httptest.NewRecorder()
	cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/available", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "second" {
		t.Fatalf("expected request to use available second origin; status=%d body=%q", rec.Code, rec.Body.String())
	}
}


func TestCDNProxySWRRefreshConcurrencyIsBounded(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "origin")
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	cdn := NewCDNProxy(pool, time.Minute)

	for i := 0; i < cap(cdn.refreshSem); i++ {
		cdn.refreshSem <- struct{}{}
	}
	cdn.cache["/cdn/stale-key"] = cacheEntry{
		status: http.StatusOK,
		header: http.Header{"Cache-Control": []string{"public, max-age=1, stale-while-revalidate=30"}},
		body: []byte("stale-body"),
		storedAt: time.Now().Add(-2 * time.Second),
		freshness: time.Second,
		staleWhileRevalidate: 30 * time.Second,
	}
	rec := httptest.NewRecorder()
	cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/stale-key", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "stale-body" {
		t.Fatalf("saturated refresh pool should still serve stale: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("no background refresh should start when the refresh pool is full; calls=%d", calls.Load())
	}
	if len(cdn.refreshSem) != cap(cdn.refreshSem) {
		t.Fatalf("refresh semaphore changed while saturated: len=%d cap=%d", len(cdn.refreshSem), cap(cdn.refreshSem))
	}
	cdn.mu.Lock()
	_, exists := cdn.flights["/cdn/stale-key"]
	cdn.mu.Unlock()
	if exists {
		t.Fatal("a refresh flight must not be registered when no refresh slot is available")
	}
}


func TestCDNProxySingleflightSharesNonCacheableOriginFailure(t *testing.T) {
	var calls atomic.Int64
	originStarted := make(chan struct{})
	releaseOrigin := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select { case <-originStarted: default: close(originStarted) }
		<-releaseOrigin
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Origin-Result", "temporary-failure")
		http.Error(w, "origin temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	const clients = 16
	responses := make([]*httptest.ResponseRecorder, clients)
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			responses[i] = httptest.NewRecorder()
			cdn.ServeHTTP(responses[i], httptest.NewRequest(http.MethodGet, "/cdn/failing-key", nil))
		}(i)
	}
	select {
	case <-originStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("origin request did not start")
	}
	// Allow all concurrent clients to join the existing flight before it fails.
	time.Sleep(75 * time.Millisecond)
	close(releaseOrigin)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("same-key waiters must share one failed origin response, got %d origin calls", got)
	}
	for i, response := range responses {
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("client %d got status %d, want %d", i, response.Code, http.StatusServiceUnavailable)
		}
		if response.Body.String() != "origin temporarily unavailable\n" {
			t.Fatalf("client %d got body %q", i, response.Body.String())
		}
		if response.Header().Get("X-Origin-Result") != "temporary-failure" {
			t.Fatalf("client %d did not receive leader response headers: %v", i, response.Header())
		}
	}
}

func TestCDNProxyCanceledFlightLeaderDoesNotCancelSharedOriginFetch(t *testing.T) {
	var calls atomic.Int64
	originStarted := make(chan struct{})
	releaseOrigin := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-originStarted:
		default:
			close(originStarted)
		}
		select {
		case <-releaseOrigin:
			w.Header().Set("Cache-Control", "public, max-age=30")
			fmt.Fprint(w, "shared-after-leader-cancel")
		case <-r.Context().Done():
			http.Error(w, "origin request canceled", http.StatusRequestTimeout)
		}
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	cdn := NewCDNProxy(pool, time.Minute)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/leader-cancel", nil).WithContext(leaderCtx))
		leaderDone <- rec
	}()
	select {
	case <-originStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not reach origin")
	}
	cancelLeader()

	waiterDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		cdn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cdn/leader-cancel", nil))
		waiterDone <- rec
	}()
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("leader cancellation must not trigger a duplicate origin request; calls=%d", got)
	}
	close(releaseOrigin)

	select {
	case waiter := <-waiterDone:
		if waiter.Code != http.StatusOK || waiter.Body.String() != "shared-after-leader-cancel" {
			t.Fatalf("waiter did not receive shared result: status=%d body=%q", waiter.Code, waiter.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not receive the shared origin result")
	}
	select {
	case <-leaderDone:
	case <-time.After(2 * time.Second):
		t.Fatal("detached flight leader did not finish")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly one origin request, got %d", got)
	}
}

func TestCDNProxyCanceledSingleflightWaiterDoesNotCancelLeader(t *testing.T) {
	var calls atomic.Int64
	originStarted := make(chan struct{})
	releaseOrigin := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		close(originStarted)
		<-releaseOrigin
		http.Error(w, "origin unavailable", http.StatusServiceUnavailable)
	}))
	defer origin.Close()
	p, _ := NewOriginPool(origin.URL)
	cdn := NewCDNProxy(p, time.Minute)

	leaderResponse := httptest.NewRecorder()
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		cdn.ServeHTTP(leaderResponse, httptest.NewRequest(http.MethodGet, "/cdn/cancel-waiter", nil))
	}()
	select {
	case <-originStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not reach origin")
	}

	waiterCtx, cancelWaiter := context.WithCancel(context.Background())
	waiterDone := make(chan struct{})
	go func() {
		defer close(waiterDone)
		cdn.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/cdn/cancel-waiter", nil).WithContext(waiterCtx))
	}()
	time.Sleep(50 * time.Millisecond)
	cancelWaiter()
	select {
	case <-waiterDone:
	case <-time.After(time.Second):
		t.Fatal("canceled waiter did not return")
	}

	close(releaseOrigin)
	select {
	case <-leaderDone:
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not complete after waiter cancellation")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("canceling a waiter must not cancel or duplicate the leader request; origin calls=%d", got)
	}
	if leaderResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("leader response status=%d, want %d", leaderResponse.Code, http.StatusServiceUnavailable)
	}
}


type unavailableCacheStore struct {
	getCalls atomic.Int64
}

func (s *unavailableCacheStore) Get(context.Context, string) (cacheEntry, bool, error) {
	s.getCalls.Add(1)
	return cacheEntry{}, false, errors.New("simulated Redis outage")
}
func (s *unavailableCacheStore) Set(context.Context, string, cacheEntry, time.Duration) error {
	return nil
}
func (s *unavailableCacheStore) Delete(context.Context, string) error { return nil }
func (s *unavailableCacheStore) Purge(context.Context, string, bool) (int, error) {
	return 0, nil
}

func TestCDNProxyCacheBackendOutageFallsBackWithLocalSingleflight(t *testing.T) {
	var originCalls atomic.Int64
	originStarted := make(chan struct{})
	releaseOrigin := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originCalls.Add(1)
		select { case <-originStarted: default: close(originStarted) }
		<-releaseOrigin
		w.Header().Set("Cache-Control", "public, max-age=30")
		fmt.Fprint(w, "degraded-mode-body")
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	store := &unavailableCacheStore{}
	cdn := NewCDNProxyWithCacheStore(pool, time.Minute, store)

	const clients = 20
	responses := make([]*httptest.ResponseRecorder, clients)
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			responses[i] = httptest.NewRecorder()
			cdn.ServeHTTP(responses[i], httptest.NewRequest(http.MethodGet, "/cdn/redis-outage", nil))
		}(i)
	}
	select {
	case <-originStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("degraded-mode origin request did not start")
	}
	time.Sleep(75 * time.Millisecond)
	close(releaseOrigin)
	wg.Wait()

	if got := originCalls.Load(); got != 1 {
		t.Fatalf("local singleflight should collapse same-key requests during cache outage; origin calls=%d", got)
	}
	if got := store.getCalls.Load(); got > cacheBackendFailureThreshold {
		t.Fatalf("open cache circuit should stop repeated Redis reads; GET calls=%d", got)
	}
	for i, response := range responses {
		if response.Code != http.StatusOK || response.Body.String() != "degraded-mode-body" {
			t.Fatalf("client %d got status=%d body=%q", i, response.Code, response.Body.String())
		}
	}
}


type fencedUnavailableCacheStore struct {
	unavailableCacheStore
	fencedWrites atomic.Int64
	plainWrites atomic.Int64
}

func (s *fencedUnavailableCacheStore) Set(context.Context, string, cacheEntry, time.Duration) error {
	s.plainWrites.Add(1)
	return nil
}

func (s *fencedUnavailableCacheStore) SetFenced(context.Context, string, cacheEntry, time.Duration, uint64) error {
	s.fencedWrites.Add(1)
	return nil
}

type failingRefreshLocker struct{}

func (failingRefreshLocker) AcquireFenced(context.Context, string, string, time.Duration) (uint64, bool, error) {
	return 0, false, errors.New("simulated Redis lease outage")
}
func (failingRefreshLocker) RenewFencedIfOwner(context.Context, string, string, uint64, time.Duration) (bool, error) {
	return false, errors.New("simulated Redis lease outage")
}
func (failingRefreshLocker) ReleaseFencedIfOwner(context.Context, string, string, uint64) (bool, error) {
	return false, errors.New("simulated Redis lease outage")
}

func TestCDNProxyCoordinationFailureDoesNotWriteUnfencedSharedCache(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=30")
		fmt.Fprint(w, "local-degraded-response")
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil { t.Fatal(err) }
	store := &fencedUnavailableCacheStore{}
	cdn := NewCDNProxyWithCoordination(pool, time.Minute, store, failingRefreshLocker{})

	response := httptest.NewRecorder()
	cdn.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/cdn/lease-outage", nil))
	if response.Code != http.StatusOK || response.Body.String() != "local-degraded-response" {
		t.Fatalf("degraded request failed: status=%d body=%q", response.Code, response.Body.String())
	}
	if got := store.fencedWrites.Load(); got != 0 {
		t.Fatalf("must not write shared cache without a fencing lease; fenced writes=%d", got)
	}
	if got := store.plainWrites.Load(); got != 0 {
		t.Fatalf("must not bypass fencing with an ordinary shared-cache write; plain writes=%d", got)
	}
}


type blockingReleaseRefreshLocker struct {
	releaseStarted chan struct{}
	allowRelease   chan struct{}
	acquireCalls   atomic.Int64
	releaseOnce    sync.Once
}

func (l *blockingReleaseRefreshLocker) AcquireFenced(context.Context, string, string, time.Duration) (uint64, bool, error) {
	l.acquireCalls.Add(1)
	return 1, true, nil
}
func (l *blockingReleaseRefreshLocker) RenewFencedIfOwner(context.Context, string, string, uint64, time.Duration) (bool, error) {
	return true, nil
}
func (l *blockingReleaseRefreshLocker) ReleaseFencedIfOwner(ctx context.Context, _ string, _ string, _ uint64) (bool, error) {
	l.releaseOnce.Do(func() { close(l.releaseStarted) })
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-l.allowRelease:
		return true, nil
	}
}

func TestCDNProxySWRKeepsFlightUntilLeaseReleaseCompletes(t *testing.T) {
	locker := &blockingReleaseRefreshLocker{
		releaseStarted: make(chan struct{}),
		allowRelease:   make(chan struct{}),
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60, stale-while-revalidate=10")
		fmt.Fprint(w, "refreshed-body")
	}))
	defer origin.Close()
	pool, err := NewOriginPool(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	cdn := NewCDNProxyWithCoordination(pool, time.Minute, nil, locker)
	cdn.cache["/cdn/swr-release-order"] = cacheEntry{
		status: http.StatusOK,
		header: http.Header{"Cache-Control": []string{"public, max-age=1, stale-while-revalidate=10"}},
		body: []byte("stale-body"), storedAt: time.Now().Add(-2 * time.Second),
		freshness: time.Second, staleWhileRevalidate: 10 * time.Second,
	}

	first := httptest.NewRecorder()
	cdn.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/cdn/swr-release-order", nil))
	if first.Body.String() != "stale-body" {
		t.Fatalf("first request should serve stale, got %q", first.Body.String())
	}
	select {
	case <-locker.releaseStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("background refresh did not reach lease release")
	}

	cdn.mu.Lock()
	_, flightPresent := cdn.flights["/cdn/swr-release-order"]
	cdn.mu.Unlock()
	if !flightPresent {
		t.Fatal("local flight was removed before distributed lease release completed")
	}

	second := httptest.NewRecorder()
	secondReq := httptest.NewRequest(http.MethodGet, "/cdn/swr-release-order", nil)
	secondReq.Header.Set("Cache-Control", "no-cache")
	secondDone := make(chan struct{})
	go func() {
		cdn.ServeHTTP(second, secondReq)
		close(secondDone)
	}()
	select {
	case <-secondDone:
		t.Fatal("revalidation waiter should remain attached to the registered flight until release completes")
	case <-time.After(30 * time.Millisecond):
	}
	if got := locker.acquireCalls.Load(); got != 1 {
		t.Fatalf("expected one lease acquisition while release is blocked, got %d", got)
	}

	close(locker.allowRelease)
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("waiter did not complete after lease release")
	}
	if second.Body.String() != "refreshed-body" {
		t.Fatalf("waiter should receive the completed refresh, got %q", second.Body.String())
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cdn.mu.Lock()
		_, running := cdn.flights["/cdn/swr-release-order"]
		entry := cdn.cache["/cdn/swr-release-order"]
		cdn.mu.Unlock()
		if !running {
			if string(entry.body) != "refreshed-body" {
				t.Fatalf("refreshed cache body = %q", entry.body)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("flight was not cleaned up after lease release completed")
}
