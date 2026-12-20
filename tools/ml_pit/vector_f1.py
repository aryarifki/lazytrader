#!/usr/bin/env python3
"""
tools/ml_pit/vector_f1.py — vectorised F1 technicals for the whole series at once.

compute_f1_technicals() re-slices the entire history for every as_of date, which is
O(dates x history). Every F1 indicator is causal (rolling/ewm only look backwards),
so one pass over the series yields the same numbers for every date.

Parity with the original extractor is proven in test_f1_parity.py, not assumed.
"""
from __future__ import annotations

from datetime import date

import numpy as np
import pandas as pd


def f1_series(df: pd.DataFrame) -> pd.DataFrame:
    """df: date, open, high, low, close, volume, value. Returns one row per date."""
    d = df.copy()
    d["date"] = pd.to_datetime(d["date"]).dt.date
    for c in ["open", "high", "low", "close", "volume", "value"]:
        d[c] = pd.to_numeric(d[c], errors="coerce").fillna(0.0)
    # same validity filter as the extractor: only tradable bars enter the series
    d = d[(d["close"] > 0) & (d["high"] > 0) & (d["low"] > 0)]
    d = d.sort_values("date").reset_index(drop=True)
    if d.empty:
        return pd.DataFrame(columns=["date"])

    close, high, low, vol = d["close"], d["high"], d["low"], d["volume"]
    out = pd.DataFrame({"date": d["date"]})

    for k in (1, 5, 10, 20, 60):
        prev = close.shift(k)
        r = (close / prev.where(prev > 0)) - 1.0
        out[f"ret_{k}d"] = r.round(4)
    out["ret_1d"] = out["ret_1d"].fillna(0.0)

    prev_close = close.shift(1)
    tr = pd.concat([high - low, (high - prev_close).abs(), (low - prev_close).abs()], axis=1).max(axis=1)
    atr14 = tr.ewm(alpha=1 / 14, min_periods=14, adjust=False).mean()
    atr14 = atr14.fillna((high - low).rolling(14).mean())
    out["atr14"] = atr14.round(2)
    out["atr_pct"] = ((atr14 / close.clip(lower=1.0)) * 100.0).round(4)

    delta = close.diff()
    ag = delta.clip(lower=0.0).ewm(alpha=1 / 14, min_periods=14, adjust=False).mean()
    al = (-delta.clip(upper=0.0)).ewm(alpha=1 / 14, min_periods=14, adjust=False).mean()
    with np.errstate(divide="ignore", invalid="ignore"):
        rs = ag / al
    rsi = 100.0 - (100.0 / (1.0 + rs))
    # monotonic guards exactly as the extractor
    rsi = rsi.mask((al == 0) & (ag > 0), 100.0)
    rsi = rsi.mask((ag == 0) & (al > 0), 0.0)
    rsi = rsi.mask((ag == 0) & (al == 0), 50.0)
    out["rsi14"] = rsi.round(2).fillna(50.0)

    tp = (high + low + close) / 3.0
    raw_mf = tp * vol
    tp_diff = tp.diff()
    pos_mf = raw_mf.where(tp_diff > 0, 0.0).rolling(14).sum()
    neg_mf = raw_mf.where(tp_diff < 0, 0.0).rolling(14).sum()
    with np.errstate(divide="ignore", invalid="ignore"):
        mfr = pos_mf / neg_mf
    mfi = 100.0 - (100.0 / (1.0 + mfr))
    mfi = mfi.mask((neg_mf == 0) & (pos_mf > 0), 100.0)
    mfi = mfi.mask((pos_mf == 0) & (neg_mf > 0), 0.0)
    mfi = mfi.mask((pos_mf == 0) & (neg_mf == 0), 50.0)
    out["mfi14"] = mfi.round(2).fillna(50.0)

    hl = (high - low).replace(0, np.nan)
    mf_mult = ((close - low) - (high - close)) / hl
    mf_vol = mf_mult.fillna(0.0) * vol
    vol_sum14 = vol.rolling(14).sum()
    with np.errstate(divide="ignore", invalid="ignore"):
        cmf = mf_vol.rolling(14).sum() / vol_sum14.where(vol_sum14 > 0)
    out["cmf14"] = cmf.round(4).fillna(0.0)

    vol_mean20 = vol.rolling(20, min_periods=1).mean()
    out["rvol20"] = (vol / vol_mean20.clip(lower=1.0)).round(2)

    for n in (20, 50, 200):
        ma = close.rolling(n, min_periods=1).mean()
        out[f"dist_ma{n}"] = ((close / ma.clip(lower=1e-9)) - 1.0).round(4)

    hi252 = high.rolling(252, min_periods=1).max()
    lo252 = low.rolling(252, min_periods=1).min()
    out["range_52w_pct"] = (((close - lo252) / (hi252 - lo252).clip(lower=1e-9)) * 100.0).round(2)

    val180 = d["value"].rolling(180, min_periods=1).sum()
    vol180 = vol.rolling(180, min_periods=1).sum()
    val180 = val180.where(val180 > 0, (close * vol).rolling(180, min_periods=1).sum())
    vwap180 = (val180 / vol180.where(vol180 > 0)).fillna(close)
    out["vwap_dist_180"] = ((close / vwap180.clip(lower=1e-9)) - 1.0).round(4)

    # volume-node HHI over 180 bars: 5 equal price bins between min(low) and max(high)
    lo180 = low.rolling(180, min_periods=1).min()
    hi180 = high.rolling(180, min_periods=1).max()
    span = (hi180 - lo180)
    width = span / 5.0
    # bin index per bar against the *window ending at that bar*: computed in a loop
    # because the bin edges move with the window. Kept simple over clever.
    hhi = np.full(len(d), 0.20)
    lows = low.to_numpy(); highs = high.to_numpy(); closes = close.to_numpy(); vols = vol.to_numpy()
    for i in range(len(d)):
        start = max(0, i - 179)
        if i - start + 1 < 10:
            continue
        pmin = lows[start:i + 1].min()
        pmax = highs[start:i + 1].max()
        if pmax <= pmin:
            continue
        edges = np.linspace(pmin, pmax, 6)
        counts, _ = np.histogram(closes[start:i + 1], bins=edges, weights=vols[start:i + 1])
        tot = counts.sum()
        if tot > 0:
            shares = counts / tot
            hhi[i] = round(float((shares ** 2).sum()), 4)
    out["vol_node_hhi"] = hhi

    return out


def lookup(series: pd.DataFrame, as_of: date) -> dict:
    """Return the row for as_of, or {} when that date has no tradable bar."""
    if series is None or series.empty:
        return {}
    hit = series[series["date"] == as_of]
    if hit.empty:
        return {}
    row = hit.iloc[0]
    return {k: (None if pd.isna(v) else v) for k, v in row.items() if k != "date"}
