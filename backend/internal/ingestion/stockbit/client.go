package stockbit

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

const baseURL = "https://exodus.stockbit.com"

const (
	maxSessionRequests = 120
	sessionMaxAge      = 5 * time.Minute
	mdCooldown         = 10 * time.Minute
	defaultRetries     = 3
)

var browserProfiles = []utls.ClientHelloID{
	utls.HelloChrome_131,
	utls.HelloChrome_120,
	utls.HelloChrome_133,
}

const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var apiHeaders = map[string]string{
	"Accept":             "application/json",
	"Accept-Language":    "id-ID,id;q=0.9,en-US;q=0.8,en;q=0.7",
	"Origin":             "https://stockbit.com",
	"Referer":            "https://stockbit.com/",
	"Sec-Fetch-Site":     "same-site",
	"Sec-Fetch-Mode":     "cors",
	"Sec-Fetch-Dest":     "empty",
	"User-Agent":         userAgent,
	"sec-ch-ua":          `"Chromium";v="131", "Not_A Brand";v="24"`,
	"sec-ch-ua-mobile":   "?0",
	"sec-ch-ua-platform": `"Windows"`,
}

// QuotaStopped is a safe-stop signal, never an error to retry.
type QuotaStopped struct {
	Reason    string
	Remaining int
}

func (e *QuotaStopped) Error() string {
	return fmt.Sprintf("quota guard stop: %s (remaining=%d)", e.Reason, e.Remaining)
}

// Stats is a request/rotation ledger. No token or secret is ever stored here.
type Stats struct {
	Requests        int64
	SilentThrottles int64
	Rotations       int64
	Retries         int64
}

// Client mirrors broker_api.py: bearer auth, browser TLS, rotating sessions,
// shared Redis quota, token bucket, marketdetectors-first with distribution fallback.
type Client struct {
	token     string
	mu        sync.Mutex
	http      *http.Client
	profile   int
	reqCount  int
	createdAt time.Time

	limiter *Limiter
	quota   *Quota
	mdCool  *Cooldown
	breaker *CircuitBreaker
	retries int
	stats   Stats
}

// NewClient builds a client. Empty token is read from BROKER_API_TOKEN.
func NewClient(token string, q *Quota, limiter *Limiter) (*Client, error) {
	if token == "" {
		token = strings.TrimSpace(envOr("BROKER_API_TOKEN", ""))
	}
	if len(token) > 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	if token == "" {
		return nil, errors.New("BROKER_API_TOKEN belum dikonfigurasi")
	}
	if q == nil {
		q = NewQuota()
	}
	if limiter == nil {
		limiter = NewLimiter(90)
	}
	return &Client{
		token:   token,
		quota:   q,
		limiter: limiter,
		mdCool:  &Cooldown{},
		breaker: &CircuitBreaker{},
		retries: defaultRetries,
	}, nil
}

func envOr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

func newSession(hello utls.ClientHelloID) (*http.Client, error) {
	dial := func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
		raw, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		host, _, _ := net.SplitHostPort(addr)
		cfg := &utls.Config{ServerName: host, NextProtos: []string{"h2", "http/1.1"}}
		u := utls.UClient(raw, cfg, hello)
		if err := u.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, err
		}
		return u, nil
	}
	tr := &http2.Transport{DialTLSContext: dial}
	return &http.Client{Timeout: 15 * time.Second, Transport: tr}, nil
}

func (c *Client) session() (*http.Client, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	expired := c.http == nil || c.reqCount >= maxSessionRequests || now.Sub(c.createdAt) >= sessionMaxAge
	rotated := false
	if expired {
		hello := browserProfiles[c.profile%len(browserProfiles)]
		c.profile++
		sess, err := newSession(hello)
		if err == nil {
			c.http = sess
			c.reqCount = 0
			c.createdAt = now
			rotated = true
			c.stats.Rotations++
		}
	}
	c.reqCount++
	return c.http, rotated
}

// rotate drops the active session so the next request opens a fresh one.
func (c *Client) rotate(reason string) {
	c.mu.Lock()
	c.http = nil
	c.reqCount = 0
	c.createdAt = time.Time{}
	c.stats.Rotations++
	c.mu.Unlock()
	_ = reason // never log secrets or full URLs
}

func (c *Client) Snapshot() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// Quota exposes the shared guard so a caller can report safe stops.
func (c *Client) Quota() *Quota { return c.quota }

// ReportBatch feeds a batch into the circuit breaker.
func (c *Client) ReportBatch(throttlePct, yieldPct float64) string {
	return c.breaker.Observe(throttlePct, yieldPct)
}

// EarlyStopped reports whether the circuit breaker tripped twice.
func (c *Client) EarlyStopped() bool { return c.breaker.EarlyStopped() }

// Get performs a quota-guarded, rate-limited GET and decodes JSON with numbers
// preserved as json.Number (no float coercion of broker values).
func (c *Client) Get(ctx context.Context, path string) (map[string]any, error) {
	var lastErr error
	for attempt := 0; attempt < c.retries; attempt++ {
		if err := c.limiter.Acquire(ctx); err != nil {
			return nil, err
		}
		ok, reason := c.quota.CanConsume(ctx, "daily", 1)
		if !ok {
			return nil, &QuotaStopped{Reason: reason, Remaining: c.quota.Remaining(ctx)}
		}
		c.quota.Record(ctx, 1)
		c.mu.Lock()
		c.stats.Requests++
		c.mu.Unlock()

		sess, _ := c.session()
		if sess == nil {
			return nil, errors.New("tidak bisa membuat sesi HTTP")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range apiHeaders {
			req.Header.Set(k, v)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)

		resp, err := sess.Do(req)
		if err != nil {
			lastErr = err
			c.rotate("transport_error")
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		switch resp.StatusCode {
		case http.StatusOK:
			var out map[string]any
			dec := json.NewDecoder(strings.NewReader(string(body)))
			dec.UseNumber()
			if err := dec.Decode(&out); err != nil {
				prefix := string(body)
				if len(prefix) > 120 {
					prefix = prefix[:120]
				}
				return nil, fmt.Errorf("decode %s: %w (body=%q)", path, err, prefix)
			}
			return out, nil
		case http.StatusTooManyRequests:
			c.mu.Lock()
			c.stats.Retries++
			c.mu.Unlock()
			c.rotate("http_429")
			wait := 10 * time.Second
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if n, err := strconv.Atoi(ra); err == nil && n > 0 {
					wait = time.Duration(n) * time.Second
				}
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
			lastErr = fmt.Errorf("HTTP 429 pada %s", path)
		default:
			return nil, fmt.Errorf("HTTP %d pada %s", resp.StatusCode, path)
		}
	}
	return nil, fmt.Errorf("gagal setelah %d percobaan: %w", c.retries, lastErr)
}

// DoJSON performs a quota-guarded, rate-limited JSON request with an explicit
// Authorization header and optional small request body. It is used by the
// monthly ownership port for the chart special-token flow without changing
// the default Get semantics.
func (c *Client) DoJSON(ctx context.Context, method, path, authHeader string, body []byte, extra map[string]string) (map[string]any, error) {
	var lastErr error
	for attempt := 0; attempt < c.retries; attempt++ {
		if err := c.limiter.Acquire(ctx); err != nil {
			return nil, err
		}
		ok, reason := c.quota.CanConsume(ctx, "daily", 1)
		if !ok {
			return nil, &QuotaStopped{Reason: reason, Remaining: c.quota.Remaining(ctx)}
		}
		c.quota.Record(ctx, 1)
		c.mu.Lock()
		c.stats.Requests++
		c.mu.Unlock()

		sess, _ := c.session()
		if sess == nil {
			return nil, errors.New("tidak bisa membuat sesi HTTP")
		}
		var rdr io.Reader
		if len(body) > 0 {
			rdr = strings.NewReader(string(body))
		}
		req, err := http.NewRequestWithContext(ctx, method, baseURL+path, rdr)
		if err != nil {
			return nil, err
		}
		for k, v := range apiHeaders {
			req.Header.Set(k, v)
		}
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		resp, err := sess.Do(req)
		if err != nil {
			lastErr = err
			c.rotate("transport_error")
			continue
		}
		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		switch resp.StatusCode {
		case http.StatusOK:
			var out map[string]any
			dec := json.NewDecoder(strings.NewReader(string(respBody)))
			dec.UseNumber()
			if err := dec.Decode(&out); err != nil {
				prefix := string(respBody)
				if len(prefix) > 120 {
					prefix = prefix[:120]
				}
				return nil, fmt.Errorf("decode %s: %w (body=%q)", path, err, prefix)
			}
			return out, nil
		case http.StatusTooManyRequests:
			c.mu.Lock()
			c.stats.Retries++
			c.mu.Unlock()
			c.rotate("http_429")
			wait := 10 * time.Second
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if n, err := strconv.Atoi(ra); err == nil && n > 0 {
					wait = time.Duration(n) * time.Second
				}
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
			lastErr = fmt.Errorf("HTTP 429 pada %s", path)
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("HTTP %d pada %s", resp.StatusCode, path)
		default:
			return nil, fmt.Errorf("HTTP %d pada %s", resp.StatusCode, path)
		}
	}
	return nil, fmt.Errorf("gagal setelah %d percobaan: %w", c.retries, lastErr)
}

// FetchMD tries marketdetectors first, then falls back to the distribution API.
// Silent throttle is detected when the response has no "from" key.
func (c *Client) FetchMD(ctx context.Context, sym, frm, to string) (map[string]any, error) {
	if !c.mdCool.Active() {
		path := fmt.Sprintf("/marketdetectors/%s?from=%s&to=%s", sym, frm, to)
		obj, err := c.Get(ctx, path)
		if err == nil {
			data := asObj(obj["data"])
			bs := asObj(data["broker_summary"])
			hasBrokers := len(asArr(bs["brokers_buy"])) > 0 || len(asArr(bs["brokers_sell"])) > 0
			_, hasFrom := data["from"]
			if hasFrom && hasBrokers {
				return data, nil
			}
			if !hasFrom {
				c.mdCool.Set(mdCooldown)
				c.mu.Lock()
				c.stats.SilentThrottles++
				c.mu.Unlock()
				c.rotate("silent_throttle")
			}
		}
	}
	// Retry pass: distribution intermittently returns empty by_value under
	// silent throttle. Rotate session and retry a small number of times.
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			c.rotate("empty_distribution_retry")
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		dist, err := c.Get(ctx, distributionPath(sym, frm, to))
		if err != nil {
			lastErr = err
			var qs *QuotaStopped
			if errors.As(err, &qs) {
				return nil, err // safe stop, never retry past quota
			}
			continue
		}
		if synth := SynthesizeMD(sym, dist, frm, to); synth != nil {
			return synth, nil
		}
		lastErr = errors.New("distribusi kosong")
	}
	return nil, lastErr
}

func distributionPath(sym, frm, to string) string {
	return fmt.Sprintf(
		"/order-trade/broker/distribution?date=&symbol=%s"+
			"&investor_type=INVESTOR_TYPE_ALL&market_board=MARKET_TYPE_REGULER"+
			"&data_type=BROKER_DISTRIBUTION_DATA_TYPE_VALUE&from=%s&to=%s",
		sym, frm, to)
}

func asObj(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func asArr(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

func num(v any) *float64 {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err == nil {
			return &f
		}
	case float64:
		return &x
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(x, ",", ""))
		if s == "" || s == "-" {
			return nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err == nil {
			return &f
		}
	}
	return nil
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}
