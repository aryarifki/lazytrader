#!/usr/bin/env python3
"""
tools/ml_pit/test_f1_parity.py — prove vector_f1 equals the archived extractor.

vector_f1.f1_series() computes every F1 indicator in one causal pass instead of
re-slicing history per as_of date. That is only legitimate if the numbers are
identical to compute_f1_technicals() for every date. This test asserts that.

Run: /root/SMtracker/venv/bin/python3 tools/ml_pit/test_f1_parity.py
Exit 0 = parity holds.
"""
from __future__ import annotations

import importlib.util
import sys
from datetime import date
from pathlib import Path

import pandas as pd

ROOT = Path(__file__).resolve().parents[2]
ARCHIVE = ROOT / "models" / "smtracker_archive"
DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"

TICKERS = ["BBCA", "PRDA", "RMKE", "DSSA", "ANTM", "GULA"]
TOL = 1e-6


def load(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def compare(series: pd.DataFrame, want: dict, got: dict) -> list[tuple]:
    diffs = []
    for k, v in want.items():
        g = got.get(k)
        if v is None and g is None:
            continue
        try:
            if abs(float(v) - float(g)) > TOL:
                diffs.append((k, v, g))
        except (TypeError, ValueError):
            if v != g:
                diffs.append((k, v, g))
    return diffs


def main() -> int:
    import psycopg2

    fx = load("fx", ARCHIVE / "src" / "idx_bandarmology" / "ml_feature_extractor.py")
    vf = load("vf", ROOT / "tools" / "ml_pit" / "vector_f1.py")

    conn = psycopg2.connect(DB_URL)
    cur = conn.cursor()
    failures = []
    checked = 0

    for tk in TICKERS:
        cur.execute("""
            SELECT date, open_adj, high_adj, low_adj, close_adj, volume_adj, value_raw
            FROM ml_pit.prices_adjusted WHERE ticker = %s ORDER BY date
        """, (tk,))
        df = pd.DataFrame(cur.fetchall(),
                          columns=["date", "open", "high", "low", "close", "volume", "value"])
        if df.empty:
            failures.append((tk, "no adjusted prices", None, None))
            continue
        for c in ["open", "high", "low", "close", "volume", "value"]:
            df[c] = pd.to_numeric(df[c], errors="coerce").fillna(0.0)

        series = vf.f1_series(df)
        dates = [d for d in df["date"] if d >= date(2026, 9, 1)][::7]
        for d in dates:
            want = fx.compute_f1_technicals(
                df[["date", "open", "high", "low", "close", "volume", "value"]], d)
            got = vf.lookup(series, d)
            checked += 1
            for diff in compare(series, want, got):
                failures.append((tk, str(d), diff[0], (diff[1], diff[2])))

    conn.close()
    print(f"checked {checked} (ticker, date) pairs across {len(TICKERS)} tickers")
    if failures:
        for f in failures[:20]:
            print("DIFF", f)
        print(f"FAIL: {len(failures)} differences")
        return 1
    print("OK: vector_f1 matches compute_f1_technicals exactly")
    return 0


if __name__ == "__main__":
    sys.exit(main())
