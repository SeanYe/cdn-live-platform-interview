package main

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	originDialTimeout              = 1 * time.Second
	originTLSHandshakeTimeout      = 2 * time.Second
	originResponseHeaderTimeout    = 3 * time.Second
	originIdleConnTimeout          = 90 * time.Second
	originMaxConnsPerHost          = 100
	originMaxConcurrentRequests   = 100
	originMaxIdleConnsPerHost      = 20
	originUnhealthyFailureThreshold = 2
	originHealthySuccessThreshold   = 2
	distributedRefreshLeaseTTL = 10 * time.Second
	// refreshTaskTimeout bounds the complete shared refresh, including origin body reads.
	// It is a demo safety limit, not a production streaming/download SLA.
	refreshTaskTimeout = 5 * time.Second
	maxCacheObjectBytes           = 1 << 20
	maxCacheEntries               = 1024
	maxBackgroundRefreshes        = 32
	cacheBackendFailureThreshold  = 3
	cacheBackendOpenDuration      = 5 * time.Second
)

type origin struct {
	target  *url.URL
	healthy atomic.Bool

	healthMu             sync.Mutex
	consecutiveFailures  int
	consecutiveSuccesses int
	inFlight             chan struct{}
}

// recordHealthResult applies hysteresis so a single transient failure or success
// cannot repeatedly remove and restore an origin.
func (o *origin) recordHealthResult(ok bool) {
	o.healthMu.Lock()
	defer o.healthMu.Unlock()

	if ok {
		o.consecutiveFailures = 0
		o.consecutiveSuccesses++
		if o.consecutiveSuccesses >= originHealthySuccessThreshold {
			o.healthy.Store(true)
		}
		return
	}

	o.consecutiveSuccesses = 0
	o.consecutiveFailures++
	if o.consecutiveFailures >= originUnhealthyFailureThreshold {
		o.healthy.Store(false)
	}
}

type OriginPool struct {
	items     []*origin
	next      atomic.Uint64
	client    *http.Client
	transport *http.Transport
}

func NewOriginPool(raw string) (*OriginPool, error) {
	if strings.TrimSpace(raw) == "" {
		raw = "http://127.0.0.1:8080"
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{Timeout: originDialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   originTLSHandshakeTimeout,
		ResponseHeaderTimeout: originResponseHeaderTimeout,
		IdleConnTimeout:       originIdleConnTimeout,
		MaxConnsPerHost:       originMaxConnsPerHost,
		MaxIdleConnsPerHost:   originMaxIdleConnsPerHost,
	}
	p := &OriginPool{transport: transport, client: &http.Client{Timeout: 2 * time.Second}}
	for _, item := range strings.Split(raw, ",") {
		u, err := url.Parse(strings.TrimSpace(item))
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, errors.New("invalid origin URL: " + item)
		}
		o := &origin{target: u, inFlight: make(chan struct{}, originMaxConcurrentRequests)}
		o.healthy.Store(true)
		p.items = append(p.items, o)
	}
	if len(p.items) == 0 {
		return nil, errors.New("no origins configured")
	}
	return p, nil
}

func (p *OriginPool) Pick() (*origin, error) {
	n := len(p.items)
	start := int(p.next.Add(1)-1) % n
	for i := 0; i < n; i++ {
		o := p.items[(start+i)%n]
		if o.healthy.Load() {
			return o, nil
		}
	}
	return nil, errors.New("no healthy origin")
}

// PickAvailable reserves an active-request slot before returning an origin.
// It skips saturated or unhealthy origins rather than queueing behind one.
func (p *OriginPool) PickAvailable(ctx context.Context) (*origin, func(), error) {
	n := len(p.items)
	start := int(p.next.Add(1)-1) % n
	for i := 0; i < n; i++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		o := p.items[(start+i)%n]
		if !o.healthy.Load() {
			continue
		}
		select {
		case o.inFlight <- struct{}{}:
			return o, func() { <-o.inFlight }, nil
		default:
		}
	}
	return nil, nil, errors.New("no healthy origin has available request capacity")
}

func (p *OriginPool) StartHealthChecks(ctx context.Context, interval time.Duration) <-chan struct{} {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		check := func() {
			for _, o := range p.items {
				u := *o.target
				u.Path = "/health"
				u.RawQuery = ""
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
				if err != nil {
					if ctx.Err() == nil {
						o.recordHealthResult(false)
					}
					continue
				}
				resp, err := p.client.Do(req)
				ok := err == nil && resp.StatusCode >= 200 && resp.StatusCode < 400
				if resp != nil {
					// Health endpoints should be tiny; cap draining so a broken origin cannot
					// consume unbounded bandwidth/CPU while keeping small bodies reusable.
					_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
					_ = resp.Body.Close()
				}
				if ctx.Err() == nil {
					o.recordHealthResult(ok)
				}
			}
		}
		// Probe immediately: do not route traffic to an origin for the first
		// interval merely because its initial health flag defaults to true.
		check()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				check()
			}
		}
	}()
	return done
}

type cacheEntry struct {
	status     int
	header     http.Header
	body       []byte
	storedAt   time.Time
	freshness            time.Duration
	staleWhileRevalidate time.Duration
	staleIfError           time.Duration
	retryAfter             time.Time
	initialAge           time.Duration
	fence                uint64
}

type flightResponse struct {
	status int
	header http.Header
	body   []byte
}

type flight struct {
	done     chan struct{}
	entry    cacheEntry
	response *flightResponse
	err      error
}

type CDNProxy struct {
	pool         *OriginPool
	cacheCircuitMu sync.Mutex
	cacheFailures int
	cacheOpenUntil time.Time
	store        CacheStore
	locker       FencedRefreshLocker
	leaseTTL     time.Duration
	mu           sync.Mutex
	storeMu      sync.Mutex
	cache        map[string]cacheEntry
	flights      map[string]*flight
	refreshSem   chan struct{}
	refreshRetryAfter map[string]time.Time // 本地退避；分布式协调失败时不能安全回写共享缓存
	ttl          time.Duration
	negativeTTL  time.Duration
	ttlJitter    float64
	generation   uint64 // Purge 后递增，阻止旧的在途回源结果重新写入缓存
}

func NewCDNProxy(pool *OriginPool, ttl time.Duration) *CDNProxy {
	return NewCDNProxyWithCacheStore(pool, ttl, nil)
}

// NewCDNProxyWithCacheStore injects a shared cache backend. A nil store keeps the in-memory map.
func NewCDNProxyWithCacheStore(pool *OriginPool, ttl time.Duration, store CacheStore) *CDNProxy {
	return NewCDNProxyWithCoordination(pool, ttl, store, nil)
}

// NewCDNProxyWithCoordination enables Redis-backed distributed refresh leases.
func NewCDNProxyWithCoordination(pool *OriginPool, ttl time.Duration, store CacheStore, locker FencedRefreshLocker) *CDNProxy {
	return &CDNProxy{
		locker: locker, leaseTTL: distributedRefreshLeaseTTL,
		store: store,
		pool: pool, cache: make(map[string]cacheEntry), flights: make(map[string]*flight), refreshSem: make(chan struct{}, maxBackgroundRefreshes), refreshRetryAfter: make(map[string]time.Time),
		ttl: ttl, negativeTTL: 2 * time.Second, ttlJitter: 0.2,
	}
}


var errCacheBackendCircuitOpen = errors.New("cache backend circuit is open")

func (c *CDNProxy) cacheCircuitOpen() bool {
	c.cacheCircuitMu.Lock()
	defer c.cacheCircuitMu.Unlock()
	if time.Now().Before(c.cacheOpenUntil) {
		return true
	}
	if !c.cacheOpenUntil.IsZero() {
		c.cacheOpenUntil = time.Time{}
		c.cacheFailures = 0
	}
	return false
}

func (c *CDNProxy) recordCacheBackendFailure() {
	c.cacheCircuitMu.Lock()
	defer c.cacheCircuitMu.Unlock()
	c.cacheFailures++
	if c.cacheFailures >= cacheBackendFailureThreshold {
		c.cacheOpenUntil = time.Now().Add(cacheBackendOpenDuration)
	}
}

func (c *CDNProxy) recordCacheReadSuccess() {
	c.cacheCircuitMu.Lock()
	c.cacheFailures = 0
	c.cacheOpenUntil = time.Time{}
	c.cacheCircuitMu.Unlock()
}

func (c *CDNProxy) getCache(ctx context.Context, key string) (cacheEntry, bool, error) {
	if c.store == nil {
		c.mu.Lock()
		entry, ok := c.cache[key]
		c.mu.Unlock()
		return entry, ok, nil
	}
	if c.cacheCircuitOpen() {
		return cacheEntry{}, false, errCacheBackendCircuitOpen
	}
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	entry, ok, err := c.store.Get(opCtx, key)
	if err != nil {
		if ctx.Err() == nil {
			c.recordCacheBackendFailure()
		}
		return cacheEntry{}, false, err
	}
	c.recordCacheReadSuccess()
	return entry, ok, nil
}

func (c *CDNProxy) setCache(ctx context.Context, key string, entry cacheEntry) error {
	if c.store == nil { c.cache[key] = entry; return nil }
	if c.cacheCircuitOpen() {
		return errCacheBackendCircuitOpen
	}
	ttl := RemainingStorageLifetime(entry)
	if ttl <= 0 { return c.store.Delete(ctx, key) }
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := c.store.Set(opCtx, key, entry, ttl)
	if err != nil && ctx.Err() == nil {
		c.recordCacheBackendFailure()
	}
	return err
}

type FencedCacheStore interface {
	SetFenced(ctx context.Context, key string, entry cacheEntry, ttl time.Duration, fence uint64) error
}

func newRefreshOwnerToken() (string, error) {
	var raw [16]byte
	if _, err := crand.Read(raw[:]); err != nil { return "", err }
	return hex.EncodeToString(raw[:]), nil
}

// acquireDistributedRefresh waits for a peer refresh or takes over after lease expiry.
func (c *CDNProxy) acquireDistributedRefresh(ctx context.Context, key string) (uint64, string, func(), cacheEntry, bool, error) {
	if c.locker == nil { return 0, "", func(){}, cacheEntry{}, false, nil }
	if _, ok := c.store.(FencedCacheStore); !ok {
		return 0, "", nil, cacheEntry{}, false, errors.New("distributed refresh requires a fenced cache store")
	}
	owner, err := newRefreshOwnerToken()
	if err != nil { return 0, "", nil, cacheEntry{}, false, err }
	deadline := time.Now().Add(15 * time.Second)
	for {
		// Check the shared cache before acquiring a new lease; the previous owner
		// may have completed and released its lease between polling intervals.
		entry, ok, getErr := c.getCache(ctx, key)
		if getErr == nil && ok && RemainingFreshness(entry) > 0 {
			return 0, "", func(){}, entry, true, nil
		}
		leaseCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		fence, acquired, acquireErr := c.locker.AcquireFenced(leaseCtx, key, owner, c.refreshLeaseTTL())
		cancel()
		if acquireErr != nil { return 0, "", nil, cacheEntry{}, false, acquireErr }
		if acquired {
			release := func() {
				releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer releaseCancel()
				_, _ = c.locker.ReleaseFencedIfOwner(releaseCtx, key, owner, fence)
			}
			// Close the read/acquire race: another owner may have populated cache
			// immediately before this lease was granted.
			if cached, exists, readErr := c.getCache(ctx, key); readErr == nil && exists && RemainingFreshness(cached) > 0 {
				release()
				return 0, "", func(){}, cached, true, nil
			}
			return fence, owner, release, cacheEntry{}, false, nil
		}
		if time.Now().After(deadline) { return 0, "", nil, cacheEntry{}, false, errors.New("timed out waiting for distributed cache refresh") }
		select {
		case <-ctx.Done(): return 0, "", nil, cacheEntry{}, false, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}


func (c *CDNProxy) refreshLeaseTTL() time.Duration {
	if c.leaseTTL > 0 { return c.leaseTTL }
	return distributedRefreshLeaseTTL
}

// startLeaseRenewal cancels the origin request if this owner can no longer renew its lease.
// The caller must invoke stop and wait for the renewal goroutine before releasing the lease.
func (c *CDNProxy) startLeaseRenewal(parent context.Context, key, owner string, fence uint64) (context.Context, func(), func() bool) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	var leaseLost atomic.Bool
	ttl := c.refreshLeaseTTL()
	interval := ttl / 3
	if interval < 10*time.Millisecond { interval = 10*time.Millisecond }
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// A renewal must finish well before the lease can expire. A fixed
				// 2-second timeout can outlive short leases and delay cancellation
				// after ownership has already become uncertain.
				renewTimeout := ttl / 3
				if renewTimeout <= 0 || renewTimeout > 2*time.Second {
					renewTimeout = 2 * time.Second
				}
				renewCtx, renewCancel := context.WithTimeout(ctx, renewTimeout)
				renewed, err := c.locker.RenewFencedIfOwner(renewCtx, key, owner, fence, ttl)
				renewCancel()
				if err != nil || !renewed {
					leaseLost.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	stop := func() {
		cancel()
		<-done
	}
	return ctx, stop, leaseLost.Load
}

func (c *CDNProxy) deleteCache(ctx context.Context, key string) error {
	if c.store == nil { delete(c.cache, key); return nil }
	if c.cacheCircuitOpen() {
		return errCacheBackendCircuitOpen
	}
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := c.store.Delete(opCtx, key)
	if err != nil && ctx.Err() == nil {
		c.recordCacheBackendFailure()
	}
	return err
}

// setCacheLocked runs with c.mu held and returns with c.mu held. Shared-store
// network IO is serialized with Purge but never holds the proxy-wide mutex.
func (c *CDNProxy) setCacheLocked(ctx context.Context, key string, entry cacheEntry, generation uint64) error {
	if c.store == nil {
		c.cache[key] = entry
		return nil
	}
	c.mu.Unlock()
	c.storeMu.Lock()
	c.mu.Lock()
	if generation != c.generation {
		c.mu.Unlock()
		c.storeMu.Unlock()
		c.mu.Lock()
		return nil
	}
	c.mu.Unlock()
	var err error
	if entry.fence > 0 {
		if fenced, ok := c.store.(FencedCacheStore); ok {
			ttl := RemainingStorageLifetime(entry)
			if ttl > 0 {
				if c.cacheCircuitOpen() {
					err = errCacheBackendCircuitOpen
				} else {
					opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
					err = fenced.SetFenced(opCtx, key, entry, ttl, entry.fence)
					cancel()
					if err != nil && ctx.Err() == nil {
						c.recordCacheBackendFailure()
					}
				}
			} else {
				err = c.deleteCache(ctx, key)
			}
		} else {
			entry.fence = 0
			err = c.setCache(ctx, key, entry)
		}
	} else {
		err = c.setCache(ctx, key, entry)
	}
	c.storeMu.Unlock()
	c.mu.Lock()
	return err
}

// deleteCacheLocked follows the same lock ordering as setCacheLocked.
func (c *CDNProxy) deleteCacheLocked(ctx context.Context, key string, generation uint64) error {
	if c.store == nil {
		delete(c.cache, key)
		return nil
	}
	c.mu.Unlock()
	c.storeMu.Lock()
	c.mu.Lock()
	if generation != c.generation {
		c.mu.Unlock()
		c.storeMu.Unlock()
		c.mu.Lock()
		return nil
	}
	c.mu.Unlock()
	err := c.deleteCache(ctx, key)
	c.storeMu.Unlock()
	c.mu.Lock()
	return err
}

// jitteredTTL 为缓存 TTL 添加向下随机抖动，避免大量同批写入的对象同时过期。
// 抖动只缩短有效期，不会突破源站声明的 freshness lifetime。
func (c *CDNProxy) jitteredTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 || c.ttlJitter <= 0 {
		return ttl
	}
	fraction := c.ttlJitter
	if fraction > 1 {
		fraction = 1
	}
	maxJitter := time.Duration(float64(ttl) * fraction)
	if maxJitter <= 0 {
		return ttl
	}
	return ttl - time.Duration(rand.Int63n(int64(maxJitter)+1))
}

func (c *CDNProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "PURGE" {
		c.handlePurge(w, r)
		return
	}
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" ||
		r.Header.Get("Cookie") != "" || r.Header.Get("Range") != "" ||
		r.Header.Get("If-Range") != "" ||
		requestDirective(r.Header.Get("Cache-Control"), "no-store") {
		c.forward(w, r)
		return
	}

	key := r.URL.RequestURI()
	forceRevalidate := requestDirective(r.Header.Get("Cache-Control"), "no-cache") ||
		requestDirective(r.Header.Get("Pragma"), "no-cache") ||
		requestDirective(r.Header.Get("Cache-Control"), "max-age=0")

	// Shared-store IO must stay outside the global mutex so one slow Redis call cannot block unrelated keys.
	stale, hasStale, cacheErr := c.getCache(r.Context(), key)
	if cacheErr != nil {
		hasStale = false
	}
	c.mu.Lock()
	if hasStale && !forceRevalidate {
		age := currentAge(stale)
		if stale.freshness > age {
			c.mu.Unlock()
			writeCached(w, r, stale)
			return
		}
		// 仅在源站明确声明 stale-while-revalidate 时，才允许过期后先返回旧对象。
		if stale.status >= 200 && stale.status < 300 &&
			stale.staleWhileRevalidate > 0 && age < stale.freshness+stale.staleWhileRevalidate {
			retryUntil := stale.retryAfter
			if localRetry := c.refreshRetryAfter[key]; localRetry.After(retryUntil) {
				retryUntil = localRetry
			}
			if time.Now().After(retryUntil) && !(c.locker != nil && c.cacheCircuitOpen()) {
				if _, refreshing := c.flights[key]; !refreshing {
					// Bound refreshes across distinct keys. If saturated, keep serving
					// stale within its permitted window and let a later request retry.
					select {
					case c.refreshSem <- struct{}{}:
						f := &flight{done: make(chan struct{})}
						c.flights[key] = f
						generation := c.generation
						go func() {
							defer func() { <-c.refreshSem }()
							c.refreshInBackground(key, stale, generation, f)
						}()
					default:
						// No background capacity: stale response remains available.
					}
				}
			}
			c.mu.Unlock()
			writeCached(w, r, stale)
			return
		}
		// 刷新失败后短暂退避，避免热点请求持续触发回源。
		if stale.status >= 200 && stale.status < 300 &&
			stale.staleIfError > 0 && age < stale.freshness+stale.staleIfError &&
			time.Now().Before(stale.retryAfter) {
			c.mu.Unlock()
			writeCached(w, r, stale)
			return
		}
	}
	if f, ok := c.flights[key]; ok {
		c.mu.Unlock()
		select {
		case <-r.Context().Done():
			return
		case <-f.done:
		}
		if f.err == nil {
			writeCached(w, r, f.entry)
			return
		}
		if f.response != nil {
			writeFlightResponse(w, f.response)
			return
		}
		// The leader streamed an oversized or unavailable response and could not
		// retain a bounded copy. Do not fan out another origin request per waiter.
		http.Error(w, "concurrent origin request failed; retry later", http.StatusBadGateway)
		return
	}
	f := &flight{done: make(chan struct{})}
	c.flights[key] = f
	requestGeneration := c.generation
	c.mu.Unlock()

	// Once this request becomes the per-key flight leader, its origin fetch is
	// shared work. Detach it from the first client's cancellation while retaining
	// request-scoped values, and bound it independently of all waiter lifetimes.
	taskCtx, cancelTask := context.WithTimeout(context.WithoutCancel(r.Context()), refreshTaskTimeout)
	defer cancelTask()
	r = r.Clone(taskCtx)

	var requestFence uint64
	coordinationUnavailable := false
	stopLeaseRenewal := func() {}
	leaseLost := func() bool { return false }
	if c.locker != nil && !c.cacheCircuitOpen() {
		fence, owner, release, peerEntry, peerHit, lockErr := c.acquireDistributedRefresh(taskCtx, key)
		if lockErr != nil {
			// Fall back to this process's flight and per-origin concurrency cap.
			// Other instances may fetch independently while shared coordination is down.
			requestFence = 0
			coordinationUnavailable = true
		} else if peerHit {
			c.mu.Lock()
			f.entry = peerEntry
			if c.flights[key] == f { delete(c.flights, key) }
			close(f.done)
			c.mu.Unlock()
			writeCached(w, r, peerEntry)
			return
		} else {
			requestFence = fence
			leaseCtx, stopRenewal, lost := c.startLeaseRenewal(taskCtx, key, owner, fence)
			stopLeaseRenewal = stopRenewal
			leaseLost = lost
			defer func() { stopLeaseRenewal(); release() }()
			r = r.Clone(leaseCtx)
		}
	}

	originReq := r.Clone(r.Context())
	originReq.Header = r.Header.Clone()
	if hasStale {
		if etag := stale.header.Get("ETag"); etag != "" {
			originReq.Header.Set("If-None-Match", etag)
		}
		if modified := stale.header.Get("Last-Modified"); modified != "" {
			originReq.Header.Set("If-Modified-Since", modified)
		}
	}

	rec := newResponseRecorder(w, maxCacheObjectBytes)
	c.forward(rec, originReq)

	// Stop and join renewal before deciding whether this cold-miss result may be
	// published. Cancellation alone is not the publication guard: a response can
	// race with lease loss, so explicitly suppress all shared-cache mutations.
	stopLeaseRenewal()
	if leaseLost() {
		coordinationUnavailable = true
		requestFence = 0
	}

	// 源站 5xx 或网络错误时，在 stale-if-error 窗口内回退到旧实体。
	if hasStale && stale.status >= 200 && stale.status < 300 &&
		stale.staleIfError > 0 && currentAge(stale) < stale.freshness+stale.staleIfError &&
		(rec.status == 0 || rec.status >= 500) {
		c.mu.Lock()
		if requestGeneration == c.generation {
			stale.retryAfter = time.Now().Add(time.Second)
			if requestFence > 0 { stale.fence = requestFence }
			if !coordinationUnavailable {
				_ = c.setCacheLocked(context.Background(), key, stale, requestGeneration)
			}
		}
		f.entry = stale
		if c.flights[key] == f {
			delete(c.flights, key)
		}
		close(f.done)
		c.mu.Unlock()
		writeCached(w, r, stale)
		return
	}

	if rec.status == http.StatusNotModified && hasStale && !rec.tooLarge {
		fallbackTTL := c.ttl
		if stale.status == http.StatusNotFound {
			fallbackTTL = c.negativeTTL
		}
		refreshed := refreshCachedEntry(stale, rec.header, fallbackTTL)
		if stale.status == http.StatusNotFound && refreshed.freshness > c.negativeTTL {
			refreshed.freshness = c.negativeTTL
		}
		refreshed.freshness = c.jitteredTTL(refreshed.freshness)
		if requestFence > 0 { refreshed.fence = requestFence }
		c.mu.Lock()
		// 304 更新后的元数据仍必须满足缓存规则；否则只复用本次响应，
		// 不再把该对象留在共享缓存中。
		if requestGeneration == c.generation && !coordinationUnavailable && refreshed.freshness > currentAge(refreshed) && cacheable(refreshed.header) {
			_ = c.setCacheLocked(context.Background(), key, refreshed, requestGeneration)
		} else if requestGeneration == c.generation && !coordinationUnavailable {
			_ = c.deleteCacheLocked(context.Background(), key, requestGeneration)
		}
		f.entry = refreshed
		if c.flights[key] == f {
			delete(c.flights, key)
		}
		close(f.done)
		c.mu.Unlock()
		writeCached(w, r, refreshed)
		return
	}

	if rec.tooLarge {
		rec.flush(w)
		f.err = errors.New("response exceeds cache object limit")
	} else if rec.status == 0 {
		f.err = errors.New("origin returned no response")
		rec.flush(w)
	} else {
		fallbackTTL := c.ttl
		if rec.status == http.StatusNotFound {
			// 负缓存仅用于短暂缓存 404，防止不存在资源被反复回源。
			fallbackTTL = c.negativeTTL
		}
		entry := buildCacheEntry(rec, fallbackTTL)
		if rec.status == http.StatusNotFound && entry.freshness > c.negativeTTL {
			entry.freshness = c.negativeTTL
		}
		entry.freshness = c.jitteredTTL(entry.freshness)
		if requestFence > 0 { entry.fence = requestFence }
		cacheableStatus := rec.status != http.StatusPartialContent &&
			((rec.status >= 200 && rec.status < 300) || rec.status == http.StatusNotFound)
		if cacheableStatus && entry.freshness > 0 && cacheable(rec.header) {
			f.entry = entry
		} else {
			f.err = errors.New("response is not cacheable")
			// Retain only the already-buffered bounded response so all waiters
			// observe the same origin result without issuing duplicate requests.
			if !rec.tooLarge && rec.status != 0 {
				f.response = &flightResponse{
					status: rec.status,
					header: rec.header.Clone(),
					body:   append([]byte(nil), rec.body...),
				}
			}
		}
		rec.flush(w)
	}

	c.mu.Lock()
	if f.err == nil && requestGeneration == c.generation {
		if c.store == nil {
			if len(c.cache) >= maxCacheEntries {
				if _, exists := c.cache[key]; !exists {
					for oldKey := range c.cache { delete(c.cache, oldKey); break }
				}
			}
			c.cache[key] = f.entry
		} else if !coordinationUnavailable {
			_ = c.setCacheLocked(context.Background(), key, f.entry, requestGeneration)
		}
	} else if f.err != nil && hasStale && requestGeneration == c.generation && !coordinationUnavailable {
		// 仅当期间没有发生 Purge 时，才清理旧实体；不能误删 Purge 后的新缓存。
		_ = c.deleteCacheLocked(context.Background(), key, requestGeneration)
	}
	if c.flights[key] == f {
		delete(c.flights, key)
	}
	close(f.done)
	c.mu.Unlock()
}

// handlePurge 支持精确清除和路径前缀清除。生产环境必须在路由层增加鉴权与审计。
func (c *CDNProxy) handlePurge(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/cdn/" || r.URL.Path == "/cdn" {
		http.Error(w, "PURGE requires a cache URL", http.StatusBadRequest)
		return
	}
	scope := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Purge-Scope")))
	if scope != "" && scope != "exact" && scope != "prefix" {
		http.Error(w, "X-Purge-Scope must be exact or prefix", http.StatusBadRequest)
		return
	}
	prefix := scope == "prefix"
	target := r.URL.RequestURI()
	if prefix {
		target = r.URL.Path
	}
	removed, err := c.PurgeWithError(target, prefix)
	if err != nil {
		http.Error(w, "cache purge failed", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `{"removed":%d,"scope":"%s"}`, removed, map[bool]string{true:"prefix",false:"exact"}[prefix])
	fmt.Fprintln(w)
}

// Purge 保留原有签名；需要处理后端错误的调用方应使用 PurgeWithError。
func (c *CDNProxy) Purge(target string, prefix bool) int {
	removed, _ := c.PurgeWithError(target, prefix)
	return removed
}

// PurgeWithError 删除精确 URL 或路径前缀，并向调用方返回共享存储错误。
func (c *CDNProxy) PurgeWithError(target string, prefix bool) (int, error) {
	c.mu.Lock()
	c.generation++
	base := strings.TrimSuffix(target, "/")
	for key := range c.refreshRetryAfter {
		path := strings.SplitN(key, "?", 2)[0]
		if key == target || (prefix && (path == base || strings.HasPrefix(path, base+"/"))) {
			delete(c.refreshRetryAfter, key)
		}
	}
	if prefix {
		for key := range c.flights {
			path := strings.SplitN(key, "?", 2)[0]
			if path == base || strings.HasPrefix(path, base+"/") {
				delete(c.flights, key)
			}
		}
	} else {
		delete(c.flights, target)
	}
	if c.store == nil {
		removed := 0
		for key := range c.cache {
			match := key == target
			if prefix {
				path := strings.SplitN(key, "?", 2)[0]
				match = path == base || strings.HasPrefix(path, base+"/")
			}
			if match {
				delete(c.cache, key)
				removed++
			}
		}
		c.mu.Unlock()
		return removed, nil
	}
	c.mu.Unlock()
	c.storeMu.Lock()
	defer c.storeMu.Unlock()
	return c.store.Purge(context.Background(), target, prefix)
}

func refreshCachedEntry(old cacheEntry, validationHeaders http.Header, fallbackTTL time.Duration) cacheEntry {
	merged := old.header.Clone()
	for _, name := range []string{
		"Cache-Control", "Expires", "ETag", "Last-Modified", "Date", "Age", "Vary",
		"Warning",
	} {
		if values, ok := validationHeaders[http.CanonicalHeaderKey(name)]; ok {
			merged.Del(name)
			for _, value := range values {
				merged.Add(name, value)
			}
		}
	}
	now := time.Now()
	initialAge := time.Duration(0)
	if raw := merged.Get("Age"); raw != "" {
		if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds > 0 {
			initialAge = time.Duration(seconds) * time.Second
		}
	}
	lifetime := cacheLifetime(merged, now, fallbackTTL)
	merged.Del("Age")
	return cacheEntry{
		status: old.status, header: merged, body: old.body,
		storedAt: now, freshness: lifetime,
		staleWhileRevalidate: staleWhileRevalidateLifetime(merged),
		staleIfError: staleIfErrorLifetime(merged),
		initialAge: initialAge,
	}
}

func buildCacheEntry(rec *responseRecorder, fallbackTTL time.Duration) cacheEntry {
	now := time.Now()
	header := rec.header.Clone()
	initialAge := time.Duration(0)
	if age, err := strconv.Atoi(header.Get("Age")); err == nil && age > 0 {
		initialAge = time.Duration(age) * time.Second
	}

	lifetime := cacheLifetime(header, now, fallbackTTL)
	header.Del("Age")
	return cacheEntry{
		status: rec.status, header: header, body: append([]byte(nil), rec.body...),
		storedAt: now, freshness: lifetime,
		staleWhileRevalidate: staleWhileRevalidateLifetime(header),
		staleIfError: staleIfErrorLifetime(header),
		initialAge: initialAge,
	}
}

func cacheLifetime(h http.Header, now time.Time, fallback time.Duration) time.Duration {
	directives := parseDirectives(h.Get("Cache-Control"))
	if _, ok := directives["no-store"]; ok {
		return 0
	}
	if _, ok := directives["no-cache"]; ok {
		return 0
	}
	if raw, ok := directives["s-maxage"]; ok {
		if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds >= 0 {
			return time.Duration(seconds) * time.Second
		}
		return 0
	}
	if raw, ok := directives["max-age"]; ok {
		if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds >= 0 {
			return time.Duration(seconds) * time.Second
		}
		return 0
	}
	if raw := h.Get("Expires"); raw != "" {
		expires, err := http.ParseTime(raw)
		if err != nil {
			return 0
		}
		base := now
		if date := h.Get("Date"); date != "" {
			if parsed, parseErr := http.ParseTime(date); parseErr == nil {
				base = parsed
			}
		}
		return expires.Sub(base)
	}
	return fallback
}


func staleWhileRevalidateLifetime(h http.Header) time.Duration {
	return cacheExtensionLifetime(h, "stale-while-revalidate")
}

func staleIfErrorLifetime(h http.Header) time.Duration {
	return cacheExtensionLifetime(h, "stale-if-error")
}

func cacheExtensionLifetime(h http.Header, name string) time.Duration {
	raw, ok := parseDirectives(h.Get("Cache-Control"))[name]
	if !ok {
		return 0
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// refreshInBackground 在后台执行一次条件回源。刷新失败时保留旧对象，
// 但只在 stale-while-revalidate 窗口内继续向客户端提供旧对象。
func (c *CDNProxy) refreshInBackground(key string, stale cacheEntry, generation uint64, f *flight) {
	taskCtx, cancel := context.WithTimeout(context.Background(), refreshTaskTimeout)
	defer cancel()
	ctx := taskCtx
	leaseLost := func() bool { return false }
	stopRenewal := func() {}
	discardStale := false
	leaseHeld := c.locker == nil
	var requestFence uint64
	release := func(){}
	if c.locker != nil {
		if c.cacheCircuitOpen() {
			f.err = errCacheBackendCircuitOpen
		}
		owner, ownerErr := newRefreshOwnerToken()
		if f.err != nil {
			// The cache backend circuit opened after scheduling; skip the lease command.
		} else if ownerErr != nil {
			f.err = ownerErr
		} else {
			leaseCtx, leaseCancel := context.WithTimeout(ctx, 2*time.Second)
			fence, acquired, acquireErr := c.locker.AcquireFenced(leaseCtx, key, owner, c.refreshLeaseTTL())
			leaseCancel()
			if acquireErr != nil {
				f.err = acquireErr
			} else if acquired {
				leaseHeld = true
				requestFence = fence
				leaseCtx, stop, lost := c.startLeaseRenewal(ctx, key, owner, fence)
				stopRenewal = stop
				leaseLost = lost
				ctx = leaseCtx
				release = func() {
					stopRenewal()
					releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer releaseCancel()
					_, _ = c.locker.ReleaseFencedIfOwner(releaseCtx, key, owner, fence)
				}
			} else {
				f.err = errors.New("another CDN instance owns the refresh lease")
			}
		}
	}
	var req *http.Request
	var err error
	if f.err == nil {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, "http://cache.local"+key, nil)
	} else {
		err = f.err
	}
	if err == nil {
		if etag := stale.header.Get("ETag"); etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		if modified := stale.header.Get("Last-Modified"); modified != "" {
			req.Header.Set("If-Modified-Since", modified)
		}
		rec := newResponseRecorder(httptest.NewRecorder(), maxCacheObjectBytes)
		c.forward(rec, req)
		// Stop and join renewal before cache publication. A failed renewal
		// cancels the request and marks this result as unauthorized.
		stopRenewal()
		switch {
		case rec.status == http.StatusNotModified:
			f.entry = refreshCachedEntry(stale, rec.header, c.ttl)
			f.entry.freshness = c.jitteredTTL(f.entry.freshness)
			if f.entry.freshness <= 0 || !cacheable(f.entry.header) {
				f.err = errors.New("revalidated response is not cacheable")
				discardStale = true
			}
		case !rec.tooLarge && rec.status != http.StatusPartialContent &&
			((rec.status >= 200 && rec.status < 300) || rec.status == http.StatusNotFound):
			fallbackTTL := c.ttl
			if rec.status == http.StatusNotFound {
				fallbackTTL = c.negativeTTL
			}
			f.entry = buildCacheEntry(rec, fallbackTTL)
			if rec.status == http.StatusNotFound && f.entry.freshness > c.negativeTTL {
				f.entry.freshness = c.negativeTTL
			}
			f.entry.freshness = c.jitteredTTL(f.entry.freshness)
			if f.entry.freshness <= 0 || !cacheable(rec.header) {
				f.err = errors.New("background response is not cacheable")
				discardStale = true
			}
		default:
			f.err = errors.New("background refresh failed")
			if rec.status >= 200 && rec.status < 400 {
				discardStale = true
			}
		}
		// Evaluate lease state after classifying the response. A response that
		// raced with lease loss must neither publish nor evict shared cache data.
		if leaseLost() || taskCtx.Err() != nil {
			f.err = errors.New("background refresh lease lost or task deadline exceeded")
			discardStale = false
			leaseHeld = false
		}
	} else {
		f.err = err
	}

	if requestFence > 0 && f.err == nil { f.entry.fence = requestFence }
	if requestFence > 0 && f.err != nil { stale.fence = requestFence }
	c.mu.Lock()
	if f.err == nil && generation == c.generation {
		delete(c.refreshRetryAfter, key)
		if c.store == nil {
			if len(c.cache) >= maxCacheEntries { if _, exists := c.cache[key]; !exists { for oldKey := range c.cache { delete(c.cache, oldKey); break } } }
			c.cache[key] = f.entry
		} else { _ = c.setCacheLocked(context.Background(), key, f.entry, generation) }
	} else if discardStale && generation == c.generation {
		delete(c.refreshRetryAfter, key)
		_ = c.deleteCacheLocked(context.Background(), key, generation)
	} else if f.err != nil && generation == c.generation {
		// 协调失败时无法安全写入共享缓存；用本地退避避免每个请求立即重试租约。
		now := time.Now()
		for retryKey, until := range c.refreshRetryAfter {
			if !until.After(now) {
				delete(c.refreshRetryAfter, retryKey)
			}
		}
		if len(c.refreshRetryAfter) >= maxCacheEntries {
			for retryKey := range c.refreshRetryAfter {
				delete(c.refreshRetryAfter, retryKey)
				break
			}
		}
		c.refreshRetryAfter[key] = now.Add(time.Second)
		if leaseHeld {
		// 刷新失败时保留旧实体，并设置短暂退避。
			stale.retryAfter = time.Now().Add(time.Second)
			_ = c.setCacheLocked(context.Background(), key, stale, generation)
		}
	}
	// Finish cache publication before releasing the lease. Keep this local
	// flight registered until the owner-checked release completes, preventing
	// this instance from starting another refresh while the old lease is held.
	c.mu.Unlock()
	release()

	c.mu.Lock()
	// PURGE may run while release is in flight; do not return an invalidated
	// refresh result to waiters.
	if generation != c.generation {
		f.err = errors.New("background refresh invalidated by purge")
	}
	if c.flights[key] == f {
		delete(c.flights, key)
	}
	close(f.done)
	c.mu.Unlock()
}

func parseDirectives(value string) map[string]string {
	result := make(map[string]string)
	for _, part := range strings.Split(value, ",") {
		name, raw, hasValue := strings.Cut(strings.TrimSpace(part), "=")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if hasValue {
			result[name] = strings.Trim(strings.TrimSpace(raw), "\"" )
		} else {
			result[name] = ""
		}
	}
	return result
}

func requestDirective(value, name string) bool {
	_, ok := parseDirectives(value)[strings.ToLower(name)]
	return ok
}

func currentAge(e cacheEntry) time.Duration {
	age := e.initialAge + time.Since(e.storedAt)
	if age < 0 {
		return 0
	}
	return age
}

func writeCached(w http.ResponseWriter, r *http.Request, e cacheEntry) {
	for k, values := range e.header {
		for _, v := range values {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Age", strconv.FormatInt(int64(currentAge(e)/time.Second), 10))
	if etag := e.header.Get("ETag"); etag != "" && ifNoneMatch(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(e.status)
	_, _ = w.Write(e.body)
}

func ifNoneMatch(headerValue, etag string) bool {
	if strings.TrimSpace(headerValue) == "" {
		return false
	}
	for _, candidate := range strings.Split(headerValue, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" {
			return true
		}
		if strings.TrimPrefix(candidate, "W/") == strings.TrimPrefix(etag, "W/") {
			return true
		}
	}
	return false
}

// writeFlightResponse replays a bounded, non-cacheable leader response to
// same-key waiters. It deliberately bypasses cache semantics such as Age and validators.
func writeFlightResponse(w http.ResponseWriter, response *flightResponse) {
	for key, values := range response.header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(response.status)
	if len(response.body) > 0 {
		_, _ = w.Write(response.body)
	}
}

type responseRecorder struct {
	header   http.Header
	body     []byte
	status   int
	maxBytes int
	tooLarge bool
	dst      http.ResponseWriter
	flushed  bool
}

func newResponseRecorder(dst http.ResponseWriter, maxBytes int) *responseRecorder {
	return &responseRecorder{header: make(http.Header), maxBytes: maxBytes, dst: dst}
}

func (r *responseRecorder) Header() http.Header { return r.header }

func (r *responseRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *responseRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.flushed {
		return r.dst.Write(p)
	}
	if len(r.body)+len(p) <= r.maxBytes {
		r.body = append(r.body, p...)
		return len(p), nil
	}
	r.tooLarge = true
	r.body = append(r.body, p...)
	r.flush(r.dst)
	return len(p), nil
}

func (r *responseRecorder) flush(dst http.ResponseWriter) {
	if r.flushed {
		return
	}
	for key, values := range r.header {
		for _, value := range values {
			dst.Header().Add(key, value)
		}
	}
	status := r.status
	if status == 0 {
		status = http.StatusOK
	}
	dst.WriteHeader(status)
	if len(r.body) > 0 {
		_, _ = dst.Write(r.body)
	}
	r.body = nil
	r.dst = dst
	r.flushed = true
}

func (c *CDNProxy) forward(w http.ResponseWriter, r *http.Request) {
	// MaxConnsPerHost limits transport connections, not necessarily concurrent
	// HTTP/2 streams. Reserve a per-origin request slot and skip saturated peers.
	o, release, err := c.pool.PickAvailable(r.Context())
	if err != nil {
		if r.Context().Err() == nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		}
		return
	}
	defer release()
	proxy := httputil.NewSingleHostReverseProxy(o.target)
	proxy.Transport = c.pool.transport
	original := proxy.Director
	proxy.Director = func(req *http.Request) {
		original(req)
		req.URL.Path = strings.TrimPrefix(req.URL.Path, "/cdn")
		if req.URL.Path == "" {
			req.URL.Path = "/"
		}
		req.Host = o.target.Host
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
		// A downstream disconnect/cancellation is not evidence that the origin is unhealthy.
		// Transport timeouts (for example ResponseHeaderTimeout) remain origin failures.
		if req.Context().Err() == nil && !errors.Is(proxyErr, context.Canceled) && !errors.Is(proxyErr, context.DeadlineExceeded) {
			o.recordHealthResult(false)
		}
		http.Error(rw, "origin unavailable", http.StatusBadGateway)
	}
	proxy.ServeHTTP(w, r)
}

func cacheable(h http.Header) bool {
	directives := parseDirectives(h.Get("Cache-Control"))
	if h.Get("Set-Cookie") != "" || h.Get("Vary") != "" {
		// 当前教学缓存尚未实现 Vary 维度的 cache key，包含 Vary: * 在内一律绕过。
		return false
	}
	if _, ok := directives["no-store"]; ok {
		return false
	}
	if _, ok := directives["private"]; ok {
		return false
	}
	if _, ok := directives["no-cache"]; ok {
		return false
	}
	return true
}
