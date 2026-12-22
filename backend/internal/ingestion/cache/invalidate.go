// Package cache invalidates the terminal Redis cache after ingestion without
// ever calling FLUSHDB/FLUSHALL (port of tools/redis_safe_purge.py).
package cache

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// ProtectedPrefixes are runtime state keys that must never be purged.
var ProtectedPrefixes = []string{"rate_limit:", "setting:"}

// IsProtected reports whether key (with or without prefix) is protected.
func IsProtected(key, prefix string) bool {
	unprefixed := key
	if prefix != "" {
		unprefixed = strings.TrimPrefix(key, prefix)
	}
	for _, p := range ProtectedPrefixes {
		if strings.HasPrefix(key, p) || strings.HasPrefix(unprefixed, p) {
			return true
		}
	}
	return false
}

// Result is the purge outcome.
type Result struct {
	OK        bool   `json:"ok"`
	Scanned   int    `json:"scanned"`
	Deleted   int    `json:"deleted"`
	Protected int    `json:"protected"`
	DryRun    bool   `json:"dry_run"`
	Error     string `json:"error,omitempty"`
}

// Invalidate purges every key matching pattern via SCAN + UNLINK. It never uses
// FLUSHDB/FLUSHALL and always skips ProtectedPrefixes.
func Invalidate(ctx context.Context, client *redis.Client, prefix, pattern string, dryRun bool) Result {
	res := Result{OK: true, DryRun: dryRun}
	if client == nil {
		res.OK = false
		res.Error = "redis client unavailable"
		return res
	}
	if pattern == "" {
		pattern = "*"
	}
	scanPattern := prefix + pattern
	var cursor uint64
	var batch []string
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if dryRun {
			res.Deleted += len(batch)
			batch = batch[:0]
			return
		}
		n, err := client.Unlink(ctx, batch...).Result()
		if err != nil {
			res.OK = false
			res.Error = err.Error()
		} else {
			res.Deleted += int(n)
		}
		batch = batch[:0]
	}
	for {
		keys, next, err := client.Scan(ctx, cursor, scanPattern, 500).Result()
		if err != nil {
			res.OK = false
			res.Error = err.Error()
			return res
		}
		res.Scanned += len(keys)
		for _, k := range keys {
			if IsProtected(k, prefix) {
				res.Protected++
				continue
			}
			batch = append(batch, k)
			if len(batch) >= 200 {
				flush()
			}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	flush()
	return res
}

// RefreshL1 calls the loopback cache refresh endpoint of the running server,
// clearing both InvestOwl and Terminal L1 caches so fresh queries are served
// immediately after ingestion instead of waiting for TTL expiry.
func RefreshL1(ctx context.Context, baseURL string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/v1/terminal/cache/refresh", nil)
	if err != nil {
		return 0, err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.StatusCode, fmt.Errorf("cache refresh status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.StatusCode, nil
}

// Open connects to Redis with short timeouts. Returns nil when unreachable so
// callers can degrade gracefully instead of failing the pipeline.
func Open(host string, port, db int) *redis.Client {
	if host == "" {
		host = "127.0.0.1"
	}
	client := redis.NewClient(&redis.Options{
		Addr:         hostPort(host, port),
		DB:           db,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil
	}
	return client
}

func hostPort(host string, port int) string {
	if port <= 0 {
		port = 6379
	}
	return host + ":" + itoa(port)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
