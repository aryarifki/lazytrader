package idx

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

const baseURL = "https://www.idx.co.id/primary"

const userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var fingerprints = []utls.ClientHelloID{
	utls.HelloChrome_120,
	utls.HelloChrome_131,
	utls.HelloChrome_133,
}

var navHeaders = map[string]string{
	"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
	"Accept-Language":           "id-ID,id;q=0.9,en-US;q=0.8,en;q=0.7",
	"Sec-Fetch-Dest":            "document",
	"Sec-Fetch-Mode":            "navigate",
	"Sec-Fetch-Site":            "none",
	"Sec-Fetch-User":            "?1",
	"Upgrade-Insecure-Requests": "1",
	"User-Agent":                userAgent,
}

var apiHeaders = map[string]string{
	"Accept":          "application/json, text/plain, */*",
	"Accept-Language": "id-ID,id;q=0.9,en-US;q=0.8,en;q=0.7",
	"Origin":          "https://www.idx.co.id",
	"Referer":         "https://www.idx.co.id/id/market-data",
	"User-Agent":      userAgent,
}

// Client is a Cloudflare-friendly IDX HTTP client (browser TLS fingerprint + cookie warm-up).
type Client struct {
	http     *http.Client
	jar      http.CookieJar
	profile  int
	lastCall time.Time
	minGap   time.Duration // jeda minimum antar-request; default 350 ms
}

// SetRate menurunkan laju request menjadi <= perMin per menit (pacing jujur
// ADENDUM 3, tanpa rotasi IP). Nilai <= 0 mengembalikan default 350 ms.
func (c *Client) SetRate(perMin float64) {
	if perMin <= 0 {
		c.minGap = 350 * time.Millisecond
		return
	}
	c.minGap = time.Duration(60.0 / perMin * float64(time.Second))
}

// NewClient warms a fresh session. It tries every fingerprint until the homepage returns 200.
func NewClient(ctx context.Context) (*Client, error) {
	var lastErr error
	for attempt := 0; attempt < len(fingerprints)*2; attempt++ {
		c, err := newSession(fingerprints[attempt%len(fingerprints)])
		if err != nil {
			lastErr = err
			continue
		}
		if err := c.warmUp(ctx); err == nil {
			c.profile = attempt % len(fingerprints)
			return c, nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no fingerprint available")
	}
	return nil, fmt.Errorf("idx warm-up failed: %w", lastErr)
}

// NewClientWithRate membangun session hangat lalu menurunkan laju request ke
// perMin per menit (pacing anggaran ADENDUM 3, tanpa proxy/rotasi IP).
func NewClientWithRate(ctx context.Context, perMin float64) (*Client, error) {
	c, err := NewClient(ctx)
	if err != nil {
		return nil, err
	}
	c.SetRate(perMin)
	return c, nil
}

func newSession(hello utls.ClientHelloID) (*Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	dial := func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
		raw, err := (&net.Dialer{Timeout: 20 * time.Second}).DialContext(ctx, network, addr)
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
	return &Client{
		http:   &http.Client{Jar: jar, Timeout: 40 * time.Second, Transport: tr},
		jar:    jar,
		minGap: 350 * time.Millisecond,
	}, nil
}

func (c *Client) warmUp(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://www.idx.co.id/id/data-pasar/ringkasan-perdagangan/ringkasan-saham", nil)
	if err != nil {
		return err
	}
	for k, v := range navHeaders {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("warm-up status %d", resp.StatusCode)
	}
	time.Sleep(700 * time.Millisecond)
	return nil
}

// rotate builds a new session with the next fingerprint and warms it.
func (c *Client) rotate(ctx context.Context) error {
	c.profile = (c.profile + 1) % len(fingerprints)
	next, err := newSession(fingerprints[c.profile])
	if err != nil {
		return err
	}
	if err := next.warmUp(ctx); err != nil {
		return err
	}
	c.http = next.http
	c.jar = next.jar
	return nil
}

func (c *Client) throttle() {
	if !c.lastCall.IsZero() {
		if wait := c.minGap - time.Since(c.lastCall); wait > 0 {
			time.Sleep(wait)
		}
	}
	c.lastCall = time.Now()
}

// FetchJSON GETs an IDX primary endpoint and returns the decoded object.
func (c *Client) FetchJSON(ctx context.Context, endpoint string, params url.Values) (map[string]any, error) {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		c.throttle()
		u := baseURL + endpoint
		if len(params) > 0 {
			u += "?" + params.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range apiHeaders {
			req.Header.Set(k, v)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(2 * time.Second)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		switch resp.StatusCode {
		case http.StatusOK:
			if strings.Contains(string(body), "Just a moment") {
				lastErr = errors.New("cloudflare challenge")
				_ = c.rotate(ctx)
				continue
			}
			var out map[string]any
			dec := json.NewDecoder(strings.NewReader(string(body)))
			dec.UseNumber()
			if err := dec.Decode(&out); err != nil {
				lastErr = fmt.Errorf("decode %s: %w", endpoint, err)
				continue
			}
			return out, nil
		case http.StatusForbidden:
			lastErr = fmt.Errorf("403 on %s", endpoint)
			if err := c.rotate(ctx); err != nil {
				lastErr = fmt.Errorf("403 on %s (rotate: %v)", endpoint, err)
			}
		case http.StatusTooManyRequests:
			lastErr = fmt.Errorf("429 on %s", endpoint)
			time.Sleep(time.Duration(10*(attempt+1)) * time.Second)
		default:
			lastErr = fmt.Errorf("HTTP %d on %s", resp.StatusCode, endpoint)
			time.Sleep(time.Second)
		}
	}
	return nil, lastErr
}

// Download fetches a raw file (e.g. EREP PDF) using the warmed session cookies.
func (c *Client) Download(ctx context.Context, rawURL string) ([]byte, error) {
	headers := map[string]string{
		"Accept":          "application/pdf,*/*",
		"Accept-Language": "id-ID,id;q=0.9,en-US;q=0.8,en;q=0.7",
		"Referer":         "https://www.idx.co.id/id/market-data",
		"User-Agent":      userAgent,
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		c.throttle()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(2 * time.Second)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode == http.StatusOK {
			if strings.Contains(string(body[:minInt(len(body), 2048)]), "Just a moment") {
				lastErr = errors.New("cloudflare challenge on download")
				_ = c.rotate(ctx)
				continue
			}
			return body, nil
		}
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			lastErr = fmt.Errorf("HTTP %d download", resp.StatusCode)
			_ = c.rotate(ctx)
			continue
		}
		lastErr = fmt.Errorf("HTTP %d download", resp.StatusCode)
		time.Sleep(time.Duration(2*(attempt+1)) * time.Second)
	}
	return nil, lastErr
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// dataRows extracts the "data" array.
func dataRows(obj map[string]any) []map[string]any {
	raw, ok := obj["data"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func num(v any) *float64 {
	switch x := v.(type) {
	case nil:
		return nil
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return nil
		}
		return &f
	case float64:
		return &x
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(x, ",", ""))
		if s == "" || s == "-" {
			return nil
		}
		var f float64
		if _, err := fmt.Sscanf(s, "%f", &f); err != nil {
			return nil
		}
		return &f
	default:
		return nil
	}
}

func numInt(v any) *int64 {
	f := num(v)
	if f == nil {
		return nil
	}
	n := int64(*f)
	return &n
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}
