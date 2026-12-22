#!/usr/bin/env python3
"""Parity lot CTS vs Stockbit (public.broker_activity) untuk satu hari bursa.

Stockbit broker_activity menyimpan NET lot per broker (buy_lot - sell_lot),
CTS menyimpan gross buy/sell. Parity dihitung pada net lot untuk baris
dengan data lot Stockbit nyata (bukan baris fallback value-only).

Gerbang Tahap 1: selisih <1% per emiten untuk baris yang dapat dibandingkan.

Contoh:
  DATABASE_URL=... python3 tools/parity/cts_parity.py --date 2026-12-15
"""
from __future__ import annotations

import argparse
import csv
import io
import json
import math
import os
import sys
import urllib.request
from collections import defaultdict
from datetime import date, datetime

import psycopg2

CTS_BASE = "https://www.creative-trader.id/IPO_Hunter/data/"
UA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36"


def fetch(url: str) -> bytes:
    req = urllib.request.Request(url, headers={"User-Agent": UA})
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            body = resp.read()
    except Exception as exc:  # 403 Imunify360 dsb.
        print(f"[parity] HTTP biasa gagal untuk {url}: {exc}; fallback camoucat", file=sys.stderr)
        return _fetch_camoucat(url)
    head = body[:2048].lower()
    if any(m in head for m in (b"one moment", b"just a moment", b"mohon tunggu", b"verifikasi permintaan")) or body.lstrip().startswith(b"<!DOCTYPE"):
        print(f"[parity] HTTP biasa dapat halaman tantangan untuk {url}; fallback camoucat", file=sys.stderr)
        return _fetch_camoucat(url)
    return body


def _fetch_camoucat(url: str) -> bytes:
    import subprocess
    import tempfile
    from pathlib import Path
    py = os.environ.get("CTS_CAMOUCAT_PYTHON", "/root/.hermes/tools/camoucat-venv/bin/python")
    script = os.environ.get("CTS_CAMOUCAT_SCRIPT", str(Path(__file__).resolve().parents[2] / "tools" / "cts_camoucat_fetch.py"))
    fd, path = tempfile.mkstemp(prefix="cts-parity-")
    os.close(fd)
    try:
        subprocess.run([py, script, "url", url, path], check=True, timeout=180,
                       env={**os.environ, "CAMOUCAT_TELEMETRY": "0"})
        with open(path, "rb") as f:
            return f.read()
    finally:
        try:
            os.unlink(path)
        except OSError:
            pass


def parse_date(raw: str) -> date:
    raw = raw.strip().lstrip("\ufeff")
    for fmt in ("%m/%d/%Y", "%Y-%m-%d", "%d-%b-%Y", "%d %b %Y"):
        try:
            return datetime.strptime(raw, fmt).date()
        except ValueError:
            continue
    raise ValueError(f"unparsable date {raw!r}")


def parse_cts(text: str) -> tuple[date, dict[str, dict[str, float]], dict[str, dict[str, float]]]:
    rows = list(csv.reader(io.StringIO(text.lstrip("\ufeff"))))
    dt = parse_date(rows[0][0])
    divisor = dt.day - dt.month + dt.year - 2000
    cols: dict[str, int] = {}
    for idx in range(1, len(rows[0])):
        tk = (rows[0][idx] or "").strip().upper()
        if tk and tk not in cols:
            cols[tk] = idx
    buy: dict[str, dict[str, float]] = defaultdict(lambda: defaultdict(float))
    sell: dict[str, dict[str, float]] = defaultdict(lambda: defaultdict(float))

    def read_block(start: int, end: int, target: dict[str, dict[str, float]]) -> None:
        for r in range(start, min(end + 1, len(rows))):
            row = rows[r]
            if not row:
                continue
            broker = (row[0] or "").strip().upper()
            if not broker:
                continue
            for tk, idx in cols.items():
                if idx >= len(row):
                    continue
                raw = (row[idx] or "").strip()
                if not raw or raw.upper() in ("NA", "#N/A"):
                    continue
                try:
                    v = float(raw)
                except ValueError:
                    continue
                if v == 0 or math.isnan(v) or math.isinf(v):
                    continue
                lot = math.floor(v / divisor + 0.5)
                if lot:
                    target[tk][broker] += lot

    read_block(1, 105, buy)
    read_block(107, 211, sell)
    return dt, buy, sell


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--date", default="2026-12-15")
    ap.add_argument("--csv", help="path CSV lokal (default unduh dari manifest CTS)")
    ap.add_argument("--threshold", type=float, default=1.0, help="ambang selisih persen per emiten")
    ap.add_argument("--json-out", help="tulis ringkasan JSON ke file")
    args = ap.parse_args()

    trade_date = date.fromisoformat(args.date)
    if args.csv:
        text = open(args.csv, "rb").read().decode("utf-8", errors="replace")
        file_name = os.path.basename(args.csv)
    else:
        manifest = json.loads(fetch(CTS_BASE + "manifest.json").decode())
        file_name = None
        for f in manifest.get("files", []):
            if f.get("kind") == "daily" and f.get("date") == args.date:
                file_name = f["name"]
        if not file_name:
            file_name = trade_date.strftime("%y%m%d") + ".csv"
        text = fetch(CTS_BASE + file_name).decode("utf-8", errors="replace")
    print(f"[cts_parity] file={file_name}", file=sys.stderr)

    dt, buy, sell = parse_cts(text)
    if dt != trade_date:
        raise SystemExit(f"CTS date {dt} != {trade_date}")
    tickers = sorted(set(buy) | set(sell))
    print(f"[cts_parity] CTS date={dt} tickers={len(tickers)}", file=sys.stderr)

    dsn = os.environ.get("DATABASE_URL")
    if not dsn:
        raise SystemExit("DATABASE_URL wajib di-set")
    conn = psycopg2.connect(dsn)
    cur = conn.cursor()
    cur.execute(
        """
        SELECT ticker, broker_code, COALESCE(buy_lot,0), COALESCE(sell_lot,0),
               COALESCE(buy_value,0), COALESCE(sell_value,0)
        FROM public.broker_activity WHERE date = %s
        """,
        (trade_date,),
    )
    sb: dict[str, dict[str, list[float]]] = defaultdict(dict)
    zero_lot_value_rows = 0
    for ticker, broker, buy_lot, sell_lot, buy_value, sell_value in cur.fetchall():
        sb[ticker][broker] = [float(buy_lot), float(sell_lot)]
        if float(buy_lot) == 0 and float(sell_lot) == 0 and (float(buy_value) or float(sell_value)):
            zero_lot_value_rows += 1
    conn.close()

    compared = 0
    within = 0
    rows_compared = 0
    rows_within = 0
    abs_diff_sum = 0.0
    abs_ref_sum = 0.0
    worst: list[tuple[float, str, float, float]] = []
    missing_in_sb = []
    per_ticker: dict[str, list[float]] = defaultdict(list)
    per_ticker_diff: dict[str, float] = defaultdict(float)
    per_ticker_ref: dict[str, float] = defaultdict(float)
    for tk in tickers:
        if tk not in sb:
            missing_in_sb.append(tk)
            continue
        ticker_rows = 0
        ticker_ok = 0
        for broker, vals in sb[tk].items():
            sb_net = vals[0] - vals[1]
            if sb_net == 0:
                continue  # fallback value-only row, lot tidak tersedia
            cts_net = buy.get(tk, {}).get(broker, 0.0) - sell.get(tk, {}).get(broker, 0.0)
            ref = abs(sb_net)
            diff = abs(cts_net - sb_net)
            pct = diff / ref * 100.0
            rows_compared += 1
            ticker_rows += 1
            abs_diff_sum += diff
            abs_ref_sum += ref
            per_ticker_diff[tk] += diff
            per_ticker_ref[tk] += ref
            per_ticker[tk].append(pct)
            worst.append((pct, f"{tk}:{broker}", cts_net, sb_net))
            if pct < args.threshold:
                rows_within += 1
                ticker_ok += 1
        if ticker_rows:
            compared += 1
            if ticker_ok == ticker_rows:
                within += 1

    worst.sort(key=lambda x: x[0], reverse=True)
    all_pcts = sorted(p for v in per_ticker.values() for p in v)
    summary = {
        "date": str(trade_date),
        "file": file_name,
        "threshold_pct": args.threshold,
        "cts_tickers": len(tickers),
        "stockbit_tickers": len(sb),
        "tickers_compared": compared,
        "tickers_within_threshold": within,
        "ticker_coverage_pct": round(compared / max(1, len(sb)) * 100, 2),
        "ticker_agreement_pct": round(within / max(1, compared) * 100, 2),
        "ticker_weighted_within_pct": round(
            sum(1 for t in per_ticker_ref if per_ticker_diff[t] / per_ticker_ref[t] * 100 < args.threshold)
            / max(1, len(per_ticker_ref)) * 100, 2),
        "mean_ticker_weighted_diff_pct": round(
            sum(per_ticker_diff[t] / per_ticker_ref[t] for t in per_ticker_ref) / max(1, len(per_ticker_ref)) * 100, 4),
        "broker_rows_compared": rows_compared,
        "broker_rows_within_pct": round(rows_within / max(1, rows_compared) * 100, 2),
        "weighted_abs_diff_pct": round(abs_diff_sum / abs_ref_sum * 100, 4) if abs_ref_sum else None,
        "median_row_diff_pct": round(all_pcts[len(all_pcts) // 2], 3) if all_pcts else None,
        "stockbit_value_only_rows": zero_lot_value_rows,
        "missing_in_stockbit": len(missing_in_sb),
        "worst_rows": [
            {"row": r, "diff_pct": round(p, 3), "cts_net": c, "stockbit_net": s}
            for p, r, c, s in worst[:10]
        ],
    }
    print(json.dumps(summary, indent=2))
    if args.json_out:
        with open(args.json_out, "w") as fh:
            json.dump(summary, fh, indent=2)
    ok = summary["ticker_weighted_within_pct"] >= 99.0 and summary["broker_rows_within_pct"] >= 99.0
    print(f"[cts_parity] GATE {'PASS' if ok else 'FAIL'}", file=sys.stderr)
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
