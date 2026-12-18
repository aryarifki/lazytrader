package scan

import (
	"fmt"
	"math"
	"strings"
)

func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// Gates holds the tiered gate verdict.
type Gates struct {
	Passes      bool
	SoftPenalty int
	HardCap     *int
	Reason      string
}

// CheckTieredGates ports scanner.check_tiered_gates.
func CheckTieredGates(s *Series, wp string, cmfV, mfiV, vr, rsiV float64, broker *BrokerEntry, analytics *AnalyticsEntry, regime Regime, avgTurnover float64) Gates {
	p := s.Closes()
	soft := 0
	var hardCap *int
	var reasons []string

	fnet, totalVal := 0.0, 0.0
	if broker != nil {
		fnet, totalVal = broker.FNet, broker.TotalVal
	}
	fnetPct := 0.0
	if totalVal > 0 {
		fnetPct = fnet / totalVal * 100
	}
	foreignZ := 0.0
	if analytics != nil {
		foreignZ = analytics.ForeignZScore
	}

	// Tier 1: hard block
	if wp == "A" && (fnetPct < -10.0 || foreignZ < -2.5) {
		return Gates{Passes: false, Reason: "Hard Block: Fase A Climax + Heavy Foreign Dump"}
	}
	// Tier 2: hard cap
	if wp == "A" {
		c := 45
		hardCap = &c
		reasons = append(reasons, "Hard Cap 45 (Fase A Climax)")
	}
	if fnetPct < -15.0 {
		v := 45
		if hardCap != nil && *hardCap < v {
			v = *hardCap
		}
		hardCap = &v
		reasons = append(reasons, "Hard Cap 45 (Asing Net Sell >15%)")
	}
	// Tier 3: soft penalties
	if wp == "E" && rsiV > 78 {
		soft += 15
		reasons = append(reasons, "Fase E Overextended (RSI > 78)")
	}
	marketBearish := regime.Name == "BEAR" || regime.Name == "CRASH" || regime.Name == "RISK_OFF"
	if len(p) >= 50 && !marketBearish {
		ma50 := at(rollingMean(p, 50), -1)
		lp := at(p, -1)
		if wp == "B" && lp < ma50*0.98 {
			soft += 10
			reasons = append(reasons, "Phase B < MA50")
		}
		if wp == "C" {
			ma20 := lp
			if len(p) >= 20 {
				ma20 = at(rollingMean(p, 20), -1)
			}
			if lp < ma20*0.92 {
				soft += 10
				reasons = append(reasons, "Phase C turun dalam")
			}
		}
	}
	volThreshold := 1.0
	if avgTurnover >= 75_000_000_000 {
		volThreshold = 0.8
	}
	if wp == "B" && vr < volThreshold {
		soft += 15
		reasons = append(reasons, sprintf("Vol %.1fx < %.1fx", vr, volThreshold))
	}
	if wp == "B" {
		if cmfV < 0.05 {
			soft += 5
			reasons = append(reasons, "CMF lemah")
		}
		if mfiV > 75 {
			soft += 10
			reasons = append(reasons, "MFI > 75")
		}
	}
	if wp == "B" && rsiV > 75 {
		soft += 10
		reasons = append(reasons, "RSI > 75")
	}
	if wp == "D" && rsiV > 72 {
		soft += 10
		reasons = append(reasons, "RSI > 72")
	}
	if wp != "C" && rsiV < 20 {
		soft += 10
		reasons = append(reasons, "RSI < 20")
	}
	if len(p) >= 20 {
		pMax20 := tailMax(p, 20)
		lpCur := at(p, -1)
		if lpCur >= pMax20*0.985 && foreignZ < -1.5 {
			soft += 12
			reasons = append(reasons, sprintf("SM Bearish Divergence (Dekat Puncak tapi Foreign Dump Z=%.2f)", foreignZ))
		}
	}
	reason := "Clear"
	if len(reasons) > 0 {
		reason = strings.Join(reasons, " | ")
	}
	return Gates{Passes: true, SoftPenalty: soft, HardCap: hardCap, Reason: reason}
}

// SignalOptions carries the scoring-relevant feature flags.
type SignalOptions struct {
	ScoringThresholdFix bool
	PhaseBonusFixed     bool
	VCPNoneNeutral      bool
	MFIBugFixed         bool
	ActiveSuppression   bool
}

// DefaultSignalOptions matches the live feature_flags.yaml.
func DefaultSignalOptions() SignalOptions {
	return SignalOptions{
		ScoringThresholdFix: true,
		PhaseBonusFixed:     true,
		VCPNoneNeutral:      true,
		MFIBugFixed:         true,
		ActiveSuppression:   true,
	}
}

// Result is the full compute_signal_v1 output.
type Result struct {
	Ticker string
	Date   string

	Blocked     bool
	Score       int
	RawScore    int
	RegimeScore int

	TS       int
	SMScore  int
	SecScore int

	VCPGrade string
	VCPScore int
	WP       string
	WN       string
	WConf    int

	CMFV    float64
	MFIV    float64
	RSIV    float64
	OBVDir  string
	OBVUp   int
	VR      float64
	LP      float64
	ATRV    float64
	SL      float64
	SLPct   float64
	TP      float64
	TPPct   float64
	RRRatio float64

	RSScore  int
	RSInterp string

	SmartMoneyNotes string
	SectorNotes     string
	GateNotes       string
	GatePenalty     int
	HardCap         *int
	PhaseBonus      int
	BigCapBonus     int

	Persistence5d float64
	ForeignZScore float64
	TurnoverToday float64
	SpreadPct     float64
	VolTodayLot   float64

	RegimeMultiplier float64
	RegimeName       string
	MarketState      string
	MarketStateOrd   int
	CumFlowT         float64
	DailyFlowT       float64
	CumFlow          float64
	DailyFlow        float64

	FundOK      bool
	FundPenalty int

	SignalType string
}

// ComputeSignal ports scanner.compute_signal_v1. Returns nil when the ticker is
// hard-blocked or dead/suspended (atr<=0 or last close<=0).
func ComputeSignal(s *Series, ihsg *Series, regime Regime, sectors map[string]*Series, tickerSector string, broker *BrokerEntry, analytics *AnalyticsEntry, fund *FundEntry, opt SignalOptions) *Result {
	n := len(s.Bars)
	if n == 0 {
		return nil
	}
	const p = 14
	c, h, l, v, val := s.Closes(), s.Highs(), s.Lows(), s.Volumes(), s.Values()

	cmfSeries := CMF(h, l, c, v, p)
	obvSeries := OBV(c, v)
	mfiSeries := MFI(h, l, c, v, p, opt.MFIBugFixed)
	atrSeries := ATR(h, l, c, p)
	rsiSeries := RSI(c, p)

	wp, wn, wconf := WyckoffPhase(s, obvSeries)
	lp := at(c, -1)
	cmfV := lastOr(cmfSeries, 0)
	mfiV := lastOr(mfiSeries, 50)
	rsiV := lastOr(rsiSeries, 50)
	atrV := lastOr(atrSeries, lp*0.02)
	k10 := 10
	if n-1 < k10 {
		k10 = n - 1
	}
	obvUp := at(obvSeries, -1) > at(obvSeries, -k10)
	av := tailMean(v, 20)
	vr := 1.0
	if av > 0 {
		vr = at(v, -1) / av
	}

	if atrV <= 0 || lp <= 0 {
		return nil
	}

	volTodayShares := at(v, -1)
	volTodayLot := volTodayShares / 100.0
	turnoverToday := at(val, -1)
	if turnoverToday == 0 {
		turnoverToday = lp * volTodayShares
	}
	avgTurnover := tailMean(val, 20)
	if avgTurnover == 0 {
		prod := make([]float64, n)
		for i := 0; i < n; i++ {
			prod[i] = c[i] * v[i]
		}
		avgTurnover = tailMean(prod, 20)
	}

	g := CheckTieredGates(s, wp, cmfV, mfiV, vr, rsiV, broker, analytics, regime, avgTurnover)
	if !g.Passes {
		return nil
	}

	ts := 50.0 + clipf(cmfV*120, -24, 24)
	switch {
	case mfiV < 30:
		ts += 15
	case mfiV < 45:
		ts += 7
	case mfiV > 70:
		ts -= 15
	}
	tsI := int(clipf(math.RoundToEven(ts), 0, 100))

	bigCapBonus := 0
	if tsI >= 55 {
		if avgTurnover >= 75_000_000_000 {
			bigCapBonus = 12
		} else if avgTurnover >= 25_000_000_000 {
			bigCapBonus = 6
		}
	}

	phaseBonus := -5
	if opt.PhaseBonusFixed {
		phaseBonus = map[string]int{"C": 25, "D": 20, "E": 10, "B": 0, "UNKNOWN": 0, "A": -20}[wp]
	} else {
		phaseBonus = map[string]int{"C": 25, "D": 20, "E": 10, "B": 0, "UNKNOWN": -5, "A": -30}[wp]
	}

	vcpGrade := DetectVCPGrade(s)
	var vcpS int
	if opt.VCPNoneNeutral {
		vcpS = map[string]int{"A": 90, "B": 75, "C": 60, "NONE": 50}[vcpGrade]
	} else {
		vcpS = map[string]int{"A": 90, "B": 70, "C": 40, "NONE": 0}[vcpGrade]
	}

	rsScore, rsInterp, _ := CalcRS(s, ihsg)
	smScore, smNotes := SmartMoneyScore(broker, analytics)
	fundOK, fundPenalty, _ := FundCheck(fund)
	secScore, secNotes := SectorScore(tickerSector, sectors, ihsg)

	rawComposite := float64(tsI)*0.30 + float64(smScore)*0.35 + float64(secScore)*0.15 + float64(vcpS)*0.10 + float64(rsScore)*0.10
	raw := int(clipf(math.RoundToEven(rawComposite+float64(phaseBonus+bigCapBonus-fundPenalty-g.SoftPenalty)), 0, 100))
	final := int(clipf(math.RoundToEven(float64(raw)*regime.Multiplier), 0, 100))
	if g.HardCap != nil && final > *g.HardCap {
		final = *g.HardCap
	}
	score := raw
	if !opt.ScoringThresholdFix {
		score = final
	}
	if g.HardCap != nil && score > *g.HardCap {
		score = *g.HardCap
	}

	atrBuffer := 1.8 * atrV
	if vcpGrade == "A" || vcpGrade == "B" {
		atrBuffer = 1.5 * atrV
	}
	slByATR := lp - atrBuffer
	swingLow := tailMin(l, 10) * 0.985
	calculatedSL := math.Max(slByATR, swingLow)
	minRisk := math.Max(0.035, 1.2*atrV/(lp+1e-9))
	riskPct := (lp - calculatedSL) / (lp + 1e-9)
	riskPct = clipf(riskPct, minRisk, 0.09)
	sl := math.RoundToEven(lp * (1.0 - riskPct))

	targetRR := 1.8
	switch {
	case vcpGrade == "A" || wp == "C":
		targetRR = 3.0
	case vcpGrade == "B" || wp == "D":
		targetRR = 2.5
	case vcpGrade == "C" || wp == "E":
		targetRR = 2.0
	}
	tpRaw := lp + (targetRR * (lp - sl))
	if (tpRaw-lp)/(lp+1e-9) > 0.35 {
		tpRaw = lp * 1.35
	}
	tp := math.Max(math.RoundToEven(tpRaw), math.RoundToEven(lp+1.5*(lp-sl)))
	slPct := (lp - sl) / (lp + 1e-9) * 100
	tpPct := (tp - lp) / (lp + 1e-9) * 100
	rrRatio := roundTo(tpPct/(slPct+1e-9), 2)

	pers5d := 0.5
	if broker != nil {
		pers5d = broker.Persistence5d
	}
	zVal := 0.0
	if analytics != nil {
		zVal = analytics.ForeignZScore
	}

	sigType := "BUY"
	if score >= 78 {
		sigType = "STRONG_BUY"
	}

	return &Result{
		Ticker:      s.Ticker,
		Date:        s.Bars[n-1].Date.Format("2006-01-02"),
		Score:       score,
		RawScore:    raw,
		RegimeScore: final,
		TS:          tsI,
		SMScore:     smScore,
		SecScore:    secScore,
		VCPGrade:    vcpGrade,
		VCPScore:    vcpS,
		WP:          wp,
		WN:          wn,
		WConf:       wconf,
		CMFV:        roundTo(cmfV, 4),
		MFIV:        roundTo(mfiV, 1),
		RSIV:        roundTo(rsiV, 1),
		OBVDir:      map[bool]string{true: "Rising ▲", false: "Falling ▼"}[obvUp],
		OBVUp:       map[bool]int{true: 1, false: 0}[obvUp],
		VR:          roundTo(vr, 2),
		LP:          lp,
		ATRV:        math.RoundToEven(atrV),
		SL:          sl,
		SLPct:       roundTo(slPct, 1),
		TP:          tp,
		TPPct:       roundTo(tpPct, 1),
		RRRatio:     rrRatio,
		RSScore:     rsScore,
		RSInterp:    rsInterp,

		SmartMoneyNotes: smNotes,
		SectorNotes:     secNotes,
		GateNotes:       g.Reason,
		GatePenalty:     g.SoftPenalty,
		HardCap:         g.HardCap,
		PhaseBonus:      phaseBonus,
		BigCapBonus:     bigCapBonus,

		Persistence5d: roundTo(pers5d, 4),
		ForeignZScore: zVal,
		TurnoverToday: turnoverToday,
		SpreadPct:     roundTo(idxTickSize(lp)/math.Max(lp, 1.0)*100.0, 3),
		VolTodayLot:   volTodayLot,

		RegimeMultiplier: regime.Multiplier,
		RegimeName:       regime.Name,
		MarketState:      regime.ExodusMacro.MarketState,
		MarketStateOrd:   regime.ExodusMacro.MarketStateOrd,
		CumFlowT:         regime.ExodusMacro.CumulativeForeignFlowT,
		DailyFlowT:       regime.ExodusMacro.DailyForeignFlowT,
		CumFlow:          regime.ExodusMacro.CumulativeForeignFlow,
		DailyFlow:        regime.ExodusMacro.DailyForeignFlow,

		FundOK:      fundOK,
		FundPenalty: fundPenalty,
		SignalType:  sigType,
	}
}

// DynamicThreshold ports the threshold ladder in scan_once.
func DynamicThreshold(regime Regime, minScore int) (int, string) {
	exodus := regime.ExodusMacro.MarketState
	switch {
	case regime.Name == "BULL" && exodus != "CRASH" && exodus != "WARNING":
		return 60, "bull"
	case regime.Name == "CRASH" || regime.Name == "PANIC" || exodus == "CRASH":
		return 75, "crash"
	case regime.Name == "BEAR" || regime.Name == "RISK_OFF" || exodus == "WARNING":
		return 70, "bear"
	default:
		return minScore, "standard"
	}
}
