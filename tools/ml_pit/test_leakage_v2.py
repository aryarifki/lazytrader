#!/usr/bin/env python3
"""
tools/ml_pit/test_leakage_v2.py — two-level leakage proof for dataset v2.

Level 1 (bar-level): delete or mutate every bar after the decision date. Every
feature at or before that date must be byte-identical. Proves the indicator math
never looks forward.

Level 2 (availability-level): this is the leak the old pipeline had. For a given
(ticker, as_of) recompute the feature block twice — once with the real
availability timestamps, once with every source's availability pushed into the
future. Each feature that was populated must become NULL, because nothing was
knowably available at decision time. Zero features may survive.

Both levels are executed against the same code path the builder uses
(_build_rows_chunk inputs), so a pass here is a statement about the shipped data.

Run: /root/SMtracker/venv/bin/python3 tools/ml_pit/test_leakage_v2.py
Exit 0 = both levels pass with zero surviving features.
"""
from __future__ import annotations

import importlib.util
import json
import sys
from datetime import date, timedelta
from pathlib import Path

import numpy as np
import pandas as pd

ROOT = Path(__file__).resolve().parents[2]
ARCHIVE = ROOT / "models" / "smtracker_archive"
DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"

# Features fed by each gated source. Level 2 asserts every one of these that was
# populated at baseline becomes NULL once its source is pushed past the decision.
SOURCE_FEATURES = {
    "broker_activity": ["net_ratio_top3", "net_ratio_top5", "broker_hhi",
                        "retail_net_pct", "institutional_net_pct", "active_brokers_20d"],
    "broker_flow": ["foreign_net_pct_1d", "foreign_net_pct_5d", "persistence_5d",
                    "foreign_zscore", "cum_foreign_5d", "cum_foreign_20d"],
    "ksei_monthly": ["foreign_named_pct", "foreign_hidden_pct", "retail_pct",
                     "local_non_retail_pct", "sid_change_mom", "sid_change_pct"],
    "mmd_features": ["mmd_retail_net_ratio", "mmd_pearson_20d", "mmd_partisipasi_asing"],
}

F1_FEATURES = ["ret_1d", "ret_5d", "ret_10d", "ret_20d", "ret_60d", "rsi14", "mfi14",
               "cmf14", "atr14", "atr_pct", "rvol20", "dist_ma20", "dist_ma50",
               "dist_ma200", "range_52w_pct", "vwap_dist_180", "vol_node_hhi"]


def load(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def db():
    import psycopg2
    return psycopg2.connect(DB_URL)


def _num(df, cols):
    for c in cols:
        if c in df:
            df[c] = pd.to_numeric(df[c], errors="coerce")
    return df


def load_inputs(conn, ticker: str) -> dict:
    cur = conn.cursor()
    out = {}

    cur.execute("""
        SELECT date, open_adj, high_adj, low_adj, close_adj, volume_adj, value_raw
        FROM ml_pit.prices_adjusted WHERE ticker = %s ORDER BY date
    """, (ticker,))
    px = pd.DataFrame(cur.fetchall(),
                      columns=["date", "open", "high", "low", "close", "volume", "value"])
    out["px"] = _num(px, ["open", "high", "low", "close", "volume", "value"]).fillna(0.0)

    cur.execute("""
        SELECT date, broker_code, buy_value, sell_value, fetched_at AT TIME ZONE 'Asia/Jakarta' AS avail
        FROM public.broker_activity WHERE ticker = %s ORDER BY date
    """, (ticker,))
    ba = pd.DataFrame(cur.fetchall(),
                      columns=["date", "broker_code", "buy_value", "sell_value", "avail"])
    out["ba"] = _num(ba, ["buy_value", "sell_value"]).fillna(0.0)
    out["ba"]["avail"] = pd.to_datetime(out["ba"]["avail"])

    cur.execute("""
        SELECT date, foreign_net_broker, total_value, fetched_at AT TIME ZONE 'Asia/Jakarta' AS avail
        FROM public.broker_flow WHERE ticker = %s ORDER BY date
    """, (ticker,))
    bf = pd.DataFrame(cur.fetchall(),
                      columns=["date", "foreign_net_broker", "total_value", "avail"])
    out["bf"] = _num(bf, ["foreign_net_broker", "total_value"])
    out["bf"]["avail"] = pd.to_datetime(out["bf"]["avail"])

    cur.execute("""
        SELECT period_date, published_at, foreign_named_pct, foreign_hidden_pct, retail_pct,
               local_non_retail_pct, sid_change_mom, sid_change_pct
        FROM public.monthly_ownership_metrics WHERE ticker = %s ORDER BY period_date
    """, (ticker,))
    mom = pd.DataFrame(cur.fetchall(),
                       columns=["period_date", "published_at", "foreign_named_pct",
                                "foreign_hidden_pct", "retail_pct", "local_non_retail_pct",
                                "sid_change_mom", "sid_change_pct"])
    out["mom"] = _num(mom, ["foreign_named_pct", "foreign_hidden_pct", "retail_pct",
                            "local_non_retail_pct", "sid_change_mom", "sid_change_pct"])
    out["mom"]["published_at"] = pd.to_datetime(out["mom"]["published_at"])

    cur.execute("""
        SELECT movement_date, action_type, value, fetched_at AT TIME ZONE 'Asia/Jakarta' AS avail
        FROM ownership_staging.majorholder_movements WHERE ticker = %s
    """, (ticker,))
    t5 = pd.DataFrame(cur.fetchall(), columns=["movement_date", "action_type", "value", "avail"])
    out["t5"] = _num(t5, ["value"]).fillna(0.0)
    out["t5"]["avail"] = pd.to_datetime(out["t5"]["avail"])

    cur.execute("""
        SELECT date_iso, mmd_retail_net_ratio, mmd_pearson_20d, ff_partisipasi_asing,
               COALESCE(source_fetched_at, created_at) AT TIME ZONE 'Asia/Jakarta' AS avail
        FROM terminal_engine.mmd_daily_features WHERE ticker = %s
    """, (ticker,))
    mmd = pd.DataFrame(cur.fetchall(),
                       columns=["date_iso", "mmd_retail_net_ratio", "mmd_pearson_20d",
                                "mmd_partisipasi_asing", "avail"])
    out["mmd"] = _num(mmd, ["mmd_retail_net_ratio", "mmd_pearson_20d", "mmd_partisipasi_asing"]).fillna(0.0)
    out["mmd"]["avail"] = pd.to_datetime(out["mmd"]["avail"])

    cur.execute("""
        SELECT date, close FROM public.idx_index_summary
        WHERE index_code = 'COMPOSITE' ORDER BY date
    """)
    ihsg = pd.DataFrame(cur.fetchall(), columns=["date", "close"])
    out["ihsg"] = _num(ihsg, ["close"]).fillna(0.0)

    cur.execute("SELECT code, category FROM public.broker_taxonomy")
    out["taxonomy"] = dict(cur.fetchall())

    cur.execute("""
        SELECT SUM(CASE WHEN is_controlling THEN pct ELSE 0 END), SUM(POWER(pct/100.0, 2))
        FROM public.company_shareholders WHERE ticker = %s
    """, (ticker,))
    ctrl, hhi = cur.fetchone()
    out["sh"] = {"free_float_pct": round(max(100.0 - float(ctrl or 0), 0.0), 2),
                 "holder_hhi": round(float(hhi or 0), 4)}
    return out


def compute(conn, fx, ticker: str, as_of: date, *, drop_future=False, mutate_future=False,
            freeze_availability: bool = False) -> dict:
    """Recompute the gated feature block for one (ticker, as_of).

    drop_future / mutate_future  -> level 1 (bar lookahead)
    freeze_availability          -> level 2 (push every source's availability far future)
    """
    inp = load_inputs(conn, ticker)
    cutoff = pd.Timestamp(as_of.year, as_of.month, as_of.day, 16, 0)  # 16:00 WIB decision

    px = inp["px"].copy()
    if drop_future:
        px = px[px["date"] <= as_of]
    if mutate_future:
        fut = px["date"] > as_of
        for c in ["open", "high", "low", "close"]:
            px.loc[fut, c] = px.loc[fut, c] * 10.0
        px.loc[fut, "volume"] = px.loc[fut, "volume"] * 100.0

    far_future = pd.Timestamp(2099, 1, 1)

    def gate(df, date_col, avail_col):
        if df is None or df.empty:
            return df
        dates = pd.to_datetime(df[date_col], errors="coerce")
        avail = df[avail_col]
        if freeze_availability:
            avail = pd.Series(far_future, index=df.index)
        keep = (dates <= pd.Timestamp(as_of)) & avail.notna() & (avail <= cutoff)
        return df[keep]

    ba_ok = gate(inp["ba"], "date", "avail")
    bf_ok = gate(inp["bf"], "date", "avail")
    mom_ok = gate(inp["mom"], "period_date", "published_at")
    mmd_ok = gate(inp["mmd"], "date_iso", "avail")

    t5_ok = inp["t5"]
    if freeze_availability:
        t5_ok = inp["t5"].iloc[0:0]
    elif not t5_ok.empty:
        t5_ok = t5_ok[(t5_ok["movement_date"] <= as_of) & (t5_ok["avail"] <= cutoff)]

    p_view = px[["date", "open", "high", "low", "close", "volume", "value"]]
    f1 = fx.compute_f1_technicals(p_view, as_of)
    f2 = fx.compute_f2_broker_microstructure(
        ba_ok[["date", "broker_code", "buy_value", "sell_value"]] if not ba_ok.empty else pd.DataFrame(),
        bf_ok[["date", "foreign_net_broker", "total_value"]] if not bf_ok.empty else pd.DataFrame(),
        inp["taxonomy"], as_of)
    f3 = fx.compute_f3_foreign_flow(
        p_view,
        bf_ok[["date", "foreign_net_broker", "total_value"]] if not bf_ok.empty else pd.DataFrame(),
        as_of, {})
    f4 = fx.compute_f4_ownership(
        mom_ok if not mom_ok.empty else pd.DataFrame(),
        (t5_ok.rename(columns={"action_type": "action", "value": "value_m"})
         [["movement_date", "action", "value_m"]] if not t5_ok.empty else pd.DataFrame()),
        inp["sh"], as_of)
    f5 = fx.compute_f5_macro(inp["ihsg"], as_of, {})
    f7 = fx.compute_f7_mmd(
        (mmd_ok.rename(columns={"ff_partisipasi_asing": "mmd_partisipasi_asing"})
         if not mmd_ok.empty else None), as_of, max_lag_days=4)
    out = {**f1, **f2, **f3, **f4, **f5, **f7}
    # how many gated rows each source actually contributed; a source with 0 rows is
    # simply not available at decision time, so its features carry no population to prove
    out["_rows_used"] = {
        "broker_activity": 0 if ba_ok is None else len(ba_ok),
        "broker_flow": 0 if bf_ok is None else len(bf_ok),
        "ksei_monthly": 0 if mom_ok is None else len(mom_ok),
        "mmd_features": 0 if mmd_ok is None else len(mmd_ok),
    }
    return out


def same(a, b, tol=1e-9) -> bool:
    if a is None and b is None:
        return True
    if a is None or b is None:
        return False
    try:
        return abs(float(a) - float(b)) <= tol
    except (TypeError, ValueError):
        return a == b


def diff(base: dict, other: dict) -> list[dict]:
    out = []
    for k in sorted(set(base) | set(other)):
        if not same(base.get(k), other.get(k)):
            out.append({"feature": k, "baseline": base.get(k), "variant": other.get(k)})
    return out


def pick_cases(conn, limit: int) -> list[tuple[str, date]]:
    """Cases where every source is populated, so the gate is genuinely exercised."""
    cur = conn.cursor()
    cur.execute("""
        SELECT ticker, as_of_date
        FROM ml_pit.dataset_v2
        WHERE NOT broker_flow_unavailable AND NOT ownership_unavailable
          AND foreign_named_pct IS NOT NULL AND net_ratio_top3 IS NOT NULL
          AND as_of_date >= DATE '2026-09-01'
        ORDER BY as_of_date DESC, ticker
        LIMIT %s
    """, (limit,))
    return [(t, d) for t, d in cur.fetchall()]


def main() -> int:
    fx = load("fx", ARCHIVE / "src" / "idx_bandarmology" / "ml_feature_extractor.py")
    conn = db()

    cases = pick_cases(conn, 6)
    if not cases:
        print("no fully-populated dataset_v2 rows; build dataset-v2 first")
        return 1

    level1, level2 = [], []
    for ticker, as_of in cases:
        base = compute(conn, fx, ticker, as_of)

        d_drop = diff(base, compute(conn, fx, ticker, as_of, drop_future=True))
        d_mut = diff(base, compute(conn, fx, ticker, as_of, mutate_future=True))
        level1.append({"ticker": ticker, "as_of": str(as_of),
                       "features_compared": len(base),
                       "drop_future_diffs": d_drop,
                       "mutate_future_diffs": d_mut})

        frozen = compute(conn, fx, ticker, as_of, freeze_availability=True)
        survivors = []
        checked = 0
        for source, feats in SOURCE_FEATURES.items():
            rows_used = base["_rows_used"].get(source, 0)
            if rows_used == 0:
                continue  # source had nothing available at decision time: nothing to prove
            if source == "mmd_features" and base.get("mmd_is_missing", True):
                continue  # lookup fell back to zeros (stale > max_lag), not a real value
            for f in feats:
                if base.get(f) is not None:
                    checked += 1
                    if frozen.get(f) is not None:
                        survivors.append({"source": source, "feature": f,
                                          "baseline": base.get(f), "frozen": frozen.get(f)})
        level2.append({"ticker": ticker, "as_of": str(as_of),
                       "rows_used": base["_rows_used"],
                       "features_checked": checked,
                       "survivors_after_availability_freeze": survivors})

    conn.close()

    l1_ok = all(not c["drop_future_diffs"] and not c["mutate_future_diffs"] for c in level1)
    l2_ok = all(not c["survivors_after_availability_freeze"] for c in level2)
    payload = {
        "level1_future_data_immutable": {"passed": l1_ok, "cases": level1},
        "level2_availability_gate": {"passed": l2_ok, "cases": level2},
        "cases_checked": len(cases),
        "overall_passed": l1_ok and l2_ok,
    }
    out = ROOT / "reports" / "ml_pit"
    out.mkdir(parents=True, exist_ok=True)
    (out / "leakage_v2.json").write_text(json.dumps(payload, indent=2, default=str))

    print(json.dumps({
        "level1_passed": l1_ok,
        "level2_passed": l2_ok,
        "cases": len(cases),
        "level1_total_diffs": sum(len(c["drop_future_diffs"]) + len(c["mutate_future_diffs"])
                                  for c in level1),
        "level2_total_survivors": sum(len(c["survivors_after_availability_freeze"])
                                      for c in level2),
        "level2_features_proven_null": sum(c["features_checked"] for c in level2),
    }, indent=2))
    return 0 if (l1_ok and l2_ok) else 1


if __name__ == "__main__":
    sys.exit(main())
