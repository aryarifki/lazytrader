// Package monthly ports the SMtracker monthly ownership staging pipeline
// (KSEI K15/K16/K26-K31, IDX BAE shareholder reports, IDX I02 profiles, and
// Exodus shareholder snapshots) into LazyTrader's Go ingestion layer.
package monthly

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	Schema = "ownership_staging"
	Source = "stockbit_exodus"
	// DefaultPeriodStart matches SMtracker backfill_ownership.DEFAULT_PERIOD_START.
	DefaultPeriodStart = "2026-02-01"
)

var jakarta = time.FixedZone("WIB", 7*3600)

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is effectively fatal; fall back to time-based bytes.
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asList(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

// scalarString mirrors Python str(value) for JSON scalars.
func scalarString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return fmt.Sprintf("%v", x)
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	return fmt.Sprintf("%v", v)
}

func strOrNil(v any) *string {
	if v == nil {
		return nil
	}
	s := strings.TrimSpace(scalarString(v))
	if s == "" {
		return nil
	}
	return &s
}

// raw unwraps the API's {"raw": ...} envelope.
func raw(v any) any {
	if m, ok := v.(map[string]any); ok {
		return m["raw"]
	}
	return v
}

// rawValue unwraps nested {"raw": {"value": ...}} envelopes.
func rawValue(v any) any {
	if m, ok := v.(map[string]any); ok {
		if r, ok := m["raw"]; ok {
			return rawValue(r)
		}
		if val, ok := m["value"]; ok {
			return rawValue(val)
		}
		return nil
	}
	return v
}

// decStr mirrors Python `_dec`: Decimal(str(value)) with commas stripped.
func decStr(v any) *string {
	if v == nil {
		return nil
	}
	s := scalarString(v)
	if s == "" {
		return nil
	}
	s = strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
	if s == "" || s == "-" {
		return nil
	}
	if _, ok := new(big.Rat).SetString(s); !ok {
		// Decimal accepts scientific notation like 1E+5
		if _, err := fmt.Sscanf(s, "%g", new(float64)); err != nil {
			return nil
		}
	}
	return &s
}

func decZero(v any) string {
	if d := decStr(v); d != nil {
		return *d
	}
	return "0"
}

var dateFormats = []string{"02-Jan-2006", "02-January-2006", "02/01/2006", "20060102"}

var compactDateRe = regexp.MustCompile(`(\d{4})(\d{2})(\d{2})`)

func parseKSEIDateStr(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(scalarString(v))
	if s == "" || s == "-" {
		return ""
	}
	cand := s
	if len(cand) >= 10 {
		cand = cand[:10]
	}
	if t, err := time.Parse("2006-01-02", cand); err == nil {
		return t.Format("2006-01-02")
	}
	for _, f := range dateFormats {
		if t, err := time.Parse(f, s); err == nil {
			return t.Format("2006-01-02")
		}
	}
	if m := compactDateRe.FindStringSubmatch(s); m != nil {
		if t, err := time.Parse("2006-01-02", m[1]+"-"+m[2]+"-"+m[3]); err == nil {
			return t.Format("2006-01-02")
		}
	}
	return ""
}

// dateOnly mirrors Python `_date`: date.fromisoformat(str(value)[:10]).
func dateOnly(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(scalarString(v))
	if s == "" {
		return ""
	}
	if len(s) > 10 {
		s = s[:10]
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.Format("2006-01-02")
	}
	return ""
}

// labelDate parses "30 Jun 26" / "30 Jun 2026".
func labelDate(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(scalarString(v))
	if s == "" {
		return ""
	}
	for _, f := range []string{"02 Jan 06", "02 Jan 2006"} {
		if t, err := time.Parse(f, s); err == nil {
			return t.Format("2006-01-02")
		}
	}
	return ""
}

func monthDate(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(scalarString(v))
	if s == "" {
		return ""
	}
	if len(s) >= 7 {
		if t, err := time.Parse("2006-01-02", s[:7]+"-01"); err == nil {
			return t.Format("2006-01-02")
		}
	}
	return dateOnly(v)
}

func chartDate(unixVal any, label any) string {
	if unixVal != nil && scalarString(unixVal) != "" {
		s := strings.TrimSpace(scalarString(unixVal))
		var stamp int64
		if _, err := fmt.Sscanf(s, "%d", &stamp); err == nil {
			return time.Unix(stamp, 0).In(jakarta).Format("2006-01-02")
		}
	}
	if label != nil {
		s := strings.TrimSpace(scalarString(label))
		if s != "" {
			if t, err := time.Parse("Jan 06", s); err == nil {
				return t.Format("2006-01-02")
			}
		}
	}
	return ""
}

func boolVal(v any) *bool {
	if v == nil {
		return nil
	}
	if b, ok := v.(bool); ok {
		return &b
	}
	s := strings.ToLower(strings.TrimSpace(scalarString(v)))
	if s == "" {
		return nil
	}
	b := s == "1" || s == "true" || s == "yes" || s == "y"
	return &b
}

func int64Of(v any) (int64, bool) {
	if v == nil {
		return 0, false
	}
	s := strings.TrimSpace(strings.ReplaceAll(scalarString(v), ",", ""))
	if s == "" {
		return 0, false
	}
	var n int64
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
		return 0, false
	}
	return n, true
}

func isNoDataErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	markers := []string{
		"tidak memiliki holders",
		"tidak memiliki periods",
		"tidak memiliki periods valid",
		"tidak memiliki legend",
		"tidak memiliki titik data",
		"tidak memiliki objek data",
		"tidak memiliki from_report_date",
		"tidak memiliki to_report_date",
	}
	for _, m := range markers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// ratio4 computes round(num*100/den, 4) with round-half-even like Python Decimal.
func ratio4(num, den int64) string {
	if den <= 0 {
		return "0.0000"
	}
	n := new(big.Int).Mul(big.NewInt(num), big.NewInt(10000)) // num*10^4
	d := big.NewInt(den)
	q, r := new(big.Int).QuoRem(n, d, new(big.Int))
	// round half even
	twice := new(big.Int).Lsh(r, 1)
	cmp := twice.Cmp(d)
	if cmp > 0 || (cmp == 0 && new(big.Int).And(q, big.NewInt(1)).Sign() != 0) {
		q.Add(q, big.NewInt(1))
	}
	neg := q.Sign() < 0
	if neg {
		q.Abs(q)
	}
	whole := new(big.Int).Quo(q, big.NewInt(10000))
	frac := new(big.Int).Rem(q, big.NewInt(10000))
	s := fmt.Sprintf("%s.%04d", whole.String(), frac.Int64())
	if neg {
		s = "-" + s
	}
	return s
}

// roundHalfEven mirrors Python round(float, n).
func roundFloat(v float64, decimals int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	pow := math.Pow10(decimals)
	return math.RoundToEven(v*pow) / pow
}

func formatFloat(v float64, decimals int) string {
	return fmt.Sprintf("%.*f", decimals, v)
}

// backfillDone implements ownership_staging.backfill_done.
func backfillDone(ctx context.Context, db *pgxpool.Pool, family, ticker, periodKey string, maxAgeHours float64) bool {
	var status *string
	var updated *time.Time
	err := db.QueryRow(ctx, `SELECT status, updated_at FROM ownership_staging.backfill_state
		WHERE family=$1 AND ticker=$2 AND period_key=$3`, family, strings.ToUpper(ticker), periodKey).Scan(&status, &updated)
	if err != nil || status == nil || *status != "ok" {
		return false
	}
	if maxAgeHours < 0 {
		return true
	}
	if updated == nil {
		return false
	}
	return !updated.Before(time.Now().UTC().Add(-time.Duration(maxAgeHours * float64(time.Hour))))
}

func shouldSkip(ctx context.Context, db *pgxpool.Pool, family, ticker, periodKey string, force bool, maxAgeHours float64) bool {
	if force {
		return false
	}
	return backfillDone(ctx, db, family, ticker, periodKey, maxAgeHours)
}

func setBackfillState(ctx context.Context, db *pgxpool.Pool, family, ticker, periodKey, status, errMsg string) {
	if len(errMsg) > 1000 {
		errMsg = errMsg[:1000]
	}
	var lastErr *string
	if errMsg != "" {
		lastErr = &errMsg
	}
	_, _ = db.Exec(ctx, `INSERT INTO ownership_staging.backfill_state
		(family, ticker, period_key, status, attempts, last_error, updated_at)
		VALUES ($1,$2,$3,$4,1,$5,now())
		ON CONFLICT (family, ticker, period_key) DO UPDATE SET
			status = EXCLUDED.status,
			attempts = ownership_staging.backfill_state.attempts + 1,
			last_error = EXCLUDED.last_error,
			updated_at = now()`,
		family, strings.ToUpper(ticker), periodKey, status, lastErr)
}
