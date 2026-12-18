// Command scan menjalankan scanner LazyTrader stand-alone (port scanner.py,
// jalur rule + AI shadow log-only) dan menulis analytics_daily_signals + signals.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/scan"
	"github.com/jackc/pgx/v5/pgxpool"
)

type report struct {
	Date         string         `json:"date"`
	DurationMS   int64          `json:"duration_ms"`
	Regime       string         `json:"regime"`
	RegimeMult   float64        `json:"regime_multiplier"`
	ExodusState  string         `json:"exodus_state"`
	Threshold    int            `json:"threshold"`
	ThresholdTag string         `json:"threshold_mode"`
	Universe     int            `json:"universe"`
	Calculated   int            `json:"calculated"`
	AboveThresh  int            `json:"above_threshold"`
	Suppressed   int            `json:"suppressed"`
	BlockedMacro int            `json:"blocked_macro"`
	Approved     int            `json:"approved_signals"`
	BlockedRisk  int            `json:"blocked_portfolio_risk"`
	Written      map[string]int `json:"written,omitempty"`
	Top          []topRow       `json:"top,omitempty"`
	DryRun       bool           `json:"dry_run"`
}

type topRow struct {
	Ticker string   `json:"ticker"`
	Score  int      `json:"score"`
	TS     int      `json:"ts"`
	SM     int      `json:"sm"`
	Sec    int      `json:"sec"`
	WP     string   `json:"wp"`
	VCP    string   `json:"vcp"`
	Prob   *float64 `json:"ml_win_prob,omitempty"`
	Label  *string  `json:"ml_label,omitempty"`
	Notes  string   `json:"gate_notes"`
}

func main() {
	log.SetFlags(log.LstdFlags)
	dateFlag := flag.String("date", "", "trade date YYYY-MM-DD (default: latest date in public.prices)")
	dryRun := flag.Bool("dry-run", false, "compute only, do not write")
	outPath := flag.String("out", "", "write JSON report to this path")
	modelPath := flag.String("model", "/root/lazytrader/models/hgb_v15.json", "exported HGB model JSON")
	maxUniverse := flag.Int("limit", 0, "limit universe size (0 = all active tickers)")
	dumpPath := flag.String("dump", "", "write every calculated candidate row to this JSON path")
	flag.Parse()

	cfg := ingestion.LoadConfig()
	if cfg.DatabaseURL == "" {
		log.Fatal("DATABASE_URL wajib di-set")
	}
	ctx := context.Background()
	db, err := ingestion.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer db.Close()

	now := time.Now()
	date, err := resolveDate(ctx, db, *dateFlag)
	if err != nil {
		log.Fatalf("date: %v", err)
	}
	started := time.Now()

	fresh, msg, err := scan.FreshnessCheck(ctx, db, now)
	if err != nil {
		log.Fatalf("freshness: %v", err)
	}
	if !fresh {
		log.Fatalf("ABORT: %s", msg)
	}
	log.Printf("freshness: %s", msg)

	ihsg, err := scan.LoadIHSG(ctx, db, date, 365)
	if err != nil {
		log.Fatalf("ihsg: %v", err)
	}
	opt := scan.DefaultRegimeOptions()
	regime := scan.MarketRegime(ihsg, opt)
	timeline, err := scan.BuildExodusTimeline(ctx, db)
	if err != nil {
		log.Fatalf("exodus timeline: %v", err)
	}
	// Point-in-time: keep only rows up to the trade date.
	cut := 0
	for i, p := range timeline {
		if p.Date <= date.Format("2006-01-02") {
			cut = i + 1
		}
	}
	timeline = timeline[:cut]
	regime.ExodusMacro = scan.MacroExodus(timeline, opt)
	log.Printf("regime: %s (x%.2f) | exodus: %s", regime.Name, regime.Multiplier, regime.ExodusMacro.MarketState)

	sectors, err := scan.LoadSectorIndices(ctx, db, date, 365)
	if err != nil {
		log.Fatalf("sectors: %v", err)
	}
	tickerSectors, err := scan.LoadTickerSectors(ctx, db)
	if err != nil {
		log.Fatalf("ticker sectors: %v", err)
	}
	prices, err := scan.LoadPrices(ctx, db, date, 420)
	if err != nil {
		log.Fatalf("prices: %v", err)
	}
	brokerMap, analyticsMap, err := scan.LoadBrokerMetadata(ctx, db, date)
	if err != nil {
		log.Fatalf("broker metadata: %v", err)
	}
	fundMap, err := scan.LoadFundamentals(ctx, db)
	if err != nil {
		log.Fatalf("fundamentals: %v", err)
	}
	universe, err := scan.LoadUniverse(ctx, db)
	if err != nil {
		log.Fatalf("universe: %v", err)
	}
	if *maxUniverse > 0 && len(universe) > *maxUniverse {
		universe = universe[:*maxUniverse]
	}

	threshold, tag := scan.DynamicThreshold(regime, 65)
	sigOpts := scan.DefaultSignalOptions()
	suppression, err := scan.SuppressionMap(ctx, db, 5)
	if err != nil {
		log.Fatalf("suppression: %v", err)
	}
	macroCrash := regime.ExodusMacro.MarketState == "CRASH" || regime.Name == "CRASH"

	ai, err := scan.LoadAIEngine(*modelPath)
	if err != nil {
		log.Fatalf("model: %v", err)
	}
	if ai.GateMode() != "disabled" {
		ai.SetGateMode("shadow")
	}
	log.Printf("AI shadow: enabled=%v version=%s gate=%s", ai.GateMode() != "disabled", ai.Version(), ai.GateStatus())

	out := scan.ScanTickers(scan.ScanInput{
		Universe:      universe,
		Prices:        prices,
		IHSG:          ihsg,
		Regime:        regime,
		SectorIndices: sectors,
		TickerSectors: tickerSectors,
		Broker:        brokerMap,
		Analytics:     analyticsMap,
		Fund:          fundMap,
		Suppression:   suppression,
		MacroCrash:    macroCrash,
		SignalOpts:    sigOpts,
		Threshold:     threshold,
		AI:            ai,
	})

	suppressedCount, macroBlocked := 0, 0
	for _, c := range out.AllCalculated {
		if c.MLLabel != nil {
			switch *c.MLLabel {
			case "SUPPRESSED":
				suppressedCount++
			case "BLOCKED_CRASH":
				macroBlocked++
			}
		}
	}

	scan.SortCandidatesForPortfolio(out.Candidates, ai.GateMode() != "disabled", ai.GateMode(), ai.GateStatus())
	openPositions, err := scan.LoadOpenPositions(ctx, db)
	if err != nil {
		log.Fatalf("open positions: %v", err)
	}
	approved, blocked := scan.ApplyPortfolioRiskGuards(out.Candidates, openPositions, tickerSectors, prices, scan.DefaultPortfolioConfig())
	for _, b := range blocked {
		for _, c := range out.AllCalculated {
			if c.Ticker == b.Ticker && b.GateNotes != "" {
				c.GateNotes = b.GateNotes
			}
		}
	}

	rep := report{
		Date:         date.Format("2006-01-02"),
		Regime:       regime.Name,
		RegimeMult:   regime.Multiplier,
		ExodusState:  regime.ExodusMacro.MarketState,
		Threshold:    threshold,
		ThresholdTag: tag,
		Universe:     len(universe),
		Calculated:   len(out.AllCalculated),
		AboveThresh:  len(out.Candidates),
		Suppressed:   suppressedCount,
		BlockedMacro: macroBlocked,
		Approved:     len(approved),
		BlockedRisk:  len(blocked),
		DryRun:       *dryRun,
	}
	ranked := append([]*scan.Candidate(nil), out.AllCalculated...)
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].Score > ranked[j].Score })
	for _, c := range ranked {
		if len(rep.Top) >= 5 {
			break
		}
		rep.Top = append(rep.Top, topRow{
			Ticker: c.Ticker, Score: c.Score, TS: c.TS, SM: c.SMScore, Sec: c.SecScore,
			WP: c.WP, VCP: c.VCPGrade, Prob: c.MLWinProb, Label: c.MLLabel, Notes: c.GateNotes,
		})
	}

	if !*dryRun {
		rep.Written = map[string]int{}
		n, err := scan.WriteAnalytics(ctx, db, date, out.AllCalculated, time.Now().UTC())
		if err != nil {
			log.Fatalf("write analytics: %v", err)
		}
		rep.Written["analytics_daily_signals"] = n
		sn, err := scan.WriteSignals(ctx, db, date, approved, time.Now().UTC())
		if err != nil {
			log.Fatalf("write signals: %v", err)
		}
		rep.Written["signals"] = sn
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	if *dumpPath != "" {
		if err := writeDump(*dumpPath, out.AllCalculated); err != nil {
			log.Printf("dump: %v", err)
		}
	}
	payload, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(payload))
	if *outPath != "" {
		if err := os.WriteFile(*outPath, append(payload, '\n'), 0644); err != nil {
			log.Printf("write report: %v", err)
		}
	}
}

func resolveDate(ctx context.Context, db *pgxpool.Pool, raw string) (time.Time, error) {
	if raw != "" {
		return time.Parse("2006-01-02", raw)
	}
	return scan.LatestTradeDate(ctx, db)
}

// dumpRow is the parity-facing projection of one calculated candidate.
type dumpRow struct {
	Ticker    string   `json:"ticker"`
	Score     int      `json:"composite_score"`
	RawScore  int      `json:"raw_score"`
	RegScore  int      `json:"regime_score"`
	TS        int      `json:"technical_score"`
	SM        int      `json:"smart_money_score"`
	Sec       int      `json:"sector_score"`
	FundScore int      `json:"fundamental_score"`
	WP        string   `json:"wp"`
	WN        string   `json:"wn"`
	WConf     int      `json:"wconf"`
	VCPGrade  string   `json:"vcp_grade"`
	VCPScore  int      `json:"vcp_score"`
	CMF       float64  `json:"cmf"`
	MFI       float64  `json:"mfi"`
	RSI       float64  `json:"rsi"`
	VR        float64  `json:"vr"`
	ATR       float64  `json:"atr"`
	LP        float64  `json:"lp"`
	SL        float64  `json:"sl"`
	SLPct     float64  `json:"sl_pct"`
	TP        float64  `json:"tp"`
	TPPct     float64  `json:"tp_pct"`
	RR        float64  `json:"rr_ratio"`
	RSScore   int      `json:"rs_score"`
	GatePen   int      `json:"gate_penalty"`
	FundPen   int      `json:"fund_penalty"`
	PhaseBon  int      `json:"phase_bonus"`
	BigCap    int      `json:"big_cap_bonus"`
	Persist   float64  `json:"persistence_5d"`
	ZScore    float64  `json:"foreign_zscore"`
	Turnover  float64  `json:"turnover_today"`
	Prob      *float64 `json:"ml_win_prob"`
	Label     *string  `json:"ml_label"`
	Notes     string   `json:"gate_notes"`
}

func writeDump(path string, rows []*scan.Candidate) error {
	out := make([]dumpRow, 0, len(rows))
	for _, c := range rows {
		out = append(out, dumpRow{
			Ticker: c.Ticker, Score: c.Score, RawScore: c.RawScore, RegScore: c.RegimeScore,
			TS: c.TS, SM: c.SMScore, Sec: c.SecScore, FundScore: 100 - c.FundPenalty,
			WP: c.WP, WN: c.WN, WConf: c.WConf, VCPGrade: c.VCPGrade, VCPScore: c.VCPScore,
			CMF: c.CMFV, MFI: c.MFIV, RSI: c.RSIV, VR: c.VR, ATR: c.ATRV, LP: c.LP,
			SL: c.SL, SLPct: c.SLPct, TP: c.TP, TPPct: c.TPPct, RR: c.RRRatio,
			RSScore: c.RSScore, GatePen: c.GatePenalty, FundPen: c.FundPenalty,
			PhaseBon: c.PhaseBonus, BigCap: c.BigCapBonus, Persist: c.Persistence5d,
			ZScore: c.ForeignZScore, Turnover: c.TurnoverToday,
			Prob: c.MLWinProb, Label: c.MLLabel, Notes: c.GateNotes,
		})
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return os.WriteFile(path, payload, 0644)
}
