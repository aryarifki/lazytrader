package cts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// File is one entry in the Creative Trader manifest.
type File struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Date  string `json:"date"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

// Manifest is the CTS daily bundle manifest.
type Manifest struct {
	Generated string `json:"generated"`
	Files     []File `json:"files"`
}

// Client fetches CTS data (public CSV bundle).
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

const ctsUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36"

// NewClient builds a CTS client with a browser User-Agent.
func NewClient(baseURL string) *Client {
	return &Client{
		BaseURL: baseURL,
		HTTP:    &http.Client{Timeout: 45 * time.Second},
	}
}

// isChallenge detects Imunify360/Cloudflare anti-bot HTML pages.
func isChallenge(b []byte) bool {
	n := len(b)
	if n > 2048 {
		n = 2048
	}
	s := strings.ToLower(string(b[:n]))
	for _, m := range []string{"one moment", "just a moment", "mohon tunggu", "verifikasi permintaan"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// camoucatFetch is the logged fallback path: fetch with a real Camoucat browser
// (passes the JS challenge naturally) via tools/cts_camoucat_fetch.py.
func camoucatFetch(ctx context.Context, rawURL string) ([]byte, error) {
	py := os.Getenv("CTS_CAMOUCAT_PYTHON")
	if py == "" {
		py = "/root/.hermes/tools/camoucat-venv/bin/python"
	}
	script := os.Getenv("CTS_CAMOUCAT_SCRIPT")
	if script == "" {
		script = "/root/lazytrader/tools/cts_camoucat_fetch.py"
	}
	tmp, err := os.CreateTemp("", "cts-camoucat-*")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)
	cmd := exec.CommandContext(ctx, py, script, "url", rawURL, tmpName)
	cmd.Env = append(os.Environ(), "CAMOUCAT_TELEMETRY=0")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("camoucat fetch %s: %w: %s", rawURL, err, snippet(out.Bytes()))
	}
	body, err := os.ReadFile(tmpName)
	if err != nil {
		return nil, err
	}
	log.Printf("[CTS] fallback camoucat OK: %s (%d bytes)", rawURL, len(body))
	return body, nil
}

func (c *Client) fetchPlain(ctx context.Context, rawURL string) ([]byte, int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("User-Agent", ctsUserAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	ct := resp.Header.Get("Content-Type")
	if rerr != nil {
		return nil, resp.StatusCode, ct, rerr
	}
	if resp.StatusCode != http.StatusOK {
		return body, resp.StatusCode, ct, fmt.Errorf("CTS HTTP %d content-type=%q body=%q",
			resp.StatusCode, ct, snippet(body))
	}
	return body, resp.StatusCode, ct, nil
}

func (c *Client) get(ctx context.Context, name string, out any) error {
	rawURL := c.BaseURL + name
	body, status, ct, ferr := c.fetchPlain(ctx, rawURL)
	if ferr == nil && isChallenge(body) {
		ferr = fmt.Errorf("CTS %s: challenge HTML content-type=%q body=%q", name, ct, snippet(body))
	}
	if ferr == nil && out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			ferr = fmt.Errorf("CTS %s: invalid JSON content-type=%q body=%q: %w",
				name, ct, snippet(body), err)
		}
	}
	if ferr == nil {
		return nil
	}
	log.Printf("[CTS] HTTP biasa gagal untuk %s (status=%d ct=%q err=%v); fallback camoucat", rawURL, status, ct, ferr)
	cb, cerr := camoucatFetch(ctx, rawURL)
	if cerr != nil {
		return fmt.Errorf("%v; %w", ferr, cerr)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(cb, out); err != nil {
		return fmt.Errorf("CTS %s (camoucat): invalid JSON: %w body=%q", name, err, snippet(cb))
	}
	return nil
}

func snippet(b []byte) string {
	s := strings.TrimSpace(strings.ReplaceAll(string(b), "\n", " "))
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}

// FetchRaw downloads any CTS URL with plain HTTP, falling back loudly to the
// Camoucat browser when the anti-bot challenge page is returned.
func FetchRaw(ctx context.Context, rawURL string) ([]byte, error) {
	c := NewClient("")
	body, status, ct, ferr := c.fetchPlain(ctx, rawURL)
	if ferr == nil && isChallenge(body) {
		ferr = fmt.Errorf("CTS: challenge HTML content-type=%q body=%q", ct, snippet(body))
	}
	if ferr == nil {
		return body, nil
	}
	log.Printf("[CTS] HTTP biasa gagal untuk %s (status=%d ct=%q err=%v); fallback camoucat", rawURL, status, ct, ferr)
	cb, cerr := camoucatFetch(ctx, rawURL)
	if cerr != nil {
		return nil, fmt.Errorf("%v; %w", ferr, cerr)
	}
	return cb, nil
}

// FetchManifest downloads manifest.json with cache-busting query.
func (c *Client) FetchManifest(ctx context.Context) (*Manifest, error) {
	var m Manifest
	url := fmt.Sprintf("manifest.json?t=%d", time.Now().Unix())
	if err := c.get(ctx, url, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// DailyFiles returns daily files sorted oldest -> newest.
func (m *Manifest) DailyFiles() []File {
	out := make([]File, 0, len(m.Files))
	for _, f := range m.Files {
		if f.Kind == "daily" {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// FetchCSV downloads one CSV file by name.
func (c *Client) FetchCSV(ctx context.Context, name string) ([]byte, error) {
	rawURL := c.BaseURL + name
	body, status, ct, ferr := c.fetchPlain(ctx, rawURL)
	if ferr == nil && isChallenge(body) {
		ferr = fmt.Errorf("CTS %s: challenge HTML content-type=%q body=%q", name, ct, snippet(body))
	}
	if ferr == nil {
		return body, nil
	}
	log.Printf("[CTS] HTTP biasa gagal untuk %s (status=%d ct=%q err=%v); fallback camoucat", rawURL, status, ct, ferr)
	cb, cerr := camoucatFetch(ctx, rawURL)
	if cerr != nil {
		return nil, fmt.Errorf("%v; %w", ferr, cerr)
	}
	return cb, nil
}
