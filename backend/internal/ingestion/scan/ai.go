package scan

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
)

// HGB model JSON layout (produced by tools/export_hgb.py).
type hgbModel struct {
	Version          string          `json:"version"`
	GateStatus       string          `json:"gate_status"`
	OptimalThreshold float64         `json:"optimal_threshold"`
	FeatureColumns   []string        `json:"feature_columns"`
	Calibrated       []hgbCalibrated `json:"calibrated"`
	Regressors       struct {
		MAE hgbBooster `json:"mae"`
		MFE hgbBooster `json:"mfe"`
	} `json:"regressors"`
}

type hgbCalibrated struct {
	hgbBooster
	A float64 `json:"a"`
	B float64 `json:"b"`
}

type hgbBooster struct {
	Baseline      float64     `json:"baseline"`
	LearningRate  float64     `json:"learning_rate"`
	BinThresholds [][]float64 `json:"bin_thresholds"`
	MissingBin    int         `json:"missing_bin"`
	Trees         []hgbTree   `json:"trees"`
}

type hgbTree struct {
	Nodes [][]float64 `json:"nodes"`
}

// AIResult is one inference output.
type AIResult struct {
	ProbWin        *float64
	PredMAE        *float64
	PredMFE        *float64
	Approved       bool
	ShadowApproved *bool
	Label          string
	KellyAlloc     string
	KellyFraction  float64
}

// AIEngine is the Go port of scanner.predict_with_ai for the shadow gate.
type AIEngine struct {
	model     *hgbModel
	threshold float64
	gateMode  string
	enabled   bool
}

// LoadAIEngine reads the exported model JSON. A missing file returns a disabled
// engine (rule-based fallback), never an error, matching scanner.py behaviour.
func LoadAIEngine(path string) (*AIEngine, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return &AIEngine{enabled: false}, nil
	}
	var m hgbModel
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse model: %w", err)
	}
	return &AIEngine{model: &m, threshold: m.OptimalThreshold, gateMode: "shadow", enabled: true}, nil
}

// DisabledAI returns an engine that mirrors AI_ENABLED=false.
func DisabledAI() *AIEngine { return &AIEngine{enabled: false} }

// SetGateMode overrides the gate mode (shadow | hard_veto | soft_penalty | disabled).
func (e *AIEngine) SetGateMode(mode string) { e.gateMode = mode }

// GateMode returns the active gate mode.
func (e *AIEngine) GateMode() string {
	if e == nil || !e.enabled {
		return "disabled"
	}
	return e.gateMode
}

// GateStatus reports the model gate status from metadata ("FAIL", "UNKNOWN", ...).
func (e *AIEngine) GateStatus() string {
	if e == nil || e.model == nil {
		return "UNKNOWN"
	}
	return e.model.GateStatus
}

// Version reports the model version string.
func (e *AIEngine) Version() string {
	if e == nil || e.model == nil {
		return ""
	}
	return e.model.Version
}

// Predict ports predict_with_ai for the shadow path plus the vetoing modes.
func (e *AIEngine) Predict(c *Candidate) AIResult {
	if e == nil || !e.enabled || e.model == nil || e.gateMode == "disabled" {
		label := "UNRATED"
		alloc := "STANDARD"
		if e != nil && e.gateMode == "disabled" {
			label = "DISABLED"
			alloc = "DISABLED"
		}
		return AIResult{Approved: true, Label: label, KellyAlloc: alloc}
	}
	features := e.extractFeatures(c)
	prob, ok := e.classify(features)
	if !ok {
		return AIResult{Approved: true, Label: "FALLBACK", KellyAlloc: "STANDARD", KellyFraction: 0.05}
	}
	mae := e.regress(&e.model.Regressors.MAE, features)
	mfe := e.regress(&e.model.Regressors.MFE, features)

	if e.gateMode == "shadow" {
		shadow := prob >= e.threshold
		label := "SHADOW_APPROVED"
		if !shadow {
			label = "SHADOW_REJECTED"
		}
		return AIResult{
			ProbWin: &prob, PredMAE: &mae, PredMFE: &mfe,
			Approved: true, ShadowApproved: &shadow, Label: label,
			KellyAlloc: "STANDARD (SHADOW)", KellyFraction: 0.05,
		}
	}

	approved := prob >= e.threshold
	var label string
	switch {
	case prob >= 0.65:
		label = "HIGH_CONVICTION"
	case prob >= 0.50:
		label = "APPROVED"
	case prob >= 0.35:
		label = "MODERATE"
	default:
		label = "REJECTED"
	}
	expUpside := math.Max(mfe, c.TPPct)
	expDownside := math.Max(math.Max(math.Abs(mae), c.SLPct), 1.0)
	b := math.Max(expUpside/expDownside, 0.5)
	p := prob
	fullKelly := (p*b - (1 - p)) / b
	halfKelly := math.Max(0, fullKelly*0.5)

	maxCap := 0.25
	liqPenalty := false
	if c.VR < 0.50 {
		maxCap = math.Min(maxCap, 0.10)
		liqPenalty = true
	}
	if c.SpreadPct >= 2.0 {
		maxCap = math.Min(maxCap, 0.10)
		liqPenalty = true
	}
	if c.TurnoverToday > 0 && c.TurnoverToday < 3_000_000_000 {
		maxCap = math.Min(maxCap, 0.12)
	}
	capped := math.Min(halfKelly, maxCap)
	suffix := ""
	if liqPenalty && capped > 0.01 {
		suffix = " ⚠️ LIQ_ADJ"
	}
	var kellyDesc string
	switch {
	case !approved || capped <= 0.01:
		kellyDesc = "SKIP / NO ALLOC"
	case capped >= 0.15:
		kellyDesc = fmt.Sprintf("AGGRESSIVE (%.0f%%)%s", capped*100, suffix)
	case capped >= 0.08:
		kellyDesc = fmt.Sprintf("OPTIMAL (%.0f%%)%s", capped*100, suffix)
	default:
		kellyDesc = fmt.Sprintf("LIGHT (%.0f%%)%s", capped*100, suffix)
	}
	kf := roundTo(capped, 3)
	return AIResult{
		ProbWin: &prob, PredMAE: &mae, PredMFE: &mfe,
		Approved: approved, Label: label, KellyAlloc: kellyDesc, KellyFraction: kf,
	}
}

// extractFeatures ports scanner.extract_ml_features for the v1.5 legacy schema.
func (e *AIEngine) extractFeatures(c *Candidate) []float64 {
	lp := math.Max(c.LP, 1.0)
	atrPct := c.ATRV / lp * 100.0
	wyckoffMap := map[string]float64{"UNKNOWN": 0, "A": 1, "B": 2, "C": 3, "D": 4, "E": 5}
	vcpMap := map[string]float64{"NONE": 0, "C": 1, "B": 2, "A": 3}
	legacy := map[string]float64{
		"rsi":                       c.RSIV,
		"mfi":                       c.MFIV,
		"cmf":                       c.CMFV,
		"ts_score":                  float64(c.TS),
		"vr":                        c.VR,
		"atr_pct":                   atrPct,
		"obv_up":                    float64(c.OBVUp),
		"wyckoff_phase_ord":         wyckoffMap[c.WP],
		"wyckoff_conf":              float64(c.WConf),
		"vcp_grade_ord":             vcpMap[c.VCPGrade],
		"vcp_score":                 float64(c.VCPScore),
		"phase_bonus":               float64(c.PhaseBonus),
		"sm_score":                  float64(c.SMScore),
		"foreign_zscore":            c.ForeignZScore,
		"foreign_hhi":               0.15,
		"hmm_acc_prob":              0.33,
		"hmm_dist_prob":             0.33,
		"persistence_5d":            c.Persistence5d,
		"sec_score":                 float64(c.SecScore),
		"rs_score":                  float64(c.RSScore),
		"regime_mult":               c.RegimeMultiplier,
		"composite_score":           float64(c.Score),
		"gate_penalty":              float64(c.GatePenalty),
		"fund_penalty":              float64(c.FundPenalty),
		"big_cap_bonus":             float64(c.BigCapBonus),
		"market_state_ord":          float64(c.MarketStateOrd),
		"cumulative_foreign_flow_t": c.CumFlowT,
		"daily_foreign_flow_t":      c.DailyFlowT,
		"target_rr":                 c.RRRatio,
		"tp_pct":                    c.TPPct,
		"sl_pct":                    c.SLPct,
	}
	cols := e.model.FeatureColumns
	out := make([]float64, len(cols))
	for i, name := range cols {
		if v, ok := legacy[name]; ok {
			out[i] = v
		}
	}
	return out
}

// binRow converts raw features to HGB bins using the exported thresholds
// (numpy.searchsorted(side='left'), NaN -> missing bin).
func binRow(thresholds [][]float64, missingBin int, x []float64) []int {
	bins := make([]int, len(thresholds))
	for f, t := range thresholds {
		if f >= len(x) || isNaN(x[f]) {
			bins[f] = missingBin
			continue
		}
		bins[f] = sort.SearchFloat64s(t, x[f])
	}
	return bins
}

func (e *AIEngine) classify(x []float64) (float64, bool) {
	if len(e.model.Calibrated) == 0 {
		return 0, false
	}
	var sum float64
	for _, cc := range e.model.Calibrated {
		raw := rawScore(&cc.hgbBooster, x)
		z := -(cc.A*raw + cc.B)
		sum += 1.0 / (1.0 + math.Exp(-z))
	}
	return sum / float64(len(e.model.Calibrated)), true
}

func (e *AIEngine) regress(b *hgbBooster, x []float64) float64 {
	return rawScore(b, x)
}

func rawScore(b *hgbBooster, x []float64) float64 {
	bins := binRow(b.BinThresholds, b.MissingBin, x)
	total := b.Baseline
	for _, tree := range b.Trees {
		if len(tree.Nodes) == 0 {
			continue
		}
		i := 0
		for {
			node := tree.Nodes[i]
			if len(node) < 8 {
				break
			}
			if node[7] == 1 {
				total += node[0]
				break
			}
			f := int(node[1])
			var v int
			if f >= 0 && f < len(bins) {
				v = bins[f]
			} else {
				v = b.MissingBin
			}
			if v == b.MissingBin {
				if node[3] == 1 {
					i = int(node[4])
				} else {
					i = int(node[5])
				}
			} else if float64(v) <= node[6] {
				i = int(node[4])
			} else {
				i = int(node[5])
			}
			if i < 0 || i >= len(tree.Nodes) {
				break
			}
		}
	}
	return total
}
