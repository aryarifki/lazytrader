package scan

import (
	"math"
	"sort"
)

// ExodusThresholdMode values mirror feature_flags.yaml.
const (
	ExodusModeAbsolute = "absolute"
	ExodusModeHybrid   = "hybrid_p5_p15"
)

const (
	exodusThresholdWindow = 252
	exodusThresholdMinObs = 60
	exodusPctl3d          = 5.0
	exodusPctl5d          = 15.0
	recoveryRelFraction   = 0.60
	recoveryFloorFlow     = 1.00e12
	convictionRelFraction = 0.15
)

// RegimeOptions carries the feature flags that change regime semantics.
type RegimeOptions struct {
	DDWindow       int
	BreakerMode    string // exodus_or_acute_crash | legacy_252d
	ExodusExitFix  bool
	ExodusRecovery bool
	ExodusMode     string
}

// DefaultRegimeOptions matches the live feature_flags.yaml.
func DefaultRegimeOptions() RegimeOptions {
	return RegimeOptions{
		DDWindow:       90,
		BreakerMode:    "exodus_or_acute_crash",
		ExodusExitFix:  true,
		ExodusRecovery: true,
		ExodusMode:     ExodusModeHybrid,
	}
}

// MarketRegime ports scanner.get_market_regime.
func MarketRegime(ihsg *Series, opt RegimeOptions) Regime {
	if ihsg == nil || len(ihsg.Bars) < 50 {
		return Regime{Name: "UNKNOWN", Multiplier: 1.0, Desc: "IHSG unavailable"}
	}
	c := ihsg.Closes()
	n := len(c)
	ma50 := rollingMean(c, 50)
	maWin := n
	if maWin > 200 {
		maWin = 200
	}
	ma200 := rollingMean(c, maWin)
	lp := at(c, -1)
	k60 := 60
	if n-1 < k60 {
		k60 = n - 1
	}
	ret60 := (lp/at(c, -k60) - 1) * 100
	ddWindow := opt.DDWindow
	if ddWindow <= 0 {
		ddWindow = 90
	}
	peak252 := tailMax(c, 252)
	dd252 := (lp - peak252) / (peak252 + 1e-9) * 100
	win := ddWindow
	if win < 20 {
		win = 20
	}
	if win > n {
		win = n
	}
	peakWin := tailMax(c, win)
	dd := (lp - peakWin) / (peakWin + 1e-9) * 100

	ddEff := dd
	crashDDThr := -30.0
	winLabel := win
	if opt.BreakerMode == "legacy_252d" {
		ddEff = dd252
		crashDDThr = -40.0
		winLabel = 252
	}
	aboveMa50 := lp > at(ma50, -1)
	aboveMa200 := lp > at(ma200, -1)
	k20 := 20
	if n-1 < k20 {
		k20 = n - 1
	}
	ma50Up := at(ma50, -1) > at(ma50, -k20)

	desc := ""
	mult := 1.0
	name := "MIXED"
	switch {
	case ddEff < crashDDThr || ret60 < -28:
		name, mult = "CRASH", 0.65
		desc = sprintf("IHSG acute crash (%.1f%%/%dd, 252d %.1f%%)", ddEff, winLabel, dd252)
	case ddEff < -20 || ret60 < -15:
		name, mult = "BEAR", 0.85
		desc = sprintf("IHSG bear (%.1f%%/%dd, 252d %.1f%%)", ddEff, winLabel, dd252)
	case (ddEff < -10 && !aboveMa50) || ret60 < -12:
		name, mult = "RISK_OFF", 0.75
		desc = "IHSG risk-off"
	case ddEff < -5 && aboveMa200 && ret60 < -3:
		name, mult = "CORRECTION", 0.90
		desc = "IHSG koreksi"
	case aboveMa50 && aboveMa200 && ma50Up:
		name, mult = "BULL", 1.05
		desc = "IHSG uptrend"
	default:
		name, mult = "MIXED", 0.90
		desc = "IHSG mixed"
	}
	return Regime{Name: name, Multiplier: mult, Desc: desc}
}

// ExodusPoint is one row of the price-derived foreign flow timeline.
type ExodusPoint struct {
	Date       string
	IHSGClose  float64
	DailyFlow  float64
	Cumulative float64
	State      string
}

// RunExodusStateMachine ports scanner._run_exodus_state_machine (v3.2).
func RunExodusStateMachine(timeline []ExodusPoint, exitFix, recoveryFix bool, mode string) {
	const (
		crash1dThreshold   = -2.50e12
		crash3dThreshold   = -3.00e12
		warning1dThreshold = -1.00e12
		warning5dThreshold = -2.00e12
		convictionFloor    = 300e9
		climacticThreshold = 1.20e12
		exitQuietSessions  = 8
	)
	if mode == "" {
		mode = ExodusModeAbsolute
	}
	var flow3dHistory, flow5dHistory []float64
	inCrash := false
	consecPositive := 0
	cumulativeExodus := 0.0
	recoveryTestCounter := 0
	bottomReferencePrice := 0.0
	bottomReferenceExodus := 0.0
	cumulativeRecoveryFlow := 0.0
	episodeLow := 0.0
	sessionsSinceLow := 0
	sessionsSinceTrigger := 0
	best5dInflow := 0.0

	for i := range timeline {
		row := &timeline[i]
		flow := row.DailyFlow
		ihsg := row.IHSGClose

		start3d := i - 2
		if start3d < 0 {
			start3d = 0
		}
		flow3d := 0.0
		for j := start3d; j <= i; j++ {
			flow3d += timeline[j].DailyFlow
		}
		start5d := i - 4
		if start5d < 0 {
			start5d = 0
		}
		flow5d := 0.0
		for j := start5d; j <= i; j++ {
			flow5d += timeline[j].DailyFlow
		}
		if flow5d > best5dInflow {
			best5dInflow = flow5d
		}
		baseIHSG := timeline[start5d].IHSGClose
		ihsgDrop5d := 0.0
		if baseIHSG > 0 {
			ihsgDrop5d = (ihsg - baseIHSG) / baseIHSG * 100
		}
		thr3d := crash3dThreshold
		thr5d := warning5dThreshold
		if mode == ExodusModeHybrid {
			if len(flow3dHistory) >= exodusThresholdMinObs {
				thr3d = math.Min(thr3d, pctlLast(flow3dHistory, exodusPctl3d))
			}
			if len(flow5dHistory) >= exodusThresholdMinObs {
				thr5d = math.Min(thr5d, pctlLast(flow5dHistory, exodusPctl5d))
			}
		}
		isCrashTrigger := flow <= crash1dThreshold || flow3d <= thr3d

		if exitFix && !inCrash && episodeLow > 0 && ihsg < episodeLow*0.98 {
			inCrash = true
			sessionsSinceTrigger = 0
			sessionsSinceLow = 0
			episodeLow = ihsg
		}
		if isCrashTrigger {
			if !inCrash || episodeLow <= 0 {
				episodeLow = ihsg
				sessionsSinceLow = 0
			}
			inCrash = true
			sessionsSinceTrigger = 0
		} else {
			sessionsSinceTrigger++
		}
		if inCrash {
			if ihsg < episodeLow {
				episodeLow = ihsg
				sessionsSinceLow = 0
			} else if !isCrashTrigger {
				sessionsSinceLow++
			}
			if flow < 0 {
				cumulativeExodus += flow
			}
		}
		if flow > 0 {
			consecPositive++
		} else {
			consecPositive = 0
		}

		st := ""
		switch {
		case isCrashTrigger:
			st = "CRASH"
			recoveryTestCounter = 0
			cumulativeRecoveryFlow = 0
		case recoveryTestCounter > 0:
			cumulativeRecoveryFlow += flow
			if ihsg < bottomReferencePrice*0.98 {
				st = "CRASH"
				inCrash = true
				recoveryTestCounter = 0
				cumulativeExodus = -bottomReferenceExodus
				cumulativeRecoveryFlow = 0
				consecPositive = 0
			} else if recoveryTestCounter == 1 {
				var recoveryThreshold float64
				if recoveryFix {
					recoveryThreshold = math.Max(recoveryFloorFlow, recoveryRelFraction*best5dInflow)
				} else {
					recoveryThreshold = 0.05 * bottomReferenceExodus
				}
				if cumulativeRecoveryFlow >= recoveryThreshold && ihsg >= bottomReferencePrice {
					st = "CONFIRMED_BOTTOM"
					inCrash = false
					cumulativeExodus = 0
				} else {
					st = "CRASH"
					inCrash = true
					cumulativeExodus = -bottomReferenceExodus
				}
				recoveryTestCounter = 0
			} else {
				recoveryTestCounter--
				st = "RECOVERY_TESTING"
			}
		case inCrash && consecPositive >= 2:
			prevFlow := 0.0
			if i > 0 {
				prevFlow = timeline[i-1].DailyFlow
			}
			var convictionThresh float64
			if recoveryFix {
				convictionThresh = math.Max(convictionFloor, convictionRelFraction*best5dInflow)
			} else {
				convictionThresh = math.Max(convictionFloor, 0.03*math.Abs(cumulativeExodus))
			}
			hasConviction := flow >= convictionThresh || (flow+prevFlow) >= 2*convictionThresh
			prevIHSG := ihsg
			if i > 0 {
				prevIHSG = timeline[i-1].IHSGClose
			}
			isClimactic := flow >= climacticThreshold
			priceStabilizing := ihsg >= prevIHSG*0.99
			if hasConviction && (isClimactic || priceStabilizing) {
				st = "BOTTOMING"
				bottomReferencePrice = ihsg
				bottomReferenceExodus = math.Abs(cumulativeExodus)
				recoveryTestCounter = 5
				cumulativeRecoveryFlow = 0
			} else {
				st = "CRASH"
			}
		case exitFix && inCrash && sessionsSinceTrigger >= exitQuietSessions && sessionsSinceLow >= exitQuietSessions:
			st = "WARNING"
			inCrash = false
			cumulativeExodus = 0
			consecPositive = 0
		case inCrash:
			st = "CRASH"
		case flow5d <= thr5d && math.Abs(ihsgDrop5d) < 3.0:
			st = "WARNING"
		case flow <= warning1dThreshold:
			st = "WARNING"
		default:
			st = "NORMAL"
		}
		row.State = st
		flow3dHistory = append(flow3dHistory, flow3d)
		flow5dHistory = append(flow5dHistory, flow5d)
	}
}

func pctlLast(hist []float64, q float64) float64 {
	start := 0
	if len(hist) > exodusThresholdWindow {
		start = len(hist) - exodusThresholdWindow
	}
	window := append([]float64(nil), hist[start:]...)
	sort.Float64s(window)
	return percentile(window, q)
}

// MacroExodus derives the Exodus radar state for the last timeline point.
func MacroExodus(timeline []ExodusPoint, opt RegimeOptions) ExodusMacro {
	fallback := ExodusMacro{MarketState: "NORMAL"}
	if len(timeline) == 0 {
		return fallback
	}
	// Forward-fill IHSG close like the Python loader.
	lastIHSG := 6800.0
	for i := range timeline {
		if timeline[i].IHSGClose <= 0 {
			timeline[i].IHSGClose = lastIHSG
		} else {
			lastIHSG = timeline[i].IHSGClose
		}
	}
	RunExodusStateMachine(timeline, opt.ExodusExitFix, opt.ExodusRecovery, opt.ExodusMode)
	row := timeline[len(timeline)-1]
	ord := map[string]int{
		"NORMAL": 0, "WARNING": 1, "CRASH": 2,
		"BOTTOMING": 3, "RECOVERY_TESTING": 4, "CONFIRMED_BOTTOM": 5,
	}
	return ExodusMacro{
		MarketState:            row.State,
		MarketStateOrd:         ord[row.State],
		DailyForeignFlowT:      roundTo(row.DailyFlow/1e12, 4),
		CumulativeForeignFlowT: roundTo(row.Cumulative/1e12, 4),
		DailyForeignFlow:       row.DailyFlow,
		CumulativeForeignFlow:  row.Cumulative,
	}
}
