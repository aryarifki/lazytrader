package scan

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	minScoreToSignal = 65
	minPriceIDR      = 50.0
	minVolumeLot     = 10_000.0
	minTurnoverIDR   = 500_000_000.0
)

// Candidate is one scanner row (candidates and all_calc entries).
type Candidate struct {
	Result

	BlockedType string // "" or "PUMP"
	Reason      string
	SignalType  string

	AIProbWin        *float64
	AIProbWinPct     *float64
	MLWinProb        *float64
	MLLabel          *string
	AILabel          string
	AIApproved       bool
	AIShadowApproved *bool
	AIPredMAE        *float64
	AIPredMFE        *float64
	KellyAlloc       string
	KellyFraction    float64
}

// ScanInput bundles everything needed to evaluate the universe.
type ScanInput struct {
	Universe      []string
	Prices        map[string]*Series
	IHSG          *Series
	Regime        Regime
	SectorIndices map[string]*Series
	TickerSectors TickerSector
	Broker        map[string]*BrokerEntry
	Analytics     map[string]*AnalyticsEntry
	Fund          map[string]*FundEntry
	Suppression   map[string]string
	MacroCrash    bool
	SignalOpts    SignalOptions
	Threshold     int
	AI            *AIEngine
}

// ScanOutput is the result of one scan pass.
type ScanOutput struct {
	Candidates    []*Candidate
	AllCalculated []*Candidate
}

// ScanTickers ports scanner._scan_tickers for the rule path, including the
// liquidity filters, goreng-pump rejection and suppression gate.
func ScanTickers(in ScanInput) ScanOutput {
	var out ScanOutput
	for _, tk := range in.Universe {
		tkUpper := strings.ToUpper(tk)
		s := in.Prices[tkUpper]
		if s == nil || len(s.Bars) < 20 {
			continue
		}
		lp := at(s.Closes(), -1)
		volTodayShares := at(s.Volumes(), -1)
		volTodayLot := volTodayShares / 100.0
		turnoverToday := at(s.Values(), -1)
		if turnoverToday == 0 {
			turnoverToday = lp * volTodayShares
		}
		if lp < minPriceIDR || volTodayLot < minVolumeLot || turnoverToday < minTurnoverIDR {
			continue
		}
		if pump, reason := IsGorengPump(s); pump {
			macro := in.Regime.ExodusMacro
			out.AllCalculated = append(out.AllCalculated, &Candidate{
				Result: Result{
					Ticker:         tkUpper,
					Date:           s.Bars[len(s.Bars)-1].Date.Format("2006-01-02"),
					Score:          0,
					WP:             "PUMP",
					GateNotes:      reason,
					MarketState:    macro.MarketState,
					MarketStateOrd: macro.MarketStateOrd,
					CumFlowT:       macro.CumulativeForeignFlowT,
					DailyFlowT:     macro.DailyForeignFlowT,
				},
				BlockedType: "PUMP",
				Reason:      reason,
				SignalType:  "BLOCKED",
				AILabel:     "REJECTED",
				MLLabel:     strPtr("REJECTED"),
				AIApproved:  false,
				AIPredMAE:   fptr(-10.0),
				AIPredMFE:   fptr(0.0),
				KellyAlloc:  "NONE",
			})
			continue
		}
		r := ComputeSignal(s, in.IHSG, in.Regime, in.SectorIndices, in.TickerSectors[tkUpper],
			in.Broker[tkUpper], in.Analytics[tkUpper], in.Fund[tkUpper], in.SignalOpts)
		if r == nil {
			continue
		}
		c := &Candidate{Result: *r}
		if in.AI != nil {
			aiRes := in.AI.Predict(c)
			c.AIProbWin = aiRes.ProbWin
			if aiRes.ProbWin != nil {
				pct := roundTo(*aiRes.ProbWin*100.0, 1)
				c.AIProbWinPct = &pct
				c.MLWinProb = &pct
			}
			c.AILabel = aiRes.Label
			c.MLLabel = strPtr(aiRes.Label)
			c.AIApproved = aiRes.Approved
			c.AIShadowApproved = aiRes.ShadowApproved
			c.AIPredMAE = aiRes.PredMAE
			c.AIPredMFE = aiRes.PredMFE
			c.KellyAlloc = aiRes.KellyAlloc
			c.KellyFraction = aiRes.KellyFraction
		} else {
			c.MLLabel = strPtr("UNRATED")
			c.AILabel = "UNRATED"
			c.AIApproved = true
			c.KellyAlloc = "STANDARD"
			c.KellyFraction = 0.05
		}
		out.AllCalculated = append(out.AllCalculated, c)
		if c.Score >= in.Threshold {
			if in.SignalOpts.ActiveSuppression && in.Suppression != nil {
				if supp, ok := in.Suppression[tkUpper]; ok {
					if c.GateNotes != "" {
						c.GateNotes += " | SUPPRESSED: " + supp
					} else {
						c.GateNotes = "SUPPRESSED: " + supp
					}
					c.MLLabel = strPtr("SUPPRESSED")
					continue
				}
			}
			if in.MacroCrash {
				if c.GateNotes != "" {
					c.GateNotes += " | BLOCKED: MACRO_CRASH"
				} else {
					c.GateNotes = "BLOCKED: MACRO_CRASH"
				}
				c.MLLabel = strPtr("BLOCKED_CRASH")
				continue
			}
			out.Candidates = append(out.Candidates, c)
		}
	}
	return out
}

func strPtr(s string) *string { return &s }
func fptr(v float64) *float64 { return &v }

// SortCandidatesForPortfolio ports scanner.sort_candidates_for_portfolio.
// With AI in shadow/disabled mode (or gate FAIL) ranking is rule-based.
func SortCandidatesForPortfolio(cands []*Candidate, aiEnabled bool, aiGateMode, gateStatus string) {
	mode := strings.ToLower(strings.TrimSpace(aiGateMode))
	useML := aiEnabled && mode != "disabled" && mode != "shadow" && strings.ToUpper(strings.TrimSpace(gateStatus)) == "PASS"
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if useML {
			ap, bp := 0.0, 0.0
			if a.MLWinProb != nil {
				ap = *a.MLWinProb
			}
			if b.MLWinProb != nil {
				bp = *b.MLWinProb
			}
			if ap != bp {
				return ap > bp
			}
			if a.Score != b.Score {
				return a.Score > b.Score
			}
			return a.SMScore > b.SMScore
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.SMScore != b.SMScore {
			return a.SMScore > b.SMScore
		}
		return a.SecScore > b.SecScore
	})
}

// PortfolioConfig mirrors PortfolioRiskConfig defaults + feature flags.
type PortfolioConfig struct {
	Enabled                bool
	MaxOpenPositions       int
	MaxSectorPositions     int
	MaxADVParticipationPct float64
	PortfolioDDLimitPct    float64
	RiskPerTradePct        float64
	PortfolioEquity        float64
	MaxGrossExposurePct    float64
	MaxCorrelation         float64
}

// DefaultPortfolioConfig matches feature_flags.yaml.
func DefaultPortfolioConfig() PortfolioConfig {
	return PortfolioConfig{
		Enabled:                true,
		MaxOpenPositions:       10,
		MaxSectorPositions:     3,
		MaxADVParticipationPct: 10.0,
		PortfolioDDLimitPct:    15.0,
		RiskPerTradePct:        1.0,
		PortfolioEquity:        100_000_000.0,
		MaxGrossExposurePct:    100.0,
		MaxCorrelation:         0.75,
	}
}

// ComputeReturnCorrelation ports portfolio_risk.compute_return_correlation.
func ComputeReturnCorrelation(tk1, tk2 string, prices map[string]*Series, lookbackDays int) float64 {
	if tk1 == tk2 {
		return 1.0
	}
	d1, d2 := prices[strings.ToUpper(tk1)], prices[strings.ToUpper(tk2)]
	if d1 == nil || d2 == nil || len(d1.Bars) < 20 || len(d2.Bars) < 20 {
		return 0.0
	}
	r1 := returnsTail(d1, lookbackDays)
	r2 := returnsTail(d2, lookbackDays)
	i1, i2 := 0, 0
	var x, y []float64
	for i1 < len(r1) && i2 < len(r2) {
		switch {
		case r1[i1].date == r2[i2].date:
			if !isNaN(r1[i1].v) && !isNaN(r2[i2].v) {
				x = append(x, r1[i1].v)
				y = append(y, r2[i2].v)
			}
			i1++
			i2++
		case r1[i1].date < r2[i2].date:
			i1++
		default:
			i2++
		}
	}
	// pandas: pct_change().dropna().tail(60), then inner join on index dates.
	if len(x) < 15 {
		return 0.0
	}
	c := pearsonTrunc(x, y)
	if isNaN(c) {
		return 0.0
	}
	return c
}

type retPoint struct {
	date string
	v    float64
}

func returnsTail(s *Series, lookback int) []retPoint {
	c := s.Closes()
	var out []retPoint
	for i := 1; i < len(c); i++ {
		if c[i-1] == 0 {
			continue
		}
		out = append(out, retPoint{date: s.Bars[i].Date.Format("2006-01-02"), v: (c[i] - c[i-1]) / c[i-1]})
	}
	if len(out) > lookback {
		out = out[len(out)-lookback:]
	}
	return out
}

func pearsonTrunc(x, y []float64) float64 {
	n := len(x)
	if n < 2 {
		return nan
	}
	mx, my := meanSlice(x), meanSlice(y)
	var sxy, sxx, syy float64
	for i := 0; i < n; i++ {
		dx, dy := x[i]-mx, y[i]-my
		sxy += dx * dy
		sxx += dx * dx
		syy += dy * dy
	}
	if sxx == 0 || syy == 0 {
		return nan
	}
	return sxy / math.Sqrt(sxx*syy)
}

// Sizing is the risk-based position sizing output.
type Sizing struct {
	RecommendedPositionIDR float64
	RecommendedLots        int64
	RiskBudgetIDR          float64
	AllocationPctEquity    float64
	ADVParticipationPct    float64
	ADVTurnover20d         float64
}

// CalculateRiskBasedSizing ports portfolio_risk.calculate_risk_based_sizing.
func CalculateRiskBasedSizing(c *Candidate, df *Series, cfg PortfolioConfig) Sizing {
	entry := c.LP
	slPct := math.Abs(c.SLPct)
	if slPct < 1.0 {
		slPct = 5.0
	}
	riskBudget := cfg.PortfolioEquity * (cfg.RiskPerTradePct / 100.0)
	rawPos := riskBudget / (slPct / 100.0)
	positionIDR := math.Min(rawPos, cfg.PortfolioEquity*0.20)
	advTurnover := 0.0
	if df != nil && len(df.Bars) >= 20 {
		advTurnover = tailMean(df.Values(), 20)
	}
	if advTurnover > 0 {
		maxADV := advTurnover * (cfg.MaxADVParticipationPct / 100.0)
		if positionIDR > maxADV {
			positionIDR = maxADV
		}
	}
	var recLots int64
	finalIDR := 0.0
	if entry > 0 {
		totalShares := math.Floor(positionIDR / entry)
		recLots = int64(totalShares) / 100
		finalIDR = float64(recLots) * 100 * entry
	}
	alloc := 0.0
	if cfg.PortfolioEquity > 0 {
		alloc = finalIDR / cfg.PortfolioEquity * 100
	}
	advPart := 0.0
	if advTurnover > 0 {
		advPart = finalIDR / advTurnover * 100
	}
	return Sizing{
		RecommendedPositionIDR: roundTo(finalIDR, 2),
		RecommendedLots:        recLots,
		RiskBudgetIDR:          roundTo(riskBudget, 2),
		AllocationPctEquity:    roundTo(alloc, 2),
		ADVParticipationPct:    roundTo(advPart, 2),
		ADVTurnover20d:         roundTo(advTurnover, 2),
	}
}

// ApplyPortfolioRiskGuards ports portfolio_risk.apply_portfolio_risk_guards.
// It returns approved and blocked candidates and updates gate notes on all.
func ApplyPortfolioRiskGuards(cands []*Candidate, openPositions []OpenPosition, sectors TickerSector, prices map[string]*Series, cfg PortfolioConfig) ([]*Candidate, []*Candidate) {
	if !cfg.Enabled || len(cands) == 0 {
		return cands, nil
	}
	var approved, blocked []*Candidate
	openByTicker := map[string][]OpenPosition{}
	for _, p := range openPositions {
		tk := strings.ToUpper(p.Ticker)
		if tk != "" {
			openByTicker[tk] = append(openByTicker[tk], p)
		}
	}
	var pnls []float64
	for tk, list := range openByTicker {
		var entries []float64
		for _, p := range list {
			if p.EntryPrice > 0 {
				entries = append(entries, p.EntryPrice)
			}
		}
		if len(entries) == 0 {
			continue
		}
		avgEntry := meanSlice(entries)
		df := prices[tk]
		if df != nil && len(df.Bars) > 0 && avgEntry > 0 {
			cur := at(df.Closes(), -1)
			pnls = append(pnls, (cur-avgEntry)/avgEntry*100.0)
		}
	}
	if len(pnls) > 0 {
		meanOpenDD := meanSlice(pnls)
		if meanOpenDD <= -math.Abs(cfg.PortfolioDDLimitPct) {
			for _, c := range cands {
				c.GateNotes = appendNote(c.GateNotes, fmt.Sprintf("BLOCKED: PORTFOLIO_DRAWDOWN_GUARD (%.1f%%)", meanOpenDD))
				blocked = append(blocked, c)
			}
			return nil, blocked
		}
	}
	openTickers := map[string]bool{}
	sectorCounts := map[string]int{}
	currentExposure := 0.0
	defaultAlloc := math.Min(20.0, 100.0/math.Max(float64(cfg.MaxOpenPositions), 1))
	for tk := range openByTicker {
		openTickers[tk] = true
		sec := sectors[tk]
		if sec == "" {
			sec = "OTHER"
		}
		sectorCounts[sec]++
		currentExposure += defaultAlloc
	}
	currentOpenCount := len(openTickers)

	for _, c := range cands {
		tk := strings.ToUpper(c.Ticker)
		sec := sectors[tk]
		if sec == "" {
			sec = "OTHER"
		}
		if currentOpenCount+len(approved) >= cfg.MaxOpenPositions {
			c.GateNotes = appendNote(c.GateNotes, fmt.Sprintf("BLOCKED: MAX_POSITIONS (%d)", cfg.MaxOpenPositions))
			blocked = append(blocked, c)
			continue
		}
		if sectorCounts[sec] >= cfg.MaxSectorPositions {
			c.GateNotes = appendNote(c.GateNotes, fmt.Sprintf("BLOCKED: SECTOR_CAP (%s: %d/%d)", sec, sectorCounts[sec], cfg.MaxSectorPositions))
			blocked = append(blocked, c)
			continue
		}
		comparison := make([]string, 0, len(openTickers)+len(approved))
		for ot := range openTickers {
			comparison = append(comparison, ot)
		}
		for _, a := range approved {
			comparison = append(comparison, a.Ticker)
		}
		highest := 0.0
		partner := ""
		for _, ex := range comparison {
			r := ComputeReturnCorrelation(tk, ex, prices, 60)
			if r > highest {
				highest = r
				partner = ex
			}
		}
		if highest >= cfg.MaxCorrelation {
			c.GateNotes = appendNote(c.GateNotes, fmt.Sprintf("BLOCKED: CORRELATION_LIMIT (%s, r=%.2f)", partner, highest))
			blocked = append(blocked, c)
			continue
		}
		sizing := CalculateRiskBasedSizing(c, prices[tk], cfg)
		remaining := math.Max(0.0, cfg.MaxGrossExposurePct-currentExposure)
		if remaining <= 0.0 {
			c.GateNotes = appendNote(c.GateNotes, fmt.Sprintf("BLOCKED: GROSS_EXPOSURE_CAP (%.1f%%/%.0f%%)", currentExposure, cfg.MaxGrossExposurePct))
			blocked = append(blocked, c)
			continue
		}
		if sizing.AllocationPctEquity > remaining {
			entry := c.LP
			remainingIDR := cfg.PortfolioEquity * (remaining / 100.0)
			var cappedLots int64
			if entry > 0 {
				cappedLots = int64(remainingIDR/entry) / 100
			}
			if cappedLots < 1 {
				c.GateNotes = appendNote(c.GateNotes, fmt.Sprintf("BLOCKED: GROSS_EXPOSURE_CAP (%.1f%%/%.0f%%)", currentExposure, cfg.MaxGrossExposurePct))
				blocked = append(blocked, c)
				continue
			}
			cappedIDR := float64(cappedLots) * 100 * entry
			sizing.RecommendedLots = cappedLots
			sizing.RecommendedPositionIDR = roundTo(cappedIDR, 2)
			if cfg.PortfolioEquity > 0 {
				sizing.AllocationPctEquity = roundTo(cappedIDR/cfg.PortfolioEquity*100.0, 2)
			}
			if sizing.ADVTurnover20d > 0 {
				sizing.ADVParticipationPct = roundTo(cappedIDR/sizing.ADVTurnover20d*100.0, 2)
			}
		}
		currentExposure += sizing.AllocationPctEquity
		sectorCounts[sec]++
		approved = append(approved, c)
	}
	return approved, blocked
}

func appendNote(base, note string) string {
	if base == "" {
		return note
	}
	return base + " | " + note
}

// FeatureSnapshot builds the analytics_daily_signals.features_snapshot payload
// (matches storage.upsert_daily_signals _sanitize_for_json(features)).
func (c *Candidate) FeatureSnapshot() map[string]any {
	sf := func(p *float64) float64 {
		if p == nil {
			return 0.0
		}
		return *p
	}
	return map[string]any{
		"cmf":                c.CMFV,
		"rsi":                c.RSIV,
		"mfi":                c.MFIV,
		"wyckoff_phase":      c.WP,
		"vcp_grade":          c.VCPGrade,
		"smart_money_notes":  c.SmartMoneyNotes,
		"sector_notes":       c.SectorNotes,
		"gate_notes":         c.GateNotes,
		"vr":                 c.VR,
		"atr_v":              c.ATRV,
		"sl_pct":             c.SLPct,
		"tp_pct":             c.TPPct,
		"rr_ratio":           c.RRRatio,
		"rs_score":           c.RSScore,
		"persistence_5d":     c.Persistence5d,
		"turnover_idr":       c.TurnoverToday,
		"wyckoff_name":       c.WN,
		"ai_prob_win":        sf(c.AIProbWin),
		"ai_prob_win_pct":    sf(c.AIProbWinPct),
		"ai_pred_mae":        sf(c.AIPredMAE),
		"ai_pred_mfe":        sf(c.AIPredMFE),
		"ai_approved":        c.AIApproved,
		"ai_shadow_approved": c.AIShadowApproved,
		"kelly_alloc":        c.KellyAlloc,
		"kelly_fraction":     c.KellyFraction,
	}
}

// ResolveMLProb ports storage._resolve_ml_prob with ML_PROB_HONEST_NULL=true.
func (c *Candidate) ResolveMLProb() *float64 {
	if c.AIProbWinPct != nil {
		return c.AIProbWinPct
	}
	return c.MLWinProb
}

// ResolveMLLabel ports storage._resolve_ml_label.
func (c *Candidate) ResolveMLLabel(prob *float64) *string {
	if c.MLLabel != nil && *c.MLLabel != "" {
		v := *c.MLLabel
		return &v
	}
	if prob == nil {
		return nil
	}
	switch {
	case *prob >= 50:
		return strPtr("WIN")
	case *prob >= 35:
		return strPtr("HOLD")
	default:
		return strPtr("LOSS")
	}
}

// SignalFeaturesJSON builds the signals.features_snapshot JSON string
// (matches scanner.log_signal_to_db key-by-key).
func (c *Candidate) SignalFeaturesJSON() []byte {
	m := map[string]any{
		"composite_score":           c.Score,
		"raw_score":                 c.RawScore,
		"ts":                        c.TS,
		"sm_score":                  c.SMScore,
		"sec_score":                 c.SecScore,
		"vcp_grade":                 c.VCPGrade,
		"vcp_score":                 c.VCPScore,
		"wp":                        c.WP,
		"cmf_v":                     c.CMFV,
		"rsi_v":                     c.RSIV,
		"mfi_v":                     c.MFIV,
		"vr":                        c.VR,
		"atr_v":                     c.ATRV,
		"sl_pct":                    c.SLPct,
		"tp_pct":                    c.TPPct,
		"rs_score":                  c.RSScore,
		"obv_up":                    c.OBVUp,
		"gate_penalty":              c.GatePenalty,
		"fund_penalty":              c.FundPenalty,
		"phase_bonus":               c.PhaseBonus,
		"big_cap_bonus":             c.BigCapBonus,
		"regime_multiplier":         c.RegimeMultiplier,
		"market_state":              c.MarketState,
		"market_state_ord":          c.MarketStateOrd,
		"cumulative_foreign_flow_t": c.CumFlowT,
		"daily_foreign_flow_t":      c.DailyFlowT,
		"cumulative_foreign_flow":   c.CumFlow,
		"daily_foreign_flow":        c.DailyFlow,
		"gate_notes":                c.GateNotes,
		"rr_ratio":                  c.RRRatio,
		"persistence_5d":            c.Persistence5d,
		"foreign_zscore":            c.ForeignZScore,
		"turnover_today":            c.TurnoverToday,
		"vol_today_lot":             c.VolTodayLot,
		"wyckoff_name":              c.WN,
		"wyckoff_conf":              c.WConf,
		"hard_cap":                  c.HardCap,
		"ai_prob_win":               c.AIProbWin,
		"ai_prob_win_pct":           c.AIProbWinPct,
		"ml_win_prob":               c.MLWinProb,
		"ai_pred_mae":               c.AIPredMAE,
		"ai_pred_mfe":               c.AIPredMFE,
		"ai_approved":               c.AIApproved,
		"ai_shadow_approved":        c.AIShadowApproved,
		"ai_label":                  c.AILabel,
		"kelly_alloc":               c.KellyAlloc,
		"kelly_fraction":            c.KellyFraction,
	}
	b, _ := json.Marshal(m)
	return b
}

// DateString returns YYYY-MM-DD of the candidate's trade date.
func (c *Candidate) DateString() string { return c.Date }

// parseDate parses YYYY-MM-DD in WIB-neutral UTC date terms.
func parseDate(s string) (time.Time, error) {
	return time.Parse("2006-01-02", s)
}
