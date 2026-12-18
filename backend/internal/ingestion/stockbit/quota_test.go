package stockbit

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestEnvIntDefaults(t *testing.T) {
	t.Setenv("QUOTA_TEST_MISSING", "")
	if got := envInt("QUOTA_TEST_MISSING", 1350); got != 1350 {
		t.Fatalf("missing env: got %d", got)
	}
	t.Setenv("QUOTA_TEST_BAD", "abc")
	if got := envInt("QUOTA_TEST_BAD", 850); got != 850 {
		t.Fatalf("bad env: got %d", got)
	}
	t.Setenv("QUOTA_TEST_OK", "500")
	if got := envInt("QUOTA_TEST_OK", 850); got != 500 {
		t.Fatalf("valid env: got %d", got)
	}
}

func TestQuotaKeysMatchPython(t *testing.T) {
	q := &Quota{mode: "utc_daily"}
	if !strings.HasPrefix(q.dailyKey(), "stockbit:quota:") {
		t.Fatalf("daily key = %q", q.dailyKey())
	}
	if len(q.dailyKey()) != len("stockbit:quota:2006-01-02") {
		t.Fatalf("daily key shape = %q", q.dailyKey())
	}
	if !strings.HasPrefix(q.dailyDoneKey(), "stockbit:daily_done:") {
		t.Fatalf("daily done key = %q", q.dailyDoneKey())
	}
	if got := utcDate(); len(got) != 10 {
		t.Fatalf("utc date = %q", got)
	}
}

func TestQuotaFailOpenWithoutRedis(t *testing.T) {
	t.Setenv("REDIS_URL", "this is not a url")
	q := NewQuota()
	if q.rdb != nil {
		t.Fatal("expected nil redis client for invalid URL")
	}
	ok, reason := q.CanConsume(context.Background(), "daily", 1)
	if !ok || reason != "redis_unavailable_fail_open" {
		t.Fatalf("got (%v, %q)", ok, reason)
	}
	if q.Used(context.Background()) != 0 || q.Remaining(context.Background()) != q.cap {
		t.Fatal("used/remaining wrong on fail-open")
	}
	if q.IsExhausted(context.Background()) {
		t.Fatal("exhausted must be false on fail-open")
	}
	// MarkExhausted must be a no-op, not a panic.
	q.MarkExhausted(context.Background(), "test")
	q.MarkDailyDone(context.Background())
	_ = q.Close()
}

func TestQuotaConfigFromEnv(t *testing.T) {
	t.Setenv("REDIS_URL", "this is not a url")
	t.Setenv("QUOTA_MODE", "rolling")
	t.Setenv("QUOTA_HARD_CAP", "100")
	t.Setenv("QUOTA_DAILY_RESERVE", "40")
	t.Setenv("QUOTA_ROLLING_WINDOW_SEC", "120")
	q := NewQuota()
	if q.mode != "rolling" || q.cap != 100 || q.reserve != 40 || q.window != 120*time.Second {
		t.Fatalf("config = %+v", q)
	}
}

func TestSecondsUntilReset(t *testing.T) {
	q := &Quota{mode: "utc_daily"}
	d := q.secondsUntilReset()
	if d < time.Minute || d > 25*time.Hour {
		t.Fatalf("reset TTL = %v", d)
	}
}
