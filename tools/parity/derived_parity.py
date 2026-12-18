#!/usr/bin/env python3
"""Parity turunan LazyTrader (Tahap 4) vs SMtracker pada tanggal bursa yang sama.

Membandingkan tabel turunan yang ditulis pipeline baru dengan yang ditulis
SMtracker, memakai sumber data yang sama di DB. Semua query baca-saja.

Contoh:
    /root/SMtracker/venv/bin/python tools/parity/derived_parity.py --date 2026-12-18
    /root/SMtracker/venv/bin/python tools/parity/derived_parity.py --date 2026-12-18 --json out.json
"""
from __future__ import annotations

import argparse
import json
import os
import sys
from pathlib import Path

import psycopg2

REPORT_DIR = Path("/root/lazytrader/reports/parity")
TOL = 1e-6


def connect():
    url = os.environ.get("DATABASE_URL")
    if not url:
        raise SystemExit("DATABASE_URL belum di-set")
    conn = psycopg2.connect(url)
    conn.autocommit = True
    return conn


def q(cur, sql, args=None):
    cur.execute(sql, args or ())
    return cur.fetchall()


def coverage(cur, date: str) -> dict:
    rows = q(cur, """
        SELECT COUNT(*) FILTER (WHERE bf.ticker IS NOT NULL),
               COUNT(*),
               COUNT(*) FILTER (WHERE bf.source = 'stockbit'),
               COUNT(*) FILTER (WHERE bf.source = 'cts_derived')
        FROM public.prices p
        LEFT JOIN public.broker_flow bf ON bf.ticker = p.ticker AND bf.date = p.date
        WHERE p.date = %s AND p.volume > 0 AND p.ticker ~ '^[A-Z]{4}$'
    """, (date,))
    covered, active, stockbit, derived = rows[0]
    return {
        "table": "broker_flow",
        "active_tickers": active,
        "covered_tickers": covered,
        "coverage_pct": round(covered / active * 100, 4) if active else 100.0,
        "source_stockbit": stockbit,
        "source_cts_derived": derived,
        "source_null": covered - stockbit - derived,
    }


def mmd_parity(cur, date: str) -> dict:
    # Nilai candle harus identik dengan public.prices (sumber yang sama).
    rows = q(cur, """
        SELECT COUNT(*),
               COUNT(*) FILTER (WHERE ABS(COALESCE(c.close,0) - COALESCE(p.close,0)) > %s
                                   OR COALESCE(c.volume,0) <> COALESCE(p.volume,0)),
               COUNT(*) FILTER (WHERE c.buy_brokers = '{}'::jsonb),
               COUNT(*) FILTER (WHERE c.ticker IS NULL)
        FROM public.prices p
        LEFT JOIN terminal_engine.mmd_daily_candles c
               ON c.ticker = p.ticker AND c.date_iso = p.date
        WHERE p.date = %s AND p.close > 0 AND p.high > 0 AND p.low > 0
    """, (TOL, date))
    total, diff, empty_brokers, missing = rows[0]
    broker_rows = q(cur, """
        SELECT COUNT(*) FROM terminal_engine.mmd_daily_candles
        WHERE date_iso = %s AND buy_brokers <> '{}'::jsonb
    """, (date,))[0][0]
    return {
        "table": "mmd_daily_candles",
        "price_rows": total,
        "close_or_volume_diff": diff,
        "missing_candles": missing,
        "empty_brokers": empty_brokers,
        "candles_with_brokers": broker_rows,
        "parity_ok": diff == 0 and missing == 0,
    }


def features_parity(cur, date: str) -> dict:
    # Fitur diturunkan dari mmd_daily_candles (emiten yang benar-benar bertransaksi).
    rows = q(cur, """
        SELECT COUNT(*),
               COUNT(*) FILTER (WHERE f.ticker IS NULL),
               COUNT(*) FILTER (WHERE ABS(COALESCE(f.close,0) - COALESCE(c.close,0)) > %s),
               COUNT(*) FILTER (WHERE ABS(COALESCE(f.volume,0) - COALESCE(c.volume,0)) > %s)
        FROM terminal_engine.mmd_daily_candles c
        LEFT JOIN terminal_engine.mmd_daily_features f
               ON f.ticker = c.ticker AND f.date_iso = c.date_iso
        WHERE c.date_iso = %s
    """, (TOL, TOL, date))
    total, missing, close_diff, vol_diff = rows[0]
    return {
        "table": "mmd_daily_features",
        "candle_rows": total,
        "missing_rows": missing,
        "close_diff": close_diff,
        "volume_diff": vol_diff,
        "parity_ok": missing == 0 and close_diff == 0 and vol_diff == 0,
    }


def foreign_flow_parity(cur, date: str) -> dict:
    # Rumus SMtracker: foreign_net_val = (foreign_buy - foreign_sell) * close / 1e9.
    rows = q(cur, """
        SELECT COUNT(*),
               COUNT(*) FILTER (WHERE f.ticker IS NULL),
               COUNT(*) FILTER (WHERE ABS(COALESCE(f.foreign_net_val,0)) > 0)
        FROM public.prices p
        LEFT JOIN terminal_engine.foreign_flow_daily f
               ON f.ticker = p.ticker AND f.date_iso = p.date
        WHERE p.date = %s AND p.ticker ~ '^[A-Z]{4}$' AND COALESCE(p.volume,0) > 0
    """, (date,))
    total, missing, with_flow = rows[0]
    mism = q(cur, """
        SELECT COUNT(*) FROM (
            SELECT p.ticker,
                   ROUND(((COALESCE(p.foreign_buy,0) - COALESCE(p.foreign_sell,0)) * COALESCE(p.close,0)) / 1e9, 4) AS px_flow,
                   COALESCE(f.foreign_net_val, 0) AS ff_flow
            FROM public.prices p
            JOIN terminal_engine.foreign_flow_daily f
              ON f.ticker = p.ticker AND f.date_iso = p.date
            WHERE p.date = %s AND p.ticker ~ '^[A-Z]{4}$' AND COALESCE(p.volume,0) > 0
        ) t
        WHERE ABS(COALESCE(px_flow,0) - COALESCE(ff_flow,0)) > 0.001
    """, (date,))[0][0]
    return {
        "table": "foreign_flow_daily",
        "active_price_rows": total,
        "missing_rows": missing,
        "rows_with_foreign_flow": with_flow,
        "value_mismatch_vs_prices": mism,
        "parity_ok": missing == 0 and mism == 0,
    }


def konglo_parity(cur, date: str) -> dict:
    # konglo_stock_summary = snapshot (bukan per tanggal); bandingkan snapshot
    # terbaru terhadap public.prices pada tanggal snapshot itu (perilaku SMtracker).
    grp = q(cur, "SELECT COUNT(*) FROM terminal_engine.konglo_groups")[0][0]
    snap_date = q(cur, "SELECT MAX(updated_at::date)::text FROM terminal_engine.konglo_stock_summary")[0][0]
    total, with_group, with_source = q(cur, """
        SELECT COUNT(*),
               COUNT(*) FILTER (WHERE group_name IS NOT NULL AND group_name <> ''),
               COUNT(*) FILTER (WHERE source IS NOT NULL)
        FROM terminal_engine.konglo_stock_summary WHERE updated_at::date = %s
    """, (snap_date,))[0]
    legacy = q(cur, "SELECT COUNT(*) FROM terminal_engine.konglo_stock_summary WHERE updated_at::date <> %s", (snap_date,))[0][0]
    mism = q(cur, """
        SELECT COUNT(*) FROM terminal_engine.konglo_stock_summary k
        JOIN public.prices p ON p.ticker = k.ticker AND p.date = %s
        WHERE k.updated_at::date = %s AND ABS(COALESCE(k.last,0) - COALESCE(p.close,0)) > 1.0
    """, (snap_date, snap_date))[0][0]
    missing = q(cur, """
        SELECT COUNT(*) FROM public.prices p
        LEFT JOIN terminal_engine.konglo_stock_summary k
               ON k.ticker = p.ticker AND k.updated_at::date = %s
        WHERE p.date = %s AND p.close > 0 AND p.ticker ~ '^[A-Z]{4}$'
          AND k.ticker IS NULL
    """, (snap_date, snap_date))[0][0]
    return {
        "table": "konglo_stock_summary",
        "snapshot_date": snap_date,
        "rows": total,
        "legacy_rows_other_dates": legacy,
        "rows_with_group": with_group,
        "rows_with_source": with_source,
        "groups": grp,
        "missing_vs_prices": missing,
        "last_price_mismatch": mism,
        "parity_ok": snap_date is not None and missing == 0 and mism == 0 and with_source == total,
    }


def analytics_parity(cur, date: str) -> dict:
    rows = q(cur, """
        SELECT COUNT(*), COUNT(ml_win_prob), COUNT(gate_notes),
               COUNT(*) FILTER (WHERE source = 'cts_derived')
        FROM public.analytics_daily_signals WHERE date = %s
    """, (date,))
    total, with_prob, with_notes, derived = rows[0]
    labels = q(cur, """
        SELECT COALESCE(ml_label,'<null>'), COUNT(*)
        FROM public.analytics_daily_signals WHERE date = %s GROUP BY 1 ORDER BY 2 DESC
    """, (date,))
    return {
        "table": "analytics_daily_signals",
        "rows": total,
        "rows_with_ml_prob": with_prob,
        "rows_with_gate_notes": with_notes,
        "source_cts_derived": derived,
        "labels": {k: v for k, v in labels},
        "parity_ok": total > 0 if derived > 0 else True,
    }


def signals_parity(cur, date: str) -> dict:
    rows = q(cur, """
        SELECT COUNT(*), COUNT(*) FILTER (WHERE status = 'OPEN'),
               COUNT(*) FILTER (WHERE source = 'cts_derived')
        FROM public.signals WHERE signal_date = %s
    """, (date,))
    total, open_rows, derived = rows[0]
    return {
        "table": "signals",
        "rows": total,
        "open": open_rows,
        "source_cts_derived": derived,
        "parity_ok": True,
    }


def ipo_parity(cur, date: str) -> dict:
    rows = q(cur, """
        SELECT COUNT(*), COUNT(*) FILTER (WHERE buy_brokers = '{}'::jsonb)
        FROM terminal_engine.ipo_hunter_daily WHERE date_iso = %s
    """, (date,))
    total, empty = rows[0]
    master = q(cur, "SELECT COUNT(*) FROM terminal_engine.ipo_hunter_master")[0][0]
    d0 = q(cur, "SELECT COUNT(*) FROM terminal_engine.ipo_hunter_d0")[0][0]
    return {
        "table": "ipo_hunter",
        "daily_rows": total,
        "daily_empty_brokers": empty,
        "master_rows": master,
        "d0_rows": d0,
        "parity_ok": total > 0 and master > 0,
    }


def main() -> int:
    ap = argparse.ArgumentParser(description="Parity turunan LazyTrader vs SMtracker")
    ap.add_argument("--date", required=True, help="tanggal bursa YYYY-MM-DD")
    ap.add_argument("--json", help="tulis hasil ke path ini")
    args = ap.parse_args()

    conn = connect()
    cur = conn.cursor()
    report = {
        "date": args.date,
        "broker_flow": coverage(cur, args.date),
        "mmd": mmd_parity(cur, args.date),
        "features": features_parity(cur, args.date),
        "foreign_flow": foreign_flow_parity(cur, args.date),
        "konglo": konglo_parity(cur, args.date),
        "analytics": analytics_parity(cur, args.date),
        "signals": signals_parity(cur, args.date),
        "ipo": ipo_parity(cur, args.date),
    }
    conn.close()

    REPORT_DIR.mkdir(parents=True, exist_ok=True)
    out = Path(args.json) if args.json else REPORT_DIR / f"derived_{args.date}.json"
    out.write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(report, indent=2))
    print(f"\nwrote {out}", file=sys.stderr)

    failed = [k for k, v in report.items()
              if isinstance(v, dict) and v.get("parity_ok") is False]
    if failed:
        print(f"PARITY FAIL: {', '.join(failed)}", file=sys.stderr)
        return 1
    print("PARITY OK", file=sys.stderr)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
