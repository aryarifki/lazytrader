// Package backup wraps pg_dump with rotation for the LazyTrader database.
package backup

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Options configures one backup run.
type Options struct {
	Dir        string        // destination directory
	Keep       int           // number of dumps to retain
	SchemaOnly bool          // schema-only dump (structure backup)
	Timeout    time.Duration // hard timeout for pg_dump
}

// Result describes what was written and what was pruned.
type Result struct {
	Path      string   `json:"path"`
	Bytes     int64    `json:"bytes"`
	DurationS float64  `json:"duration_s"`
	Pruned    []string `json:"pruned,omitempty"`
}

// Run dumps DATABASE_URL to a gzip file named lazytrader_<timestamp>.sql.gz and
// prunes everything beyond Keep newest dumps.
func Run(ctx context.Context, databaseURL string, opt Options) (Result, error) {
	res := Result{}
	if databaseURL == "" {
		return res, fmt.Errorf("DATABASE_URL is required")
	}
	if opt.Dir == "" {
		opt.Dir = "/root/lazytrader/backups"
	}
	if opt.Keep <= 0 {
		opt.Keep = 3
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 10 * time.Minute
	}
	if err := os.MkdirAll(opt.Dir, 0o750); err != nil {
		return res, err
	}
	start := time.Now()
	name := fmt.Sprintf("lazytrader_%s.sql.gz", start.Format("20060102_150405"))
	path := filepath.Join(opt.Dir, name)

	args := []string{"--no-owner", "--no-privileges", "--compress=0"}
	if opt.SchemaOnly {
		args = append(args, "--schema-only")
	}
	args = append(args, databaseURL)

	runCtx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "pg_dump", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	f, err := os.Create(path)
	if err != nil {
		return res, err
	}
	gz := gzip.NewWriter(f)
	if err := cmd.Start(); err != nil {
		_ = gz.Close()
		_ = f.Close()
		_ = os.Remove(path)
		return res, err
	}
	if _, err := io.Copy(gz, stdout); err != nil {
		_ = cmd.Wait()
		_ = gz.Close()
		_ = f.Close()
		_ = os.Remove(path)
		return res, fmt.Errorf("copy dump: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		_ = gz.Close()
		_ = f.Close()
		_ = os.Remove(path)
		return res, fmt.Errorf("pg_dump: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	if err := gz.Close(); err != nil {
		_ = f.Close()
		return res, err
	}
	if err := f.Close(); err != nil {
		return res, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return res, err
	}
	res.Path = path
	res.Bytes = info.Size()
	res.DurationS = time.Since(start).Seconds()
	res.Pruned, err = prune(opt.Dir, opt.Keep)
	return res, err
}

// prune removes the oldest dumps beyond keep.
func prune(dir string, keep int) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), "lazytrader_") && strings.HasSuffix(e.Name(), ".sql.gz") {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keep {
		return nil, nil
	}
	sort.Strings(names)
	var pruned []string
	for _, n := range names[:len(names)-keep] {
		if err := os.Remove(filepath.Join(dir, n)); err == nil {
			pruned = append(pruned, n)
		}
	}
	return pruned, nil
}
