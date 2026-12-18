#!/usr/bin/env python3
"""Laporan parity harian dual-run CTS vs Stockbit + coverage emiten.

Menulis satu JSON per tanggal ke reports/parity/. Tidak menulis ke DB.
Parity dihitung atas NET lot per (ticker, broker): public.broker_activity
menyimpan net lot, CTS menyimpan gross buy/sell then net = buy - sell.

Contoh:
  DATABASE_URL=... python3 tools/parity/daily_report.py --date 2026-12-17
  python3 tools/parity/daily_report.py --dates 2026-12-12,2026-12-14,2026-12-15,2026-12-16,2026-12-17,2026-12-18
"""
from __future__ import annotations

import argparse
import json
import os
import sys
from collections import defaultdict
from datetime import date
from pathlib import Path

import psycopg2

sys.path.insert(0, str(Path(__file__).resolve().parent))
from cts_parity import CTS_BASE, fetch, parse_cts  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "reports" / "parity"


def load_cts(trade_date: date, csv_path: str | None = None):
    if csv_path:
        text = open(csv_path, "rb").read().decode("utf-8", errors="replace")
        file_name = os.path.basename(csv_path)
    else:
        manifest = json.loads(fetch(CTS_BASE + "manifest.json").decode())
        file_name = None
        for f in manifest.get("files", []):
            if f.get("kind") == "daily" and f.get("date") == str(trade_date):
                file_name = f["name"]
                break
        if not file_name:
            file_name = trade_date.strftime("%y%m%d") + ".csv"
        text = fetch(CTS_BASE + file_name).decode("utf-8", errors="replace")
    dt, buy, sell = parse_cts(text)
    if dt != trade_date:
        raise SystemExit(f"CTS date {dt} != {trade_date}")
    return file_name, buy, sell


def report_one(conn, trade_date: date, csv_path: str | None, threshold: float) -> dict:
    file_name, buy, sell = load_cts(trade_date, csv_path)
    cts_tickers = set(buy) | set(sell)
    cur = conn.cursor()

    cur.execute("SELECT count(DISTINCT ticker) FROM public.prices WHERE date=%s", (trade_date,))
    price_tickers = cur.fetchone()[0] or 0
    cur.execute("SELECT count(DISTINCT ticker) FROM public.tickers WHERE is_active")
    active_tickers = cur.fetchone()[0] or 0
    # "Emiten aktif" = emiten yang benar-benar bertransaksi hari itu
    # (volume>0 AND value>0 di prices), bukan seluruh ticker aktif di master.
    cur.execute(
        "SELECT count(DISTINCT ticker) FROM public.prices "
        "WHERE date=%s AND volume>0 AND value>0", (trade_date,),
    )
    traded_tickers = cur.fetchone()[0] or 0
    cur.execute(
        "SELECT count(DISTINCT p.ticker) FROM public.prices p "
        "JOIN (SELECT DISTINCT unnest(%s::varchar[]) AS ticker) c ON c.ticker=p.ticker "
        "WHERE p.date=%s AND p.volume>0 AND p.value>0",
        (list(cts_tickers), trade_date),
    )
    cts_in_traded = cur.fetchone()[0] or 0

    cur.execute(
        """SELECT ticker, broker_code, COALESCE(buy_lot,0), COALESCE(sell_lot,0), source
           FROM public.broker_activity WHERE date=%s""",
        (trade_date,),
    )
    sb: dict[str, dict[str, tuple[float, float, str | None]]] = defaultdict(dict)
    for tk, broker, bl, sl, src in cur.fetchall():
        sb[tk][broker] = (float(bl), float(sl), src)

    rows = 0
    within = 0
    per_ticker_diff: dict[str, float] = defaultdict(float)
    per_ticker_ref: dict[str, float] = defaultdict(float)
    per_ticker_rows: dict[str, int] = defaultdict(int)
    per_ticker_ok: dict[str, int] = defaultdict(int)
    abs_diff = 0.0
    abs_ref = 0.0
    worst = []
    for tk in sorted(cts_tickers & set(sb)):
        for broker, (sb_bl, sb_sl, _src) in sb[tk].items():
            sb_net = sb_bl - sb_sl
            if sb_net == 0:
                continue  # fallback value-only
            cts_net = buy.get(tk, {}).get(broker, 0.0) - sell.get(tk, {}).get(broker, 0.0)
            ref = abs(sb_net)
            diff = abs(cts_net - sb_net)
            pct = diff / ref * 100.0
            rows += 1
            per_ticker_rows[tk] += 1
            abs_diff += diff
            abs_ref += ref
            per_ticker_diff[tk] += diff
            per_ticker_ref[tk] += ref
            worst.append((pct, f"{tk}:{broker}", cts_net, sb_net))
            if pct < threshold:
                within += 1
                per_ticker_ok[tk] += 1
    worst.sort(reverse=True)
    good_tickers = sum(
        1 for tk in per_ticker_ref
        if per_ticker_ok[tk] == per_ticker_rows[tk] and per_ticker_rows[tk] > 0
    )
    weighted_good = sum(
        1 for tk in per_ticker_ref
        if per_ticker_diff[tk] / per_ticker_ref[tk] * 100 < threshold
    )

    return {
        "date": str(trade_date),
        "file": file_name,
        "threshold_pct": threshold,
        "cts_tickers": len(cts_tickers),
        "prices_tickers": price_tickers,
        "active_tickers": active_tickers,
        "traded_tickers": traded_tickers,
        "cts_in_traded": cts_in_traded,
        "coverage_active_pct": round(cts_in_traded / max(1, traded_tickers) * 100, 2),
        "coverage_prices_pct": round(cts_in_traded / max(1, price_tickers) * 100, 2),
        "broker_rows_compared": rows,
        "broker_rows_within_pct": round(within / max(1, rows) * 100, 2),
        "tickers_compared": len(per_ticker_ref),
        "tickers_within_pct": round(good_tickers / max(1, len(per_ticker_ref)) * 100, 2),
        "ticker_weighted_within_pct": round(weighted_good / max(1, len(per_ticker_ref)) * 100, 2),
        "weighted_abs_diff_pct": round(abs_diff / abs_ref * 100, 4) if abs_ref else None,
        "worst_rows": [
            {"row": r, "diff_pct": round(p, 3), "cts_net": c, "stockbit_net": s}
            for p, r, c, s in worst[:10]
        ],
        "gate_coverage": traded_tickers > 0 and cts_in_traded / traded_tickers >= 0.99,
        # Gerbang eksplisit Adryan: >=99% BARIS punya selisih <1%.
        # ticker_weighted_within_pct adalah metrik informasi tambahan, bukan gerbang.
        "gate_lot_parity": rows > 0 and within / rows >= 0.99,
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--date", help="single trade date YYYY-MM-DD")
    ap.add_argument("--dates", help="comma-separated trade dates")
    ap.add_argument("--csv", help="local CTS csv (single date only)")
    ap.add_argument("--threshold", type=float, default=1.0)
    ap.add_argument("--out-dir", default=str(OUT))
    args = ap.parse_args()
    dates = []
    if args.dates:
        dates = [date.fromisoformat(x) for x in args.dates.split(",") if x]
    elif args.date:
        dates = [date.fromisoformat(args.date)]
    else:
        raise SystemExit("--date or --dates required")

    dsn = os.environ.get("DATABASE_URL")
    if not dsn:
        raise SystemExit("DATABASE_URL wajib di-set")
    conn = psycopg2.connect(dsn)
    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    results = []
    for dt in dates:
        r = report_one(conn, dt, args.csv if len(dates) == 1 else None, args.threshold)
        path = out_dir / f"daily_{dt.strftime('%Y%m%d')}.json"
        path.write_text(json.dumps(r, indent=2))
        results.append(r)
        print(json.dumps(r))
    conn.close()

    if len(results) > 1:
        gate = all(r["gate_coverage"] and r["gate_lot_parity"] for r in results)
        summary = {
            "days": len(results),
            "coverage_min_pct": min(r["coverage_active_pct"] for r in results),
            "lot_parity_min_pct": min(r["broker_rows_within_pct"] for r in results),
            "gate_all_days": gate,
            "dates": [r["date"] for r in results],
        }
        (out_dir / "summary.json").write_text(json.dumps(summary, indent=2))
        print(json.dumps(summary))
        return 0 if gate else 1
    r = results[0]
    return 0 if r["gate_coverage"] and r["gate_lot_parity"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
