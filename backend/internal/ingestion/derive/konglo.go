package derive

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Konglomerat canonicalization: Stockbit short group names mapped to the
// canonical group names used by the baseline catalog.
var stockbitCanonicalGroup = map[string]string{
	"Aguan": "Aguan Group", "Astra": "Astra Group", "Bakrie": "Bakrie Group",
	"Prajogo Pangestu": "Barito Group", "Ciputra": "Ciputra Group",
	"CT Corp": "CT Corp Group", "Djarum": "Djarum Group", "Emtek": "Emtek Group",
	"Haji Isam": "Jhonlin Group", "Lippo": "Lippo Group",
	"Low Tuck Kwong": "LTK Group", "MNC": "MNC Group", "Panin": "Panin Group",
	"Rajawali": "Rajawali Group", "Salim": "Salim Group",
	"Saratoga": "Saratoga Group", "Sinarmas": "Sinarmas Group",
	"Tancorp": "Tancorp Group", "Thohir": "Thohir Group",
	"TP Rachmat": "Triputra Group",
}

// KongloGroup is one conglomerate group with its member tickers.
type KongloGroup struct {
	Name    string
	Tickers []string
}

// BuildKongloGroups merges the Stockbit staging catalog with the baseline
// HTML catalog (present in DB only through konglo_groups rows previously
// loaded). Groups are canonicalized so duplicate short names never appear.
func BuildKongloGroups(ctx context.Context, db *pgxpool.Pool) ([]KongloGroup, error) {
	merged := map[string]map[string]struct{}{}
	existing, err := db.Query(ctx, `SELECT group_name, tickers_arr FROM terminal_engine.konglo_groups`)
	if err != nil {
		return nil, err
	}
	for existing.Next() {
		var name string
		var tk []string
		if err := existing.Scan(&name, &tk); err != nil {
			existing.Close()
			return nil, err
		}
		set := merged[name]
		if set == nil {
			set = map[string]struct{}{}
			merged[name] = set
		}
		for _, t := range tk {
			set[strings.ToUpper(t)] = struct{}{}
		}
	}
	existing.Close()
	if err := existing.Err(); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `
		SELECT group_name, array_agg(ticker ORDER BY ticker)
		FROM ownership_staging.v_conglomerate_members
		WHERE group_name IS NOT NULL AND TRIM(group_name) <> ''
		GROUP BY group_name ORDER BY group_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var tickers []string
		if err := rows.Scan(&name, &tickers); err != nil {
			return nil, err
		}
		canon := stockbitCanonicalGroup[name]
		if canon == "" {
			if _, ok := merged[name+" Group"]; ok {
				canon = name + " Group"
			} else {
				canon = name
			}
		}
		set := merged[canon]
		if set == nil {
			set = map[string]struct{}{}
			merged[canon] = set
		}
		for _, tk := range tickers {
			tk = strings.ToUpper(strings.TrimSpace(tk))
			if tk != "" {
				set[tk] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]KongloGroup, 0, len(merged))
	for name, set := range merged {
		if name == "" {
			continue
		}
		tickers := make([]string, 0, len(set))
		for tk := range set {
			tickers = append(tickers, tk)
		}
		sort.Strings(tickers)
		out = append(out, KongloGroup{Name: name, Tickers: tickers})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// WriteKongloGroups replaces konglo_groups rows with the merged catalog.
func WriteKongloGroups(ctx context.Context, db *pgxpool.Pool, groups []KongloGroup, latest time.Time, fetchedAt time.Time) (int, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	names := make([]string, 0, len(groups))
	for _, g := range groups {
		names = append(names, g.Name)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM terminal_engine.konglo_groups WHERE group_name <> ALL($1::varchar[])`, names); err != nil {
		return 0, err
	}
	const sql = `
		INSERT INTO terminal_engine.konglo_groups
		  (group_name, tickers, total_tickers, updated_at, tickers_arr, source, source_fetched_at)
		VALUES ($1,$2,$3,$4,$5,'cts_derived',$6)
		ON CONFLICT (group_name) DO UPDATE SET
			tickers=EXCLUDED.tickers, total_tickers=EXCLUDED.total_tickers,
			updated_at=EXCLUDED.updated_at, tickers_arr=EXCLUDED.tickers_arr,
			source=EXCLUDED.source, source_fetched_at=EXCLUDED.source_fetched_at`
	batch := &pgx.Batch{}
	for _, g := range groups {
		buf, err := json.Marshal(g.Tickers)
		if err != nil {
			return 0, err
		}
		batch.Queue(sql, g.Name, string(buf), len(g.Tickers), latest, g.Tickers, fetchedAt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(groups), nil
}

// KongloStockRow is one konglo_stock_summary row for the latest trade day.
type KongloStockRow struct {
	Ticker    string
	Name      string
	GroupName *string
	Prev      float64
	Open      float64
	High      float64
	Low       float64
	Last      float64
	Chg       float64
	Vol       int64
	Val       float64
	Freq      int64
	Shares    float64
	MarketCap float64
}

// DeriveKongloStock computes one row per 4-letter equity from IDX prices plus
// the company_shares and group catalogs.
func DeriveKongloStock(ctx context.Context, db *pgxpool.Pool, date time.Time) ([]KongloStockRow, error) {
	prev, err := prevTradingDate(ctx, db, date)
	if err != nil {
		return nil, err
	}
	groups, err := BuildKongloGroups(ctx, db)
	if err != nil {
		return nil, err
	}
	tickerGroup := map[string]string{}
	for _, g := range groups {
		for _, tk := range g.Tickers {
			if _, ok := tickerGroup[tk]; !ok {
				tickerGroup[tk] = g.Name
			}
		}
	}
	shares, err := loadShares(ctx, db)
	if err != nil {
		return nil, err
	}
	names, err := loadCompanyNames(ctx, db)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `
		SELECT p.ticker, COALESCE(p.open, p.close, 0), COALESCE(p.high, p.close, 0),
		       COALESCE(p.low, p.close, 0), COALESCE(p.close, 0),
		       COALESCE(p.volume, 0), COALESCE(p.value, 0), COALESCE(p.frequency, 0),
		       COALESCE(pp.close, p.open, p.close, 0)
		FROM public.prices p
		LEFT JOIN public.prices pp ON pp.ticker = p.ticker AND pp.date = $2
		WHERE p.date = $1 AND p.ticker ~ '^[A-Z]{4}$'
		ORDER BY p.ticker`, date, prev)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KongloStockRow{}
	for rows.Next() {
		var r KongloStockRow
		var tk string
		if err := rows.Scan(&tk, &r.Open, &r.High, &r.Low, &r.Last,
			&r.Vol, &r.Val, &r.Freq, &r.Prev); err != nil {
			return nil, err
		}
		r.Ticker = strings.ToUpper(tk)
		r.Chg = r.Last - r.Prev
		r.Name = names[r.Ticker]
		if r.Name == "" {
			r.Name = r.Ticker + " Tbk."
		}
		if g, ok := tickerGroup[r.Ticker]; ok {
			gn := g
			r.GroupName = &gn
		}
		r.Shares = shares[r.Ticker]
		r.MarketCap = r.Shares * r.Last
		out = append(out, r)
	}
	return out, rows.Err()
}

func prevTradingDate(ctx context.Context, db *pgxpool.Pool, date time.Time) (time.Time, error) {
	var prev *time.Time
	if err := db.QueryRow(ctx, `
		SELECT MAX(date) FROM public.prices WHERE date < $1`, date).Scan(&prev); err != nil {
		return time.Time{}, err
	}
	if prev != nil {
		return *prev, nil
	}
	return date, nil
}

func loadShares(ctx context.Context, db *pgxpool.Pool) (map[string]float64, error) {
	rows, err := db.Query(ctx, `
		SELECT DISTINCT ON (ticker) ticker, COALESCE(listed_shares, 0)::float8
		FROM public.company_shares ORDER BY ticker, as_of DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var tk string
		var v float64
		if err := rows.Scan(&tk, &v); err != nil {
			return nil, err
		}
		out[tk] = v
	}
	return out, rows.Err()
}

func loadCompanyNames(ctx context.Context, db *pgxpool.Pool) (map[string]string, error) {
	out := map[string]string{}
	queries := []struct {
		sql string
		col string
	}{
		{`SELECT ticker, name FROM ownership_staging.idx_company_profiles WHERE name IS NOT NULL`, "name"},
		{`SELECT ticker, company_name FROM public.stocks WHERE company_name IS NOT NULL`, "company_name"},
		{`SELECT ticker, company_name FROM public.master_emiten WHERE company_name IS NOT NULL`, "company_name"},
	}
	for i, q := range queries {
		rows, err := db.Query(ctx, q.sql)
		if err != nil {
			continue
		}
		for rows.Next() {
			var tk, name string
			if err := rows.Scan(&tk, &name); err != nil {
				continue
			}
			if i == 0 {
				out[tk] = name
			} else if _, ok := out[tk]; !ok {
				out[tk] = name
			}
		}
		rows.Close()
	}
	return out, nil
}

// WriteKongloStock upserts konglo_stock_summary rows.
func WriteKongloStock(ctx context.Context, db *pgxpool.Pool, rows []KongloStockRow, updatedAt, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.konglo_stock_summary (
			ticker, name, group_name, prev, open, high, low, last, chg,
			vol, val, freq, shares_listed, market_cap, updated_at,
			source, source_fetched_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,'cts_derived',$16)
		ON CONFLICT (ticker) DO UPDATE SET
			name=EXCLUDED.name, group_name=EXCLUDED.group_name, prev=EXCLUDED.prev,
			open=EXCLUDED.open, high=EXCLUDED.high, low=EXCLUDED.low,
			last=EXCLUDED.last, chg=EXCLUDED.chg, vol=EXCLUDED.vol,
			val=EXCLUDED.val, freq=EXCLUDED.freq,
			shares_listed=EXCLUDED.shares_listed, market_cap=EXCLUDED.market_cap,
			updated_at=EXCLUDED.updated_at,
			source=EXCLUDED.source, source_fetched_at=EXCLUDED.source_fetched_at`
	batch := &pgx.Batch{}
	for _, r := range rows {
		batch.Queue(sql, r.Ticker, r.Name, r.GroupName, r.Prev, r.Open, r.High,
			r.Low, r.Last, r.Chg, r.Vol, r.Val, r.Freq, r.Shares, r.MarketCap,
			updatedAt, fetchedAt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}
