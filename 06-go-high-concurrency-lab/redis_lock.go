package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalidLockRequest = errors.New("Redis lock key, token and positive TTL are required")
	ErrRedisLockProtocol = errors.New("unexpected Redis RESP response")
)

const maxRedisRESPBulkBytes = 16 << 20

const releaseLockScript = `if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0`

const acquireFencedLockScript = `
if redis.call("EXISTS", KEYS[1]) == 0 then
  local fence = redis.call("INCR", KEYS[2])
  local token = ARGV[2] .. ":" .. tostring(fence)
  redis.call("PSETEX", KEYS[1], ARGV[1], token)
  return fence
end
return 0
`

const renewFencedLockScript = `
local token = ARGV[1] .. ":" .. ARGV[2]
if redis.call("GET", KEYS[1]) == token then
  return redis.call("PEXPIRE", KEYS[1], ARGV[3])
end
return 0
`

const releaseFencedLockScript = `
local token = ARGV[1] .. ":" .. ARGV[2]
if redis.call("GET", KEYS[1]) == token then
  return redis.call("DEL", KEYS[1])
end
return 0
`

// FencedRefreshLocker extends lease ownership with a monotonic fencing number.
type FencedRefreshLocker interface {
	AcquireFenced(ctx context.Context, key, owner string, ttl time.Duration) (uint64, bool, error)
	RenewFencedIfOwner(ctx context.Context, key, owner string, fence uint64, ttl time.Duration) (bool, error)
	ReleaseFencedIfOwner(ctx context.Context, key, owner string, fence uint64) (bool, error)
}

// AcquireFenced increments a persistent per-key counter only when the lease is acquired.
// The Redis key prefix must match RedisCacheStore.KeyPrefix.
func (r *RedisRefreshLocker) AcquireFenced(ctx context.Context, key, owner string, ttl time.Duration) (uint64, bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(owner) == "" || ttl <= 0 {
		return 0, false, ErrInvalidLockRequest
	}
	ms := ttl.Milliseconds()
	if ms < 1 { ms = 1 }
	prefix := r.KeyPrefix
	if prefix == "" { prefix = "cdn:cache:" }
	value, err := r.command(ctx, "EVAL", acquireFencedLockScript, "2",
		prefix+"__lock__:"+key, prefix+"__fence__:"+key,
		strconv.FormatInt(ms, 10), owner)
	if err != nil { return 0, false, err }
	n, ok := value.(int64)
	if !ok { return 0, false, ErrRedisLockProtocol }
	if n == 0 { return 0, false, nil }
	return uint64(n), true, nil
}


// RenewFencedIfOwner extends a lease only while the exact owner and fence still hold it.
func (r *RedisRefreshLocker) RenewFencedIfOwner(ctx context.Context, key, owner string, fence uint64, ttl time.Duration) (bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(owner) == "" || fence == 0 || ttl <= 0 {
		return false, ErrInvalidLockRequest
	}
	ms := ttl.Milliseconds()
	if ms < 1 { ms = 1 }
	prefix := r.KeyPrefix
	if prefix == "" { prefix = "cdn:cache:" }
	value, err := r.command(ctx, "EVAL", renewFencedLockScript, "1",
		prefix+"__lock__:"+key, owner, strconv.FormatUint(fence, 10), strconv.FormatInt(ms, 10))
	if err != nil { return false, err }
	n, ok := value.(int64)
	if !ok { return false, ErrRedisLockProtocol }
	return n == 1, nil
}

func (r *RedisRefreshLocker) ReleaseFencedIfOwner(ctx context.Context, key, owner string, fence uint64) (bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(owner) == "" || fence == 0 {
		return false, ErrInvalidLockRequest
	}
	prefix := r.KeyPrefix
	if prefix == "" { prefix = "cdn:cache:" }
	value, err := r.command(ctx, "EVAL", releaseFencedLockScript, "1",
		prefix+"__lock__:"+key, owner, strconv.FormatUint(fence, 10))
	if err != nil { return false, err }
	n, ok := value.(int64)
	if !ok { return false, ErrRedisLockProtocol }
	return n == 1, nil
}

// RefreshLocker coordinates refresh ownership across CDN instances.
type RefreshLocker interface {
	Acquire(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	ReleaseIfOwner(ctx context.Context, key, token string) (bool, error)
}

// RedisRefreshLocker uses SET NX PX and token-checked Lua release.
// It opens one connection per operation to avoid adding a client dependency;
// production deployments should use a pooled Redis client.
type RedisRefreshLocker struct {
	Address string
	Password string
	DB int
	KeyPrefix string
	DialTimeout time.Duration
	IOTimeout time.Duration
}

func (r *RedisRefreshLocker) Acquire(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(token) == "" || ttl <= 0 {
		return false, ErrInvalidLockRequest
	}
	ms := ttl.Milliseconds()
	if ms < 1 { ms = 1 }
	value, err := r.command(ctx, "SET", r.KeyPrefix+key, token, "NX", "PX", strconv.FormatInt(ms, 10))
	if err != nil { return false, err }
	if value == nil { return false, nil }
	s, ok := value.(string)
	if !ok || s != "OK" { return false, ErrRedisLockProtocol }
	return true, nil
}

func (r *RedisRefreshLocker) ReleaseIfOwner(ctx context.Context, key, token string) (bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(token) == "" {
		return false, ErrInvalidLockRequest
	}
	value, err := r.command(ctx, "EVAL", releaseLockScript, "1", r.KeyPrefix+key, token)
	if err != nil { return false, err }
	n, ok := value.(int64)
	if !ok { return false, ErrRedisLockProtocol }
	return n == 1, nil
}

func (r *RedisRefreshLocker) command(ctx context.Context, args ...string) (any, error) {
	if r.Address == "" { return nil, errors.New("Redis address is required") }
	dialTimeout := r.DialTimeout
	if dialTimeout <= 0 { dialTimeout = time.Second }
	ioTimeout := r.IOTimeout
	if ioTimeout <= 0 { ioTimeout = time.Second }
	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", r.Address)
	if err != nil { return nil, err }
	defer conn.Close()
	// A context without a deadline must still interrupt an in-flight socket operation.
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()
	if err := ctx.Err(); err != nil { return nil, err }
	deadline := time.Now().Add(ioTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) { deadline = d }
	if err := conn.SetDeadline(deadline); err != nil { return nil, err }
	reader := bufio.NewReader(conn)
	if r.Password != "" {
		if err := writeRESP(conn, "AUTH", r.Password); err != nil { return nil, contextOrError(ctx, err) }
		if err := expectRedisOK(reader); err != nil { return nil, contextOrError(ctx, err) }
	}
	if r.DB != 0 {
		if err := writeRESP(conn, "SELECT", strconv.Itoa(r.DB)); err != nil { return nil, contextOrError(ctx, err) }
		if err := expectRedisOK(reader); err != nil { return nil, contextOrError(ctx, err) }
	}
	if err := writeRESP(conn, args...); err != nil { return nil, contextOrError(ctx, err) }
	value, err := readRESP(reader)
	if err != nil { return nil, contextOrError(ctx, err) }
	return value, nil
}

func contextOrError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil { return ctxErr }
	return err
}

func expectRedisOK(r *bufio.Reader) error {
	value, err := readRESP(r)
	if err != nil { return err }
	if value != "OK" { return ErrRedisLockProtocol }
	return nil
}

func writeRESP(w io.Writer, args ...string) error {
	if _, err := fmt.Fprintf(w, "*%d\r\n", len(args)); err != nil { return err }
	for _, arg := range args {
		if _, err := fmt.Fprintf(w, "$%d\r\n", len(arg)); err != nil { return err }
		if _, err := io.WriteString(w, arg+"\r\n"); err != nil { return err }
	}
	return nil
}

func readRESP(r *bufio.Reader) (any, error) {
	prefix, err := r.ReadByte()
	if err != nil { return nil, err }
	lineBytes, err := r.ReadSlice('\n')
	if err != nil { return nil, err }
	if len(lineBytes) < 2 || lineBytes[len(lineBytes)-2] != '\r' { return nil, ErrRedisLockProtocol }
	line := string(lineBytes[:len(lineBytes)-2])
	switch prefix {
	case '+':
		return line, nil
	case '-':
		return nil, errors.New("Redis: " + line)
	case ':':
		return strconv.ParseInt(line, 10, 64)
	case '$':
		n, err := strconv.Atoi(line)
		if err != nil { return nil, err }
		if n == -1 { return nil, nil }
		if n < 0 || n > maxRedisRESPBulkBytes { return nil, ErrRedisLockProtocol }
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil { return nil, err }
		if string(buf[n:]) != "\r\n" { return nil, ErrRedisLockProtocol }
		return string(buf[:n]), nil
	default:
		return nil, ErrRedisLockProtocol
	}
}
