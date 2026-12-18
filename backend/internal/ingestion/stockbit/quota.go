package stockbit

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Quota guard mirroring SMtracker src/idx_bandarmology/stockbit_quota.py.
// Redis keys are IDENTICAL so Go and Python share one cross-process budget.
const (
	DefaultHardCap  = 1350
	DefaultReserve  = 850
	DefaultWindow   = 18 * time.Hour
	dailyTTL        = 26 * time.Hour
	exhaustedKey    = "stockbit:quota_exhausted"
	rollingKey      = "stockbit:quota:rolling"
	dailyKeyPrefix  = "stockbit:quota:"
	dailyDonePrefix = "stockbit:daily_done:"
)

// Quota fails open when Redis is unavailable, matching the Python guard.
type Quota struct {
	rdb     redis.UniversalClient
	mode    string // "utc_daily" (default) or "rolling"
	cap     int
	reserve int
	window  time.Duration
}

func envInt(name string, def int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// NewQuota builds a guard from env. Missing/invalid REDIS_URL yields a nil
// client so every method fails open (matches stockbit_quota.py).
func NewQuota() *Quota {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("QUOTA_MODE")))
	if mode != "rolling" {
		mode = "utc_daily"
	}
	q := &Quota{
		mode:    mode,
		cap:     maxInt(1, envInt("QUOTA_HARD_CAP", DefaultHardCap)),
		reserve: maxInt(0, envInt("QUOTA_DAILY_RESERVE", DefaultReserve)),
		window:  time.Duration(maxInt(60, envInt("QUOTA_ROLLING_WINDOW_SEC", int(DefaultWindow/time.Second)))) * time.Second,
	}
	url := strings.TrimSpace(os.Getenv("REDIS_URL"))
	if url == "" {
		url = "redis://localhost:6379/0"
	}
	opt, err := redis.ParseURL(url)
	if err == nil {
		q.rdb = redis.NewClient(opt)
	}
	return q
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (q *Quota) Close() error {
	if q.rdb != nil {
		return q.rdb.Close()
	}
	return nil
}

func utcDate() string { return time.Now().UTC().Format("2006-01-02") }

func (q *Quota) dailyKey() string     { return dailyKeyPrefix + utcDate() }
func (q *Quota) dailyDoneKey() string { return dailyDonePrefix + utcDate() }

func isWIBWeekend() bool {
	w := time.Now().In(time.FixedZone("WIB", 7*3600)).Weekday()
	return w == time.Saturday || w == time.Sunday
}

func (q *Quota) secondsUntilReset() time.Duration {
	now := time.Now().UTC()
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 5, 0, 0, time.UTC)
	d := next.Sub(now)
	if d < time.Minute {
		return time.Minute
	}
	return d
}

// IsExhausted reads the cross-process exhausted flag.
func (q *Quota) IsExhausted(ctx context.Context) bool {
	if q.rdb == nil {
		return false
	}
	v, err := q.rdb.Get(ctx, exhaustedKey).Result()
	return err == nil && v != ""
}

// MarkExhausted sets the flag with UTC-reset TTL (or 30 min in rolling mode).
func (q *Quota) MarkExhausted(ctx context.Context, reason string) {
	if q.rdb == nil {
		return
	}
	ttl := 30 * time.Minute
	if q.mode == "utc_daily" {
		ttl = q.secondsUntilReset()
	}
	_ = q.rdb.Set(ctx, exhaustedKey, "1", ttl).Err()
	_ = reason // reason is reported by caller, never logged as a secret
}

func (q *Quota) MarkDailyDone(ctx context.Context) {
	if q.rdb == nil {
		return
	}
	_ = q.rdb.Set(ctx, q.dailyDoneKey(), "1", dailyTTL).Err()
}

func (q *Quota) isDailyDone(ctx context.Context) bool {
	if q.rdb == nil {
		return false
	}
	v, err := q.rdb.Get(ctx, q.dailyDoneKey()).Result()
	return err == nil && v != ""
}

// Used returns the current request count within the active window.
func (q *Quota) Used(ctx context.Context) int {
	if q.rdb == nil {
		return 0
	}
	if q.mode == "rolling" {
		cutoff := time.Now().Add(-q.window).UnixNano() / 1e9
		_ = q.rdb.ZRemRangeByScore(ctx, rollingKey, "0", fmt.Sprintf("%.6f", float64(cutoff))).Err()
		n, err := q.rdb.ZCard(ctx, rollingKey).Result()
		if err != nil {
			return 0
		}
		return int(n)
	}
	v, err := q.rdb.Get(ctx, q.dailyKey()).Int()
	if err != nil {
		return 0
	}
	return v
}

// Record consumes `count` requests and returns the new used count.
func (q *Quota) Record(ctx context.Context, count int) int {
	if q.rdb == nil || count <= 0 {
		return q.Used(ctx)
	}
	if q.mode == "rolling" {
		now := time.Now()
		score := float64(now.UnixNano()) / 1e9
		member := fmt.Sprintf("%.6f:%d", score, now.UnixNano())
		_ = q.rdb.ZAdd(ctx, rollingKey, redis.Z{Score: score, Member: member}).Err()
		_ = q.rdb.Expire(ctx, rollingKey, q.window+time.Hour).Err()
		return int(q.rdb.ZCard(ctx, rollingKey).Val())
	}
	used, err := q.rdb.IncrBy(ctx, q.dailyKey(), int64(count)).Result()
	if err == nil && used == int64(count) {
		_ = q.rdb.Expire(ctx, q.dailyKey(), dailyTTL).Err()
	}
	return int(used)
}

// Remaining reports budget left under the hard cap (never negative).
func (q *Quota) Remaining(ctx context.Context) int {
	r := q.cap - q.Used(ctx)
	if r < 0 {
		return 0
	}
	return r
}

// CanConsume checks the budget before a request. role is "daily" (only hard
// cap) or "backfill" (also protected by the 850-request daily reserve on
// weekdays until daily_done is set).
func (q *Quota) CanConsume(ctx context.Context, role string, count int) (bool, string) {
	if q.rdb == nil {
		return true, "redis_unavailable_fail_open"
	}
	if q.IsExhausted(ctx) {
		return false, "quota_exhausted"
	}
	used := q.Used(ctx)
	if used+count > q.cap {
		return false, fmt.Sprintf("hard_cap_reached (%d/%d)", used, q.cap)
	}
	if role == "backfill" && !isWIBWeekend() && !q.isDailyDone(ctx) {
		backfillCap := maxInt(0, q.cap-q.reserve)
		if used+count > backfillCap {
			return false, fmt.Sprintf("daily_reserve_protected (%d/%d, reserve=%d)",
				used, backfillCap, q.reserve)
		}
	}
	return true, "ok"
}
