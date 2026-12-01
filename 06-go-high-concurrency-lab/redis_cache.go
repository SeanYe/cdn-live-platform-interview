package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// CacheStore 是 CDN 缓存的共享存储边界。
type CacheStore interface {
	Get(ctx context.Context, key string) (cacheEntry, bool, error)
	Set(ctx context.Context, key string, entry cacheEntry, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Purge(ctx context.Context, target string, prefix bool) (int, error)
}

type redisCacheEntry struct {
	Status int
	Header map[string][]string
	Body []byte
	StoredAt time.Time
	Freshness time.Duration
	StaleWhileRevalidate time.Duration
	StaleIfError time.Duration
	RetryAfter time.Time
	InitialAge time.Duration
	Fence uint64
}

// RedisCacheStore 将缓存实体存入 Redis；Set 的 TTL 应传入剩余 freshness。
type RedisCacheStore struct {
	Client RedisRefreshLocker
	KeyPrefix string
}

func (s *RedisCacheStore) prefix() string {
	prefix := s.KeyPrefix
	if prefix == "" { return "cdn:cache:" }
	return prefix
}

func (s *RedisCacheStore) redisKey(key string) string {
	return s.prefix() + key
}

func (s *RedisCacheStore) Get(ctx context.Context, key string) (cacheEntry, bool, error) {
	if strings.TrimSpace(key) == "" { return cacheEntry{}, false, errors.New("cache key is required") }
	value, err := s.Client.command(ctx, "GET", s.redisKey(key))
	if err != nil { return cacheEntry{}, false, err }
	if value == nil { return cacheEntry{}, false, nil }
	raw, ok := value.(string)
	if !ok { return cacheEntry{}, false, ErrRedisLockProtocol }
	var dto redisCacheEntry
	if err := json.Unmarshal([]byte(raw), &dto); err != nil { return cacheEntry{}, false, err }
	header := make(map[string][]string, len(dto.Header))
	for k, values := range dto.Header { header[k] = append([]string(nil), values...) }
	return cacheEntry{status:dto.Status, header:header, body:append([]byte(nil), dto.Body...), storedAt:dto.StoredAt, freshness:dto.Freshness, staleWhileRevalidate:dto.StaleWhileRevalidate, staleIfError:dto.StaleIfError, retryAfter:dto.RetryAfter, initialAge:dto.InitialAge, fence:dto.Fence}, true, nil
}

func (s *RedisCacheStore) Set(ctx context.Context, key string, entry cacheEntry, ttl time.Duration) error {
	if strings.TrimSpace(key) == "" || ttl <= 0 { return errors.New("cache key and positive TTL are required") }
	dto := redisCacheEntry{Status:entry.status, Header:entry.header, Body:entry.body, StoredAt:entry.storedAt, Freshness:entry.freshness, StaleWhileRevalidate:entry.staleWhileRevalidate, StaleIfError:entry.staleIfError, RetryAfter:entry.retryAfter, InitialAge:entry.initialAge, Fence:entry.fence}
	payload, err := json.Marshal(dto)
	if err != nil { return err }
	ms := ttl.Milliseconds()
	if ms < 1 { ms = 1 }
	value, err := s.Client.command(ctx, "SET", s.redisKey(key), string(payload), "PX", strconv.FormatInt(ms, 10))
	if err != nil { return err }
	if value != "OK" { return ErrRedisLockProtocol }
	return nil
}

const setFencedCacheScript = `
if redis.call("GET", KEYS[2]) == ARGV[1] then
  redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
  return 1
end
return 0
`

// SetFenced accepts a cache write only while its fencing number is still current.
// The fence key is deliberately persistent: expiring it could revive an old owner.
func (s *RedisCacheStore) SetFenced(ctx context.Context, key string, entry cacheEntry, ttl time.Duration, fence uint64) error {
	if fence == 0 { return errors.New("positive fencing number is required") }
	if strings.TrimSpace(key) == "" || ttl <= 0 { return errors.New("cache key and positive TTL are required") }
	entry.fence = fence
	dto := redisCacheEntry{Status:entry.status, Header:entry.header, Body:entry.body, StoredAt:entry.storedAt, Freshness:entry.freshness, StaleWhileRevalidate:entry.staleWhileRevalidate, StaleIfError:entry.staleIfError, RetryAfter:entry.retryAfter, InitialAge:entry.initialAge, Fence:fence}
	payload, err := json.Marshal(dto)
	if err != nil { return err }
	ms := ttl.Milliseconds()
	if ms < 1 { ms = 1 }
	value, err := s.Client.command(ctx, "EVAL", setFencedCacheScript, "2",
		s.redisKey(key), s.prefix()+"__fence__:"+key,
		strconv.FormatUint(fence, 10), string(payload), strconv.FormatInt(ms, 10))
	if err != nil { return err }
	n, ok := value.(int64)
	if !ok { return ErrRedisLockProtocol }
	if n != 1 { return errors.New("stale cache write rejected by fencing token") }
	return nil
}

func (s *RedisCacheStore) Delete(ctx context.Context, key string) error {
	if strings.TrimSpace(key) == "" { return errors.New("cache key is required") }
	_, err := s.Client.command(ctx, "DEL", s.redisKey(key))
	return err
}


const purgeCacheScript = `
local removed = 0
local cursor = "0"
local prefix = ARGV[1]
local scope = ARGV[2]
local target = ARGV[3]
local fencePrefix = prefix .. "__fence__:"
local lockPrefix = prefix .. "__lock__:"
local function matches(path)
  if scope == "exact" then return path == target end
  path = string.match(path, "^[^?]*")
  if target == "/" then return string.sub(path, 1, 1) == "/" end
  return path == target or string.sub(path, 1, string.len(target) + 1) == target .. "/"
end
repeat
  local result = redis.call("SCAN", cursor, "MATCH", prefix .. "*", "COUNT", 200)
  cursor = result[1]
  for _, key in ipairs(result[2]) do
    local suffix = string.sub(key, string.len(prefix) + 1)
    if string.sub(key, 1, string.len(fencePrefix)) == fencePrefix then
      local path = string.sub(key, string.len(fencePrefix) + 1)
      if matches(path) then redis.call("INCR", key) end
    elseif string.sub(key, 1, string.len(lockPrefix)) == lockPrefix then
      local path = string.sub(key, string.len(lockPrefix) + 1)
      if matches(path) then redis.call("DEL", key) end
    elseif matches(suffix) then
      removed = removed + redis.call("DEL", key)
      local fenceKey = fencePrefix .. suffix
      if redis.call("EXISTS", fenceKey) == 0 then redis.call("INCR", fenceKey) end
    end
  end
until cursor == "0"
return removed
`

func (s *RedisCacheStore) Purge(ctx context.Context, target string, prefix bool) (int, error) {
	if strings.TrimSpace(target) == "" { return 0, errors.New("purge target is required") }
	scope := "exact"
	if prefix { scope = "prefix"; target = strings.SplitN(target, "?", 2)[0] }
	value, err := s.Client.command(ctx, "EVAL", purgeCacheScript, "0", s.redisKey(""), scope, target)
	if err != nil { return 0, err }
	n, ok := value.(int64)
	if !ok { return 0, ErrRedisLockProtocol }
	return int(n), nil
}

// RemainingFreshness 返回剩余新鲜时间。
func RemainingFreshness(entry cacheEntry) time.Duration {
	remaining := entry.freshness - currentAge(entry)
	if remaining < 0 { return 0 }
	return remaining
}

// RemainingStorageLifetime 在 freshness 之外保留 SWR/SIE 窗口，
// 否则 Redis 会在刚过期时删除对象，导致 stale fallback 无法工作。
func RemainingStorageLifetime(entry cacheEntry) time.Duration {
	keepFor := entry.freshness
	if entry.freshness + entry.staleWhileRevalidate > keepFor { keepFor = entry.freshness + entry.staleWhileRevalidate }
	if entry.freshness + entry.staleIfError > keepFor { keepFor = entry.freshness + entry.staleIfError }
	remaining := keepFor - currentAge(entry)
	if remaining < 0 { return 0 }
	return remaining
}
