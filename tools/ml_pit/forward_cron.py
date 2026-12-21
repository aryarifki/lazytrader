#!/usr/bin/env python3
"""tools/ml_pit/forward_cron.py — cron runner for the frozen forward study.

Two modes, matching the locked schedule (Mon-Fri, WIB, after parity 20:45):
  log      21:00  prices-adjusted incremental -> f1-cache today ->
                  dataset-v2 today (1 worker) -> forward_pit.py log --shadow
  resolve  21:15  labels-v2 last 45 days -> forward_pit.py resolve

Hard limits: 1 worker, thread pools pinned to 1, nice 10 (inherited by every
child). flock is applied by the cron line on the shared lock so 21:15 waits for
a still-running 21:00 instead of overlapping.

Every run writes its own log file and appends one ledger row per step to
reports/ml_pit/forward_cron_ledger.jsonl. A failed step is recorded and stops
the remaining steps of that run; it never touches the production pipeline.
"""
from __future__ import annotations

import argparse
import json
import os
import sys
import time
from datetime import date, datetime, timedelta
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PY = "/root/SMtracker/venv/bin/python3"
VERSION = "lazytrader-hgb-pit-20261220"
DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"
RUN_DIR = Path("/var/tmp/ml_forward_study")
LEDGER = ROOT / "reports" / "ml_pit" / "forward_cron_ledger.jsonl"

THREAD_ENV = {
    "OMP_NUM_THREADS": "1",
    "OPENBLAS_NUM_THREADS": "1",
    "MKL_NUM_THREADS": "1",
    "NUMEXPR_NUM_THREADS": "1",
    "VECLIB_MAXIMUM_THREADS": "1",
    "BLIS_NUM_THREADS": "1",
    "GOTO_NUM_THREADS": "1",
}


def _prices_start(today: date) -> date:
    """Incremental window; a split inside it needs a full rebuild so bars older
    than the window keep the same adjustment basis."""
    start = today - timedelta(days=21)
    try:
        import psycopg2
        conn = psycopg2.connect(DB_URL)
        cur = conn.cursor()
        cur.execute("""SELECT count(*) FROM ownership_staging.corporate_action_splits
                       WHERE ex_date >= %s AND ex_date <= %s""", (start, today))
        n = cur.fetchone()[0]
        conn.close()
        if n:
            return date(2022, 7, 1)
    except Exception as exc:  # fail safe: full rebuild is always correct
        print(f"[warn] split check failed ({exc}); using full rebuild", flush=True)
        return date(2022, 7, 1)
    return start


def _steps(mode: str, today: date):
    if mode == "log":
        d = today.isoformat()
        return [
            ("prices-adjusted", ["tools/ml_pit/build_pit.py", "prices-adjusted",
                                 "--start", _prices_start(today).isoformat()]),
            ("f1-cache", ["tools/ml_pit/build_pit.py", "f1-cache",
                          "--start", d, "--end", d]),
            ("dataset-v2", ["tools/ml_pit/build_pit.py", "dataset-v2",
                            "--start", d, "--end", d, "--workers", "1"]),
            ("forward-log", ["tools/ml_pit/forward_pit.py", "log",
                             "--version", VERSION, "--date", d, "--shadow"]),
        ]
    if mode == "resolve":
        d = today.isoformat()
        return [
            ("labels-v2", ["tools/ml_pit/build_pit.py", "labels-v2",
                           "--start", (today - timedelta(days=45)).isoformat(),
                           "--end", d]),
            ("forward-resolve", ["tools/ml_pit/forward_pit.py", "resolve",
                                 "--version", VERSION]),
        ]
    raise SystemExit(f"unknown mode {mode}")


def _run_step(name: str, args: list[str], log_path: Path, env: dict) -> dict:
    """Fork/exec one step, wait4 for its own exit status and peak RSS."""
    log_fd = os.open(log_path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o644)
    started = time.time()
    pid = os.fork()
    if pid == 0:
        try:
            os.dup2(log_fd, 1)
            os.dup2(log_fd, 2)
            os.close(log_fd)
            os.chdir(ROOT)
            os.execve(PY, [PY] + args, env)
        except BaseException as exc:  # pragma: no cover
            os.write(2, f"exec failed: {exc}\n".encode())
            os._exit(127)
    os.close(log_fd)
    _, status, ru = os.wait4(pid, 0)
    code = os.waitstatus_to_exitcode(status)
    return {
        "ts": datetime.now().astimezone().isoformat(timespec="seconds"),
        "step": name,
        "cmd": " ".join(args),
        "exit": code,
        "duration_s": round(time.time() - started, 2),
        "peak_rss_mb": round(ru.ru_maxrss / 1024.0, 1),
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--mode", required=True, choices=["log", "resolve"])
    ap.add_argument("--date", default=None, help="override today (YYYY-MM-DD)")
    args = ap.parse_args()

    os.nice(10)
    env = dict(os.environ, **THREAD_ENV)
    today = date.fromisoformat(args.date) if args.date else date.today()
    RUN_DIR.mkdir(parents=True, exist_ok=True)
    LEDGER.parent.mkdir(parents=True, exist_ok=True)
    stamp = datetime.now().strftime("%Y%m%d-%H%M%S")
    log_path = RUN_DIR / f"run-{stamp}-{args.mode}.log"

    with open(log_path, "a") as f:
        f.write(f"# forward_cron mode={args.mode} date={today} start={stamp} "
                f"nice={os.nice(0)} threads={THREAD_ENV['OMP_NUM_THREADS']}\n")

    overall = 0
    results = []
    for name, cmd in _steps(args.mode, today):
        r = _run_step(name, cmd, log_path, env)
        r.update({"mode": args.mode, "date": today.isoformat(), "log": str(log_path)})
        results.append(r)
        with open(LEDGER, "a") as lf:
            lf.write(json.dumps(r) + "\n")
        print(json.dumps(r), flush=True)
        if r["exit"] != 0:
            overall = r["exit"] if r["exit"] > 0 else 1
            break

    summary = {"mode": args.mode, "date": today.isoformat(), "exit": overall,
               "log": str(log_path), "steps": results}
    print(json.dumps(summary, indent=2), flush=True)
    return overall


if __name__ == "__main__":
    sys.exit(main())
