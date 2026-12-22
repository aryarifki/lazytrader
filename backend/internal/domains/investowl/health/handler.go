package health

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/core/httpx"
	"github.com/jackc/pgx/v5/pgxpool"
)

const latestDateCacheTTL = 5 * time.Second

// Handler serves InvestOwl and Terminal healthcheck endpoints.
type Handler struct {
	DB *pgxpool.Pool

	mu        sync.Mutex
	now       func() time.Time
	fetch     func(context.Context) (*time.Time, error)
	cacheSet  bool
	cached    *time.Time
	cacheExp  time.Time
	queryRuns int
}

func (h *Handler) currentTime() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *Handler) latestDate(ctx context.Context) (*time.Time, error) {
	if h.fetch != nil {
		return h.fetch(ctx)
	}
	var d *time.Time
	if err := h.DB.QueryRow(ctx, `SELECT MAX(date) FROM public.broker_flow`).Scan(&d); err != nil {
		return nil, err
	}
	return d, nil
}

// cachedLatestDate returns the max broker_flow date, cached for latestDateCacheTTL.
func (h *Handler) cachedLatestDate(ctx context.Context) (*time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cacheSet && h.currentTime().Before(h.cacheExp) {
		return h.cached, nil
	}
	d, err := h.latestDate(ctx)
	if err != nil {
		return nil, err
	}
	h.cacheSet = true
	h.cached = d
	h.cacheExp = h.currentTime().Add(latestDateCacheTTL)
	h.queryRuns++
	return d, nil
}

// InvestowlHealth mirrors GET /api/health -> {"status":"healthy","latest_date":...}.
func (h *Handler) InvestowlHealth(w http.ResponseWriter, r *http.Request) {
	latestDate, err := h.cachedLatestDate(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "Database health check failed")
		return
	}
	var formatted *string
	if latestDate != nil {
		s := latestDate.Format("2006-01-02")
		formatted = &s
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"status":      "healthy",
		"latest_date": formatted,
	})
}

// TerminalHealth mirrors GET /api/v1/terminal/health.
func (h *Handler) TerminalHealth(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"status":    "healthy",
		"service":   "lazytrader-fusion",
		"version":   "1.0.0",
		"timestamp": float64(time.Now().UnixNano()) / 1e9,
	})
}
