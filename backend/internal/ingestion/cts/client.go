package cts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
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

// NewClient builds a CTS client with a browser User-Agent.
func NewClient(baseURL string) *Client {
	return &Client{
		BaseURL: baseURL,
		HTTP:    &http.Client{Timeout: 45 * time.Second},
	}
}

func (c *Client) get(ctx context.Context, name string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+name, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "+
		"(KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("CTS %s: HTTP %d", name, resp.StatusCode)
	}
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+name, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "+
		"(KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CTS %s: HTTP %d", name, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}
