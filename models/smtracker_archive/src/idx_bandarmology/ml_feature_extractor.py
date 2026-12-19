#!/usr/bin/env python3
"""
src/idx_bandarmology/ml_feature_extractor.py
Canonical Point-in-Time ML Feature Extractor (Single Source of Truth)
=============================================================================
Digunakan bersama oleh:
- `tools/build_ml_features.py` (training & backfill feature store)
- `scanner.py` (live serving inference)

Menjamin zero training-serving skew:
1. Wilder's EMA (alpha = 1/14) untuk RSI14 & ATR14.
2. Filter baris suspend/invalid OHLC (`close > 0 & high > 0 & low > 0`).
3. Kasus tepi monoton RSI14 & MFI14 (`100.0` saat naik murni, `0.0` saat turun murni).
4. `active_brokers_20d` pada 20 hari bursa unik terakhir (bukan `.tail(2000)`).
5. `foreign_zscore` tanpa self-contamination (`iloc[-21:-1]`) + authentic `fp_score`.
6. Lookback MMD toleransi akhir pekan (`<= 4` hari kalender).
"""

from __future__ import annotations

from datetime import date, datetime, timedelta
from typing import Any

import numpy as np
import pandas as pd

V2_FEATURE_COLUMNS: list[str] = [
    # 1. Momentum & Teknikal
    "ret_1d", "ret_5d", "ret_10d", "ret_20d", "ret_60d",
    "rsi14", "mfi14", "cmf14", "atr14", "atr_pct", "rvol20",
    "dist_ma20", "dist_ma50", "dist_ma200", "range_52w_pct", "vwap_dist_180", "vol_node_hhi",
    # 2. Bandarmology & Broker Flow
    "net_ratio_top3", "net_ratio_top5", "broker_hhi", "persistence_5d",
    "foreign_net_pct_1d", "foreign_net_pct_5d", "retail_net_pct", "institutional_net_pct",
    "active_brokers_20d", "foreign_zscore", "cum_foreign_5d", "cum_foreign_20d",
    "broker_flow_is_missing",
    # 3. Smart Money / Foreign Participation
    "fp_score",
    # 4. KSEI Ownership & Demographics
    "foreign_named_pct", "foreign_hidden_pct", "retail_pct", "local_non_retail_pct",
    "sid_change_mom", "sid_change_pct", "t5_net_value_20d", "free_float_pct", "holder_hhi",
    "ownership_is_missing",
    # 5. Macro Regime & Wyckoff / VCP
    "ihsg_ret_5d", "ihsg_ret_20d", "market_state_ord", "wyckoff_phase_ord", "vcp_grade_ord",
    # 6. Setup Geometry
    "target_rr", "tp_pct", "sl_pct",
    # 7. Avenium MMD & Foreign Participation (Fase T1/T2)
    "mmd_retail_net_ratio", "mmd_pearson_20d", "mmd_partisipasi_asing", "mmd_is_missing",
]


def _normalize_date(d: Any) -> date:
    if isinstance(d, pd.Timestamp):
        return d.date()
    if isinstance(d, datetime):
        return d.date()
    if isinstance(d, date):
        return d
    return datetime.strptime(str(d)[:10], "%Y-%m-%d").date()


def _date_series(df: pd.DataFrame, col: str) -> pd.Series:
    if df.empty or col not in df.columns:
        return pd.Series(dtype="object")
    s = df[col]
    if len(s) > 0 and isinstance(s.iloc[0], date) and not isinstance(s.iloc[0], datetime):
        return s
    return pd.to_datetime(s).dt.date


def compute_f1_technicals(df_history: pd.DataFrame, as_of: date) -> dict[str, Any]:
    """Computes F1 Price & Volume indicators up to as_of_date strictly point-in-time."""
    if df_history is None or df_history.empty:
        return {}

    as_of_d = _normalize_date(as_of)
    dates = _date_series(df_history, "date")
    valid_ohlc = (
        (dates <= as_of_d)
        & (pd.to_numeric(df_history["close"], errors="coerce") > 0)
        & (pd.to_numeric(df_history["high"], errors="coerce") > 0)
        & (pd.to_numeric(df_history["low"], errors="coerce") > 0)
    )
    sub = df_history[valid_ohlc].copy()
    if sub.empty:
        return {}
    sub["_d"] = _date_series(sub, "date")
    sub = sub.sort_values("_d").reset_index(drop=True)

    n = len(sub)
    cur_row = sub.iloc[-1]
    p_close = float(cur_row["close"])
    p_vol = float(cur_row["volume"])

    # Returns (guarded close > 0)
    def _safe_ret(offset: int) -> float | None:
        if n <= offset:
            return None
        base_c = float(sub.iloc[-(offset + 1)]["close"])
        if base_c <= 0.0:
            return None
        return round((p_close / base_c) - 1.0, 4)

    ret_1d = _safe_ret(1)
    if ret_1d is None:
        ret_1d = 0.0
    ret_5d = _safe_ret(5)
    ret_10d = _safe_ret(10)
    ret_20d = _safe_ret(20)
    ret_60d = _safe_ret(60)

    # True Range & ATR14 (Wilder's EMA alpha = 1/14, paritas dengan scanner.atr)
    prev_close = sub["close"].shift(1)
    hl = sub["high"] - sub["low"]
    tr1 = hl
    tr2 = (sub["high"] - prev_close).abs()
    tr3 = (sub["low"] - prev_close).abs()
    tr = pd.concat([tr1, tr2, tr3], axis=1).max(axis=1)
    atr14_series = tr.ewm(alpha=1.0 / 14.0, min_periods=14, adjust=False).mean().fillna(hl.rolling(14).mean())
    atr14 = float(atr14_series.iloc[-1]) if n >= 14 and pd.notna(atr14_series.iloc[-1]) else (p_close * 0.03)
    atr_pct = round((atr14 / max(p_close, 1.0)) * 100.0, 4)

    # RSI 14 (Wilder's EMA alpha = 1/14, paritas dengan scanner.rsi + monotonic guard)
    delta = sub["close"].diff()
    gain = delta.clip(lower=0.0)
    loss = -delta.clip(upper=0.0)
    avg_gain = gain.ewm(alpha=1.0 / 14.0, min_periods=14, adjust=False).mean()
    avg_loss = loss.ewm(alpha=1.0 / 14.0, min_periods=14, adjust=False).mean()
    if n >= 15 and pd.notna(avg_gain.iloc[-1]) and pd.notna(avg_loss.iloc[-1]):
        ag = float(avg_gain.iloc[-1])
        al = float(avg_loss.iloc[-1])
        if al == 0.0 and ag > 0.0:
            rsi14 = 100.0
        elif ag == 0.0 and al > 0.0:
            rsi14 = 0.0
        elif al == 0.0 and ag == 0.0:
            rsi14 = 50.0
        else:
            rs = ag / al
            rsi14 = round(100.0 - (100.0 / (1.0 + rs)), 2)
    else:
        rsi14 = 50.0

    # MFI 14 (monotonic guard: pure_pos -> 100.0, pure_neg -> 0.0)
    tp = (sub["high"] + sub["low"] + sub["close"]) / 3.0
    raw_mf = tp * sub["volume"]
    tp_diff = tp.diff()
    pos_mf = raw_mf.where(tp_diff > 0, 0.0).rolling(14).sum()
    neg_mf = raw_mf.where(tp_diff < 0, 0.0).rolling(14).sum()
    if n >= 15 and pd.notna(pos_mf.iloc[-1]) and pd.notna(neg_mf.iloc[-1]):
        pmf = float(pos_mf.iloc[-1])
        nmf = float(neg_mf.iloc[-1])
        if nmf == 0.0 and pmf > 0.0:
            mfi14 = 100.0
        elif pmf == 0.0 and nmf > 0.0:
            mfi14 = 0.0
        elif nmf == 0.0 and pmf == 0.0:
            mfi14 = 50.0
        else:
            mfr = pmf / nmf
            mfi14 = round(100.0 - (100.0 / (1.0 + mfr)), 2)
    else:
        mfi14 = 50.0

    # CMF 14
    hl_diff = sub["high"] - sub["low"]
    mf_mult = ((sub["close"] - sub["low"]) - (sub["high"] - sub["close"])) / hl_diff.replace(0, np.nan)
    mf_vol = mf_mult.fillna(0.0) * sub["volume"]
    vol_sum14 = sub["volume"].rolling(14).sum()
    if n >= 14 and pd.notna(vol_sum14.iloc[-1]) and float(vol_sum14.iloc[-1]) > 0:
        cmf14 = round(float(mf_vol.rolling(14).sum().iloc[-1]) / float(vol_sum14.iloc[-1]), 4)
    else:
        cmf14 = 0.0

    # RVOL20
    vol_mean20 = float(sub["volume"].tail(20).mean()) if n >= 20 else float(sub["volume"].mean())
    rvol20 = round(p_vol / max(vol_mean20, 1.0), 2)

    # MA Distances
    ma20 = float(sub["close"].tail(20).mean()) if n >= 20 else p_close
    ma50 = float(sub["close"].tail(50).mean()) if n >= 50 else p_close
    ma200 = float(sub["close"].tail(200).mean()) if n >= 200 else p_close
    dist_ma20 = round((p_close / max(ma20, 1e-9)) - 1.0, 4)
    dist_ma50 = round((p_close / max(ma50, 1e-9)) - 1.0, 4)
    dist_ma200 = round((p_close / max(ma200, 1e-9)) - 1.0, 4)

    # 52-week position
    sub252 = sub.tail(252)
    hi252 = float(sub252["high"].max())
    lo252 = float(sub252["low"].min())
    range_52w_pct = round(((p_close - lo252) / max(hi252 - lo252, 1e-9)) * 100.0, 2)

    # VWAP 180 & Node HHI
    sub180 = sub.tail(180)
    tot_val180 = float(sub180["value"].sum()) if "value" in sub180 else float((sub180["close"] * sub180["volume"]).sum())
    if tot_val180 <= 0.0:
        tot_val180 = float((sub180["close"] * sub180["volume"]).sum())
    tot_vol180 = float(sub180["volume"].sum())
    vwap180 = (tot_val180 / tot_vol180) if tot_vol180 > 0 else p_close
    vwap_dist_180 = round((p_close / max(vwap180, 1e-9)) - 1.0, 4)

    if len(sub180) >= 10:
        p_min = float(sub180["low"].min())
        p_max = float(sub180["high"].max())
        if p_max > p_min:
            bins = np.linspace(p_min, p_max, 6)
            vol_counts, _ = np.histogram(sub180["close"], bins=bins, weights=sub180["volume"])
            tot_b_vol = np.sum(vol_counts)
            if tot_b_vol > 0:
                shares = vol_counts / tot_b_vol
                vol_node_hhi = round(float(np.sum(shares ** 2)), 4)
            else:
                vol_node_hhi = 0.20
        else:
            vol_node_hhi = 0.20
    else:
        vol_node_hhi = 0.20

    return {
        "ret_1d": ret_1d, "ret_5d": ret_5d, "ret_10d": ret_10d, "ret_20d": ret_20d, "ret_60d": ret_60d,
        "rsi14": rsi14, "mfi14": mfi14, "cmf14": cmf14, "atr14": round(atr14, 2), "atr_pct": atr_pct,
        "rvol20": rvol20, "dist_ma20": dist_ma20, "dist_ma50": dist_ma50, "dist_ma200": dist_ma200,
        "range_52w_pct": range_52w_pct, "vwap_dist_180": vwap_dist_180, "vol_node_hhi": vol_node_hhi,
    }


def compute_f2_broker_microstructure(
    df_ba_tk: pd.DataFrame,
    df_bf_tk: pd.DataFrame,
    taxonomy: dict[str, str],
    as_of: date,
) -> dict[str, Any]:
    """Computes F2 Broker Microstructure indicators up to as_of_date strictly point-in-time."""
    as_of_d = _normalize_date(as_of)

    ba_sub = pd.DataFrame()
    ba_today = pd.DataFrame()
    if df_ba_tk is not None and not df_ba_tk.empty:
        ba_dates = _date_series(df_ba_tk, "date")
        ba_sub = df_ba_tk[ba_dates <= as_of_d].copy()
        if not ba_sub.empty:
            ba_sub["_d"] = _date_series(ba_sub, "date")
            latest_ba_date = ba_sub["_d"].max()
            if (as_of_d - latest_ba_date).days <= 4:
                ba_today = ba_sub[ba_sub["_d"] == latest_ba_date]

    bf_sub = pd.DataFrame()
    if df_bf_tk is not None and not df_bf_tk.empty:
        bf_dates = _date_series(df_bf_tk, "date")
        bf_sub = df_bf_tk[bf_dates <= as_of_d].copy()
        if not bf_sub.empty:
            bf_sub["_d"] = _date_series(bf_sub, "date")
            bf_sub = bf_sub.sort_values("_d").reset_index(drop=True)

    has_ba = not ba_today.empty
    has_bf = not bf_sub.empty

    if not has_ba and not has_bf:
        return {
            "net_ratio_top3": None, "net_ratio_top5": None,
            "broker_hhi": None, "persistence_5d": None,
            "foreign_net_pct_1d": None, "foreign_net_pct_5d": None,
            "retail_net_pct": None, "institutional_net_pct": None,
            "active_brokers_20d": None,
            "broker_flow_is_missing": True,
        }

    if has_ba:
        ba_agg = ba_today.groupby("broker_code", as_index=False).agg({"buy_value": "sum", "sell_value": "sum"})
        ba_agg["net_val"] = ba_agg["buy_value"] - ba_agg["sell_value"]
        ba_agg["turnover"] = ba_agg["buy_value"] + ba_agg["sell_value"]
        total_turnover = float(ba_agg["turnover"].sum()) / 2.0

        sorted_buyers = ba_agg[ba_agg["net_val"] > 0].sort_values("net_val", ascending=False)
        sorted_sellers = ba_agg[ba_agg["net_val"] < 0].sort_values("net_val", ascending=True)

        top3_buy = float(sorted_buyers.head(3)["net_val"].sum())
        top3_sell = abs(float(sorted_sellers.head(3)["net_val"].sum()))
        top5_buy = float(sorted_buyers.head(5)["net_val"].sum())
        top5_sell = abs(float(sorted_sellers.head(5)["net_val"].sum()))

        net_ratio_top3 = round((top3_buy - top3_sell) / max(total_turnover, 1.0) * 100.0, 2)
        net_ratio_top5 = round((top5_buy - top5_sell) / max(total_turnover, 1.0) * 100.0, 2)

        tot_abs_net = float(ba_agg["net_val"].abs().sum())
        if tot_abs_net > 0:
            net_shares = ba_agg["net_val"].abs() / tot_abs_net
            broker_hhi = round(float((net_shares ** 2).sum()), 4)
        else:
            broker_hhi = 0.0

        ba_agg["category"] = ba_agg["broker_code"].map(taxonomy).fillna("institusi")
        ret_net = float(ba_agg[ba_agg["category"] == "retail"]["net_val"].sum())
        inst_net = float(ba_agg[ba_agg["category"].isin(["institusi", "semi_institusi"])]["net_val"].sum())

        retail_net_pct = round(ret_net / max(total_turnover, 1.0) * 100.0, 2)
        institutional_net_pct = round(inst_net / max(total_turnover, 1.0) * 100.0, 2)
    else:
        net_ratio_top3 = None
        net_ratio_top5 = None
        broker_hhi = None
        retail_net_pct = None
        institutional_net_pct = None

    if has_bf:
        last_bf = bf_sub.iloc[-1]
        f_net_1d = float(last_bf.get("foreign_net_broker") or 0.0)
        tot_val_1d = float(last_bf.get("total_value") or 1.0)
        foreign_net_pct_1d = round((f_net_1d / max(tot_val_1d, 1.0)) * 100.0, 2)

        sub5 = bf_sub.tail(5)
        f_net_5d = float(sub5["foreign_net_broker"].sum())
        tot_val_5d = float(sub5["total_value"].sum())
        foreign_net_pct_5d = round((f_net_5d / max(tot_val_5d, 1.0)) * 100.0, 2)
        persistence_5d = round(float((sub5["foreign_net_broker"] > 0).mean()), 2)
    else:
        foreign_net_pct_1d = None
        foreign_net_pct_5d = None
        persistence_5d = None

    # Active brokers past 20 unique trading dates (bukan .tail(2000) baris)
    if not ba_sub.empty:
        last_20_dates = sorted(ba_sub["_d"].unique())[-20:]
        ba_20d = ba_sub[ba_sub["_d"].isin(last_20_dates)]
        b_days = ba_20d.groupby("broker_code")["_d"].nunique()
        active_brokers_20d = int((b_days >= 5).sum())
    else:
        active_brokers_20d = None

    return {
        "net_ratio_top3": net_ratio_top3, "net_ratio_top5": net_ratio_top5,
        "broker_hhi": broker_hhi, "persistence_5d": persistence_5d,
        "foreign_net_pct_1d": foreign_net_pct_1d, "foreign_net_pct_5d": foreign_net_pct_5d,
        "retail_net_pct": retail_net_pct, "institutional_net_pct": institutional_net_pct,
        "active_brokers_20d": active_brokers_20d,
        "broker_flow_is_missing": False,
    }


def compute_f3_foreign_flow(
    df_p_tk: pd.DataFrame,
    df_bf_tk: pd.DataFrame,
    as_of: date,
    feat_snapshot: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Computes F3 Foreign Flow & Smart Money indicators up to as_of_date strictly point-in-time."""
    as_of_d = _normalize_date(as_of)

    bf_sub = pd.DataFrame()
    if df_bf_tk is not None and not df_bf_tk.empty:
        bf_dates = _date_series(df_bf_tk, "date")
        bf_sub = df_bf_tk[bf_dates <= as_of_d].copy()
        if not bf_sub.empty:
            bf_sub["_d"] = _date_series(bf_sub, "date")
            bf_sub = bf_sub.sort_values("_d").reset_index(drop=True)

    if not bf_sub.empty and len(bf_sub) >= 5:
        fn_series = pd.to_numeric(bf_sub["foreign_net_broker"], errors="coerce").fillna(0.0)
        cur_f = float(fn_series.iloc[-1])
        # Tanpa self-contamination: baseline iloc[-21:-1] saat >= 6 baris (paritas dengan scanner.py)
        if len(fn_series) >= 6:
            baseline = fn_series.iloc[-21:-1]
        else:
            baseline = fn_series.iloc[:-1]
        mu = float(baseline.mean()) if len(baseline) > 0 else 0.0
        sd = float(baseline.std(ddof=1)) if len(baseline) >= 2 else 0.0
        foreign_zscore = round(float(np.clip((cur_f - mu) / sd, -6.0, 6.0)), 2) if sd > 0 else 0.0
        cum_foreign_5d = round(float(fn_series.tail(5).sum()) / 1e9, 2)
        cum_foreign_20d = round(float(fn_series.tail(20).sum()) / 1e9, 2)
    else:
        foreign_zscore = None
        cum_foreign_5d = None
        cum_foreign_20d = None

    # Authentic 20-day Foreign Participation (FP) rate dari candle valid
    fp_score = None
    if df_p_tk is not None and not df_p_tk.empty and "volume" in df_p_tk and "foreign_buy" in df_p_tk and "foreign_sell" in df_p_tk:
        p_dates = _date_series(df_p_tk, "date")
        valid_p = (
            (p_dates <= as_of_d)
            & (pd.to_numeric(df_p_tk["close"], errors="coerce") > 0)
            & (pd.to_numeric(df_p_tk["high"], errors="coerce") > 0)
            & (pd.to_numeric(df_p_tk["low"], errors="coerce") > 0)
        )
        sub_p = df_p_tk[valid_p].copy()
        if not sub_p.empty:
            sub_p["_d"] = _date_series(sub_p, "date")
            sub_p = sub_p.sort_values("_d").tail(20)
            if len(sub_p) >= 5:
                tot_vol = float(pd.to_numeric(sub_p["volume"], errors="coerce").fillna(0.0).sum())
                tot_fb = float(pd.to_numeric(sub_p["foreign_buy"], errors="coerce").fillna(0.0).sum())
                tot_fs = float(pd.to_numeric(sub_p["foreign_sell"], errors="coerce").fillna(0.0).sum())
                if tot_vol > 0:
                    fp_val = ((tot_fb + tot_fs) / (2.0 * tot_vol)) * 100.0
                    fp_score = round(float(np.clip(fp_val, 0.0, 100.0)), 2)

    return {
        "foreign_zscore": foreign_zscore,
        "cum_foreign_5d": cum_foreign_5d,
        "cum_foreign_20d": cum_foreign_20d,
        "hmm_state_acc_prob": None,
        "hmm_state_dist_prob": None,
        "fp_score": fp_score,
    }


def compute_f4_ownership(
    df_mom_tk: pd.DataFrame,
    df_t5_tk: pd.DataFrame,
    sh_info: dict[str, Any],
    as_of: date,
) -> dict[str, Any]:
    """Computes F4 Ownership indicators strictly point-in-time: published_at <= as_of_date."""
    as_of_d = _normalize_date(as_of)

    mom_pit = pd.DataFrame()
    if df_mom_tk is not None and not df_mom_tk.empty:
        pub_dates = _date_series(df_mom_tk, "published_at")
        mom_pit = df_mom_tk[pub_dates <= as_of_d].sort_values("period_date").reset_index(drop=True)

    if not mom_pit.empty:
        last_ksei = mom_pit.iloc[-1]
        foreign_named = float(last_ksei["foreign_named_pct"]) if pd.notna(last_ksei["foreign_named_pct"]) else 0.0
        foreign_hidden = float(last_ksei["foreign_hidden_pct"]) if pd.notna(last_ksei["foreign_hidden_pct"]) else 0.0
        retail = float(last_ksei["retail_pct"]) if pd.notna(last_ksei["retail_pct"]) else 0.0
        local_non_retail = float(last_ksei["local_non_retail_pct"]) if pd.notna(last_ksei["local_non_retail_pct"]) else 0.0
        sid_mom = int(last_ksei["sid_change_mom"]) if pd.notna(last_ksei["sid_change_mom"]) else 0
        sid_pct = float(last_ksei["sid_change_pct"]) if pd.notna(last_ksei["sid_change_pct"]) else 0.0
        own_as_of = last_ksei["period_date"]
        ownership_is_missing = False
    else:
        foreign_named = None
        foreign_hidden = None
        retail = None
        local_non_retail = None
        sid_mom = None
        sid_pct = None
        own_as_of = None
        ownership_is_missing = True

    if df_t5_tk is not None and not df_t5_tk.empty:
        mv_dates = _date_series(df_t5_tk, "movement_date")
        t5_sub = df_t5_tk[(mv_dates <= as_of_d) & (mv_dates >= as_of_d - timedelta(days=30))]
        if not t5_sub.empty:
            t5_net = float(t5_sub.apply(
                lambda r: float(r["value_m"] or 0) * (1.0 if str(r["action"]).upper() == "BUY" else -1.0),
                axis=1,
            ).sum())
            t5_net_value_20d = round(t5_net, 2)
        else:
            t5_net_value_20d = 0.0
    else:
        t5_net_value_20d = 0.0

    free_float = float(sh_info.get("free_float_pct", 30.0))
    holder_hhi = float(sh_info.get("holder_hhi", 0.35))

    return {
        "foreign_named_pct": foreign_named,
        "foreign_hidden_pct": foreign_hidden,
        "retail_pct": retail,
        "local_non_retail_pct": local_non_retail,
        "sid_change_mom": sid_mom,
        "sid_change_pct": round(sid_pct, 2) if sid_pct is not None else None,
        "t5_net_value_20d": t5_net_value_20d,
        "free_float_pct": free_float,
        "holder_hhi": holder_hhi,
        "ownership_as_of": own_as_of,
        "ownership_is_missing": ownership_is_missing,
    }


def compute_f5_macro(
    df_ihsg: pd.DataFrame,
    as_of: date,
    feat_snapshot: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Computes F5 Macro indicators from COMPOSITE index up to as_of_date strictly point-in-time."""
    as_of_d = _normalize_date(as_of)
    snap = feat_snapshot or {}

    sub = pd.DataFrame()
    if df_ihsg is not None and not df_ihsg.empty:
        i_dates = _date_series(df_ihsg, "date")
        sub = df_ihsg[(i_dates <= as_of_d) & (pd.to_numeric(df_ihsg["close"], errors="coerce") > 0)].copy()
        if not sub.empty:
            sub["_d"] = _date_series(sub, "date")
            sub = sub.sort_values("_d").reset_index(drop=True)

    if not sub.empty and len(sub) >= 5:
        p_close = float(sub.iloc[-1]["close"])
        ihsg_ret_5d = round((p_close / float(sub.iloc[-6]["close"]) - 1.0) * 100.0, 2) if len(sub) >= 6 else 0.0
        ihsg_ret_20d = round((p_close / float(sub.iloc[-21]["close"]) - 1.0) * 100.0, 2) if len(sub) >= 21 else 0.0
        ma50 = float(sub["close"].tail(50).mean()) if len(sub) >= 50 else p_close
        ma200 = float(sub["close"].tail(200).mean()) if len(sub) >= 200 else p_close
        ihsg_above_ma50 = bool(p_close > ma50)
        ihsg_above_ma200 = bool(p_close > ma200)
    else:
        ihsg_ret_5d = 0.0
        ihsg_ret_20d = 0.0
        ihsg_above_ma50 = True
        ihsg_above_ma200 = True

    market_state_ord = int(snap.get("market_state_ord", 0))

    return {
        "ihsg_ret_5d": ihsg_ret_5d,
        "ihsg_ret_20d": ihsg_ret_20d,
        "ihsg_above_ma50": ihsg_above_ma50,
        "ihsg_above_ma200": ihsg_above_ma200,
        "market_state_ord": market_state_ord,
    }


def compute_f6_setup(
    sig_row: dict[str, Any],
    feat_snapshot: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Computes F6 Setup & Risk Geometry indicators point-in-time from signal."""
    snap = feat_snapshot or {}
    wyckoff_map = {"UNKNOWN": 0, "A": 1, "B": 2, "C": 3, "D": 4, "E": 5}
    vcp_map = {"NONE": 0, "C": 1, "B": 2, "A": 3}

    wp_str = str(snap.get("wp") or snap.get("wyckoff_phase") or "UNKNOWN").upper()
    vcp_str = str(snap.get("vcp_grade") or "NONE").upper()

    wyckoff_phase_ord = wyckoff_map.get(wp_str, 0)
    vcp_grade_ord = vcp_map.get(vcp_str, 0)

    entry = float(sig_row.get("entry_price") or sig_row.get("lp") or 1.0)
    tp = float(sig_row.get("tp_price") or sig_row.get("tp") or entry * 1.10)
    sl = float(sig_row.get("sl_price") or sig_row.get("sl") or entry * 0.95)

    risk = max(entry - sl, 1.0)
    gain = max(tp - entry, 0.0)
    target_rr = round(gain / risk, 2)
    tp_pct = round((gain / max(entry, 1e-9)) * 100.0, 2)
    sl_pct = round((risk / max(entry, 1e-9)) * 100.0, 2)

    return {
        "wyckoff_phase_ord": wyckoff_phase_ord,
        "vcp_grade_ord": vcp_grade_ord,
        "target_rr": target_rr,
        "tp_pct": tp_pct,
        "sl_pct": sl_pct,
    }


def compute_f7_mmd(
    df_mmd_tk: pd.DataFrame | None,
    as_of: date,
    max_lag_days: int = 4,
) -> dict[str, Any]:
    """Lookup fitur MMD Avenium point-in-time dengan toleransi akhir pekan <= max_lag_days."""
    as_of_d = _normalize_date(as_of)
    if df_mmd_tk is not None and not df_mmd_tk.empty:
        m_dates = _date_series(df_mmd_tk, "date_iso")
        mmd_sub = df_mmd_tk[m_dates <= as_of_d].copy()
        if not mmd_sub.empty:
            mmd_sub["_d"] = _date_series(mmd_sub, "date_iso")
            mmd_sub = mmd_sub.sort_values("_d")
            last_row = mmd_sub.iloc[-1]
            if (as_of_d - last_row["_d"]).days <= max_lag_days:
                return {
                    "mmd_retail_net_ratio": float(last_row.get("mmd_retail_net_ratio") or 0.0),
                    "mmd_pearson_20d": float(last_row.get("mmd_pearson_20d") or 0.0),
                    "mmd_partisipasi_asing": float(last_row.get("ff_partisipasi_asing") or last_row.get("mmd_partisipasi_asing") or 0.0),
                    "mmd_is_missing": False,
                }
    return {
        "mmd_retail_net_ratio": 0.0,
        "mmd_pearson_20d": 0.0,
        "mmd_partisipasi_asing": 0.0,
        "mmd_is_missing": True,
    }
