#!/usr/bin/env python3
"""tools/ml_pit/forward_pit.py — frozen forward study for the PIT dataset model.

The model artifact is frozen before any forward outcome exists. Predictions are
written to ml_ops.forward_predictions with resolved_at IS NULL; outcome columns
are filled later by `resolve`, only from ml_pit.labels_v2 (split-adjusted triple
barrier) once a label has actually matured.

Two steps, deliberately separate:
  log     score ml_pit.dataset_v2 rows for one as_of_date with the frozen artifact
  resolve fill label_barrier / touch_type / t1_date / realized_return on rows
          whose label exists in ml_pit.labels_v2 already (never touches filled rows)
"""
from __future__ import annotations

import argparse
import hashlib
import importlib.util
import json
import sys
from datetime import date
from pathlib import Path

import joblib
import numpy as np
import pandas as pd

ROOT = Path(__file__).resolve().parents[2]
DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"
OUT = ROOT / "reports" / "ml_pit"


def db():
    import psycopg2
    return psycopg2.connect(DB_URL)


def _vm():
    """Load validate_ml.py only for the feature contract (FEATURES, V2_FLAG_MAP)."""
    path = ROOT / "tools" / "ml_validation" / "validate_ml.py"
    spec = importlib.util.spec_from_file_location("_validate_ml", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _emit(name: str, payload: dict) -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    (OUT / f"{name}.json").write_text(json.dumps(payload, indent=2, default=str))
    print(json.dumps(payload, indent=2, default=str))


def _features_frame(df: pd.DataFrame, features: list[str], flag_map: dict) -> pd.DataFrame:
    x = pd.DataFrame(index=df.index)
    for c in features:
        src = flag_map.get(c, c)
        col = df[src] if src in df.columns else df[c]
        x[c] = col.astype(float) if c not in flag_map else col.astype(bool).astype(float)
    return x.replace([np.inf, -np.inf], np.nan)


def _features_hash(row: pd.Series, features: list[str]) -> str:
    vals = []
    for c in features:
        v = row.get(c)
        try:
            f = float(v)
            vals.append(None if not np.isfinite(f) else round(f, 6))
        except (TypeError, ValueError):
            vals.append(None)
    return hashlib.sha256(json.dumps(vals, separators=(",", ":")).encode()).hexdigest()[:32]


def cmd_log(args) -> int:
    vm = _vm()
    conn = db()
    cur = conn.cursor()
    cur.execute("""SELECT gate_status, is_active, artifact_path, dataset_hash, dataset_rows, dataset_dates
                   FROM ml_ops.model_registry WHERE version = %s""", (args.version,))
    row = cur.fetchone()
    if not row:
        print(f"unknown version {args.version}")
        return 1
    gate_status, is_active, artifact_path, ds_hash, ds_rows, ds_dates = row
    if not artifact_path or not (ROOT / artifact_path).exists():
        print(f"version {args.version} has no artifact at {artifact_path}")
        return 1
    if gate_status != "PASS" and not args.shadow:
        print(f"version {args.version} gate={gate_status}; pass --shadow to log it as a "
              "frozen forward-study candidate (never promotion)")
        return 1

    as_of = date.fromisoformat(args.date)
    cols = ", ".join(sorted(set(vm.FEATURES) - set(vm.V2_FLAG_MAP) | set(vm.V2_FLAG_MAP.values())))
    df = pd.read_sql(f"""
        SELECT ticker, as_of_date, {cols}
        FROM ml_pit.dataset_v2 WHERE as_of_date = %s ORDER BY ticker
    """, conn, params=(as_of,))
    if df.empty:
        print(f"no ml_pit.dataset_v2 rows for {as_of}; build them first "
              f"(build_pit.py dataset-v2 --start {as_of} --end {as_of})")
        return 1

    model = joblib.load(ROOT / artifact_path)
    X = _features_frame(df, vm.FEATURES, vm.V2_FLAG_MAP)
    proba = model.predict_proba(X)[:, 1]

    logged = 0
    for i, (ticker, p) in enumerate(zip(df["ticker"], proba)):
        cur.execute("""
            INSERT INTO ml_ops.forward_predictions
                (version, ticker, as_of_date, prob_win, threshold, would_trade, features_hash)
            VALUES (%s,%s,%s,%s,%s,%s,%s)
            ON CONFLICT (version, ticker, as_of_date) DO NOTHING
        """, (args.version, ticker, as_of, round(float(p), 6), args.threshold,
              bool(p >= args.threshold), _features_hash(df.iloc[i], vm.FEATURES)))
        logged += cur.rowcount
    conn.commit()
    cur.execute("""SELECT count(*), count(*) FILTER (WHERE resolved_at IS NULL)
                   FROM ml_ops.forward_predictions WHERE version = %s""", (args.version,))
    total, pending = cur.fetchone()
    conn.close()
    _emit("forward_log_pit", {
        "version": args.version, "as_of_date": str(as_of),
        "dataset_rows": int(len(df)), "logged": int(logged),
        "pending_unresolved": int(pending), "total_for_version": int(total),
        "would_trade": int((proba >= args.threshold).sum()),
        "shadow": bool(args.shadow),
        "note": "predictions written before outcomes exist; nothing resolved at log time",
    })
    return 0


def cmd_resolve(args) -> int:
    """Fill outcome columns from ml_pit.labels_v2 once the 10-bar label has matured."""
    conn = db()
    cur = conn.cursor()
    cur.execute("""
        UPDATE ml_ops.forward_predictions fp
        SET label_barrier = l.label_barrier,
            touch_type = l.touch_type,
            t1_date = l.t1_date,
            realized_return = CASE
                WHEN l.touch_type = 'UPPER' THEN (l.upper_barrier / l.entry_adj) - 1.0
                WHEN l.touch_type = 'LOWER' THEN (l.lower_barrier / l.entry_adj) - 1.0
                WHEN l.t1_date IS NOT NULL THEN COALESCE(px.close_adj / l.entry_adj - 1.0, 0.0)
                ELSE NULL END,
            resolved_at = now()
        FROM ml_pit.labels_v2 l
        LEFT JOIN ml_pit.prices_adjusted px
          ON px.ticker = l.ticker AND px.date = l.t1_date
        WHERE fp.resolved_at IS NULL
          AND l.ticker = fp.ticker
          AND l.signal_date = fp.as_of_date
          AND l.touch_type IN ('UPPER','LOWER','TIMEOUT')
          AND l.t1_date IS NOT NULL
          AND l.t1_date <= COALESCE(%s, CURRENT_DATE)
          AND (%s IS NULL OR fp.version = %s)
    """, (date.fromisoformat(args.as_of) if args.as_of else None, args.version, args.version))
    resolved = cur.rowcount
    conn.commit()
    cur.execute("""
        SELECT version,
               count(*) AS logged,
               count(*) FILTER (WHERE resolved_at IS NOT NULL) AS resolved,
               count(*) FILTER (WHERE would_trade AND label_barrier = 1) AS wins,
               count(*) FILTER (WHERE would_trade AND label_barrier = -1) AS losses,
               round(avg(realized_return) FILTER (WHERE would_trade)::numeric, 6) AS mean_realized
        FROM ml_ops.forward_predictions GROUP BY version ORDER BY version
    """)
    summary = [{"version": v, "logged": int(n), "resolved": int(r), "wins": int(w),
                "losses": int(lo), "mean_realized": float(m) if m is not None else None}
               for v, n, r, w, lo, m in cur.fetchall()]
    conn.close()
    _emit("forward_resolve_pit", {"resolved_now": int(resolved), "by_version": summary})
    return 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("log", help="score one as_of_date with the frozen artifact")
    p.add_argument("--version", required=True)
    p.add_argument("--date", required=True)
    p.add_argument("--threshold", type=float, default=0.5)
    p.add_argument("--shadow", action="store_true",
                   help="log a gate-FAIL frozen candidate as shadow forward study (never promotion)")
    p.set_defaults(func=cmd_log)

    p = sub.add_parser("resolve", help="fill matured outcomes from ml_pit.labels_v2")
    p.add_argument("--version", required=False, default=None)
    p.add_argument("--as-of", default=None, help="optional upper bound for t1_date (YYYY-MM-DD)")
    p.set_defaults(func=cmd_resolve)
    args = ap.parse_args()
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())
