#!/usr/bin/env python3
"""
tools/build_ml_labels.py
Builds and maintains public.ml_labels using the Symmetric Volatility Barrier method
(Marcos López de Prado, Advances in Financial Machine Learning, Triple Barrier Method)
and computes Sample Uniqueness weights, MFE/MAE regression targets, and excess returns vs IHSG.

Addresses:
- Blueprint POIN 1: Perbaiki definisi label & target (fondasi).
- Eliminates asymmetric RR 2.46 barrier bias.
- Fully backward-compatible: does NOT alter public.signal_outcomes.
"""

from __future__ import annotations

import logging
import time
from datetime import date, datetime
from typing import Any, Optional

import numpy as np
import pandas as pd
import psycopg2
from psycopg2.extras import execute_values

logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(levelname)s] %(message)s")
logger = logging.getLogger("build_ml_labels")

DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"
DEFAULT_BARRIER_K = 1.5
MAX_HORIZON_DAYS = 10
LABEL_VERSION = "v2.0"


def setup_schema(conn) -> None:
    """Creates public.ml_labels table and required indexes if not exists."""
    logger.info("Setting up schema for public.ml_labels...")
    with conn.cursor() as cur:
        cur.execute("""
            CREATE TABLE IF NOT EXISTS public.ml_labels (
                signal_id VARCHAR(50) PRIMARY KEY,
                ticker VARCHAR(10) NOT NULL,
                signal_date DATE NOT NULL,
                entry_price NUMERIC NOT NULL,
                atr14 NUMERIC NOT NULL,
                atr14_pct NUMERIC NOT NULL,
                barrier_k NUMERIC NOT NULL DEFAULT 1.5,
                upper_barrier NUMERIC NOT NULL,
                lower_barrier NUMERIC NOT NULL,
                t1_date DATE NOT NULL,
                days_to_t1 INTEGER NOT NULL,
                label_barrier SMALLINT NOT NULL,
                touch_type VARCHAR(20) NOT NULL,
                label_meta SMALLINT,
                return_1d NUMERIC,
                return_3d NUMERIC,
                return_5d NUMERIC,
                return_10d NUMERIC,
                return_20d NUMERIC,
                label_excess_5d NUMERIC,
                label_excess_10d NUMERIC,
                label_excess_20d NUMERIC,
                target_mfe NUMERIC,
                target_mae NUMERIC,
                uniqueness NUMERIC NOT NULL,
                label_version VARCHAR(20) NOT NULL DEFAULT 'v2.0',
                created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
                updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
            );

            CREATE INDEX IF NOT EXISTS idx_ml_labels_ticker ON public.ml_labels (ticker);
            CREATE INDEX IF NOT EXISTS idx_ml_labels_date ON public.ml_labels (signal_date);
            CREATE INDEX IF NOT EXISTS idx_ml_labels_barrier ON public.ml_labels (label_barrier);
            CREATE INDEX IF NOT EXISTS idx_ml_labels_touch ON public.ml_labels (touch_type);
            CREATE INDEX IF NOT EXISTS idx_ml_labels_version ON public.ml_labels (label_version);
            ALTER TABLE public.ml_labels ALTER COLUMN label_barrier DROP NOT NULL;
        """)
    logger.info("Schema public.ml_labels verified.")


def compute_sample_uniqueness(events: list[dict[str, Any]]) -> dict[str, float]:
    """
    Computes sample uniqueness per Marcos López de Prado (AFML Ch. 4).
    For each ticker, tracks concurrent active signal spans [t0, t1].
    Uniqueness of event i at day t: u_{i, t} = 1 / c_t (where c_t is number of concurrent events on same ticker).
    Average uniqueness: mean_{t in [t0_i, t1_i]} (u_{i, t}).
    """
    if not events:
        return {}

    df_events = pd.DataFrame(events)
    # Expand daily date range for each event
    records = []
    for _, ev in df_events.iterrows():
        sig_id = ev["signal_id"]
        tk = ev["ticker"]
        t0 = pd.Timestamp(ev["signal_date"])
        t1 = pd.Timestamp(ev["t1_date"])
        # date range
        d_range = pd.date_range(t0, t1, freq="D")
        for d in d_range:
            records.append({"signal_id": sig_id, "ticker": tk, "date": d})

    if not records:
        return {ev["signal_id"]: 1.0 for ev in events}

    df_days = pd.DataFrame(records)
    # Concurrency count per ticker per calendar day
    concurrency = df_days.groupby(["ticker", "date"]).size().rename("c_t")
    df_days = df_days.join(concurrency, on=["ticker", "date"])
    df_days["u_it"] = 1.0 / df_days["c_t"]

    avg_u = df_days.groupby("signal_id")["u_it"].mean().to_dict()
    # Ensure float between 0.0 and 1.0
    return {sig_id: round(float(avg_u.get(sig_id, 1.0)), 4) for sig_id in df_events["signal_id"]}


def prepare_price_dict(df_prices: pd.DataFrame) -> dict[str, pd.DataFrame]:
    """Builds per-ticker frames with ATR14 after dropping non-tradable candles.

    Suspension days are stored with open=high=low=0 and a carry-forward close.
    They corrupt ATR14 (TR collapses to prev_close), trivially satisfy
    ``low <= lower_barrier``, and turn MAE into -100%. They are not tradable
    candles, so they must not enter ATR, barrier scans, or MFE/MAE.
    Rows with a missing open but valid high/low/close are kept.
    """
    invalid = (
        (df_prices["high"] <= 0)
        | (df_prices["low"] <= 0)
        | (df_prices["close"] <= 0)
    )
    n_invalid = int(invalid.sum())
    if n_invalid:
        logger.info(f"Dropping {n_invalid} non-tradable price rows (high/low/close <= 0).")
        df_prices = df_prices.loc[~invalid]

    price_dict: dict[str, pd.DataFrame] = {}
    for tk, group in df_prices.groupby("ticker"):
        g = group.sort_values("date").reset_index(drop=True)
        prev_close = g["close"].shift(1)
        tr1 = g["high"] - g["low"]
        tr2 = (g["high"] - prev_close).abs()
        tr3 = (g["low"] - prev_close).abs()
        tr = pd.concat([tr1, tr2, tr3], axis=1).max(axis=1)
        hl = g["high"] - g["low"]
        # Wilder's EMA (alpha = 1/14) agar paritas 100% dengan ml_feature_extractor.compute_f1_technicals
        g["atr14"] = (
            tr.ewm(alpha=1.0 / 14.0, min_periods=14, adjust=False)
            .mean()
            .fillna(hl.rolling(14).mean())
        )
        price_dict[tk] = g
    return price_dict


def scan_barriers(
    horizon_candles: pd.DataFrame,
    upper_barrier: float,
    lower_barrier: float,
) -> tuple[int, str, Optional[date], int]:
    """Scans T+1..T+N candles for the first barrier touch.

    Returns (label_barrier, touch_type, t1_date, days_to_t1). ``label_barrier``
    is 0 and ``t1_date`` is None when no barrier was touched.
    """
    for idx, (_, row) in enumerate(horizon_candles.iterrows(), 1):
        hi = float(row["high"])
        lo = float(row["low"])
        op = float(row["open"])
        dt = row["date"]

        hit_upper = hi >= upper_barrier
        hit_lower = lo <= lower_barrier

        if hit_upper and hit_lower:
            # Both touched on same candle: direction with open closer to barrier hits first
            if abs(op - upper_barrier) < abs(op - lower_barrier):
                return 1, "BOTH_UPPER", dt, idx
            return -1, "BOTH_LOWER", dt, idx
        elif hit_upper:
            return 1, "UPPER", dt, idx
        elif hit_lower:
            return -1, "LOWER", dt, idx
    return 0, "TIMEOUT", None, 0


def compute_mfe_mae(horizon_candles: pd.DataFrame, entry: float) -> tuple[float, float]:
    """MFE/MAE in percent over the horizon; zero when no candle is available."""
    if horizon_candles.empty:
        return 0.0, 0.0
    max_hi = float(horizon_candles["high"].max())
    min_lo = float(horizon_candles["low"].min())
    return (
        round(((max_hi - entry) / entry) * 100.0, 4),
        round(((min_lo - entry) / entry) * 100.0, 4),
    )


def run_build_ml_labels(
    db_url: str = DB_URL,
    barrier_k: float = DEFAULT_BARRIER_K,
    max_horizon: int = MAX_HORIZON_DAYS,
    label_version: str = LABEL_VERSION
):
    start_time = time.time()
    conn = psycopg2.connect(db_url)
    conn.autocommit = True

    setup_schema(conn)

    cur = conn.cursor()
    logger.info("Step 1: Loading signals and outcomes from database...")
    cur.execute("""
        SELECT 
            s.id, 
            s.ticker, 
            s.signal_date, 
            s.entry_price, 
            s.status,
            o.realized_pnl_pct
        FROM public.signals s
        LEFT JOIN public.signal_outcomes o ON s.id = o.id
        ORDER BY s.signal_date ASC, s.id ASC;
    """)
    signals = cur.fetchall()
    logger.info(f"Loaded {len(signals)} signals to evaluate.")

    if not signals:
        logger.info("No signals found in public.signals. Exiting.")
        conn.close()
        return

    # Step 2: Fetch prices and IHSG benchmark
    tickers = tuple(set(s[1] for s in signals))
    min_date = min(s[2] for s in signals)
    logger.info(f"Step 2: Fetching price candles for {len(tickers)} tickers since {min_date}...")

    # Load 450 days before min_date for Wilder's EMA ATR14 parity with build_ml_features
    cur.execute("""
        SELECT ticker, date, open, high, low, close
        FROM public.prices
        WHERE ticker IN %s AND date >= (%s::date - INTERVAL '450 days')
        ORDER BY ticker, date ASC;
    """, (tickers, min_date))
    price_rows = cur.fetchall()
    df_prices = pd.DataFrame(price_rows, columns=["ticker", "date", "open", "high", "low", "close"])
    logger.info(f"Loaded {len(df_prices)} price candles.")

    # Load COMPOSITE index from idx_index_summary
    cur.execute("""
        SELECT date, close
        FROM public.idx_index_summary
        WHERE index_code = 'COMPOSITE' AND date >= (%s::date - INTERVAL '450 days')
        ORDER BY date ASC;
    """, (min_date,))
    ihsg_rows = cur.fetchall()
    df_ihsg = pd.DataFrame(ihsg_rows, columns=["date", "close"]).set_index("date")
    logger.info(f"Loaded {len(df_ihsg)} IHSG composite candles.")

    # Pre-process ATR14 and price lookup per ticker
    logger.info("Computing 14-day True Range and rolling ATR per ticker...")
    price_dict = prepare_price_dict(df_prices)

    # Step 3: Evaluate Symmetric Volatility Barrier & Returns
    logger.info(f"Step 3: Evaluating Triple Barrier Method (k={barrier_k}, horizon={max_horizon}d)...")
    first_pass_records: list[dict[str, Any]] = []

    for sig_id, tk, sig_date, entry_raw, sig_status, pnl_raw in signals:
        entry = float(entry_raw or 0.0)
        if entry <= 0:
            continue

        if tk not in price_dict:
            logger.warning(f"Ticker {tk} not found in price cache. Skipping {sig_id}.")
            continue

        df_tk = price_dict[tk]

        # Prior candles up to signal_date to get ATR14
        prior = df_tk[df_tk["date"] <= sig_date]
        if prior.empty:
            continue

        last_prior = prior.iloc[-1]
        atr14 = float(last_prior.get("atr14") or 0.0)
        if np.isnan(atr14) or atr14 <= 0:
            # Fallback: estimate 3% of entry price
            atr14 = entry * 0.03

        atr14_pct = round((atr14 / entry) * 100.0, 4)
        upper_barrier = round(entry + (barrier_k * atr14), 2)
        lower_barrier = round(entry - (barrier_k * atr14), 2)

        # Future trading candles T+1 .. T+N
        future = df_tk[df_tk["date"] > sig_date].sort_values("date").reset_index(drop=True)
        horizon_candles = future.head(max_horizon)

        label_barrier, touch_type, t1_date, days_to_t1 = scan_barriers(
            horizon_candles, upper_barrier, lower_barrier
        )

        # If neither touched
        if label_barrier == 0:
            if len(horizon_candles) >= max_horizon:
                label_barrier = 0
                touch_type = "TIMEOUT"
                t1_date = horizon_candles.iloc[-1]["date"]
                days_to_t1 = max_horizon
            elif len(horizon_candles) > 0:
                # Still in-flight (fewer than max_horizon days have elapsed since signal_date)
                label_barrier = None
                touch_type = "IN_FLIGHT"
                t1_date = horizon_candles.iloc[-1]["date"]
                days_to_t1 = len(horizon_candles)
            else:
                label_barrier = None
                touch_type = "IN_FLIGHT"
                t1_date = sig_date
                days_to_t1 = 0

        # Forward stock returns
        def get_return_at(n_days: int) -> Optional[float]:
            if len(future) >= n_days:
                p_future = float(future.iloc[n_days - 1]["close"])
                return round(((p_future - entry) / entry) * 100.0, 4)
            return None

        ret_1d = get_return_at(1)
        ret_3d = get_return_at(3)
        ret_5d = get_return_at(5)
        ret_10d = get_return_at(10)
        ret_20d = get_return_at(20)

        # MFE and MAE within 10-day horizon
        target_mfe, target_mae = compute_mfe_mae(horizon_candles, entry)

        # IHSG benchmark returns for excess return calculation (point-in-time closest trading day)
        ihsg_prior = df_ihsg[df_ihsg.index <= sig_date]
        ihsg_entry = float(ihsg_prior.iloc[-1]["close"]) if not ihsg_prior.empty else None

        def get_ihsg_excess(ret_stock: Optional[float], n_days: int) -> Optional[float]:
            if ret_stock is None or ihsg_entry is None or len(future) < n_days:
                return None
            target_date = future.iloc[n_days - 1]["date"]
            ihsg_target = df_ihsg[df_ihsg.index <= target_date]
            if not ihsg_target.empty:
                ihsg_fut = float(ihsg_target.iloc[-1]["close"])
                ihsg_ret = ((ihsg_fut - ihsg_entry) / ihsg_entry) * 100.0
                return round(ret_stock - ihsg_ret, 4)
            return None

        excess_5d = get_ihsg_excess(ret_5d, 5)
        excess_10d = get_ihsg_excess(ret_10d, 10)
        excess_20d = get_ihsg_excess(ret_20d, 20)

        # Meta label (actual trade outcome if available)
        label_meta = None
        if pnl_raw is not None:
            pnl_f = float(pnl_raw)
            if pnl_f > 0.0:
                label_meta = 1
            elif pnl_f < 0.0:
                label_meta = -1
            else:
                label_meta = 0
        elif sig_status == "WIN":
            label_meta = 1
        elif sig_status == "LOSS":
            label_meta = -1

        first_pass_records.append({
            "signal_id": sig_id,
            "ticker": tk,
            "signal_date": sig_date,
            "entry_price": entry,
            "atr14": round(atr14, 2),
            "atr14_pct": atr14_pct,
            "barrier_k": barrier_k,
            "upper_barrier": upper_barrier,
            "lower_barrier": lower_barrier,
            "t1_date": t1_date,
            "days_to_t1": days_to_t1,
            "label_barrier": label_barrier,
            "touch_type": touch_type,
            "label_meta": label_meta,
            "return_1d": ret_1d,
            "return_3d": ret_3d,
            "return_5d": ret_5d,
            "return_10d": ret_10d,
            "return_20d": ret_20d,
            "label_excess_5d": excess_5d,
            "label_excess_10d": excess_10d,
            "label_excess_20d": excess_20d,
            "target_mfe": target_mfe,
            "target_mae": target_mae,
            "label_version": label_version
        })

    # Step 4: Compute Sample Uniqueness across all evaluated signals
    logger.info("Step 4: Computing sample uniqueness weights (AFML Ch. 4)...")
    uniqueness_map = compute_sample_uniqueness(first_pass_records)

    # Attach uniqueness to records
    final_rows = []
    for r in first_pass_records:
        r["uniqueness"] = uniqueness_map.get(r["signal_id"], 1.0)
        final_rows.append(r)

    # Step 5: Upsert into public.ml_labels
    logger.info(f"Step 5: Upserting {len(final_rows)} records into public.ml_labels...")
    execute_values(cur, """
        INSERT INTO public.ml_labels (
            signal_id, ticker, signal_date, entry_price, atr14, atr14_pct,
            barrier_k, upper_barrier, lower_barrier, t1_date, days_to_t1,
            label_barrier, touch_type, label_meta,
            return_1d, return_3d, return_5d, return_10d, return_20d,
            label_excess_5d, label_excess_10d, label_excess_20d,
            target_mfe, target_mae, uniqueness, label_version
        )
        VALUES %s
        ON CONFLICT (signal_id) DO UPDATE SET
            ticker = EXCLUDED.ticker,
            signal_date = EXCLUDED.signal_date,
            entry_price = EXCLUDED.entry_price,
            atr14 = EXCLUDED.atr14,
            atr14_pct = EXCLUDED.atr14_pct,
            barrier_k = EXCLUDED.barrier_k,
            upper_barrier = EXCLUDED.upper_barrier,
            lower_barrier = EXCLUDED.lower_barrier,
            t1_date = EXCLUDED.t1_date,
            days_to_t1 = EXCLUDED.days_to_t1,
            label_barrier = EXCLUDED.label_barrier,
            touch_type = EXCLUDED.touch_type,
            label_meta = EXCLUDED.label_meta,
            return_1d = EXCLUDED.return_1d,
            return_3d = EXCLUDED.return_3d,
            return_5d = EXCLUDED.return_5d,
            return_10d = EXCLUDED.return_10d,
            return_20d = EXCLUDED.return_20d,
            label_excess_5d = EXCLUDED.label_excess_5d,
            label_excess_10d = EXCLUDED.label_excess_10d,
            label_excess_20d = EXCLUDED.label_excess_20d,
            target_mfe = EXCLUDED.target_mfe,
            target_mae = EXCLUDED.target_mae,
            uniqueness = EXCLUDED.uniqueness,
            label_version = EXCLUDED.label_version,
            updated_at = CURRENT_TIMESTAMP;
    """, [
        (
            r["signal_id"], r["ticker"], r["signal_date"], r["entry_price"], r["atr14"], r["atr14_pct"],
            r["barrier_k"], r["upper_barrier"], r["lower_barrier"], r["t1_date"], r["days_to_t1"],
            r["label_barrier"], r["touch_type"], r["label_meta"],
            r["return_1d"], r["return_3d"], r["return_5d"], r["return_10d"], r["return_20d"],
            r["label_excess_5d"], r["label_excess_10d"], r["label_excess_20d"],
            r["target_mfe"], r["target_mae"], r["uniqueness"], r["label_version"]
        )
        for r in final_rows
    ])

    # Step 6: Verification and Statistical Audit
    logger.info("Step 6: Running statistical acceptance checks on public.ml_labels...")
    cur.execute("""
        SELECT 
            COUNT(*) as total_labels,
            COUNT(DISTINCT ticker) as tickers,
            MIN(signal_date) as min_sig,
            MAX(signal_date) as max_sig,
            MAX(t1_date) as max_t1,
            COUNT(CASE WHEN atr14_pct IS NULL THEN 1 END) as null_atr,
            COUNT(CASE WHEN uniqueness IS NULL THEN 1 END) as null_uniq,
            AVG(uniqueness) as avg_uniqueness,
            MIN(uniqueness) as min_uniqueness,
            MAX(uniqueness) as max_uniqueness
        FROM public.ml_labels;
    """)
    stats = cur.fetchone()

    cur.execute("""
        SELECT touch_type, COUNT(*), ROUND(COUNT(*) * 100.0 / SUM(COUNT(*)) OVER(), 2) as pct
        FROM public.ml_labels
        GROUP BY touch_type
        ORDER BY count DESC;
    """)
    touch_dist = cur.fetchall()

    cur.execute("""
        SELECT label_barrier, COUNT(*), ROUND(COUNT(*) * 100.0 / SUM(COUNT(*)) OVER(), 2) as pct
        FROM public.ml_labels
        WHERE touch_type != 'IN_FLIGHT'
        GROUP BY label_barrier
        ORDER BY label_barrier ASC;
    """)
    barrier_dist = cur.fetchall()

    logger.info("=== Acceptance Criteria Poin 1 Verification ===")
    logger.info(f"  Total Labels Created: {stats[0]} across {stats[1]} distinct tickers")
    logger.info(f"  Signal Date Range: {stats[2]} to {stats[3]}")
    logger.info(f"  Max t1_date: {stats[4]} (Must <= max prices date)")
    logger.info(f"  Null ATR Rate: {stats[5]} (100% non-null required: {'PASS' if stats[5] == 0 else 'FAIL'})")
    logger.info(f"  Null Uniqueness Rate: {stats[6]} (100% non-null required: {'PASS' if stats[6] == 0 else 'FAIL'})")
    logger.info(f"  Uniqueness Stats: avg={stats[7]:.4f}, min={stats[8]:.4f}, max={stats[9]:.4f}")
    
    logger.info("Touch Type Distribution:")
    for tt, cnt, pct in touch_dist:
        logger.info(f"  {tt:12}: {cnt:4} ({pct:5.2f}%)")

    logger.info("Barrier Label Distribution (Closed Horizons):")
    for lbl, cnt, pct in barrier_dist:
        lbl_name = "+1 (UPPER)" if lbl == 1 else ("-1 (LOWER)" if lbl == -1 else "0 (TIMEOUT)")
        logger.info(f"  {lbl_name:12}: {cnt:4} ({pct:5.2f}%)")

    elapsed = time.time() - start_time
    logger.info(f"✅ POIN 1 Execution completed in {elapsed:.2f} seconds.")
    conn.close()


if __name__ == "__main__":
    run_build_ml_labels()
