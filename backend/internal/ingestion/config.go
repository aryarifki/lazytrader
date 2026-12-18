package ingestion

import (
	"os"
	"strings"
)

// Mode controls where rows are written.
type Mode string

const (
	ModeDryRun Mode = "dry-run"
	ModeShadow Mode = "shadow"
	ModeActive Mode = "active"
)

// Target resolves the schema-qualified table for a write. Shadow mode writes
// only to ingestion_shadow.*; active mode keeps the production tables.
func Target(mode Mode, table string) string {
	if mode == ModeShadow {
		return "ingestion_shadow." + table
	}
	return "public." + table
}

// Config holds ingestion runtime configuration (no credentials are logged).
type Config struct {
	DatabaseURL string
	CTSBaseURL  string
	Mode        Mode
}

// LoadConfig reads environment with safe defaults; never prints secret values.
func LoadConfig() Config {
	mode := Mode(strings.ToLower(strings.TrimSpace(os.Getenv("INGESTION_MODE"))))
	switch mode {
	case ModeDryRun, ModeShadow, ModeActive:
	default:
		mode = ModeActive
	}
	base := strings.TrimSpace(os.Getenv("CTS_BASE_URL"))
	if base == "" {
		base = "https://www.creative-trader.id/IPO_Hunter/data/"
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		CTSBaseURL:  base,
		Mode:        mode,
	}
}
