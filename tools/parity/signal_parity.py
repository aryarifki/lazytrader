#!/usr/bin/env python3
"""Parity label sinyal: turunan CTS (definisi docs/SIGNAL_DEFINITIONS.md) vs Stockbit.

Menulis hasil turunan HANYA ke ingestion_shadow.broker_flow (source='cts_derived'),
bukan ke produksi. Membandingkan bandar_signal, bandar_signal_score, foreign_signal,
conclusion_broker (token readable), dan conclusion_flow (token word) dengan label
Stockbit di public.broker_flow pada hari yang sama.

Catatan jujur:
- avg5 asli (agregasi 5 hari server Stockbit) tidak bisa direproduksi; fallback
  _synthesize_md_from_distribution menyamakan avg5 = top5 — itu yang dipakai.
- Nilai rupiah CTS = lot × 100 × tavg harga IDX (taksiran, bukan nilai persis).
- conclusion_broker / conclusion_flow dibandingkan sebagai TOKEN, bukan byte-identik.

Contoh:
  DATABASE_URL=... python3 tools/parity/signal_parity.py --date 2026-10-05 \
    --csv /var/tmp/cts_cache/261005.csv
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys
from datetime import date
from pathlib import Path

import psycopg2

sys.path.insert(0, str(Path(__file__).resolve().parent))
from cts_parity import CTS_BASE, fetch, parse_cts  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "reports" / "parity"

ACC = {
    "Big Acc": ("STRONG_ACCUMULATION", 2, "strong accumulation"),
    "Small Acc": ("ACCUMULATION", 1, "accumulation"),
    "Neutral": ("NEUTRAL", 0, "neutral"),
    "Small Dist": ("DISTRIBUTION", -1, "distribution"),
    "Big Dist": ("STRONG_DISTRIBUTION", -2, "strong distribution"),
}


def lbl(p: float) -> str:
    if p >= 20:
        return "Big Acc"
    if p >= 5:
        return "Small Acc"
    if p <= -20:
        return "Big Dist"
    if p <= -5:
        return "Small Dist"
    return "Neutral"


def foreign_signal(net: float | None, total: float | None) -> tuple[str, str]:
    if net is None or not total:
        return "NEUTRAL", "unavailable"
    pct = net / total * 100.0
    if net > 0:
        return ("ACCUMULATION" if pct >= 5 else "NET_BUY"), "net buying (foreign accumulation)"
    if net < 0:
        return ("DISTRIBUTION" if pct <= -5 else "NET_SELL"), "net selling (foreign distribution)"
    return "NEUTRAL", "balanced"


def rp(v: float | None) -> str:
    if v is None:
        return "-"
    a = abs(v)
    sign = "-" if v < 0 else ""
    if a >= 1e12:
        return f"{sign}Rp {a/1e12:.2f} T"
    if a >= 1e9:
        return f"{sign}Rp {a/1e9:.2f} M"
    if a >= 1e6:
        return f"{sign}Rp {a/1e6:.2f} Jt"
    return f"{sign}Rp {a:.0f}"


def active_label_row(total_value, net_flow, domestic_flow) -> bool:
    """Stockbit row carries a REAL label only when upstream returned data.

    A zero-fill row (total_value=0 AND net flows=0) is the API-unavailable
    sentinel: every label collapses to NEUTRAL. Counting it as a label makes
    parity structurally impossible. Such rows are excluded from the denominator.
    """
    return bool((total_value or 0) > 0 or (net_flow or 0) != 0 or (domestic_flow or 0) != 0)


def load_cts(trade_date: date, csv_path: str | None):
    if csv_path:
        text = open(csv_path, "rb").read().decode("utf-8", errors="replace")
        file_name = os.path.basename(csv_path)
    else:
        manifest = json.loads(fetch(CTS_BASE + "manifest.json").decode())
        file_name = next(
            (f["name"] for f in manifest.get("files", [])
             if f.get("kind") == "daily" and f.get("date") == str(trade_date)), None)
        if not file_name:
            raise SystemExit(f"no CTS daily file for {trade_date}")
        text = fetch(CTS_BASE + file_name).decode("utf-8", errors="replace")
    dt, buy, sell = parse_cts(text)
    if dt != trade_date:
        raise SystemExit(f"CTS date {dt} != {trade_date}")
    return file_name, buy, sell


def derive(conn, trade_date: date, buy, sell) -> dict[str, dict]:
    cur = conn.cursor()
    cur.execute(
        "SELECT ticker, close, volume, value FROM public.prices WHERE date=%s", (trade_date,)
    )
    price = {}
    for tk, close, vol, val in cur.fetchall():
        if val and vol and float(vol) > 0:
            price[tk] = float(val) / float(vol)
        elif close:
            price[tk] = float(close)
    cur.execute("SELECT code, is_foreign FROM public.broker_taxonomy")
    foreign = {code: bool(f) for code, f in cur.fetchall()}

    out = {}
    for tk in sorted(set(buy) | set(sell)):
        px = price.get(tk, 0.0)
        buy_amt = {b: lot * 100.0 * px for b, lot in buy.get(tk, {}).items()}
        sell_amt = {b: lot * 100.0 * px for b, lot in sell.get(tk, {}).items()}
        buyers = sorted(buy_amt.items(), key=lambda kv: kv[1], reverse=True)
        sellers = sorted(sell_amt.items(), key=lambda kv: kv[1], reverse=True)
        total_val = sum(v for _, v in buyers)
        top5_diff = sum(v for _, v in buyers[:5]) - sum(v for _, v in sellers[:5])
        top5_pct = (top5_diff / total_val * 100.0) if total_val > 0 else 0.0
        raw = lbl(top5_pct)
        sig, score, readable = ACC[raw]
        # avg5 disamakan ke top5 (fallback _synthesize_md_from_distribution)
        net_foreign = 0.0
        for b, v in buy_amt.items():
            if foreign.get(b):
                net_foreign += v
        for b, v in sell_amt.items():
            if foreign.get(b):
                net_foreign -= v
        fsig, fword = foreign_signal(net_foreign, total_val)
        nb = sum(1 for v in buy_amt.values() if v > 0)
        ns = sum(1 for v in sell_amt.values() if v > 0)
        conclusion = (
            f"Large players (top 5 brokers) are flagged as {readable} "
            f"({rp(top5_diff)}, {top5_pct:.1f}% of traded value). "
            f"Foreign flow is {'net buying' if net_foreign>0 else 'net selling' if net_foreign<0 else 'balanced'} "
            f"{rp(abs(net_foreign))} today; local flow is {rp(total_val-net_foreign)}. "
            f"{nb} buying brokers versus {ns} selling brokers."
        )
        fnet_pct = (net_foreign / total_val * 100.0) if total_val else None
        conclusion_flow = (
            f"Foreign flow is {fword} {rp(abs(net_foreign))}"
            + (f" ({fnet_pct:+.1f}% of traded value {rp(total_val)})" if fnet_pct is not None else "")
            + f"; domestic net flow is {rp(total_val-net_foreign)}."
        )
        out[tk] = {
            "bandar_signal": sig, "bandar_signal_score": score,
            "foreign_signal": fsig, "conclusion_broker": conclusion,
            "conclusion_flow": conclusion_flow,
            "readable": readable, "foreign_word": fword,
            "top5_pct": round(top5_pct, 4), "net_foreign": net_foreign,
            "total_val": total_val,
        }
    return out


def token_readable(text: str | None) -> str | None:
    if not text:
        return None
    m = re.search(r"flagged as ([a-z ]+) \(", text)
    return m.group(1) if m else None


def token_foreign_word(text: str | None) -> str | None:
    if not text:
        return None
    m = re.search(r"Foreign flow is (.+?) Rp", text)
    if m:
        return m.group(1).strip()
    return None


def compare(conn, trade_date: date, derived: dict[str, dict]) -> dict:
    cur = conn.cursor()
    cur.execute(
        """SELECT ticker, bandar_signal, bandar_signal_score, foreign_signal,
                  conclusion_broker, conclusion_flow, total_value,
                  foreign_net_flow, domestic_net_flow
           FROM public.broker_flow WHERE date=%s""", (trade_date,)
    )
    stock = {r[0]: r for r in cur.fetchall()}
    fields = ["bandar_signal", "bandar_signal_score", "foreign_signal",
              "conclusion_broker", "conclusion_flow"]
    res = {f: {"compared": 0, "agree": 0} for f in fields}
    examples = []
    excluded_zero_fill = 0
    real_label_rows = 0
    for tk, d in derived.items():
        if tk not in stock:
            continue
        s = stock[tk]
        if not active_label_row(s[6], s[7], s[8]):
            excluded_zero_fill += 1
            continue
        real_label_rows += 1
        for i, f in enumerate(fields):
            a, b = d[f], s[i + 1]  # row = (ticker, bandar_signal, ..., total_value, fnf, dnf)
            if f == "conclusion_broker":
                a, b = token_readable(d[f]), token_readable(s[i + 1])
            elif f == "conclusion_flow":
                a, b = token_foreign_word(d[f]), token_foreign_word(s[i + 1])
            if a is None and b is None:
                continue
            if a is None or b is None:
                res[f]["compared"] += 1
                continue
            res[f]["compared"] += 1
            if a == b:
                res[f]["agree"] += 1
            elif len(examples) < 12:
                examples.append({"ticker": tk, "field": f, "cts": a, "stockbit": b})
    for f in fields:
        r = res[f]
        r["agreement_pct"] = (round(r["agree"] / r["compared"] * 100, 2)
                              if r["compared"] else None)
        if r["compared"] == 0:
            r["status"] = "no_active_label"
    # conclusion_flow and foreign_signal are dead in production (see SIGNAL_AUDIT.md):
    # mark them explicitly instead of reporting a meaningless 0%.
    cur.execute("""SELECT
        count(*) FILTER (WHERE conclusion_flow IS NOT NULL),
        count(*) FILTER (WHERE foreign_signal IS NOT NULL AND foreign_signal<>'NEUTRAL' AND total_value>0)
        FROM public.broker_flow WHERE date=%s""", (trade_date,))
    cf_nonnull, fs_real = cur.fetchone()
    if cf_nonnull == 0:
        res["conclusion_flow"]["status"] = "dead_column_never_populated"
        res["conclusion_flow"]["production_nonnull_rows"] = 0
    if fs_real == 0:
        res["foreign_signal"]["status"] = "dead_column_never_populated"
        res["foreign_signal"]["production_nonnull_rows"] = 0
    return {" per_signal": res, "examples": examples, "stockbit_tickers": len(stock),
            "derived_tickers": len(derived), "real_label_rows": real_label_rows,
            "excluded_zero_fill_rows": excluded_zero_fill}


def write_shadow(conn, trade_date: date, derived: dict[str, dict]) -> int:
    if not derived:
        return 0
    cur = conn.cursor()
    rows = [
        (trade_date, tk, d["bandar_signal"], d["bandar_signal_score"], d["foreign_signal"],
         d["conclusion_broker"], d["conclusion_flow"], "cts_derived")
        for tk, d in derived.items()
    ]
    from psycopg2.extras import execute_values
    execute_values(cur, """
        INSERT INTO ingestion_shadow.broker_flow
            (date, ticker, bandar_signal, bandar_signal_score, foreign_signal,
             conclusion_broker, conclusion_flow, source)
        VALUES %s
        ON CONFLICT (date, ticker) DO UPDATE SET
            bandar_signal=EXCLUDED.bandar_signal,
            bandar_signal_score=EXCLUDED.bandar_signal_score,
            foreign_signal=EXCLUDED.foreign_signal,
            conclusion_broker=EXCLUDED.conclusion_broker,
            conclusion_flow=EXCLUDED.conclusion_flow,
            source='cts_derived', shadow_written_at=NOW();
    """, rows)
    conn.commit()
    return len(rows)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--date", required=True)
    ap.add_argument("--csv")
    ap.add_argument("--threshold", type=float, default=90.0)
    ap.add_argument("--out-dir", default=str(OUT))
    args = ap.parse_args()
    trade_date = date.fromisoformat(args.date)
    dsn = os.environ.get("DATABASE_URL")
    if not dsn:
        raise SystemExit("DATABASE_URL wajib di-set")
    conn = psycopg2.connect(dsn)
    file_name, buy, sell = load_cts(trade_date, args.csv)
    derived = derive(conn, trade_date, buy, sell)
    written = write_shadow(conn, trade_date, derived)
    cmp = compare(conn, trade_date, derived)
    conn.close()

    per = cmp.pop(" per_signal")
    cmp["per_signal"] = per
    result = {
        "date": str(trade_date), "file": file_name,
        "shadow_rows_written": written,
        "decision_threshold_pct": args.threshold,
        "note": ("Baris zero-fill Stockbit (total_value=0 dan net flow=0) adalah sentinel "
                 "'API unavailable' — semua label collapse ke NEUTRAL — dan DIKELUARKAN dari "
                 "penyebut parity, bukan dihitung sebagai ketidaksepahaman. foreign_signal & "
                 "conclusion_flow ditandai dead_column: 0 label nyata di seluruh produksi "
                 "(lihat docs/SIGNAL_AUDIT.md). conclusion_* dibandingkan sbg token. "
                 "avg5 server-side tidak direproduksi — fallback avg5=top5 dipakai."),
        **cmp,
    }
    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    path = out_dir / f"signal_{trade_date.strftime('%Y%m%d')}.json"
    path.write_text(json.dumps(result, indent=2))
    print(json.dumps(result, indent=2))
    keys = ["bandar_signal", "bandar_signal_score", "foreign_signal",
            "conclusion_broker", "conclusion_flow"]
    measurable = [k for k in keys if per[k].get("agreement_pct") is not None]
    passing = [k for k in measurable if per[k]["agreement_pct"] >= args.threshold]
    dead = [k for k in keys if per[k].get("status", "").startswith("dead_column")]
    print(f"[signal_parity] {len(passing)}/{len(measurable)} sinyal terukur >= {args.threshold}% "
          f"({', '.join(passing) or 'none'}); "
          f"dead_column={','.join(dead) or 'none'}; "
          f"zero_fill_dikeluarkan={cmp['excluded_zero_fill_rows']}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
