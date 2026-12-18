#!/usr/bin/env python3
"""Parity engine scanner Go (Tahap 4) vs scanner.py SMtracker pada tanggal sama.

Membandingkan dua dump JSON (format `scan.py` Go `-dump` dan dump Python
`_scan_tickers`) per ticker: skor komposit, komponen, indikator, gate, label.

Contoh:
    python3 tools/parity/scan_parity.py \
        --date 2026-12-18 --go /var/tmp/go_scan_1218.json --py /var/tmp/py_scan_1218.json
"""
from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path

REPORT_DIR = Path("/root/lazytrader/reports/parity")

# Field kanonik yang wajib identik. Field tambahan khusus satu sisi diabaikan.
FIELDS = [
    "composite_score", "technical_score", "smart_money_score", "sector_score",
    "wp", "vcp_grade", "vcp_score", "cmf", "rsi", "mfi", "vr", "atr",
    "lp", "sl", "tp", "sl_pct", "tp_pct", "rr_ratio", "rs_score",
    "gate_penalty", "fund_penalty", "phase_bonus", "big_cap_bonus",
    "persistence_5d", "foreign_zscore", "wconf", "ml_win_prob", "ml_label",
    "gate_notes",
]
# Robin Hood: selisih yang murni bentuk dump (None Python vs nol Go).
SHAPE_OK_VALUE_FIELDS = {
    "technical_score", "smart_money_score", "sector_score", "vcp_score", "cmf",
    "rsi", "mfi", "vr", "atr", "lp", "sl", "tp", "sl_pct", "tp_pct", "rr_ratio",
    "rs_score", "gate_penalty", "fund_penalty", "phase_bonus", "big_cap_bonus",
    "persistence_5d", "foreign_zscore", "wconf", "vcp_grade",
}


# Catatan portfolio-risk ditulis ke baris `all_calc` oleh scanner.py (baris 2545-2553)
# SESUDAH dump analitik diambil, jadi dump Python tidak memuatnya. Go menulisnya
# langsung ke baris yang sama seperti perilaku produksi Python. Normalisasi ini
# membandingkan inti gate_notes dan menghitung catatan portfolio secara terpisah.
PORTFOLIO_NOTE = re.compile(
    r"\s*\|\s*BLOCKED: (CORRELATION_LIMIT|MAX_POSITIONS|SECTOR_CAP|"
    r"GROSS_EXPOSURE_CAP|PORTFOLIO_DRAWDOWN_GUARD)[^|]*")


def strip_portfolio_notes(note) -> tuple[str, int]:
    if not isinstance(note, str):
        return note, 0
    found = len(PORTFOLIO_NOTE.findall(note))
    return PORTFOLIO_NOTE.sub("", note).strip(), found


def same(field: str, a, b) -> tuple[bool, bool]:
    """Return (equal, shape_only). shape_only = Python None vs Go zero-value."""
    if isinstance(a, float) or isinstance(b, float):
        try:
            if abs(float(a) - float(b)) <= 1e-6:
                return True, False
        except (TypeError, ValueError):
            pass
    if field == "gate_notes":
        sa, na = strip_portfolio_notes(a)
        sb, nb = strip_portfolio_notes(b)
        if sa == sb:
            return True, na != nb
    if a == b:
        return True, False
    if field in SHAPE_OK_VALUE_FIELDS:
        zero = (0, 0.0, "")
        if (a is None or a in zero) and (b is None or b in zero):
            return True, True
    return False, False


def compare(go_rows: list[dict], py_rows: list[dict]) -> dict:
    go = {r["ticker"]: r for r in go_rows}
    py = {r["ticker"]: r for r in py_rows}
    diffs: dict[str, list] = {}
    shape_only: dict[str, int] = {}
    compared = 0
    for ticker in sorted(set(go) & set(py)):
        compared += 1
        g, p = go[ticker], py[ticker]
        for field in FIELDS:
            eq, shape = same(field, g.get(field), p.get(field))
            if eq:
                if shape:
                    shape_only[field] = shape_only.get(field, 0) + 1
                continue
            diffs.setdefault(field, []).append(
                {"ticker": ticker, "go": g.get(field), "py": p.get(field)})
    return {
        "go_tickers": len(go),
        "py_tickers": len(py),
        "compared": compared,
        "only_go": sorted(set(go) - set(py)),
        "only_py": sorted(set(py) - set(go)),
        "diff_fields": {k: len(v) for k, v in diffs.items()},
        "samples": {k: v[:5] for k, v in diffs.items()},
        "shape_only_null_vs_zero": shape_only,
        "portfolio_note_only": shape_only.get("gate_notes", 0),
        "parity_ok": (set(go) == set(py)) and not diffs,
    }


def main() -> int:
    ap = argparse.ArgumentParser(description="Parity scanner Go vs SMtracker")
    ap.add_argument("--date", required=True)
    ap.add_argument("--go", required=True)
    ap.add_argument("--py", required=True)
    ap.add_argument("--tolerance", type=float, default=1e-6)
    args = ap.parse_args()

    go_rows = json.loads(Path(args.go).read_text())
    py_rows = json.loads(Path(args.py).read_text())
    rep = compare(go_rows, py_rows)
    rep["date"] = args.date
    REPORT_DIR.mkdir(parents=True, exist_ok=True)
    out = REPORT_DIR / f"scan_{args.date}.json"
    out.write_text(json.dumps(rep, indent=2) + "\n")
    summary = {k: v for k, v in rep.items() if k != "samples"}
    print(json.dumps(summary, indent=1))
    print(f"wrote {out}", file=sys.stderr)
    if not rep["parity_ok"]:
        print(f"SCAN PARITY DIFF: {rep['diff_fields']}", file=sys.stderr)
        return 1
    print("SCAN PARITY OK", file=sys.stderr)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
