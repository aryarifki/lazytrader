#!/usr/bin/env python3
"""Snapshot & bandingkan response API lama sebelum/sesudah dual-run.

Field lama WAJIB byte-identik. Satu-satunya field aditif yang diizinkan
adalah `freshness` (Tahap 1). Tool ini hanya GET — tidak menulis DB/state.

Usage:
  python3 tools/parity/api_parity.py --label before
  python3 tools/parity/api_parity.py --label after --compare before

Snapshot disimpan ke reports/parity/api_<label>.json.
"""
from __future__ import annotations

import argparse
import copy
import json
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "reports" / "parity"
BASE = "http://127.0.0.1:8099"

ENDPOINTS = {
    "mmd_tickers": "/api/v1/terminal/mmd/tickers",
    "stocks_history": "/api/stocks/BBCA/history",
    "ipo_explorer": "/api/v1/terminal/ipo-hunter/explorer?mode=normal&group=Akumulasi&bucket=lt5&criteria=resume",
    "ipo_list": "/api/v1/terminal/ipo-hunter/list?limit=3",
    "konglo_groups": "/api/v1/terminal/konglo/groups",
}
ADDITIVE = {"freshness"}


def get(path: str) -> tuple[int, str, str]:
    req = urllib.request.Request(BASE + path, headers={"User-Agent": "lazytrader-parity/1.0"})
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            return resp.status, resp.headers.get("Content-Type", ""), resp.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        return e.code, e.headers.get("Content-Type", ""), e.read().decode("utf-8", "replace")


def snapshot() -> dict:
    out = {"captured_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "endpoints": {}}
    for name, path in ENDPOINTS.items():
        status, ctype, body = get(path)
        obj = None
        try:
            obj = json.loads(body)
        except Exception:
            obj = body
        out["endpoints"][name] = {"path": path, "status": status, "type": ctype, "body": obj, "raw": body}
    return out


def strip_additive(node):
    """Remove additive-only keys so legacy fields can be compared byte-wise."""
    if isinstance(node, dict):
        return {k: strip_additive(v) for k, v in node.items() if k not in ADDITIVE}
    if isinstance(node, list):
        return [strip_additive(x) for x in node]
    return node


def compare(before: dict, after: dict) -> dict:
    result = {"regression": False, "endpoints": {}}
    for name in ENDPOINTS:
        b = before["endpoints"].get(name, {})
        a = after["endpoints"].get(name, {})
        braw = strip_additive(b.get("body"))
        araw = strip_additive(a.get("body"))
        bser = json.dumps(bsort(braw), sort_keys=True, ensure_ascii=False)
        aser = json.dumps(bsort(araw), sort_keys=True, ensure_ascii=False)
        status_same = b.get("status") == a.get("status")
        body_same = bser == aser
        result["endpoints"][name] = {
            "status_before": b.get("status"), "status_after": a.get("status"),
            "legacy_fields_identical": body_same,
            "status_identical": status_same,
        }
        if not (status_same and body_same):
            result["regression"] = True
    return result


def bsort(x):
    if isinstance(x, dict):
        return {k: bsort(v) for k, v in x.items()}
    if isinstance(x, list):
        return [bsort(v) for v in x]
    return x


def main() -> int:
    global BASE
    ap = argparse.ArgumentParser()
    ap.add_argument("--label", required=True)
    ap.add_argument("--compare", help="label snapshot sebelumnya untuk dibandingkan")
    ap.add_argument("--base", default=BASE)
    args = ap.parse_args()
    BASE = args.base.rstrip("/")
    OUT.mkdir(parents=True, exist_ok=True)

    snap = snapshot()
    (OUT / f"api_{args.label}.json").write_text(json.dumps(snap, indent=2, ensure_ascii=False))
    print(json.dumps({"label": args.label, "captured_at": snap["captured_at"],
                      "statuses": {k: v["status"] for k, v in snap["endpoints"].items()}}, indent=2))

    if args.compare:
        before = json.loads((OUT / f"api_{args.compare}.json").read_text())
        cmp = compare(before, snap)
        (OUT / f"api_compare_{args.compare}_to_{args.label}.json").write_text(json.dumps(cmp, indent=2))
        print(json.dumps(cmp, indent=2))
        return 1 if cmp["regression"] else 0
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
