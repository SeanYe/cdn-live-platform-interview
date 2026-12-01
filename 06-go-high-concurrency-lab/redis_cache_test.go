package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRedisCacheStoreRoundTripAndDelete(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	defer ln.Close()
	data := map[string]string{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil { return }
			go func(c net.Conn) {
				defer c.Close()
				reader := bufio.NewReader(c)
				for {
					args, err := readCommandRESP(reader)
					if err != nil { return }
					switch strings.ToUpper(args[0]) {
					case "SET": data[args[1]] = args[2]; _, _ = c.Write([]byte("+OK\r\n"))
					case "GET":
						if value, ok := data[args[1]]; ok { _, _ = c.Write([]byte("$"+strconv.Itoa(len(value))+"\r\n"+value+"\r\n")) } else { _, _ = c.Write([]byte("$-1\r\n")) }
					case "DEL": delete(data, args[1]); _, _ = c.Write([]byte(":1\r\n"))
					default: _, _ = c.Write([]byte("-unsupported command\r\n"))
					}
				}
			}(conn)
		}
	}()
	store := &RedisCacheStore{Client:RedisRefreshLocker{Address:ln.Addr().String()}, KeyPrefix:"test:"}
	ctx := context.Background()
	entry := cacheEntry{status:200, header:map[string][]string{"Etag":{"v1"}}, body:[]byte("payload"), storedAt:time.Now(), freshness:time.Minute, staleWhileRevalidate:5*time.Second, initialAge:time.Second}
	if err := store.Set(ctx, "/asset.js", entry, 30*time.Second); err != nil { t.Fatal(err) }
	got, ok, err := store.Get(ctx, "/asset.js")
	if err != nil || !ok { t.Fatalf("Get: ok=%v err=%v", ok, err) }
	if got.status != entry.status || string(got.body) != string(entry.body) || got.header.Get("Etag") != "v1" || got.staleWhileRevalidate != entry.staleWhileRevalidate { t.Fatalf("round trip mismatch: %#v", got) }
	if err := store.Delete(ctx, "/asset.js"); err != nil { t.Fatal(err) }
	if _, ok, err := store.Get(ctx, "/asset.js"); err != nil || ok { t.Fatalf("expected deleted key, ok=%v err=%v", ok, err) }
}

func TestRemainingFreshnessNeverNegative(t *testing.T) {
	entry := cacheEntry{storedAt:time.Now().Add(-2*time.Second), freshness:time.Second}
	if got := RemainingFreshness(entry); got != 0 { t.Fatalf("expected zero remaining freshness, got %v", got) }
}

func readCommandRESP(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil { return nil, err }
	if len(line) < 3 || line[0] != '*' { return nil, ErrRedisLockProtocol }
	count, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil { return nil, err }
	args := make([]string, count)
	for i := range args {
		line, err = r.ReadString('\n')
		if err != nil { return nil, err }
		if len(line) < 3 || line[0] != '$' { return nil, ErrRedisLockProtocol }
		n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil { return nil, err }
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil { return nil, err }
		args[i] = string(buf[:n])
	}
	return args, nil
}

func TestReadRESPRejectsOversizedBulkString(t *testing.T) {
	_, err := readRESP(bufio.NewReader(strings.NewReader("$16777217\r\n")))
	if !errors.Is(err, ErrRedisLockProtocol) { t.Fatalf("expected protocol error for oversized bulk string, got %v", err) }
}

func TestReadRESPRequiresCRLF(t *testing.T) {
	_, err := readRESP(bufio.NewReader(strings.NewReader("+OK\n")))
	if !errors.Is(err, ErrRedisLockProtocol) { t.Fatalf("expected protocol error for malformed line ending, got %v", err) }
}

func TestRedisCommandCancellationInterruptsSocketRead(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	defer ln.Close()
	requestRead := make(chan struct{})
	releaseServer := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil { return }
		defer conn.Close()
		if _, err := readCommandRESP(bufio.NewReader(conn)); err != nil { return }
		close(requestRead)
		<-releaseServer
	}()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	client := RedisRefreshLocker{Address:ln.Addr().String(), IOTimeout:5*time.Second}
	go func() { _, err := client.command(ctx, "PING"); result <- err }()
	select { case <-requestRead: case <-time.After(time.Second): t.Fatal("server did not receive Redis command") }
	cancel()
	select {
	case err := <-result: if !errors.Is(err, context.Canceled) { t.Fatalf("expected context cancellation, got %v", err) }
	case <-time.After(time.Second): t.Fatal("Redis command did not stop after context cancellation")
	}
	close(releaseServer)
}

func TestRedisCommandRequiresOKForAuthAndSelect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil { return }
		defer conn.Close()
		_, _ = readCommandRESP(bufio.NewReader(conn))
		_, _ = conn.Write([]byte(":1\r\n"))
	}()
	client := RedisRefreshLocker{Address:ln.Addr().String(), Password:"secret"}
	if _, err := client.command(context.Background(), "PING"); !errors.Is(err, ErrRedisLockProtocol) { t.Fatalf("expected AUTH response type validation error, got %v", err) }
}
