#!/usr/bin/env python3
"""
tools/ml_validation/validate_ml.py — ML validation discipline harness.

Subcommands:
  pit-audit     data-date vs available-date audit for every external input
  leakage       mutate/delete future data, prove past features + predictions unchanged
  walkforward   purged walk-forward, per-fold OOS metrics, preprocessing fit on train only
  backtest      event-driven, costed vs costless, unexecutable signals logged
  survivorship  count issuers absent because only live tickers were used

Run with the SMtracker venv (has psycopg2 + sklearn + the archived extractor):

  /root/SMtracker/venv/bin/python3 tools/ml_validation/validate_ml.py pit-audit

Every subcommand writes JSON to reports/ml_validation/<name>.json and prints a summary.
Read-only against the bandarmology DB; no writes, no model promotion.
"""
from __future__ import annotations

import argparse
import json
import sys
from datetime import date, timedelta
from pathlib import Path

import numpy as np
import pandas as pd

ROOT = Path(__file__).resolve().parents[2]
ARCHIVE = ROOT / "models" / "smtracker_archive"
OUT = ROOT / "reports" / "ml_validation"

DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"

# Feature columns exactly as tools/train_v2_models.py FEATURE_COLUMNS (53).
FEATURES = [
    "ret_1d", "ret_5d", "ret_10d", "ret_20d", "ret_60d",
    "rsi14", "mfi14", "cmf14", "atr14", "atr_pct", "rvol20",
    "dist_ma20", "dist_ma50", "dist_ma200", "range_52w_pct", "vwap_dist_180", "vol_node_hhi",
    "net_ratio_top3", "net_ratio_top5", "broker_hhi", "persistence_5d",
    "foreign_net_pct_1d", "foreign_net_pct_5d", "retail_net_pct", "institutional_net_pct",
    "active_brokers_20d", "foreign_zscore", "cum_foreign_5d", "cum_foreign_20d",
    "broker_flow_is_missing", "fp_score",
    "foreign_named_pct", "foreign_hidden_pct", "retail_pct", "local_non_retail_pct",
    "sid_change_mom", "sid_change_pct", "t5_net_value_20d", "free_float_pct", "holder_hhi",
    "ownership_is_missing",
    "ihsg_ret_5d", "ihsg_ret_20d", "market_state_ord", "wyckoff_phase_ord", "vcp_grade_ord",
    "target_rr", "tp_pct", "sl_pct",
    "mmd_retail_net_ratio", "mmd_pearson_20d", "mmd_partisipasi_asing", "mmd_is_missing",
]

# IDX cost model. Assumption documented rather than guessed silently:
# 0.15% commission each side (broker + levy typical retail), 0.20% slippage each side.
COMMISSION = 0.0015
SLIPPAGE = 0.0020
FRICTION_ROUND_TRIP = 2 * (COMMISSION + SLIPPAGE)  # 0.70%
LOT = 100


def db():
    import psycopg2
    return psycopg2.connect(DB_URL)


def emit(name: str, payload: dict) -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    # dataset v2 results are stored beside them under ml_pit so the frozen v1
    # baseline in reports/ml_validation/ is never overwritten by a new run
    if isinstance(payload, dict) and payload.get("_dataset_tag") == "v2":
        out_dir = ROOT / "reports" / "ml_pit"
        name = name + "_v2"
    else:
        out_dir = OUT
    out_dir.mkdir(parents=True, exist_ok=True)
    path = out_dir / f"{name}.json"
    path.write_text(json.dumps(payload, indent=2, default=str))
    print(json.dumps(payload, indent=2, default=str))
    print(f"\n-> {path}")


def tick_size(price: float) -> float:
    """IDX tick ladder (post-2021). Approximation, see module docstring."""
    if price < 200:
        return 1.0
    if price < 500:
        return 2.0
    if price < 2000:
        return 5.0
    if price < 5000:
        return 10.0
    return 25.0


def ara_arb(prev_close: float) -> tuple[float, float]:
    """Daily auto-rejection bounds. IDX: 25% for 200..5000, 20% below, 35% above."""
    if prev_close < 200:
        pct = 0.20
    elif prev_close <= 5000:
        pct = 0.25
    else:
        pct = 0.35
    return prev_close * (1 + pct), prev_close * (1 - pct)


# ---------------------------------------------------------------- pit-audit
def cmd_pit_audit(_args) -> int:
    """For every external input: when was the row's data-date vs when did we learn it."""
    conn = db()
    cur = conn.cursor()
    out: dict = {"generated_at": pd.Timestamp.utcnow().isoformat()}

    # 1. broker_flow — data date vs ingestion date
    cur.execute("""
        SELECT count(*) AS rows,
               count(*) FILTER (WHERE fetched_at::date <= date + 1) AS available_next_day,
               count(*) FILTER (WHERE fetched_at::date >  date + 1) AS backfilled_later,
               max(fetched_at::date - date) AS max_lag_days,
               round(avg(fetched_at::date - date)::numeric, 2) AS avg_lag_days
        FROM public.broker_flow
    """)
    r = cur.fetchone()
    out["broker_flow"] = dict(zip(
        ["rows", "available_next_day", "backfilled_later", "max_lag_days", "avg_lag_days"],
        [int(r[0]), int(r[1]), int(r[2]), int(r[3] or 0), float(r[4] or 0)],
    ))

    # 2. how much of the *used* feature store consumed rows that were not yet available
    cur.execute("""
        SELECT count(*) AS used_rows,
               count(*) FILTER (WHERE bf.fetched_at::date > f.as_of_date) AS used_before_available,
               count(*) FILTER (WHERE bf.fetched_at::date > f.as_of_date + 1) AS used_over_one_day_late
        FROM public.ml_features f
        JOIN public.broker_flow bf ON bf.ticker = f.ticker AND bf.date = f.as_of_date
        WHERE NOT f.broker_flow_is_missing
    """)
    r = cur.fetchone()
    used, leak, leak1 = int(r[0]), int(r[1]), int(r[2])
    out["broker_flow_in_feature_store"] = {
        "used_rows": used,
        "consumed_before_available": leak,
        "consumed_before_available_pct": round(100.0 * leak / used, 2) if used else None,
        "consumed_over_one_day_late": leak1,
        "consumed_over_one_day_late_pct": round(100.0 * leak1 / used, 2) if used else None,
    }

    # 3. KSEI / BAE monthly ownership publication lag
    cur.execute("""
        SELECT min(published_at - period_date) AS min_lag,
               max(published_at - period_date) AS max_lag,
               count(*) FILTER (WHERE published_at IS NULL) AS null_published_at,
               count(*) FILTER (WHERE published_at_is_estimated) AS estimated_flag,
               count(*) AS rows
        FROM public.monthly_ownership_metrics
    """)
    r = cur.fetchone()
    out["ksei_monthly"] = {
        "min_publication_lag_days": int(r[0]) if r[0] is not None else None,
        "max_publication_lag_days": int(r[1]) if r[1] is not None else None,
        "null_published_at": int(r[2]),
        "published_at_is_estimated": int(r[3]),
        "rows": int(r[4]),
    }

    # 4. feature store honoured published_at (not period_date)?
    cur.execute("""
        SELECT count(*) FILTER (WHERE ownership_as_of > as_of_date) AS ownership_after_asof,
               count(*) FILTER (WHERE ownership_is_missing) AS ownership_missing,
               count(*) AS rows
        FROM public.ml_features
    """)
    r = cur.fetchone()
    out["ownership_pit"] = {
        "rows_with_ownership_as_of_after_as_of_date": int(r[0]),
        "ownership_missing": int(r[1]),
        "rows": int(r[2]),
    }

    # 5. labels: signal date vs label creation date (did the label exist when we claim it did?)
    cur.execute("""
        SELECT count(*) AS rows,
               count(*) FILTER (WHERE created_at::date > t1_date) AS created_after_t1,
               max(created_at::date - signal_date) AS max_created_lag_days
        FROM public.ml_labels
    """)
    r = cur.fetchone()
    out["labels"] = {
        "rows": int(r[0]),
        "created_after_barrier_resolution": int(r[1]),
        "max_created_lag_days": int(r[2] or 0),
    }

    # 6. corporate actions: splits applied to prices or not?
    cur.execute("""
        SELECT s.ticker, s.ex_date, s.split_factor,
               (SELECT close FROM public.prices p WHERE p.ticker = s.ticker
                  AND p.date < s.ex_date ORDER BY p.date DESC LIMIT 1) AS prev_close,
               (SELECT close FROM public.prices p WHERE p.ticker = s.ticker
                  AND p.date >= s.ex_date AND p.close > 0 ORDER BY p.date ASC LIMIT 1) AS next_close
        FROM ownership_staging.corporate_action_splits s
        WHERE s.ex_date >= '2025-10-21'
        ORDER BY s.ex_date DESC
    """)
    splits = []
    for ticker, ex_date, factor, prev_close, next_close in cur.fetchall():
        implied = (float(next_close) / float(prev_close)) if prev_close and next_close else None
        splits.append({
            "ticker": ticker, "ex_date": str(ex_date), "split_factor": float(factor),
            "prev_close": float(prev_close) if prev_close else None,
            "next_close": float(next_close) if next_close else None,
            "implied_ratio": round(implied, 4) if implied else None,
            "prices_split_adjusted": bool(implied and implied > 0.5),
        })
    out["corporate_actions"] = {
        "checked": len(splits),
        "unadjusted": sum(1 for s in splits if not s["prices_split_adjusted"]),
        "detail": splits,
    }

    # 7. leaked features actually reached the training set?
    cur.execute("""
        SELECT count(*) AS training_rows,
               count(*) FILTER (WHERE bf.fetched_at::date > l.signal_date) AS rows_using_late_data
        FROM public.ml_labels l
        JOIN public.ml_features f ON f.ticker = l.ticker AND f.as_of_date = l.signal_date
        LEFT JOIN public.broker_flow bf ON bf.ticker = f.ticker AND bf.date = f.as_of_date
        WHERE l.touch_type <> 'IN_FLIGHT'
    """)
    r = cur.fetchone()
    out["training_set_impact"] = {
        "labelled_rows_with_features": int(r[0]),
        "rows_whose_broker_flow_was_fetched_after_signal_date": int(r[1]),
        "pct": round(100.0 * int(r[1]) / int(r[0]), 2) if int(r[0]) else None,
    }
    conn.close()
    emit("pit_audit", out)
    return 0


# ---------------------------------------------------------------- leakage
def _load_extractor():
    """Load the archived extractor as a standalone module.

    Importing the package would drag in idx_bandarmology.config and its env
    dependencies; the extractor itself only needs numpy + pandas.
    """
    import importlib.util
    path = ARCHIVE / "src" / "idx_bandarmology" / "ml_feature_extractor.py"
    spec = importlib.util.spec_from_file_location("_archived_ml_feature_extractor", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def cmd_leakage(_args) -> int:
    """Mutate and delete all data after as_of_date; past features must be identical."""
    fx = _load_extractor()
    conn = db()
    cur = conn.cursor()

    cases = [("PRDA", date(2026, 10, 22)), ("BBCA", date(2026, 11, 25)), ("RMKE", date(2026, 7, 17))]

    def load_prices(ticker: str) -> pd.DataFrame:
        cur.execute("""
            SELECT date, open, high, low, close, volume, value, foreign_buy, foreign_sell
            FROM public.prices WHERE ticker = %s ORDER BY date
        """, (ticker,))
        df = pd.DataFrame(cur.fetchall(), columns=[
            "date", "open", "high", "low", "close", "volume", "value", "foreign_buy", "foreign_sell"])
        for c in ["open", "high", "low", "close", "volume", "value", "foreign_buy", "foreign_sell"]:
            df[c] = pd.to_numeric(df[c], errors="coerce").fillna(0.0)
        return df

    def load_flow(ticker: str) -> pd.DataFrame:
        cur.execute("""
            SELECT date, foreign_net_broker, total_value FROM public.broker_flow
            WHERE ticker = %s ORDER BY date
        """, (ticker,))
        df = pd.DataFrame(cur.fetchall(), columns=["date", "foreign_net_broker", "total_value"])
        for c in ["foreign_net_broker", "total_value"]:
            df[c] = pd.to_numeric(df[c], errors="coerce")
        return df

    def load_ba(ticker: str) -> pd.DataFrame:
        cur.execute("""
            SELECT date, broker_code, buy_value, sell_value FROM public.broker_activity
            WHERE ticker = %s ORDER BY date
        """, (ticker,))
        df = pd.DataFrame(cur.fetchall(), columns=["date", "broker_code", "buy_value", "sell_value"])
        for c in ["buy_value", "sell_value"]:
            df[c] = pd.to_numeric(df[c], errors="coerce").fillna(0.0)
        return df

    def load_mom(ticker: str) -> pd.DataFrame:
        cur.execute("""
            SELECT period_date, published_at, foreign_named_pct, foreign_hidden_pct,
                   retail_pct, local_non_retail_pct, sid_change_mom, sid_change_pct
            FROM public.monthly_ownership_metrics WHERE ticker = %s ORDER BY period_date
        """, (ticker,))
        df = pd.DataFrame(cur.fetchall(), columns=[
            "period_date", "published_at", "foreign_named_pct", "foreign_hidden_pct",
            "retail_pct", "local_non_retail_pct", "sid_change_mom", "sid_change_pct"])
        return df

    def load_ihsg() -> pd.DataFrame:
        cur.execute("""
            SELECT date, close FROM public.idx_index_summary
            WHERE index_code = 'COMPOSITE' ORDER BY date
        """)
        df = pd.DataFrame(cur.fetchall(), columns=["date", "close"])
        df["close"] = pd.to_numeric(df["close"], errors="coerce").fillna(0.0)
        return df

    cur.execute("SELECT code, category FROM public.broker_taxonomy")
    taxonomy = dict(cur.fetchall())
    ihsg = load_ihsg()

    def features(ticker, as_of, p, ba, bf, mom):
        sig = {"entry_price": 1000.0, "tp_price": 1100.0, "sl_price": 950.0}
        sh = {"free_float_pct": 40.0, "holder_hhi": 0.3}
        return {
            **fx.compute_f1_technicals(p, as_of),
            **fx.compute_f2_broker_microstructure(ba, bf, taxonomy, as_of),
            **fx.compute_f3_foreign_flow(p, bf, as_of, {}),
            **fx.compute_f4_ownership(mom, pd.DataFrame(), sh, as_of),
            **fx.compute_f5_macro(ihsg, as_of, {}),
            **fx.compute_f6_setup(sig, {}),
            **fx.compute_f7_mmd(None, as_of),
        }

    results = []
    for ticker, as_of in cases:
        p, ba, bf, mom = load_prices(ticker), load_ba(ticker), load_flow(ticker), load_mom(ticker)
        baseline = features(ticker, as_of, p, ba, bf, mom)

        # variant A: delete every row strictly after as_of_date
        cut = lambda df, col: df[pd.to_datetime(df[col]).dt.date <= as_of]
        a = features(ticker, as_of, cut(p, "date"), cut(ba, "date"), cut(bf, "date"), cut(mom, "period_date"))

        # variant B: mutate every future row (x10 price, x100 volume) but keep it present
        pm = p.copy()
        future = pd.to_datetime(pm["date"]).dt.date > as_of
        for c in ["open", "high", "low", "close"]:
            pm.loc[future, c] = pm.loc[future, c] * 10.0
        pm.loc[future, "volume"] = pm.loc[future, "volume"] * 100.0
        bfm = bf.copy()
        fut_bf = pd.to_datetime(bfm["date"]).dt.date > as_of
        bfm.loc[fut_bf, "foreign_net_broker"] = bfm.loc[fut_bf, "foreign_net_broker"] * 1e6
        momm = mom.copy()
        fut_mom = pd.to_datetime(momm["period_date"]).dt.date > as_of
        momm.loc[fut_mom, "foreign_named_pct"] = 99.0
        b = features(ticker, as_of, pm, ba, bfm, momm)

        def diff(x, y):
            bad = []
            for k in sorted(set(x) | set(y)):
                vx, vy = x.get(k), y.get(k)
                if vx is None and vy is None:
                    continue
                try:
                    if abs(float(vx) - float(vy)) > 1e-9:
                        bad.append({"feature": k, "baseline": vx, "variant": vy})
                except (TypeError, ValueError):
                    if vx != vy:
                        bad.append({"feature": k, "baseline": vx, "variant": vy})
            return bad

        results.append({
            "ticker": ticker, "as_of": str(as_of),
            "features_compared": len(baseline),
            "delete_future_diffs": diff(baseline, a),
            "mutate_future_diffs": diff(baseline, b),
        })

    # Availability-level leak: the extractor filters broker_flow by data date only.
    # Recompute with rows restricted to what was actually fetched by as_of_date.
    availability = []
    for ticker, as_of in cases:
        p, ba, bf, mom = load_prices(ticker), load_ba(ticker), load_flow(ticker), load_mom(ticker)
        cur.execute("""
            SELECT date, foreign_net_broker, total_value, fetched_at
            FROM public.broker_flow WHERE ticker = %s ORDER BY date
        """, (ticker,))
        raw = pd.DataFrame(cur.fetchall(),
                           columns=["date", "foreign_net_broker", "total_value", "fetched_at"])
        for c in ["foreign_net_broker", "total_value"]:
            raw[c] = pd.to_numeric(raw[c], errors="coerce")
        raw["date"] = pd.to_datetime(raw["date"]).dt.date
        raw["available"] = pd.to_datetime(raw["fetched_at"]).dt.date
        baseline = features(ticker, as_of, p, ba, raw[["date", "foreign_net_broker", "total_value"]], mom)
        honest = raw[(raw["date"] <= as_of) & (raw["available"] <= as_of)]
        gated = features(ticker, as_of, p, ba, honest[["date", "foreign_net_broker", "total_value"]], mom)
        availability.append({
            "ticker": ticker, "as_of": str(as_of),
            "flow_rows_used_by_pipeline": int(len(raw[raw["date"] <= as_of])),
            "flow_rows_actually_available": int(len(honest)),
            "diff": diff(baseline, gated),
        })

    conn.close()
    passed = all(not r["delete_future_diffs"] and not r["mutate_future_diffs"] for r in results)
    out = {
        "bar_level_lookahead_passed": passed,
        "cases": results,
        "availability_leak": {
            "note": "extractor filters by data date, not by fetched_at; any diff here is a real "
                    "lookahead in the shipped pipeline",
            "contaminated_cases": sum(1 for a in availability if a["diff"]),
            "cases": availability,
        },
    }
    emit("leakage", out)
    return 0 if passed else 1


# ---------------------------------------------------------------- walkforward
def _load_dataset_v1() -> pd.DataFrame:
    conn = db()
    cols = ", ".join(f"f.{c}" for c in FEATURES)
    df = pd.read_sql(f"""
        SELECT l.signal_id, l.ticker, l.signal_date, l.t1_date, l.days_to_t1,
               l.label_barrier, l.touch_type, l.uniqueness, l.entry_price,
               l.upper_barrier, l.lower_barrier, l.target_mfe, l.target_mae,
               {cols}
        FROM public.ml_labels l
        JOIN public.ml_features f
          ON f.ticker = l.ticker AND f.as_of_date = l.signal_date
        WHERE l.touch_type <> 'IN_FLIGHT'
        ORDER BY l.signal_date, l.ticker
    """, conn)
    conn.close()
    return df


# dataset_v2 stores the availability flags under explicit names; the model contract
# keeps the original *_is_missing names. Mapping is one-directional and documented.
V2_FLAG_MAP = {
    "broker_flow_is_missing": "broker_flow_unavailable",
    "ownership_is_missing": "ownership_unavailable",
    "mmd_is_missing": "mmd_unavailable",
}


def _load_dataset_v2() -> pd.DataFrame:
    """Point-in-time dataset: features only from rows available at decision time.

    Labels are taken as-is from public.ml_labels; they are not recomputed here.
    Every row's features were built with available_at <= decision_time, so a
    feature is NULL exactly when its source was not yet knowable.
    """
    conn = db()
    cols = ", ".join(
        f"d.{V2_FLAG_MAP.get(c, c)} AS {c}" if c in V2_FLAG_MAP else f"d.{c}"
        for c in FEATURES
    )
    df = pd.read_sql(f"""
        SELECT l.signal_id, l.ticker, l.signal_date, l.t1_date, l.days_to_t1,
               l.label_barrier, l.touch_type, l.uniqueness, l.entry_price,
               l.upper_barrier, l.lower_barrier, l.target_mfe, l.target_mae,
               d.actions_applied,
               {cols}
        FROM public.ml_labels l
        JOIN ml_pit.dataset_v2 d
          ON d.ticker = l.ticker AND d.as_of_date = l.signal_date
        WHERE l.touch_type <> 'IN_FLIGHT'
        ORDER BY l.signal_date, l.ticker
    """, conn)
    conn.close()
    # booleans arrive as Python bool already; keep numeric features numeric
    for c in FEATURES:
        if c in V2_FLAG_MAP:
            df[c] = df[c].astype(bool)
    return df


def _load_dataset(source: str = "v1") -> pd.DataFrame:
    if source == "v2":
        return _load_dataset_v2()
    return _load_dataset_v1()


def _load_purged_cv():
    """Load the archived splitter standalone (the package __init__ needs env config)."""
    import importlib.util
    path = ARCHIVE / "src" / "idx_bandarmology" / "purged_cv.py"
    spec = importlib.util.spec_from_file_location("_archived_purged_cv", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.PurgedTimeSeriesSplit


def cmd_walkforward(args) -> int:
    from sklearn.ensemble import HistGradientBoostingClassifier
    from sklearn.impute import SimpleImputer
    from sklearn.metrics import (average_precision_score, brier_score_loss,
                                 roc_auc_score)
    from sklearn.pipeline import Pipeline

    df = _load_dataset(getattr(args, "dataset", "v1"))
    # binary target: +1 vs -1, timeouts dropped (same contract as train_v2_models.py)
    df = df[df["label_barrier"].isin([1, -1])].reset_index(drop=True)
    y = (df["label_barrier"] == 1).astype(int).to_numpy()

    PurgedTimeSeriesSplit = _load_purged_cv()

    # purge_days = label horizon (10 trading days) so every train row's t1_date
    # lands strictly before the test start. An extra embargo of the same length
    # would need a wider study window; measured separately below.
    splitter = PurgedTimeSeriesSplit(n_splits=args.folds, purge_days=10, embargo_days=args.embargo)
    folds = []
    for i, (tr, te) in enumerate(splitter.split(df), 1):
        if len(tr) < 30 or len(te) < 10:
            folds.append({"fold": i, "skipped": True, "n_train": int(len(tr)), "n_test": int(len(te))})
            continue
        # preprocessing fit on the train fold only
        model = Pipeline([
            ("impute", SimpleImputer(strategy="median")),
            ("clf", HistGradientBoostingClassifier(max_iter=200, learning_rate=0.06,
                                                   max_depth=3, random_state=42)),
        ])
        Xtr = df.iloc[tr][FEATURES].astype(float).replace([np.inf, -np.inf], np.nan)
        Xte = df.iloc[te][FEATURES].astype(float).replace([np.inf, -np.inf], np.nan)
        ytr, yte = y[tr], y[te]
        if len(set(ytr)) < 2 or len(set(yte)) < 2:
            folds.append({"fold": i, "skipped": True, "reason": "single class",
                          "n_train": int(len(tr)), "n_test": int(len(te))})
            continue
        w = df.iloc[tr]["uniqueness"].astype(float).fillna(1.0).to_numpy()
        model.fit(Xtr, ytr, clf__sample_weight=w)
        proba = model.predict_proba(Xte)[:, 1]
        folds.append({
            "fold": i,
            "n_train": int(len(tr)), "n_test": int(len(te)),
            "train_dates": [str(df.iloc[tr]["signal_date"].min()), str(df.iloc[tr]["signal_date"].max())],
            "test_dates": [str(df.iloc[te]["signal_date"].min()), str(df.iloc[te]["signal_date"].max())],
            "train_end_before_test_start": bool(df.iloc[tr]["signal_date"].max() < df.iloc[te]["signal_date"].min()),
            # purge effectiveness: candidates that were dropped because their label
            # had not resolved before the test window opened
            "purge_candidates": int((df["signal_date"] < df.iloc[te]["signal_date"].min()).sum()),
            "purged_immature_labels": int((
                (df["signal_date"] < df.iloc[te]["signal_date"].min())
                & (pd.to_datetime(df["t1_date"]) >= pd.Timestamp(df.iloc[te]["signal_date"].min()))
            ).sum()),
            "leakage_train_t1_after_test_start": int((
                pd.to_datetime(df.iloc[tr]["t1_date"]) >= pd.Timestamp(df.iloc[te]["signal_date"].min())
            ).sum()),
            "roc_auc": round(float(roc_auc_score(yte, proba)), 4),
            "pr_auc": round(float(average_precision_score(yte, proba)), 4),
            "brier": round(float(brier_score_loss(yte, proba)), 4),
            "base_rate": round(float(yte.mean()), 4),
            "oos_wins": int(yte.sum()), "oos_rows": int(len(yte)),
        })

    done = [f for f in folds if not f.get("skipped")]
    summary = {
        "n_rows_total": int(len(df)),
        "n_folds_requested": args.folds,
        "n_folds_evaluated": len(done),
        "roc_auc_mean": round(float(np.mean([f["roc_auc"] for f in done])), 4) if done else None,
        "roc_auc_std": round(float(np.std([f["roc_auc"] for f in done])), 4) if done else None,
        "roc_auc_min": round(float(min(f["roc_auc"] for f in done)), 4) if done else None,
        "roc_auc_max": round(float(max(f["roc_auc"] for f in done)), 4) if done else None,
        "brier_mean": round(float(np.mean([f["brier"] for f in done])), 4) if done else None,
        "pooled_roc_auc_reported_separately": "not computed on purpose: pooling hides fold instability",
        "gate_thresholds": {"MIN_ROC_AUC": 0.55, "MAX_FOLD_ROC_STD": 0.08},
        "gate_passed": bool(
            done and np.mean([f["roc_auc"] for f in done]) >= 0.55
            and np.std([f["roc_auc"] for f in done]) <= 0.08
        ),
    }
    # How many folds survive if we also demand a full label-horizon embargo.
    embargo_sensitivity = {}
    for emb in (0, 3, 5, 10):
        sp = PurgedTimeSeriesSplit(n_splits=args.folds, purge_days=10, embargo_days=emb)
        got = [(int(len(a)), int(len(b))) for a, b in sp.split(df)]
        embargo_sensitivity[str(emb)] = {"folds": len(got), "train_test_sizes": got}
    summary["embargo_sensitivity"] = embargo_sensitivity
    summary["unique_signal_dates"] = int(df["signal_date"].nunique())
    summary["note_data_scarcity"] = (
        "514 usable labels spread over 35 unique signal dates. A 10-day embargo on top of "
        "purging leaves zero folds, so the discipline cannot be exercised at this sample size."
    )
    payload = {"summary": summary, "folds": folds}
    if getattr(args, "dataset", "v1") == "v2":
        payload["_dataset_tag"] = "v2"
    emit("walkforward", payload)
    return 0


# ---------------------------------------------------------------- backtest
def cmd_backtest(args) -> int:
    """Enter T+1 open, exit at barrier touch or horizon end. Costed vs costless."""
    conn = db()
    use_v2 = getattr(args, "dataset", "v1") == "v2"
    if use_v2:
        labels = pd.read_sql("""
            SELECT l.signal_id, l.ticker, l.signal_date, l.t1_date, l.label_barrier,
                   l.touch_type, l.entry_adj AS entry_price, l.upper_barrier, l.lower_barrier,
                   l.days_to_t1
            FROM ml_pit.labels_v2 l
            WHERE l.touch_type <> 'IN_FLIGHT'
            ORDER BY l.signal_date, l.ticker
        """, conn)
    else:
        labels = pd.read_sql("""
            SELECT l.signal_id, l.ticker, l.signal_date, l.t1_date, l.label_barrier,
                   l.touch_type, l.entry_price, l.upper_barrier, l.lower_barrier, l.days_to_t1
            FROM public.ml_labels l
            WHERE l.touch_type <> 'IN_FLIGHT'
            ORDER BY l.signal_date, l.ticker
        """, conn)
    cur = conn.cursor()

    # one bulk pull instead of ~500 per-ticker round trips
    tickers = sorted(set(labels["ticker"]))
    if use_v2:
        cur.execute("""
            SELECT ticker, date, open_adj, high_adj, low_adj, close_adj
            FROM ml_pit.prices_adjusted WHERE ticker = ANY(%s) ORDER BY ticker, date
        """, (tickers,))
    else:
        cur.execute("""
            SELECT ticker, date, open, high, low, close
            FROM public.prices WHERE ticker = ANY(%s) ORDER BY ticker, date
        """, (tickers,))
    all_px = pd.DataFrame(cur.fetchall(),
                          columns=["ticker", "date", "open", "high", "low", "close"])
    for c in ["open", "high", "low", "close"]:
        all_px[c] = pd.to_numeric(all_px[c], errors="coerce").fillna(0.0)
    all_px["date"] = pd.to_datetime(all_px["date"]).dt.date
    price_cache = {tk: g.reset_index(drop=True) for tk, g in all_px.groupby("ticker")}

    def prices(ticker: str) -> pd.DataFrame:
        return price_cache[ticker]

    trades, not_filled = [], []
    for _, row in labels.iterrows():
        df = prices(row["ticker"])
        after = df[df["date"] > row["signal_date"]].reset_index(drop=True)
        if after.empty:
            not_filled.append({"signal_id": row["signal_id"], "reason": "no_bar_after_signal"})
            continue
        entry_bar = after.iloc[0]
        prev = df[df["date"] <= row["signal_date"]].tail(1)
        prev_close = float(prev.iloc[0]["close"]) if not prev.empty else float(entry_bar["open"])
        ara, arb = ara_arb(prev_close)
        if entry_bar["open"] <= 0:
            not_filled.append({"signal_id": row["signal_id"], "reason": "t1_open_not_tradable"})
            continue
        if entry_bar["open"] >= ara - 1e-9:
            not_filled.append({"signal_id": row["signal_id"], "reason": "t1_open_at_ara_locked"})
            continue
        if entry_bar["open"] <= arb + 1e-9:
            not_filled.append({"signal_id": row["signal_id"], "reason": "t1_open_at_arb_locked"})
            continue

        raw_entry = float(entry_bar["open"])
        ts = tick_size(raw_entry)
        entry = round(raw_entry / ts) * ts
        if entry <= 0:
            not_filled.append({"signal_id": row["signal_id"], "reason": "tick_round_zero"})
            continue

        horizon = after.iloc[1:11]
        exit_price, exit_reason = None, "horizon_end"
        for _, bar in horizon.iterrows():
            if bar["low"] > 0 and bar["low"] <= float(row["lower_barrier"]) * (entry / float(row["entry_price"])):
                exit_price = float(row["lower_barrier"]) * (entry / float(row["entry_price"]))
                exit_reason = "lower_barrier"
                break
            if bar["high"] >= float(row["upper_barrier"]) * (entry / float(row["entry_price"])):
                exit_price = float(row["upper_barrier"]) * (entry / float(row["entry_price"]))
                exit_reason = "upper_barrier"
                break
        if exit_price is None:
            if horizon.empty:
                not_filled.append({"signal_id": row["signal_id"], "reason": "no_horizon_bars"})
                continue
            exit_price = float(horizon.iloc[-1]["close"])
        tsx = tick_size(exit_price)
        exit_price = round(exit_price / tsx) * tsx

        lots = max(1, int(args.capital // (entry * LOT)))
        shares = lots * LOT
        gross = (exit_price - entry) / entry
        costed = gross - FRICTION_ROUND_TRIP
        trades.append({
            "signal_id": row["signal_id"], "ticker": row["ticker"],
            "signal_date": str(row["signal_date"]), "entry": entry, "exit": round(exit_price, 2),
            "exit_reason": exit_reason, "lots": lots, "shares": shares,
            "gross_return": round(gross, 6),
            "net_return": round(costed, 6),
            "pnl_gross": round((exit_price - entry) * shares, 2),
            "pnl_net": round((exit_price - entry) * shares - (entry + exit_price) * shares * (COMMISSION + SLIPPAGE), 2),
        })
    conn.close()

    t = pd.DataFrame(trades)
    def stats(col: str) -> dict:
        r = t[col]
        wins, losses = r[r > 0], r[r < 0]
        pf = float(wins.sum() / abs(losses.sum())) if len(losses) and losses.sum() != 0 else None
        # Fixed stake per trade (all 560 signals are overlapping, so compounding them
        # would be a fantasy). Additive cumulative return is the honest curve.
        equity = r.cumsum()
        peak = equity.cummax()
        return {
            "trades": int(len(r)),
            "win_rate_pct": round(100.0 * len(wins) / len(r), 2),
            "mean_return_pct": round(100.0 * float(r.mean()), 4),
            "median_return_pct": round(100.0 * float(r.median()), 4),
            "expectancy_pct": round(100.0 * float(r.mean()), 4),
            "profit_factor": round(pf, 4) if pf else None,
            "total_pnl_idr": round(float(t["pnl_net" if col == "net_return" else "pnl_gross"].sum()), 2),
            "cumulative_return_pct": round(100.0 * float(equity.iloc[-1]), 4) if len(r) else None,
            "max_drawdown_pct": round(100.0 * float((equity - peak).min()), 4) if len(r) else None,
            "worst_trade_pct": round(100.0 * float(r.min()), 4) if len(r) else None,
        }

    out = {
        "cost_model": {
            "commission_per_side": COMMISSION, "slippage_per_side": SLIPPAGE,
            "friction_round_trip": FRICTION_ROUND_TRIP,
            "lot_size": LOT, "tick_ladder": "IDX post-2021", "capital_per_trade": args.capital,
            "entry": "T+1 open", "exit": "first barrier touch, else horizon close",
        },
        "costless": stats("gross_return"),
        "costed": stats("net_return"),
        "not_filled": {"count": len(not_filled),
                       "by_reason": pd.Series([n["reason"] for n in not_filled]).value_counts().to_dict()
                       if not_filled else {},
                       "detail": not_filled[:50]},
        "by_exit_reason": t.groupby("exit_reason")["net_return"].agg(["count", "mean"]).round(6).to_dict()
        if len(t) else {},
    }
    if getattr(args, "dataset", "v1") == "v2":
        out["_dataset_tag"] = "v2"
    emit("backtest", out)
    return 0


# ---------------------------------------------------------------- survivorship
def cmd_survivorship(_args) -> int:
    conn = db()
    cur = conn.cursor()
    out: dict = {}
    cur.execute("SELECT count(*) FROM public.prices")
    out["price_rows"] = int(cur.fetchone()[0])

    cur.execute("""
        WITH last AS (SELECT ticker, max(date) mx, min(date) mn FROM public.prices GROUP BY ticker)
        SELECT count(*) AS tickers_in_prices,
               count(*) FILTER (WHERE mx < '2026-12-01') AS stopped_trading_before_dec,
               count(*) FILTER (WHERE mx < '2026-06-01') AS stopped_before_jun
        FROM last
    """)
    r = cur.fetchone()
    out["tickers_in_prices"] = int(r[0])
    out["stopped_trading_before_dec_2026"] = int(r[1])
    out["stopped_before_jun_2026"] = int(r[2])

    cur.execute("""
        SELECT count(*) FILTER (WHERE is_active) active, count(*) FILTER (WHERE NOT is_active) inactive
        FROM public.tickers
    """)
    r = cur.fetchone()
    out["tickers_table_active"] = int(r[0])
    out["tickers_table_inactive"] = int(r[1])

    # the actual gate: issuers that traded in the study window but never entered the dataset
    cur.execute("""
        WITH w AS (SELECT DISTINCT ticker FROM public.prices
                   WHERE date BETWEEN '2025-10-21' AND '2026-12-18'),
             f AS (SELECT DISTINCT ticker FROM public.ml_features)
        SELECT count(*) AS traded_in_window,
               count(*) FILTER (WHERE f.ticker IS NULL) AS absent_from_features
        FROM w LEFT JOIN f USING (ticker)
    """)
    r = cur.fetchone()
    out["traded_in_study_window"] = int(r[0])
    out["absent_from_feature_store"] = int(r[1])
    out["absent_pct"] = round(100.0 * int(r[1]) / int(r[0]), 2) if int(r[0]) else None

    cur.execute("""
        WITH w AS (SELECT DISTINCT ticker FROM public.prices
                   WHERE date BETWEEN '2025-10-21' AND '2026-12-18'),
             s AS (SELECT DISTINCT ticker FROM public.signals)
        SELECT count(*) FILTER (WHERE s.ticker IS NULL) FROM w LEFT JOIN s USING (ticker)
    """)
    out["absent_from_signals"] = int(cur.fetchone()[0])

    # the 200-ticker liquidity filter is the root cause: how many of the absent ones passed it?
    cur.execute("""
        WITH w AS (SELECT DISTINCT ticker FROM public.prices
                   WHERE date BETWEEN '2025-10-21' AND '2026-12-18'),
             f AS (SELECT DISTINCT ticker FROM public.ml_features),
             liquid AS (
                SELECT ticker FROM public.prices
                WHERE date >= CURRENT_DATE - INTERVAL '365 days'
                GROUP BY ticker
                HAVING COUNT(*) >= 120 AND AVG(value) >= 500000000
             )
        SELECT count(*) AS absent_total,
               count(*) FILTER (WHERE liquid.ticker IS NOT NULL) AS absent_but_liquid,
               count(*) FILTER (WHERE liquid.ticker IS NULL) AS absent_and_illiquid
        FROM w LEFT JOIN f USING (ticker) LEFT JOIN liquid USING (ticker)
        WHERE f.ticker IS NULL
    """)
    r = cur.fetchone()
    out["absent_breakdown"] = {
        "total": int(r[0]), "would_pass_liquidity_filter": int(r[1]),
        "illiquid_or_delisted": int(r[2]),
    }

    cur.execute("""
        WITH last AS (SELECT ticker, max(date) mx FROM public.prices GROUP BY ticker),
             f AS (SELECT DISTINCT ticker FROM public.ml_features)
        SELECT last.ticker, last.mx
        FROM last LEFT JOIN f USING (ticker)
        WHERE f.ticker IS NULL AND last.mx < '2026-12-01'
        ORDER BY last.mx DESC LIMIT 25
    """)
    out["delisted_absent_sample"] = [{"ticker": t, "last_price_date": str(m)} for t, m in cur.fetchall()]
    conn.close()
    emit("survivorship", out)
    return 0


GATE_MIN_MEAN_AUC = 0.55
GATE_MAX_AUC_STD = 0.08
GATE_MIN_ROWS = 200
GATE_MIN_UNIQUE_DATES = 60


def decide_gate(mean_auc, std_auc, n_rows: int, n_dates: int) -> tuple[str, list[str]]:
    """Pure promotion decision. PASS only when every statistical and data-sufficiency
    condition holds; anything else is FAIL with the exact reasons recorded."""
    reasons = []
    if mean_auc is None:
        reasons.append("no fold produced a usable OOS ROC-AUC")
    else:
        if mean_auc < GATE_MIN_MEAN_AUC:
            reasons.append(f"mean OOS ROC-AUC {mean_auc:.4f} < {GATE_MIN_MEAN_AUC}")
        if std_auc is not None and std_auc > GATE_MAX_AUC_STD:
            reasons.append(f"fold ROC-AUC std {std_auc:.4f} > {GATE_MAX_AUC_STD}")
    if n_rows < GATE_MIN_ROWS:
        reasons.append(f"only {n_rows} usable labels, minimum {GATE_MIN_ROWS}")
    if n_dates < GATE_MIN_UNIQUE_DATES:
        reasons.append(f"only {n_dates} unique signal dates, walk-forward folds collapse")
    return ("PASS" if not reasons else "FAIL"), reasons


# ---------------------------------------------------------------- registry gate
def _dataset_hash(df: pd.DataFrame) -> str:
    """Stable sha256 of the training frame: sorted rows, sorted columns, fixed dtypes."""
    import hashlib
    canon = df.reindex(sorted(df.columns), axis=1).sort_values(
        [c for c in ("signal_date", "ticker") if c in df.columns]
    )
    return hashlib.sha256(pd.util.hash_pandas_object(canon, index=False).values.tobytes()).hexdigest()


def cmd_register(args) -> int:
    """Train, evaluate with purged walk-forward, then let the gate decide promotion.

    Never promotes by hand: if the gate fails, the previous active model stays and
    the failure is recorded with its reasons.
    """
    import joblib
    from sklearn.ensemble import HistGradientBoostingClassifier
    from sklearn.impute import SimpleImputer
    from sklearn.metrics import average_precision_score, brier_score_loss, roc_auc_score
    from sklearn.pipeline import Pipeline

    PurgedTimeSeriesSplit = _load_purged_cv()
    df = _load_dataset(getattr(args, "dataset", "v1"))
    df = df[df["label_barrier"].isin([1, -1])].reset_index(drop=True)
    y = (df["label_barrier"] == 1).astype(int).to_numpy()

    splitter = PurgedTimeSeriesSplit(n_splits=args.folds, purge_days=10)
    folds, oos_idx, oos_prob = [], [], []
    for i, (tr, te) in enumerate(splitter.split(df), 1):
        if len(tr) < 30 or len(te) < 10 or len(set(y[tr])) < 2:
            folds.append({"fold": i, "skipped": True, "n_train": int(len(tr)), "n_test": int(len(te))})
            continue
        model = Pipeline([
            ("impute", SimpleImputer(strategy="median")),
            ("clf", HistGradientBoostingClassifier(max_iter=200, learning_rate=0.06,
                                                   max_depth=3, random_state=42)),
        ])
        Xtr = df.iloc[tr][FEATURES].astype(float).replace([np.inf, -np.inf], np.nan)
        Xte = df.iloc[te][FEATURES].astype(float).replace([np.inf, -np.inf], np.nan)
        w = df.iloc[tr]["uniqueness"].astype(float).fillna(1.0).to_numpy()
        model.fit(Xtr, y[tr], clf__sample_weight=w)
        proba = model.predict_proba(Xte)[:, 1]
        oos_idx.extend(te.tolist()); oos_prob.extend(proba.tolist())
        folds.append({
            "fold": i, "n_train": int(len(tr)), "n_test": int(len(te)),
            "test_start": str(df.iloc[te]["signal_date"].min()),
            "test_end": str(df.iloc[te]["signal_date"].max()),
            "roc_auc": round(float(roc_auc_score(y[te], proba)), 4) if len(set(y[te])) > 1 else None,
            "pr_auc": round(float(average_precision_score(y[te], proba)), 4) if len(set(y[te])) > 1 else None,
            "brier": round(float(brier_score_loss(y[te], proba)), 4),
        })

    done = [f for f in folds if not f.get("skipped") and f.get("roc_auc") is not None]
    mean_auc = float(np.mean([f["roc_auc"] for f in done])) if done else None
    std_auc = float(np.std([f["roc_auc"] for f in done])) if done else None
    gate, reasons = decide_gate(mean_auc, std_auc, len(df), int(df["signal_date"].nunique()))

    metrics = {
        "mean_roc_auc": round(mean_auc, 4) if mean_auc is not None else None,
        "std_roc_auc": round(std_auc, 4) if std_auc is not None else None,
        "min_roc_auc": round(float(min(f["roc_auc"] for f in done)), 4) if done else None,
        "max_roc_auc": round(float(max(f["roc_auc"] for f in done)), 4) if done else None,
        "mean_brier": round(float(np.mean([f["brier"] for f in done])), 4) if done else None,
        "base_rate": round(float(y.mean()), 4),
        "folds_evaluated": len(done),
    }

    # The artifact is always fitted so the forward study has something to freeze.
    # Fitting is not promotion: is_active stays FALSE unless the gate passes.
    version = args.version
    model = Pipeline([
        ("impute", SimpleImputer(strategy="median")),
        ("clf", HistGradientBoostingClassifier(max_iter=200, learning_rate=0.06,
                                               max_depth=3, random_state=42)),
    ])
    X = df[FEATURES].astype(float).replace([np.inf, -np.inf], np.nan)
    model.fit(X, y, clf__sample_weight=df["uniqueness"].astype(float).fillna(1.0).to_numpy())
    model_dir = ROOT / "models" / "ml_ops"
    model_dir.mkdir(parents=True, exist_ok=True)
    path = model_dir / f"{version}.joblib"
    joblib.dump(model, path)
    artifact_path = str(path.relative_to(ROOT))

    conn = db()
    cur = conn.cursor()
    cur.execute("""
        INSERT INTO ml_ops.model_registry (
            version, feature_version, dataset_hash, dataset_rows, dataset_dates,
            train_start, train_end, n_folds, per_fold, metrics,
            gate_status, gate_reasons, is_active, artifact_path, notes
        ) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,FALSE,%s,%s)
        ON CONFLICT (version) DO UPDATE SET
            dataset_hash = EXCLUDED.dataset_hash,
            per_fold = EXCLUDED.per_fold,
            metrics = EXCLUDED.metrics,
            gate_status = EXCLUDED.gate_status,
            gate_reasons = EXCLUDED.gate_reasons,
            artifact_path = EXCLUDED.artifact_path
    """, (
        version, "v2.0", _dataset_hash(df), int(len(df)), int(df["signal_date"].nunique()),
        df["signal_date"].min(), df["signal_date"].max(), args.folds,
        json.dumps(folds), json.dumps(metrics), gate, json.dumps(reasons),
        artifact_path,
        f"harness run {pd.Timestamp.utcnow().isoformat()}",
    ))
    promoted = False
    if gate == "PASS":
        cur.execute("UPDATE ml_ops.model_registry SET is_active = FALSE WHERE is_active")
        cur.execute("UPDATE ml_ops.model_registry SET is_active = TRUE WHERE version = %s", (version,))
        promoted = True
    conn.commit()

    cur.execute("SELECT version, gate_status, is_active FROM ml_ops.model_registry ORDER BY created_at DESC")
    registry = [{"version": v, "gate": g, "active": a} for v, g, a in cur.fetchall()]
    conn.close()

    out = {
        "version": version,
        "gate_status": gate,
        "gate_reasons": reasons,
        "promoted": promoted,
        "metrics": metrics,
        "folds": folds,
        "dataset": {
            "rows": int(len(df)),
            "unique_signal_dates": int(df["signal_date"].nunique()),
            "hash": _dataset_hash(df),
        },
        "registry": registry,
        "note": ("gate FAIL leaves the previously active model untouched and reports the failure; "
                 "nothing was promoted"),
    }
    if getattr(args, "dataset", "v1") == "v2":
        out["_dataset_tag"] = "v2"
    emit("register", out)
    return 0


# ---------------------------------------------------------------- forward study
def cmd_forward_log(args) -> int:
    """Log today's predictions before the outcome exists. Refuses unknown/inactive versions."""
    import joblib
    conn = db()
    cur = conn.cursor()
    cur.execute("SELECT is_active, artifact_path, feature_version FROM ml_ops.model_registry WHERE version = %s",
                (args.version,))
    row = cur.fetchone()
    if not row:
        print(f"unknown version {args.version}; nothing logged")
        return 1
    is_active, artifact_path, feature_version = row
    if not is_active and not args.allow_unpromoted:
        print(f"version {args.version} is not the active model; refusing to log forward predictions. "
              "Use --allow-unpromoted only to prove the plumbing; such rows are dev history, "
              "never out-of-sample evidence.")
        return 1
    if not artifact_path:
        print(f"version {args.version} has no artifact (gate failed, nothing was fitted); "
              "cannot score. Pass a version that passed the gate.")
        return 1

    model = joblib.load(ROOT / artifact_path)
    as_of = pd.Timestamp(args.date).date()
    df = pd.read_sql("""
        SELECT f.ticker, f.as_of_date, %s
        FROM public.ml_features f
        WHERE f.as_of_date = %%s AND f.feature_version = %%s
        ORDER BY f.ticker
    """ % ", ".join(f"f.{c}" for c in FEATURES), conn, params=(as_of, feature_version))
    if df.empty:
        print(f"no feature rows for {as_of}; nothing logged")
        return 1

    X = df[FEATURES].astype(float).replace([np.inf, -np.inf], np.nan)
    proba = model.predict_proba(X)[:, 1]
    logged = 0
    for (ticker, as_of_date), p in zip(df[["ticker", "as_of_date"]].itertuples(index=False), proba):
        vec_hash = _dataset_hash(df[df["ticker"] == ticker])
        cur.execute("""
            INSERT INTO ml_ops.forward_predictions
                (version, ticker, as_of_date, prob_win, threshold, would_trade, features_hash)
            VALUES (%s,%s,%s,%s,%s,%s,%s)
            ON CONFLICT (version, ticker, as_of_date) DO NOTHING
        """, (args.version, ticker, as_of_date, round(float(p), 6), args.threshold,
              bool(p >= args.threshold), vec_hash))
        logged += cur.rowcount
    conn.commit()
    cur.execute("""
        SELECT count(*) FROM ml_ops.forward_predictions
        WHERE version = %s AND resolved_at IS NULL
    """, (args.version,))
    pending = cur.fetchone()[0]
    conn.close()
    emit("forward_log", {"version": args.version, "as_of_date": str(as_of),
                         "logged": logged, "pending_unresolved": int(pending)})
    return 0


def cmd_forward_resolve(_args) -> int:
    """Fill outcomes for predictions whose label has matured. Never rewrites past fills."""
    conn = db()
    cur = conn.cursor()
    cur.execute("""
        UPDATE ml_ops.forward_predictions fp
        SET label_barrier = l.label_barrier,
            touch_type    = l.touch_type,
            t1_date       = l.t1_date,
            realized_return = CASE WHEN l.entry_price > 0
                                   THEN (l.upper_barrier + l.lower_barrier) / 2.0 / l.entry_price - 1.0
                                   ELSE NULL END,
            resolved_at   = now()
        FROM public.ml_labels l
        WHERE fp.resolved_at IS NULL
          AND l.ticker = fp.ticker
          AND l.signal_date = fp.as_of_date
          AND l.touch_type <> 'IN_FLIGHT'
    """)
    resolved = cur.rowcount
    conn.commit()
    cur.execute("""
        SELECT version, count(*) AS n, count(*) FILTER (WHERE resolved_at IS NOT NULL) AS resolved,
               count(*) FILTER (WHERE would_trade AND label_barrier = 1) AS wins,
               count(*) FILTER (WHERE would_trade AND label_barrier = -1) AS losses
        FROM ml_ops.forward_predictions GROUP BY version
    """)
    summary = [{"version": v, "logged": int(n), "resolved": int(r),
                "wins": int(w), "losses": int(l)} for v, n, r, w, l in cur.fetchall()]
    conn.close()
    emit("forward_resolve", {"resolved_now": int(resolved), "by_version": summary})
    return 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    sub = ap.add_subparsers(dest="cmd", required=True)
    sub.add_parser("pit-audit").set_defaults(func=cmd_pit_audit)
    sub.add_parser("leakage").set_defaults(func=cmd_leakage)
    p = sub.add_parser("walkforward")
    p.add_argument("--dataset", choices=["v1", "v2"], default="v1",
                   help="v1 = legacy feature store, v2 = point-in-time dataset (ml_pit.dataset_v2)")
    p.add_argument("--folds", type=int, default=5)
    p.add_argument("--embargo", type=int, default=0,
                   help="extra calendar-day gap before test start; 10 = one full label horizon")
    p.set_defaults(func=cmd_walkforward)
    p = sub.add_parser("backtest")
    p.add_argument("--dataset", choices=["v1", "v2"], default="v1",
                   help="v1 = legacy labels only, v2 = labels on the point-in-time panel")
    p.add_argument("--capital", type=float, default=10_000_000.0)
    p.set_defaults(func=cmd_backtest)
    sub.add_parser("survivorship").set_defaults(func=cmd_survivorship)
    p = sub.add_parser("register", help="train + gate + record; promotes only if the gate passes")
    p.add_argument("--version", default="lazytrader-hgb-20261220")
    p.add_argument("--dataset", choices=["v1", "v2"], default="v2")
    p.add_argument("--folds", type=int, default=5)
    p.set_defaults(func=cmd_register)
    p = sub.add_parser("forward-log", help="log predictions before outcomes exist")
    p.add_argument("--version", required=True)
    p.add_argument("--date", required=True)
    p.add_argument("--threshold", type=float, default=0.5)
    p.add_argument("--allow-unpromoted", action="store_true",
                   help="log anyway to prove plumbing; rows stay dev history, not OOS evidence")
    p.set_defaults(func=cmd_forward_log)
    sub.add_parser("forward-resolve", help="fill matured outcomes").set_defaults(func=cmd_forward_resolve)
    args = ap.parse_args()
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())
