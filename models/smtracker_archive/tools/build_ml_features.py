#!/usr/bin/env python3
"""
tools/build_ml_features.py
Point-in-Time Feature Store Engine for SMtracker, Avenium, and InvestOwl.
Constructs public.ml_features across 6 feature groups (F1-F6) with strict anti-leakage:
- Prices & Technicals: date <= as_of_date
- Broker Microstructure: date <= as_of_date (canonical broker_taxonomy)
- KSEI Ownership: published_at <= as_of_date
- T5 Insider Transactions: movement_date <= as_of_date
- Macro IHSG: date <= as_of_date

Addresses:
- Blueprint POIN 2: Feature store point-in-time dari data yang sudah ada.
- Ensures 100% determinism, null rate < 10%, and zero future data leakage.
"""

from __future__ import annotations

import argparse
import logging
import sys
import time
from datetime import date, datetime, timedelta
from pathlib import Path
from typing import Any, Optional

import numpy as np
import pandas as pd
import psycopg2
from psycopg2.extras import execute_values

_ROOT = Path(__file__).resolve().parent.parent
_SRC = _ROOT / "src"
if str(_SRC) not in sys.path:
    sys.path.insert(0, str(_SRC))

from idx_bandarmology.ml_feature_extractor import (  # noqa: E402
    compute_f1_technicals,
    compute_f2_broker_microstructure,
    compute_f3_foreign_flow,
    compute_f4_ownership,
    compute_f5_macro,
    compute_f6_setup,
    compute_f7_mmd,
)

logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(levelname)s] %(message)s")
logger = logging.getLogger("build_ml_features")

DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"
FEATURE_VERSION = "v2.0"


def setup_schema(conn) -> None:
    """Creates public.ml_features table and indexes if not exists."""
    logger.info("Setting up schema for public.ml_features...")
    with conn.cursor() as cur:
        cur.execute("""
            CREATE TABLE IF NOT EXISTS public.ml_features (
                ticker VARCHAR(10) NOT NULL,
                as_of_date DATE NOT NULL,
                feature_version VARCHAR(20) NOT NULL DEFAULT 'v2.0',

                -- F1 Harga/Volume & Teknikal
                ret_1d NUMERIC,
                ret_5d NUMERIC,
                ret_10d NUMERIC,
                ret_20d NUMERIC,
                ret_60d NUMERIC,
                rsi14 NUMERIC,
                mfi14 NUMERIC,
                cmf14 NUMERIC,
                atr14 NUMERIC,
                atr_pct NUMERIC,
                rvol20 NUMERIC,
                dist_ma20 NUMERIC,
                dist_ma50 NUMERIC,
                dist_ma200 NUMERIC,
                range_52w_pct NUMERIC,
                vwap_dist_180 NUMERIC,
                vol_node_hhi NUMERIC,

                -- F2 Broker Microstructure (Canonical Broker Taxonomy)
                net_ratio_top3 NUMERIC,
                net_ratio_top5 NUMERIC,
                broker_hhi NUMERIC,
                persistence_5d NUMERIC,
                foreign_net_pct_1d NUMERIC,
                foreign_net_pct_5d NUMERIC,
                retail_net_pct NUMERIC,
                institutional_net_pct NUMERIC,
                active_brokers_20d INTEGER,

                -- F3 Foreign Flow & Smart Money
                foreign_zscore NUMERIC,
                cum_foreign_5d NUMERIC,
                cum_foreign_20d NUMERIC,
                hmm_state_acc_prob NUMERIC,
                hmm_state_dist_prob NUMERIC,
                fp_score NUMERIC,

                -- F4 Kepemilikan KSEI (Point-in-Time: published_at <= as_of_date)
                foreign_named_pct NUMERIC,
                foreign_hidden_pct NUMERIC,
                retail_pct NUMERIC,
                local_non_retail_pct NUMERIC,
                sid_change_mom INTEGER,
                sid_change_pct NUMERIC,
                t5_net_value_20d NUMERIC,
                free_float_pct NUMERIC,
                holder_hhi NUMERIC,
                ownership_as_of DATE,

                -- F5 Makro & Sektor (IHSG Composite)
                ihsg_ret_5d NUMERIC,
                ihsg_ret_20d NUMERIC,
                ihsg_above_ma50 BOOLEAN,
                ihsg_above_ma200 BOOLEAN,
                market_state_ord SMALLINT,

                -- F6 Setup/Risk Geometry (Point-in-Time dari setup sinyal)
                wyckoff_phase_ord SMALLINT,
                vcp_grade_ord SMALLINT,
                target_rr NUMERIC,
                tp_pct NUMERIC,
                sl_pct NUMERIC,

                created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
                updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
                PRIMARY KEY (ticker, as_of_date, feature_version)
            );

            CREATE INDEX IF NOT EXISTS idx_ml_features_date ON public.ml_features (as_of_date);
            CREATE INDEX IF NOT EXISTS idx_ml_features_version ON public.ml_features (feature_version);

            ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS ownership_is_missing BOOLEAN DEFAULT FALSE;
            ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS broker_flow_is_missing BOOLEAN DEFAULT FALSE;
            ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_retail_net_ratio NUMERIC;
            ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_pearson_20d NUMERIC;
            ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_partisipasi_asing NUMERIC;
            ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_is_missing BOOLEAN DEFAULT TRUE;
        """)
    logger.info("Schema public.ml_features verified.")


def run_build_features_for_signals(
    db_url: str = DB_URL,
    feature_version: str = FEATURE_VERSION
):
    """Builds point-in-time features for all 586 historical signals."""
    start_time = time.time()
    conn = psycopg2.connect(db_url)
    conn.autocommit = True

    setup_schema(conn)
    cur = conn.cursor()

    logger.info("Loading canonical broker taxonomy...")
    cur.execute("SELECT code, category FROM public.broker_taxonomy;")
    taxonomy = {r[0]: r[1] for r in cur.fetchall()}

    logger.info("Loading company shareholder profiles for HHI and Free Float...")
    cur.execute("""
        SELECT ticker, 
               COALESCE(SUM(CASE WHEN is_controlling THEN pct ELSE 0 END), 0) as controlling_pct,
               SUM(POWER(pct / 100.0, 2)) as hhi
        FROM public.company_shareholders
        GROUP BY ticker;
    """)
    sh_map = {
        r[0]: {
            "free_float_pct": round(max(100.0 - float(r[1]), 0.0), 2),
            "holder_hhi": round(float(r[2]), 4)
        }
        for r in cur.fetchall()
    }

    logger.info("Loading signals and snapshots...")
    cur.execute("""
        SELECT id, ticker, signal_date, entry_price, tp_price, sl_price, features_snapshot
        FROM public.signals
        ORDER BY signal_date ASC, id ASC;
    """)
    signals = cur.fetchall()
    logger.info(f"Loaded {len(signals)} signals.")

    tickers = tuple(set(s[1] for s in signals))
    min_date = min(s[2] for s in signals)
    logger.info(f"Prefetching datasets for {len(tickers)} tickers since {min_date}...")

    # Prefetch prices (filter suspend/invalid OHLC bars)
    cur.execute("""
        SELECT ticker, date, open, high, low, close, volume, value, foreign_buy, foreign_sell
        FROM public.prices
        WHERE ticker IN %s
          AND date >= (%s::date - INTERVAL '450 days')
          AND close > 0 AND high > 0 AND low > 0
        ORDER BY ticker, date ASC;
    """, (tickers, min_date))
    df_prices = pd.DataFrame(cur.fetchall(), columns=["ticker", "date", "open", "high", "low", "close", "volume", "value", "foreign_buy", "foreign_sell"])
    for col in ["open", "high", "low", "close", "volume", "value", "foreign_buy", "foreign_sell"]:
        df_prices[col] = pd.to_numeric(df_prices[col], errors="coerce").fillna(0.0)
    logger.info(f"Prefetched {len(df_prices)} price candles.")

    # Prefetch broker_activity (45 hari kalender untuk cakupan penuh 20 hari bursa active_brokers_20d)
    cur.execute("""
        SELECT ticker, date, broker_code, buy_value, sell_value
        FROM public.broker_activity
        WHERE ticker IN %s AND date >= (%s::date - INTERVAL '45 days')
        ORDER BY ticker, date ASC;
    """, (tickers, min_date))
    df_ba = pd.DataFrame(cur.fetchall(), columns=["ticker", "date", "broker_code", "buy_value", "sell_value"])
    df_ba["buy_value"] = pd.to_numeric(df_ba["buy_value"], errors="coerce").fillna(0.0)
    df_ba["sell_value"] = pd.to_numeric(df_ba["sell_value"], errors="coerce").fillna(0.0)
    logger.info(f"Prefetched {len(df_ba)} broker activity rows.")

    # Prefetch broker_flow
    cur.execute("""
        SELECT ticker, date, foreign_net_broker, total_value
        FROM public.broker_flow
        WHERE ticker IN %s AND date >= (%s::date - INTERVAL '60 days')
        ORDER BY ticker, date ASC;
    """, (tickers, min_date))
    df_bf = pd.DataFrame(cur.fetchall(), columns=["ticker", "date", "foreign_net_broker", "total_value"])
    df_bf["foreign_net_broker"] = pd.to_numeric(df_bf["foreign_net_broker"], errors="coerce")
    df_bf["total_value"] = pd.to_numeric(df_bf["total_value"], errors="coerce")
    logger.info(f"Prefetched {len(df_bf)} broker flow rows.")

    # Prefetch monthly_ownership_metrics (PIT)
    cur.execute("""
        SELECT ticker, period_date, published_at, foreign_named_pct, foreign_hidden_pct,
               retail_pct, local_non_retail_pct, sid_change_mom, sid_change_pct
        FROM public.monthly_ownership_metrics
        WHERE ticker IN %s
          AND COALESCE(is_valid, TRUE)
        ORDER BY ticker, period_date ASC;
    """, (tickers,))
    df_mom = pd.DataFrame(cur.fetchall(), columns=[
        "ticker", "period_date", "published_at", "foreign_named_pct", "foreign_hidden_pct",
        "retail_pct", "local_non_retail_pct", "sid_change_mom", "sid_change_pct"
    ])
    for col in ["foreign_named_pct", "foreign_hidden_pct", "retail_pct", "local_non_retail_pct", "sid_change_mom", "sid_change_pct"]:
        df_mom[col] = pd.to_numeric(df_mom[col], errors="coerce")
    logger.info(f"Prefetched {len(df_mom)} KSEI monthly ownership rows.")

    # Prefetch T5 transactions
    cur.execute("""
        SELECT ticker, movement_date, action, value_m
        FROM ownership_staging.v_t5_transactions
        WHERE ticker IN %s AND movement_date >= (%s::date - INTERVAL '60 days')
        ORDER BY ticker, movement_date ASC;
    """, (tickers, min_date))
    df_t5 = pd.DataFrame(cur.fetchall(), columns=["ticker", "movement_date", "action", "value_m"])
    df_t5["value_m"] = pd.to_numeric(df_t5["value_m"], errors="coerce").fillna(0.0)
    logger.info(f"Prefetched {len(df_t5)} T5 transactions.")

    # Prefetch IHSG COMPOSITE
    cur.execute("""
        SELECT date, close
        FROM public.idx_index_summary
        WHERE index_code = 'COMPOSITE' AND date >= (%s::date - INTERVAL '450 days')
        ORDER BY date ASC;
    """, (min_date,))
    df_ihsg = pd.DataFrame(cur.fetchall(), columns=["date", "close"])
    df_ihsg["close"] = pd.to_numeric(df_ihsg["close"], errors="coerce").fillna(0.0)
    logger.info(f"Prefetched {len(df_ihsg)} IHSG candles.")

    # Prefetch Avenium MMD daily features (Fase T0/T1)
    cur.execute("""
        SELECT ticker, date_iso, mmd_retail_net_ratio, mmd_pearson_20d, ff_partisipasi_asing
        FROM terminal_engine.mmd_daily_features
        WHERE ticker IN %s AND date_iso >= (%s::date - INTERVAL '30 days')
        ORDER BY ticker, date_iso ASC;
    """, (tickers, min_date))
    df_mmd = pd.DataFrame(cur.fetchall(), columns=["ticker", "date_iso", "mmd_retail_net_ratio", "mmd_pearson_20d", "ff_partisipasi_asing"])
    for col in ["mmd_retail_net_ratio", "mmd_pearson_20d", "ff_partisipasi_asing"]:
        df_mmd[col] = pd.to_numeric(df_mmd[col], errors="coerce").fillna(0.0)
    logger.info(f"Prefetched {len(df_mmd)} Avenium MMD daily feature rows.")
    mmd_by_tk = {tk: g for tk, g in df_mmd.groupby("ticker")}

    # Index pre-fetched dataframes by ticker for fast slicing
    prices_by_tk = {tk: g for tk, g in df_prices.groupby("ticker")}
    ba_by_tk = {tk: g for tk, g in df_ba.groupby("ticker")}
    bf_by_tk = {tk: g for tk, g in df_bf.groupby("ticker")}
    mom_by_tk = {tk: g for tk, g in df_mom.groupby("ticker")}
    t5_by_tk = {tk: g for tk, g in df_t5.groupby("ticker")}

    logger.info("Computing point-in-time features for all signals...")
    feature_rows = []

    for sig_id, tk, as_of, entry, tp, sl, snap_json in signals:
        feat_snap = snap_json if isinstance(snap_json, dict) else {}
        sig_row = {"entry_price": entry, "tp_price": tp, "sl_price": sl}

        df_p_tk = prices_by_tk.get(tk, pd.DataFrame())
        df_ba_tk = ba_by_tk.get(tk, pd.DataFrame())
        df_bf_tk = bf_by_tk.get(tk, pd.DataFrame())
        df_mom_tk = mom_by_tk.get(tk, pd.DataFrame())
        df_t5_tk = t5_by_tk.get(tk, pd.DataFrame())
        sh_info = sh_map.get(tk, {"free_float_pct": 30.0, "holder_hhi": 0.35})

        f1 = compute_f1_technicals(df_p_tk, as_of)
        f2 = compute_f2_broker_microstructure(df_ba_tk, df_bf_tk, taxonomy, as_of)
        f3 = compute_f3_foreign_flow(df_p_tk, df_bf_tk, as_of, feat_snap)
        f4 = compute_f4_ownership(df_mom_tk, df_t5_tk, sh_info, as_of)
        f5 = compute_f5_macro(df_ihsg, as_of, feat_snap)
        f6 = compute_f6_setup(sig_row, feat_snap)
        f7 = compute_f7_mmd(mmd_by_tk.get(tk), as_of, max_lag_days=4)

        row = {
            "ticker": tk,
            "as_of_date": as_of,
            "feature_version": feature_version,
            **f1, **f2, **f3, **f4, **f5, **f6, **f7
        }
        feature_rows.append(row)

    logger.info(f"Upserting {len(feature_rows)} records into public.ml_features...")
    execute_values(cur, """
        INSERT INTO public.ml_features (
            ticker, as_of_date, feature_version,
            ret_1d, ret_5d, ret_10d, ret_20d, ret_60d,
            rsi14, mfi14, cmf14, atr14, atr_pct,
            rvol20, dist_ma20, dist_ma50, dist_ma200,
            range_52w_pct, vwap_dist_180, vol_node_hhi,
            net_ratio_top3, net_ratio_top5, broker_hhi, persistence_5d,
            foreign_net_pct_1d, foreign_net_pct_5d, retail_net_pct, institutional_net_pct, active_brokers_20d,
            foreign_zscore, cum_foreign_5d, cum_foreign_20d, hmm_state_acc_prob, hmm_state_dist_prob, fp_score,
            foreign_named_pct, foreign_hidden_pct, retail_pct, local_non_retail_pct,
            sid_change_mom, sid_change_pct, t5_net_value_20d, free_float_pct, holder_hhi, ownership_as_of,
            ihsg_ret_5d, ihsg_ret_20d, ihsg_above_ma50, ihsg_above_ma200, market_state_ord,
            wyckoff_phase_ord, vcp_grade_ord, target_rr, tp_pct, sl_pct,
            ownership_is_missing, broker_flow_is_missing,
            mmd_retail_net_ratio, mmd_pearson_20d, mmd_partisipasi_asing, mmd_is_missing
        )
        VALUES %s
        ON CONFLICT (ticker, as_of_date, feature_version) DO UPDATE SET
            ret_1d = EXCLUDED.ret_1d, ret_5d = EXCLUDED.ret_5d, ret_10d = EXCLUDED.ret_10d,
            ret_20d = EXCLUDED.ret_20d, ret_60d = EXCLUDED.ret_60d,
            rsi14 = EXCLUDED.rsi14, mfi14 = EXCLUDED.mfi14, cmf14 = EXCLUDED.cmf14,
            atr14 = EXCLUDED.atr14, atr_pct = EXCLUDED.atr_pct,
            rvol20 = EXCLUDED.rvol20, dist_ma20 = EXCLUDED.dist_ma20, dist_ma50 = EXCLUDED.dist_ma50, dist_ma200 = EXCLUDED.dist_ma200,
            range_52w_pct = EXCLUDED.range_52w_pct, vwap_dist_180 = EXCLUDED.vwap_dist_180, vol_node_hhi = EXCLUDED.vol_node_hhi,
            net_ratio_top3 = EXCLUDED.net_ratio_top3, net_ratio_top5 = EXCLUDED.net_ratio_top5, broker_hhi = EXCLUDED.broker_hhi,
            persistence_5d = EXCLUDED.persistence_5d, foreign_net_pct_1d = EXCLUDED.foreign_net_pct_1d,
            foreign_net_pct_5d = EXCLUDED.foreign_net_pct_5d, retail_net_pct = EXCLUDED.retail_net_pct,
            institutional_net_pct = EXCLUDED.institutional_net_pct, active_brokers_20d = EXCLUDED.active_brokers_20d,
            foreign_zscore = EXCLUDED.foreign_zscore, cum_foreign_5d = EXCLUDED.cum_foreign_5d, cum_foreign_20d = EXCLUDED.cum_foreign_20d,
            hmm_state_acc_prob = EXCLUDED.hmm_state_acc_prob, hmm_state_dist_prob = EXCLUDED.hmm_state_dist_prob, fp_score = EXCLUDED.fp_score,
            foreign_named_pct = EXCLUDED.foreign_named_pct, foreign_hidden_pct = EXCLUDED.foreign_hidden_pct,
            retail_pct = EXCLUDED.retail_pct, local_non_retail_pct = EXCLUDED.local_non_retail_pct,
            sid_change_mom = EXCLUDED.sid_change_mom, sid_change_pct = EXCLUDED.sid_change_pct,
            t5_net_value_20d = EXCLUDED.t5_net_value_20d, free_float_pct = EXCLUDED.free_float_pct,
            holder_hhi = EXCLUDED.holder_hhi, ownership_as_of = EXCLUDED.ownership_as_of,
            ihsg_ret_5d = EXCLUDED.ihsg_ret_5d, ihsg_ret_20d = EXCLUDED.ihsg_ret_20d,
            ihsg_above_ma50 = EXCLUDED.ihsg_above_ma50, ihsg_above_ma200 = EXCLUDED.ihsg_above_ma200,
            market_state_ord = EXCLUDED.market_state_ord,
            wyckoff_phase_ord = EXCLUDED.wyckoff_phase_ord, vcp_grade_ord = EXCLUDED.vcp_grade_ord,
            target_rr = EXCLUDED.target_rr, tp_pct = EXCLUDED.tp_pct, sl_pct = EXCLUDED.sl_pct,
            ownership_is_missing = EXCLUDED.ownership_is_missing,
            broker_flow_is_missing = EXCLUDED.broker_flow_is_missing,
            mmd_retail_net_ratio = EXCLUDED.mmd_retail_net_ratio,
            mmd_pearson_20d = EXCLUDED.mmd_pearson_20d,
            mmd_partisipasi_asing = EXCLUDED.mmd_partisipasi_asing,
            mmd_is_missing = EXCLUDED.mmd_is_missing,
            updated_at = CURRENT_TIMESTAMP;
    """, [
        (
            r["ticker"], r["as_of_date"], r["feature_version"],
            r.get("ret_1d"), r.get("ret_5d"), r.get("ret_10d"), r.get("ret_20d"), r.get("ret_60d"),
            r.get("rsi14"), r.get("mfi14"), r.get("cmf14"), r.get("atr14"), r.get("atr_pct"),
            r.get("rvol20"), r.get("dist_ma20"), r.get("dist_ma50"), r.get("dist_ma200"),
            r.get("range_52w_pct"), r.get("vwap_dist_180"), r.get("vol_node_hhi"),
            r.get("net_ratio_top3"), r.get("net_ratio_top5"), r.get("broker_hhi"), r.get("persistence_5d"),
            r.get("foreign_net_pct_1d"), r.get("foreign_net_pct_5d"), r.get("retail_net_pct"), r.get("institutional_net_pct"), r.get("active_brokers_20d"),
            r.get("foreign_zscore"), r.get("cum_foreign_5d"), r.get("cum_foreign_20d"), r.get("hmm_state_acc_prob"), r.get("hmm_state_dist_prob"), r.get("fp_score"),
            r.get("foreign_named_pct"), r.get("foreign_hidden_pct"), r.get("retail_pct"), r.get("local_non_retail_pct"),
            r.get("sid_change_mom"), r.get("sid_change_pct"), r.get("t5_net_value_20d"), r.get("free_float_pct"), r.get("holder_hhi"), r.get("ownership_as_of"),
            r.get("ihsg_ret_5d"), r.get("ihsg_ret_20d"), r.get("ihsg_above_ma50"), r.get("ihsg_above_ma200"), r.get("market_state_ord"),
            r.get("wyckoff_phase_ord"), r.get("vcp_grade_ord"), r.get("target_rr"), r.get("tp_pct"), r.get("sl_pct"),
            r.get("ownership_is_missing", False), r.get("broker_flow_is_missing", False),
            r.get("mmd_retail_net_ratio", 0.0), r.get("mmd_pearson_20d", 0.0),
            r.get("mmd_partisipasi_asing", 0.0), r.get("mmd_is_missing", True)
        )
        for r in feature_rows
    ])

    # Verification & Acceptance Criteria Audit
    cur.execute("""
        SELECT 
            COUNT(*) as total_rows,
            COUNT(DISTINCT ticker) as distinct_tickers,
            MIN(as_of_date) as min_date,
            MAX(as_of_date) as max_date,
            AVG(CASE WHEN rsi14 IS NULL THEN 1.0 ELSE 0.0 END) as null_rsi,
            AVG(CASE WHEN atr_pct IS NULL THEN 1.0 ELSE 0.0 END) as null_atr,
            AVG(CASE WHEN net_ratio_top3 IS NULL THEN 1.0 ELSE 0.0 END) as null_top3,
            AVG(CASE WHEN retail_pct IS NULL THEN 1.0 ELSE 0.0 END) as null_ksei,
            AVG(CASE WHEN ihsg_ret_5d IS NULL THEN 1.0 ELSE 0.0 END) as null_macro
        FROM public.ml_features
        WHERE feature_version = %s;
    """, (feature_version,))
    stats = cur.fetchone()

    logger.info("=== Acceptance Criteria Poin 2 Verification ===")
    logger.info(f"  Total Features Rows: {stats[0]} across {stats[1]} distinct tickers")
    logger.info(f"  Date Range: {stats[2]} to {stats[3]}")
    logger.info(f"  Null Rate RSI14: {stats[4]*100:.2f}% (Threshold < 10%: {'PASS' if stats[4] < 0.10 else 'FAIL'})")
    logger.info(f"  Null Rate ATR: {stats[5]*100:.2f}% (Threshold < 10%: {'PASS' if stats[5] < 0.10 else 'FAIL'})")
    logger.info(f"  Null Rate Top3 Net Ratio: {stats[6]*100:.2f}% (Threshold < 10%: {'PASS' if stats[6] < 0.10 else 'FAIL'})")
    logger.info(f"  Null Rate KSEI Ownership: {stats[7]*100:.2f}% (Threshold < 10%: {'PASS' if stats[7] < 0.10 else 'FAIL'})")
    logger.info(f"  Null Rate Macro IHSG: {stats[8]*100:.2f}% (Threshold < 10%: {'PASS' if stats[8] < 0.10 else 'FAIL'})")

    elapsed = time.time() - start_time
    logger.info(f"✅ POIN 2 Execution completed in {elapsed:.2f} seconds.")
    conn.close()


def run_build_features_for_universe(
    db_url: str = DB_URL,
    feature_version: str = FEATURE_VERSION,
    top_n_tickers: int = 200,
    days: int = 250
):
    """
    Builds daily point-in-time features across the liquid universe (POIN 2 & C4).
    Generates daily observations (e.g. 200 liquid tickers x 250 trading days)
    to eliminate selection bias and provide negative control samples.
    """
    start_time = time.time()
    conn = psycopg2.connect(db_url)
    conn.autocommit = True
    setup_schema(conn)
    cur = conn.cursor()

    logger.info(f"Selecting top {top_n_tickers} liquid tickers over past 365 days...")
    cur.execute("""
        SELECT ticker
        FROM public.prices
        WHERE date >= CURRENT_DATE - INTERVAL '365 days'
        GROUP BY ticker
        HAVING COUNT(*) >= 120 AND AVG(value) >= 500000000
        ORDER BY AVG(value) DESC
        LIMIT %s;
    """, (top_n_tickers,))
    tickers = tuple(r[0] for r in cur.fetchall())
    logger.info(f"Selected {len(tickers)} liquid tickers.")

    logger.info(f"Fetching latest {days} trading days from IHSG Composite...")
    cur.execute("""
        SELECT date
        FROM public.idx_index_summary
        WHERE index_code = 'COMPOSITE'
        ORDER BY date DESC
        LIMIT %s;
    """, (days,))
    trading_dates = sorted([r[0] for r in cur.fetchall()])
    if not trading_dates:
        logger.error("No trading dates found in idx_index_summary.")
        conn.close()
        return

    min_date = trading_dates[0]
    max_date = trading_dates[-1]
    logger.info(f"Building universe features for {len(tickers)} tickers across {len(trading_dates)} dates ({min_date} to {max_date})...")

    # Load shared reference data
    cur.execute("SELECT code, category FROM public.broker_taxonomy;")
    taxonomy = {r[0]: r[1] for r in cur.fetchall()}

    cur.execute("""
        SELECT ticker, 
               COALESCE(SUM(CASE WHEN is_controlling THEN pct ELSE 0 END), 0) as controlling_pct,
               SUM(POWER(pct / 100.0, 2)) as hhi
        FROM public.company_shareholders
        WHERE ticker IN %s
        GROUP BY ticker;
    """, (tickers,))
    sh_map = {
        r[0]: {
            "free_float_pct": round(max(100.0 - float(r[1]), 0.0), 2),
            "holder_hhi": round(float(r[2]), 4)
        }
        for r in cur.fetchall()
    }

    # Prefetch prices (filter suspend/invalid OHLC bars)
    logger.info("Prefetching price candles...")
    cur.execute("""
        SELECT ticker, date, open, high, low, close, volume, value, foreign_buy, foreign_sell
        FROM public.prices
        WHERE ticker IN %s
          AND date >= (%s::date - INTERVAL '450 days')
          AND close > 0 AND high > 0 AND low > 0
        ORDER BY ticker, date ASC;
    """, (tickers, min_date))
    df_prices = pd.DataFrame(cur.fetchall(), columns=["ticker", "date", "open", "high", "low", "close", "volume", "value", "foreign_buy", "foreign_sell"])
    for col in ["open", "high", "low", "close", "volume", "value", "foreign_buy", "foreign_sell"]:
        df_prices[col] = pd.to_numeric(df_prices[col], errors="coerce").fillna(0.0)

    # Prefetch broker_activity (45 hari kalender untuk cakupan penuh 20 hari bursa active_brokers_20d)
    logger.info("Prefetching broker activity...")
    cur.execute("""
        SELECT ticker, date, broker_code, buy_value, sell_value
        FROM public.broker_activity
        WHERE ticker IN %s AND date >= (%s::date - INTERVAL '45 days')
        ORDER BY ticker, date ASC;
    """, (tickers, min_date))
    df_ba = pd.DataFrame(cur.fetchall(), columns=["ticker", "date", "broker_code", "buy_value", "sell_value"])
    df_ba["buy_value"] = pd.to_numeric(df_ba["buy_value"], errors="coerce").fillna(0.0)
    df_ba["sell_value"] = pd.to_numeric(df_ba["sell_value"], errors="coerce").fillna(0.0)
    logger.info(f"Prefetched {len(df_ba)} broker activity rows.")

    # Prefetch broker_flow
    logger.info("Prefetching broker flow...")
    cur.execute("""
        SELECT ticker, date, foreign_net_broker, total_value
        FROM public.broker_flow
        WHERE ticker IN %s AND date >= (%s::date - INTERVAL '60 days')
        ORDER BY ticker, date ASC;
    """, (tickers, min_date))
    df_bf = pd.DataFrame(cur.fetchall(), columns=["ticker", "date", "foreign_net_broker", "total_value"])
    df_bf["foreign_net_broker"] = pd.to_numeric(df_bf["foreign_net_broker"], errors="coerce")
    df_bf["total_value"] = pd.to_numeric(df_bf["total_value"], errors="coerce")

    # Prefetch KSEI monthly_ownership_metrics
    logger.info("Prefetching KSEI monthly ownership metrics...")
    cur.execute("""
        SELECT ticker, period_date, published_at, foreign_named_pct, foreign_hidden_pct,
               retail_pct, local_non_retail_pct, sid_change_mom, sid_change_pct
        FROM public.monthly_ownership_metrics
        WHERE ticker IN %s
          AND COALESCE(is_valid, TRUE)
        ORDER BY ticker, period_date ASC;
    """, (tickers,))
    df_mom = pd.DataFrame(cur.fetchall(), columns=[
        "ticker", "period_date", "published_at", "foreign_named_pct", "foreign_hidden_pct",
        "retail_pct", "local_non_retail_pct", "sid_change_mom", "sid_change_pct"
    ])
    for col in ["foreign_named_pct", "foreign_hidden_pct", "retail_pct", "local_non_retail_pct", "sid_change_mom", "sid_change_pct"]:
        df_mom[col] = pd.to_numeric(df_mom[col], errors="coerce")

    # Prefetch T5 transactions
    logger.info("Prefetching T5 insider transactions...")
    cur.execute("""
        SELECT ticker, movement_date, action, value_m
        FROM ownership_staging.v_t5_transactions
        WHERE ticker IN %s AND movement_date >= (%s::date - INTERVAL '60 days')
        ORDER BY ticker, movement_date ASC;
    """, (tickers, min_date))
    df_t5 = pd.DataFrame(cur.fetchall(), columns=["ticker", "movement_date", "action", "value_m"])
    df_t5["value_m"] = pd.to_numeric(df_t5["value_m"], errors="coerce").fillna(0.0)

    # Prefetch IHSG
    logger.info("Prefetching IHSG Composite candles...")
    cur.execute("""
        SELECT date, close
        FROM public.idx_index_summary
        WHERE index_code = 'COMPOSITE' AND date >= (%s::date - INTERVAL '450 days')
        ORDER BY date ASC;
    """, (min_date,))
    df_ihsg = pd.DataFrame(cur.fetchall(), columns=["date", "close"])
    df_ihsg["close"] = pd.to_numeric(df_ihsg["close"], errors="coerce").fillna(0.0)

    # Prefetch Avenium MMD daily features (Fase T0/T1)
    logger.info("Prefetching Avenium MMD daily features...")
    cur.execute("""
        SELECT ticker, date_iso, mmd_retail_net_ratio, mmd_pearson_20d, ff_partisipasi_asing
        FROM terminal_engine.mmd_daily_features
        WHERE ticker IN %s AND date_iso >= (%s::date - INTERVAL '30 days')
        ORDER BY ticker, date_iso ASC;
    """, (tickers, min_date))
    df_mmd = pd.DataFrame(cur.fetchall(), columns=["ticker", "date_iso", "mmd_retail_net_ratio", "mmd_pearson_20d", "ff_partisipasi_asing"])
    for col in ["mmd_retail_net_ratio", "mmd_pearson_20d", "ff_partisipasi_asing"]:
        df_mmd[col] = pd.to_numeric(df_mmd[col], errors="coerce").fillna(0.0)
    mmd_by_tk = {tk: g for tk, g in df_mmd.groupby("ticker")}

    # Index by ticker
    prices_by_tk = {tk: g for tk, g in df_prices.groupby("ticker")}
    ba_by_tk = {tk: g for tk, g in df_ba.groupby("ticker")}
    bf_by_tk = {tk: g for tk, g in df_bf.groupby("ticker")}
    mom_by_tk = {tk: g for tk, g in df_mom.groupby("ticker")}
    t5_by_tk = {tk: g for tk, g in df_t5.groupby("ticker")}

    logger.info("Computing features for universe daily observations...")
    upsert_sql = """
        INSERT INTO public.ml_features (
            ticker, as_of_date, feature_version,
            ret_1d, ret_5d, ret_10d, ret_20d, ret_60d,
            rsi14, mfi14, cmf14, atr14, atr_pct,
            rvol20, dist_ma20, dist_ma50, dist_ma200,
            range_52w_pct, vwap_dist_180, vol_node_hhi,
            net_ratio_top3, net_ratio_top5, broker_hhi, persistence_5d,
            foreign_net_pct_1d, foreign_net_pct_5d, retail_net_pct, institutional_net_pct, active_brokers_20d,
            foreign_zscore, cum_foreign_5d, cum_foreign_20d, hmm_state_acc_prob, hmm_state_dist_prob, fp_score,
            foreign_named_pct, foreign_hidden_pct, retail_pct, local_non_retail_pct,
            sid_change_mom, sid_change_pct, t5_net_value_20d, free_float_pct, holder_hhi, ownership_as_of,
            ihsg_ret_5d, ihsg_ret_20d, ihsg_above_ma50, ihsg_above_ma200, market_state_ord,
            wyckoff_phase_ord, vcp_grade_ord, target_rr, tp_pct, sl_pct,
            ownership_is_missing, broker_flow_is_missing,
            mmd_retail_net_ratio, mmd_pearson_20d, mmd_partisipasi_asing, mmd_is_missing
        )
        VALUES %s
        ON CONFLICT (ticker, as_of_date, feature_version) DO UPDATE SET
            ret_1d = EXCLUDED.ret_1d, ret_5d = EXCLUDED.ret_5d, ret_10d = EXCLUDED.ret_10d,
            ret_20d = EXCLUDED.ret_20d, ret_60d = EXCLUDED.ret_60d,
            rsi14 = EXCLUDED.rsi14, mfi14 = EXCLUDED.mfi14, cmf14 = EXCLUDED.cmf14,
            atr14 = EXCLUDED.atr14, atr_pct = EXCLUDED.atr_pct,
            rvol20 = EXCLUDED.rvol20, dist_ma20 = EXCLUDED.dist_ma20, dist_ma50 = EXCLUDED.dist_ma50, dist_ma200 = EXCLUDED.dist_ma200,
            range_52w_pct = EXCLUDED.range_52w_pct, vwap_dist_180 = EXCLUDED.vwap_dist_180, vol_node_hhi = EXCLUDED.vol_node_hhi,
            net_ratio_top3 = EXCLUDED.net_ratio_top3, net_ratio_top5 = EXCLUDED.net_ratio_top5, broker_hhi = EXCLUDED.broker_hhi,
            persistence_5d = EXCLUDED.persistence_5d, foreign_net_pct_1d = EXCLUDED.foreign_net_pct_1d,
            foreign_net_pct_5d = EXCLUDED.foreign_net_pct_5d, retail_net_pct = EXCLUDED.retail_net_pct,
            institutional_net_pct = EXCLUDED.institutional_net_pct, active_brokers_20d = EXCLUDED.active_brokers_20d,
            foreign_zscore = EXCLUDED.foreign_zscore, cum_foreign_5d = EXCLUDED.cum_foreign_5d, cum_foreign_20d = EXCLUDED.cum_foreign_20d,
            hmm_state_acc_prob = EXCLUDED.hmm_state_acc_prob, hmm_state_dist_prob = EXCLUDED.hmm_state_dist_prob, fp_score = EXCLUDED.fp_score,
            foreign_named_pct = EXCLUDED.foreign_named_pct, foreign_hidden_pct = EXCLUDED.foreign_hidden_pct,
            retail_pct = EXCLUDED.retail_pct, local_non_retail_pct = EXCLUDED.local_non_retail_pct,
            sid_change_mom = EXCLUDED.sid_change_mom, sid_change_pct = EXCLUDED.sid_change_pct,
            t5_net_value_20d = EXCLUDED.t5_net_value_20d, free_float_pct = EXCLUDED.free_float_pct,
            holder_hhi = EXCLUDED.holder_hhi, ownership_as_of = EXCLUDED.ownership_as_of,
            ihsg_ret_5d = EXCLUDED.ihsg_ret_5d, ihsg_ret_20d = EXCLUDED.ihsg_ret_20d,
            ihsg_above_ma50 = EXCLUDED.ihsg_above_ma50, ihsg_above_ma200 = EXCLUDED.ihsg_above_ma200,
            market_state_ord = EXCLUDED.market_state_ord,
            wyckoff_phase_ord = COALESCE(ml_features.wyckoff_phase_ord, EXCLUDED.wyckoff_phase_ord),
            vcp_grade_ord = COALESCE(ml_features.vcp_grade_ord, EXCLUDED.vcp_grade_ord),
            target_rr = COALESCE(ml_features.target_rr, EXCLUDED.target_rr),
            tp_pct = COALESCE(ml_features.tp_pct, EXCLUDED.tp_pct),
            sl_pct = COALESCE(ml_features.sl_pct, EXCLUDED.sl_pct),
            ownership_is_missing = EXCLUDED.ownership_is_missing,
            broker_flow_is_missing = EXCLUDED.broker_flow_is_missing,
            mmd_retail_net_ratio = EXCLUDED.mmd_retail_net_ratio,
            mmd_pearson_20d = EXCLUDED.mmd_pearson_20d,
            mmd_partisipasi_asing = EXCLUDED.mmd_partisipasi_asing,
            mmd_is_missing = EXCLUDED.mmd_is_missing,
            updated_at = CURRENT_TIMESTAMP;
    """

    batch_rows = []
    total_inserted = 0

    # Macro values pre-computed per trading date
    macro_by_date = {dt: compute_f5_macro(df_ihsg, dt, {}) for dt in trading_dates}

    for tk in tickers:
        df_p_tk = prices_by_tk.get(tk, pd.DataFrame())
        if df_p_tk.empty:
            continue
        df_ba_tk = ba_by_tk.get(tk, pd.DataFrame())
        df_bf_tk = bf_by_tk.get(tk, pd.DataFrame())
        df_mom_tk = mom_by_tk.get(tk, pd.DataFrame())
        df_t5_tk = t5_by_tk.get(tk, pd.DataFrame())
        sh_info = sh_map.get(tk, {"free_float_pct": 30.0, "holder_hhi": 0.35})

        traded_dates = set(df_p_tk["date"])

        for as_of in trading_dates:
            if as_of not in traded_dates:
                continue

            f1 = compute_f1_technicals(df_p_tk, as_of)
            f2 = compute_f2_broker_microstructure(df_ba_tk, df_bf_tk, taxonomy, as_of)
            f3 = compute_f3_foreign_flow(df_p_tk, df_bf_tk, as_of, {})
            f4 = compute_f4_ownership(df_mom_tk, df_t5_tk, sh_info, as_of)
            f5 = macro_by_date.get(as_of, {})
            f6 = {
                "wyckoff_phase_ord": 0,
                "vcp_grade_ord": 0,
                "target_rr": 2.0,
                "tp_pct": 10.0,
                "sl_pct": 5.0
            }
            f7 = compute_f7_mmd(mmd_by_tk.get(tk), as_of, max_lag_days=4)

            row_tuple = (
                tk, as_of, feature_version,
                f1.get("ret_1d"), f1.get("ret_5d"), f1.get("ret_10d"), f1.get("ret_20d"), f1.get("ret_60d"),
                f1.get("rsi14"), f1.get("mfi14"), f1.get("cmf14"), f1.get("atr14"), f1.get("atr_pct"),
                f1.get("rvol20"), f1.get("dist_ma20"), f1.get("dist_ma50"), f1.get("dist_ma200"),
                f1.get("range_52w_pct"), f1.get("vwap_dist_180"), f1.get("vol_node_hhi"),
                f2.get("net_ratio_top3"), f2.get("net_ratio_top5"), f2.get("broker_hhi"), f2.get("persistence_5d"),
                f2.get("foreign_net_pct_1d"), f2.get("foreign_net_pct_5d"), f2.get("retail_net_pct"), f2.get("institutional_net_pct"), f2.get("active_brokers_20d"),
                f3.get("foreign_zscore"), f3.get("cum_foreign_5d"), f3.get("cum_foreign_20d"), f3.get("hmm_state_acc_prob"), f3.get("hmm_state_dist_prob"), f3.get("fp_score"),
                f4.get("foreign_named_pct"), f4.get("foreign_hidden_pct"), f4.get("retail_pct"), f4.get("local_non_retail_pct"),
                f4.get("sid_change_mom"), f4.get("sid_change_pct"), f4.get("t5_net_value_20d"), f4.get("free_float_pct"), f4.get("holder_hhi"), f4.get("ownership_as_of"),
                f5.get("ihsg_ret_5d"), f5.get("ihsg_ret_20d"), f5.get("ihsg_above_ma50"), f5.get("ihsg_above_ma200"), f5.get("market_state_ord"),
                f6.get("wyckoff_phase_ord"), f6.get("vcp_grade_ord"), f6.get("target_rr"), f6.get("tp_pct"), f6.get("sl_pct"),
                f4.get("ownership_is_missing", False), f2.get("broker_flow_is_missing", False),
                f7.get("mmd_retail_net_ratio", 0.0), f7.get("mmd_pearson_20d", 0.0),
                f7.get("mmd_partisipasi_asing", 0.0), f7.get("mmd_is_missing", True)
            )
            batch_rows.append(row_tuple)

            if len(batch_rows) >= 2000:
                execute_values(cur, upsert_sql, batch_rows, page_size=2000)
                total_inserted += len(batch_rows)
                batch_rows = []
                logger.info(f"Inserted/updated {total_inserted} universe feature rows...")

    if batch_rows:
        execute_values(cur, upsert_sql, batch_rows, page_size=2000)
        total_inserted += len(batch_rows)
        logger.info(f"Inserted/updated {total_inserted} universe feature rows.")

    elapsed = time.time() - start_time
    logger.info(f"✅ Universe Feature Store (C4) built {total_inserted} records in {elapsed:.2f} seconds.")
    conn.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Build Point-in-Time ML Features")
    parser.add_argument("--mode", type=str, choices=["signals", "universe", "all"], default="signals", help="Execution mode")
    parser.add_argument("--version", type=str, default=FEATURE_VERSION, help="Feature store version")
    parser.add_argument("--top-tickers", type=int, default=200, help="Number of liquid tickers for universe")
    parser.add_argument("--days", type=int, default=250, help="Number of trading days for universe")
    args = parser.parse_args()

    if args.mode in ("signals", "all"):
        run_build_features_for_signals(feature_version=args.version)
    if args.mode in ("universe", "all"):
        run_build_features_for_universe(feature_version=args.version, top_n_tickers=args.top_tickers, days=args.days)
