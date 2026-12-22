package health

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestInvestowlHealth_CachesLatestDateFiveSeconds(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	date := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	var calls int32

	h := &Handler{
		now: func() time.Time { return now },
		fetch: func(context.Context) (*time.Time, error) {
			atomic.AddInt32(&calls, 1)
			d := date
			return &d, nil
		},
	}

	get := func() string {
		rec := httptest.NewRecorder()
		h.InvestowlHealth(rec, httptest.NewRequest("GET", "/api/health", nil))
		if rec.Code != 200 {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Status     string  `json:"status"`
			LatestDate *string `json:"latest_date"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.LatestDate == nil {
			t.Fatal("latest_date null")
		}
		return *out.LatestDate
	}

	if got := get(); got != "2026-12-19" {
		t.Fatalf("latest_date=%q", got)
	}
	now = now.Add(4 * time.Second)
	if got := get(); got != "2026-12-19" {
		t.Fatalf("latest_date=%q", got)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("query ran %d times within TTL, want 1", n)
	}

	// Pipeline advances latest_date; after 5s TTL response reflects new date.
	date = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	now = now.Add(time.Second)
	if got := get(); got != "2026-12-20" {
		t.Fatalf("latest_date after pipeline=%q want 2026-12-20", got)
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("query ran %d times, want 2", n)
	}
}

func TestInvestowlHealth_ErrorNotCached(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var calls int32
	h := &Handler{
		now: func() time.Time { return now },
		fetch: func(context.Context) (*time.Time, error) {
			if atomic.AddInt32(&calls, 1) == 1 {
				return nil, errors.New("boom")
			}
			d := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
			return &d, nil
		},
	}
	rec := httptest.NewRecorder()
	h.InvestowlHealth(rec, httptest.NewRequest("GET", "/api/health", nil))
	if rec.Code != 500 {
		t.Fatalf("status=%d want 500", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.InvestowlHealth(rec, httptest.NewRequest("GET", "/api/health", nil))
	if rec.Code != 200 {
		t.Fatalf("retry status=%d want 200", rec.Code)
	}
}

func BenchmarkInvestowlHealth_Cached(b *testing.B) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	d := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	h := &Handler{
		now:   func() time.Time { return now },
		fetch: func(context.Context) (*time.Time, error) { return &d, nil },
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/health", nil)
	h.InvestowlHealth(rec, req) // warm cache
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.InvestowlHealth(rec, req)
	}
}
