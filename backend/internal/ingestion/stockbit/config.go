package stockbit

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Priority is the label-eligible universe: watchlist + IDX80 constituents.
type Priority struct {
	Watchlist []string `json:"watchlist"`
	IDX80     []string `json:"idx80"`
}

// LoadPriority reads a deliberately simple two-section YAML file. No external
// YAML dependency is needed for this fixed shape (Ponytail: stdlib only).
func LoadPriority(path string) (*Priority, error) {
	p := &Priority{}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("baca %s: %w", path, err)
	}
	var cur *[]string
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasSuffix(line, ":") {
			switch strings.TrimSuffix(line, ":") {
			case "watchlist":
				cur = &p.Watchlist
			case "idx80":
				cur = &p.IDX80
			default:
				cur = nil
			}
			continue
		}
		if cur == nil || !strings.HasPrefix(line, "-") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(line, "-"))
		v = strings.Trim(v, `"'`)
		if v != "" {
			*cur = append(*cur, strings.ToUpper(v))
		}
	}
	if len(p.Watchlist) == 0 && len(p.IDX80) == 0 {
		return nil, fmt.Errorf("%s tidak memuat watchlist/idx80", path)
	}
	return p, nil
}

// Set returns the deduplicated union of watchlist and IDX80.
func (p *Priority) Set() map[string]bool {
	out := map[string]bool{}
	for _, t := range append(append([]string{}, p.Watchlist...), p.IDX80...) {
		out[strings.ToUpper(t)] = true
	}
	return out
}

// Tickers returns the sorted deduplicated union.
func (p *Priority) Tickers() []string {
	out := []string{}
	for t := range p.Set() {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
