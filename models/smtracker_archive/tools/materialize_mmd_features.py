#!/usr/bin/env python3
"""Materialize Avenium MMD & Foreign Flow Features (Fase T0 Blueprint).
========================================================================
Menghitung dan mematerialisasi 3 fitur mikrostruktur terkurasi:
1. mmd_retail_net_ratio: (Buy_Ritel - Sell_Ritel) / Total_Volume [-1.0, +1.0]
2. mmd_pearson_20d: Pearson correlation (Close[20], CumNetVol[20]) [-1.0, +1.0]
3. ff_partisipasi_asing: Foreign Flow participation ratio [0.0, 1.0]

Target Tabel: `terminal_engine.mmd_daily_features`

Usage:
    ./venv/bin/python tools/materialize_mmd_features.py
    ./venv/bin/python tools/materialize_mmd_features.py --days 30
    ./venv/bin/python tools/materialize_mmd_features.py --date 2026-11-06
"""

from __future__ import annotations

import argparse
import sys
import time
from datetime import date, datetime, timedelta
from pathlib import Path
from typing import Any

import numpy as np
import pandas as pd
from psycopg2.extras import execute_batch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from idx_bandarmology.storage import engine, _get_raw_conn, text

# Canonical retail broker set (Avenium + SMtracker taxonomy)
RETAIL_BROKERS = {"CC", "EP", "GR", "KK", "NI", "PD", "XC", "XL", "YP"}
WARMUP_CALENDAR_DAYS = 45


def load_raw_mmd_and_ff(
    start_date: date | None = None,
    target_date: date | None = None,
) -> pd.DataFrame:
    """Load mmd_daily_candles merged with foreign_flow_daily."""
    with engine.connect() as conn:
        clauses: list[str] = []
        params: dict[str, Any] = {}
        if start_date is not None:
            clauses.append("m.date_iso >= :start_date")
            params["start_date"] = start_date
        if target_date is not None:
            clauses.append("m.date_iso <= :target_date")
            params["target_date"] = target_date
        filter_clause = ("WHERE " + " AND ".join(clauses)) if clauses else ""

        q = text(f"""
            SELECT 
                m.ticker,
                m.date_iso,
                m.open,
                m.high,
                m.low,
                m.close,
                m.volume,
                m.net_volume,
                m.buy_brokers,
                m.sell_brokers,
                COALESCE(f.partisipasi_asing, 0.0) as partisipasi_asing
            FROM terminal_engine.mmd_daily_candles m
            LEFT JOIN terminal_engine.foreign_flow_daily f 
                ON m.ticker = f.ticker AND m.date_iso = f.date_iso
            {filter_clause}
            ORDER BY m.ticker ASC, m.date_iso ASC;
        """)
        df = pd.read_sql(q, conn, params=params)
    return df


def compute_features(df: pd.DataFrame) -> list[tuple[str, date, float, float, float, int, float]]:
    """Compute mmd_retail_net_ratio, mmd_pearson_20d, and ff_partisipasi_asing."""
    if df.empty:
        return []

    # 1. Hitung retail net volume untuk setiap baris
    def extract_retail_net(row: Any) -> float:
        vol = float(row.volume or 0)
        if vol <= 0:
            return 0.0
        buys = row.buy_brokers if isinstance(row.buy_brokers, dict) else {}
        sells = row.sell_brokers if isinstance(row.sell_brokers, dict) else {}

        buy_ritel_lots = sum(float(buys.get(b, 0.0) or 0.0) for b in RETAIL_BROKERS)
        sell_ritel_lots = sum(float(sells.get(b, 0.0) or 0.0) for b in RETAIL_BROKERS)
        retail_net_shares = (buy_ritel_lots - sell_ritel_lots) * 100.0
        ratio = retail_net_shares / vol
        return float(np.clip(ratio, -1.0, 1.0))

    df["retail_net_ratio"] = [extract_retail_net(row) for row in df.itertuples(index=False)]
    df["ff_partisipasi_asing"] = [
        float(np.clip(float(p or 0.0) / 100.0, 0.0, 1.0)) for p in df["partisipasi_asing"]
    ]

    records: list[tuple[str, date, float, float, float, int, float]] = []

    # 2. Hitung rolling 20-day Pearson correlation per ticker
    for ticker, group in df.groupby("ticker", sort=False):
        group = group.copy().sort_values("date_iso")
        close_series = group["close"].astype(float)
        net_vol_series = group["net_volume"].fillna(0).astype(float)
        cum_net_vol = net_vol_series.cumsum()

        # Rolling Pearson correlation 20-day
        rolling_corr = close_series.rolling(20, min_periods=5).corr(cum_net_vol)
        group["pearson_20d"] = rolling_corr.fillna(0.0).clip(-1.0, 1.0)

        for row in group.itertuples(index=False):
            records.append((
                str(row.ticker),
                row.date_iso,
                round(float(row.retail_net_ratio), 6),
                round(float(row.pearson_20d), 6),
                round(float(row.ff_partisipasi_asing), 6),
                int(row.volume or 0),
                round(float(row.close or 0.0), 2),
            ))

    return records


def upsert_features(records: list[tuple[str, date, float, float, float, int, float]], batch_size: int = 1000) -> int:
    """UPSERT records into terminal_engine.mmd_daily_features."""
    if not records:
        return 0

    raw_conn = _get_raw_conn()
    try:
        with raw_conn.cursor() as cur:
            stmt = """
                INSERT INTO terminal_engine.mmd_daily_features (
                    ticker, date_iso, mmd_retail_net_ratio, mmd_pearson_20d, ff_partisipasi_asing, volume, close
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s)
                ON CONFLICT (ticker, date_iso) DO UPDATE SET
                    mmd_retail_net_ratio = EXCLUDED.mmd_retail_net_ratio,
                    mmd_pearson_20d = EXCLUDED.mmd_pearson_20d,
                    ff_partisipasi_asing = EXCLUDED.ff_partisipasi_asing,
                    volume = EXCLUDED.volume,
                    close = EXCLUDED.close,
                    created_at = CURRENT_TIMESTAMP;
            """
            execute_batch(cur, stmt, records, page_size=batch_size)
        raw_conn.commit()
        return len(records)
    finally:
        raw_conn.close()


def main() -> int:
    parser = argparse.ArgumentParser(description="Materialize MMD Features")
    parser.add_argument("--days", type=int, default=None, help="Jumlah hari ke belakang")
    parser.add_argument("--date", type=str, default=None, help="Target tanggal spesifik (YYYY-MM-DD)")
    args = parser.parse_args()

    t0 = time.monotonic()
    target_date = date.fromisoformat(args.date) if args.date else None
    upsert_start_date: date | None = None
    load_start_date: date | None = None

    if target_date is not None:
        load_start_date = target_date - timedelta(days=WARMUP_CALENDAR_DAYS)
    elif args.days:
        upsert_start_date = date.today() - timedelta(days=args.days)
        load_start_date = upsert_start_date - timedelta(days=WARMUP_CALENDAR_DAYS)

    print("🚀 Memulai materialisasi fitur Avenium MMD...")
    df = load_raw_mmd_and_ff(start_date=load_start_date, target_date=target_date)
    print(f"  📥 Dimuat {len(df)} baris candle MMD dari database.")

    if df.empty:
        print("  ⚠️ Tidak ada data candle yang ditemukan.")
        return 0

    records = compute_features(df)
    print(f"  ⚙️ Fitur dihitung untuk {len(records)} observasi emiten-tanggal.")

    # Filter agar upsert hanya menargetkan tanggal yang diminta setelah rolling window dihitung penuh
    if target_date is not None:
        records = [r for r in records if r[1] == target_date]
        print(f"  🎯 Disaring ke tanggal {target_date}: {len(records)} baris.")
    elif upsert_start_date is not None:
        records = [r for r in records if r[1] >= upsert_start_date]
        print(f"  🎯 Disaring ke window >= {upsert_start_date}: {len(records)} baris.")

    n_upserted = upsert_features(records)
    elapsed = time.monotonic() - t0
    print(f"  💾 Berhasil menyimpan {n_upserted} baris ke terminal_engine.mmd_daily_features ({elapsed:.2f}s).")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
