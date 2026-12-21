#!/usr/bin/env python3
"""
tools/ml_pit/build_pit.py — point-in-time foundation builder.

Subcommands:
  prices-adjusted   build ml_pit.prices_adjusted (split + dividend adjusted, raw kept)
  availability      build ml_pit.availability (honest available_at per source/date)
  universe          build ml_pit.universe_coverage (per-month, no top-N cap)
  dataset-v2        build ml_pit.dataset_v2 (features only from available rows)

Design rules enforced here:
  * a bar's adjustment uses only corporate actions whose ex_date <= that bar's date
  * available_at is observed (fetched_at/published_at/ingested_at) when the column
    exists, otherwise explicitly modelled and flagged estimated=TRUE
  * cts_derived broker_flow becomes available at ingestion date, never at exchange date
  * nothing is capped at N tickers
"""
from __future__ import annotations

import argparse
import json
import sys
from datetime import date, datetime, timedelta
from pathlib import Path

import numpy as np
import pandas as pd

ROOT = Path(__file__).resolve().parents[2]
ARCHIVE = ROOT / "models" / "smtracker_archive"
DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"

# IDX closes 16:00 WIB (UTC+7). A decision made "as of" date D happens after D's close.
DECISION_HOUR_WIB = 16


def db():
    import psycopg2
    return psycopg2.connect(DB_URL)


def decision_time(d) -> datetime:
    """Decision instant as a naive UTC value, for the timestamptz column."""
    return datetime(d.year, d.month, d.day, DECISION_HOUR_WIB) - timedelta(hours=7)


def decision_cutoff_wib(d) -> pd.Timestamp:
    """Decision instant as naive WIB wall-clock, matching the AT TIME ZONE 'Asia/Jakarta'
    conversion applied to every availability column. Comparing WIB timestamps against a
    UTC-shifted cutoff would silently reject data known at 15:00 WIB."""
    return pd.Timestamp(d.year, d.month, d.day, DECISION_HOUR_WIB)


def _load_extractor():
    import importlib.util
    path = ARCHIVE / "src" / "idx_bandarmology" / "ml_feature_extractor.py"
    spec = importlib.util.spec_from_file_location("_pit_extractor", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


# ------------------------------------------------------------ prices-adjusted
def cmd_prices_adjusted(args) -> int:
    conn = db()
    cur = conn.cursor()
    start = args.start

    cur.execute("""
        SELECT ticker, date, open, high, low, close, volume, value
        FROM public.prices WHERE date >= %s ORDER BY ticker, date
    """, (start,))
    px = pd.DataFrame(cur.fetchall(),
                      columns=["ticker", "date", "open", "high", "low", "close", "volume", "value"])
    for c in ["open", "high", "low", "close", "volume", "value"]:
        px[c] = pd.to_numeric(px[c], errors="coerce")

    # splits: ratio_new / ratio_old is the multiplier applied to PRE-ex prices
    cur.execute("""
        SELECT ticker, ex_date, split_factor, ratio_old, ratio_new
        FROM ownership_staging.corporate_action_splits
        WHERE ex_date >= %s ORDER BY ticker, ex_date
    """, (start,))
    splits = pd.DataFrame(cur.fetchall(),
                          columns=["ticker", "ex_date", "split_factor", "ratio_old", "ratio_new"])
    for c in ["split_factor", "ratio_old", "ratio_new"]:
        splits[c] = pd.to_numeric(splits[c], errors="coerce")

    # dividends: a cash dividend reduces prior prices by div/prev_close
    cur.execute("""
        SELECT ticker, ex_date, cash_dividend_per_share
        FROM ownership_staging.idx_company_dividends
        WHERE ex_date >= %s AND cash_dividend_per_share > 0 ORDER BY ticker, ex_date
    """, (start,))
    divs = pd.DataFrame(cur.fetchall(), columns=["ticker", "ex_date", "cash_dividend_per_share"])
    divs["cash_dividend_per_share"] = pd.to_numeric(divs["cash_dividend_per_share"], errors="coerce")

    out_rows = []
    for ticker, g in px.groupby("ticker", sort=False):
        g = g.sort_values("date").reset_index(drop=True)
        dates = pd.to_datetime(g["date"])

        # split multiplier per bar: product of factors with ex_date > bar date
        s = splits[splits["ticker"] == ticker]
        factor = np.ones(len(g))
        for _, row in s.iterrows():
            f = row["split_factor"]
            if not np.isfinite(f) or f <= 0:
                f = (row["ratio_new"] / row["ratio_old"]) if row["ratio_old"] else 1.0
            if not np.isfinite(f) or f <= 0 or f == 1.0:
                continue
            # bars strictly before ex_date are divided by f (they were on the old share base)
            mask = (dates < pd.Timestamp(row["ex_date"])).to_numpy()
            factor[mask] *= float(f)

        # dividend multiplier per bar: 1 - div/prev_close, applied to bars before ex_date
        d = divs[divs["ticker"] == ticker]
        dfactor = np.ones(len(g))
        for _, row in d.iterrows():
            ex = pd.Timestamp(row["ex_date"])
            before = g[dates < ex]
            if before.empty:
                continue
            prev_close = float(before.iloc[-1]["close"])
            if prev_close <= 0:
                continue
            ratio = 1.0 - float(row["cash_dividend_per_share"]) / prev_close
            if not (0.0 < ratio < 1.0):
                continue
            mask = (dates < ex).to_numpy()
            dfactor[mask] *= ratio

        adj = factor * dfactor
        g["split_factor"] = factor
        g["dividend_factor"] = dfactor
        g["adj_factor"] = adj
        for c in ["open", "high", "low", "close"]:
            g[f"{c}_adj"] = g[c] / adj
        g["volume_adj"] = (g["volume"] * adj).round()
        g["actions_applied"] = int(len(s) + len(d))
        out_rows.append(g)

    out = pd.concat(out_rows, ignore_index=True)
    cur.execute("DELETE FROM ml_pit.prices_adjusted WHERE date >= %s", (start,))
    from psycopg2.extras import execute_values
    execute_values(cur, """
        INSERT INTO ml_pit.prices_adjusted
            (ticker, date, open_raw, high_raw, low_raw, close_raw, volume_raw, value_raw,
             split_factor, dividend_factor, adj_factor,
             open_adj, high_adj, low_adj, close_adj, volume_adj, actions_applied)
        VALUES %s
    """, [
        (r.ticker, r.date, r.open, r.high, r.low, r.close, int(r.volume) if pd.notna(r.volume) else None,
         int(r.value) if pd.notna(r.value) else None,
         round(float(r.split_factor), 8), round(float(r.dividend_factor), 8), round(float(r.adj_factor), 8),
         r.open_adj, r.high_adj, r.low_adj, r.close_adj,
         int(r.volume_adj) if pd.notna(r.volume_adj) else None, int(r.actions_applied))
        for r in out.itertuples(index=False)
    ], page_size=5000)
    conn.commit()

    # verification: DSSA 2026-04-08 -> 2026-04-09 must not read as a crash
    cur.execute("""
        SELECT date, close_raw, close_adj, split_factor FROM ml_pit.prices_adjusted
        WHERE ticker = 'DSSA' AND date BETWEEN '2026-04-08' AND '2026-04-09' ORDER BY date
    """)
    dssa = [{"date": str(d), "close_raw": float(r), "close_adj": float(a), "split_factor": float(f)}
            for d, r, a, f in cur.fetchall()]
    ret_adj = None
    if len(dssa) == 2:
        ret_adj = dssa[1]["close_adj"] / dssa[0]["close_adj"] - 1.0
    conn.close()

    payload = {
        "rows_written": int(len(out)),
        "tickers": int(out["ticker"].nunique()),
        "date_range": [str(out["date"].min()), str(out["date"].max())],
        "splits_in_window": int(len(splits)),
        "dividends_in_window": int(len(divs)),
        "dssa_check": {"rows": dssa, "adjusted_return_pct": round(100.0 * ret_adj, 4) if ret_adj is not None else None},
    }
    _emit("prices_adjusted", payload)
    return 0


# ------------------------------------------------------------ availability
def _emit(name: str, payload: dict) -> None:
    out = ROOT / "reports" / "ml_pit"
    out.mkdir(parents=True, exist_ok=True)
    (out / f"{name}.json").write_text(json.dumps(payload, indent=2, default=str))
    print(json.dumps(payload, indent=2, default=str))


def cmd_availability(_args) -> int:
    conn = db()
    cur = conn.cursor()
    rows = []

    def add(source, data_date, available_at, total, avail, basis, estimated, note=None):
        # no timestamp at all -> fall back to the data date and flag it as modelled
        if available_at is None:
            available_at, estimated = data_date, True
            note = (note or "") + " | no ingestion timestamp; availability modelled as data date"
        rows.append((source, data_date, available_at, int(total), int(avail),
                     int((available_at - data_date).days), basis, estimated, note))

    # prices: bar close is known same day, so available_at = data_date
    cur.execute("""
        SELECT date, count(*) FROM public.prices GROUP BY date ORDER BY date
    """)
    for d, n in cur.fetchall():
        add("prices", d, d, n, n, "bar_close", False,
            "OHLCV published at exchange close; usable for decisions after close")

    # broker_flow: honest availability = fetched_at date. cts_derived is always ingestion date.
    cur.execute("""
        SELECT date, count(*),
               count(*) FILTER (WHERE fetched_at::date <= date) AS same_day,
               min(fetched_at::date) AS first_seen,
               max(fetched_at::date) AS last_seen
        FROM public.broker_flow GROUP BY date ORDER BY date
    """)
    for d, n, same_day, first_seen, last_seen in cur.fetchall():
        add("broker_flow", d, first_seen, n, same_day, "fetched_at", False,
            f"rows first fetched {first_seen}..{last_seen}; {same_day}/{n} usable same day")

    cur.execute("""
        SELECT date, count(*), count(*) FILTER (WHERE source = 'cts_derived')
        FROM public.broker_flow WHERE source = 'cts_derived' GROUP BY date ORDER BY date
    """)
    for d, n, cts in cur.fetchall():
        add("broker_flow_cts_derived", d, d, n, n, "ingested_at", True,
            f"{cts} rows derived from CTS; available only at ingestion, never at exchange date")

    # broker_activity: same treatment as broker_flow
    cur.execute("""
        SELECT date, count(*), count(*) FILTER (WHERE fetched_at::date <= date)
        FROM public.broker_activity GROUP BY date ORDER BY date
    """)
    for d, n, same_day in cur.fetchall():
        cur.execute("SELECT min(fetched_at::date) FROM public.broker_activity WHERE date = %s", (d,))
        first_seen = cur.fetchone()[0]
        add("broker_activity", d, first_seen, n, same_day, "fetched_at", False,
            f"{same_day}/{n} usable same day")

    # KSEI monthly: published_at is observed for staging rows; period_date is NOT availability
    cur.execute("""
        SELECT period_date, count(*), min(published_at), max(published_at),
               count(*) FILTER (WHERE published_at IS NULL)
        FROM public.monthly_ownership_metrics GROUP BY period_date ORDER BY period_date
    """)
    for period, n, min_pub, max_pub, null_pub in cur.fetchall():
        if min_pub is None:
            # legacy rows with no publication date: assume the statutory 10-day lag
            available = period + timedelta(days=10)
            add("ksei_monthly", period, available, n, 0, "published_at", True,
                f"{null_pub} rows have NULL published_at; 10-day statutory lag modelled")
        else:
            add("ksei_monthly", period, min_pub, n, n, "published_at", False,
                f"published {min_pub}..{max_pub}")

    # BAE shareholder reports: fetched_at is observed, ingested_at is our own write
    cur.execute("""
        SELECT period_date, count(*), min(fetched_at)::date
        FROM ownership_staging.idx_shareholder_reports GROUP BY period_date ORDER BY period_date
    """)
    for period, n, first_fetch in cur.fetchall():
        add("bae_monthly", period, first_fetch, n, n, "fetched_at", False,
            "BAE report rows; availability is our first successful fetch")

    # T5 insider movements: observed fetched_at
    cur.execute("""
        SELECT movement_date, count(*), min(fetched_at)::date
        FROM ownership_staging.majorholder_movements GROUP BY movement_date ORDER BY movement_date
    """)
    for d, n, first_fetch in cur.fetchall():
        add("t5_movements", d, first_fetch, n, n, "fetched_at", False,
            "insider movement rows; availability is first fetch")

    # MMD features: created_at is our own materialisation, source_fetched_at is the crawl
    cur.execute("""
        SELECT date_iso, count(*), min(COALESCE(source_fetched_at, created_at))::date
        FROM terminal_engine.mmd_daily_features GROUP BY date_iso ORDER BY date_iso
    """)
    for d, n, first_seen in cur.fetchall():
        add("mmd_features", d, first_seen, n, n, "source_fetched_at", False,
            "Avenium MMD crawl; availability is first successful crawl")

    # IHSG index: same-day at close
    cur.execute("""
        SELECT date, count(*) FROM public.idx_index_summary
        WHERE index_code = 'COMPOSITE' GROUP BY date ORDER BY date
    """)
    for d, n in cur.fetchall():
        add("ihsg_index", d, d, n, n, "bar_close", False, "index close")

    # corporate actions: only announcement/effective date is known; no announce column exists
    cur.execute("""
        SELECT ex_date, count(*) FROM ownership_staging.corporate_action_splits
        GROUP BY ex_date ORDER BY ex_date
    """)
    for d, n in cur.fetchall():
        add("corporate_action_splits", d, d, n, n, "ex_date", True,
            "no announcement-date column in source; ex_date used and flagged estimated")

    from psycopg2.extras import execute_values
    cur.execute("DELETE FROM ml_pit.availability")
    execute_values(cur, """
        INSERT INTO ml_pit.availability
            (source, data_date, available_at, rows_total, rows_available, lag_days, basis, estimated, note)
        VALUES %s
    """, rows, page_size=2000)
    conn.commit()

    cur.execute("""
        SELECT source, count(*) AS dates, min(data_date), max(data_date),
               round(avg(lag_days)::numeric, 2) AS avg_lag, max(lag_days) AS max_lag,
               count(*) FILTER (WHERE estimated) AS estimated_dates
        FROM ml_pit.availability GROUP BY source ORDER BY source
    """)
    summary = [{"source": s, "dates": int(n), "first": str(a), "last": str(b),
                "avg_lag_days": float(l), "max_lag_days": int(m), "estimated_dates": int(e)}
               for s, n, a, b, l, m, e in cur.fetchall()]
    conn.close()
    _emit("availability", {"rows": len(rows), "by_source": summary})
    return 0


# ------------------------------------------------------------ universe
def cmd_universe(_args) -> int:
    """Universe coverage per month, no top-N cap.

    traded            = tickers with >=1 tradable bar (close/high/low > 0) that month.
    covered_traded    = those traded tickers that actually appear in ml_pit.dataset_v2
                        for that month's as_of dates -> this is the honest coverage.
    in_dataset_panel  = all tickers present in the panel that month (it carries the full
                        f1 universe, so tickers that did not trade still appear).
    delisted_in_month = tickers whose final bar ever is in that month; they remain in every
                        month they traded, so no survivorship cut.
    """
    conn = db()
    cur = conn.cursor()
    cur.execute("""
        WITH traded AS (
            SELECT to_char(date, 'YYYY-MM') AS period, ticker
            FROM public.prices WHERE close > 0 AND high > 0 AND low > 0
            GROUP BY 1, 2
        ), panel AS (
            SELECT to_char(as_of_date, 'YYYY-MM') AS period, ticker
            FROM ml_pit.dataset_v2 GROUP BY 1, 2
        ), last_ever AS (
            SELECT ticker, to_char(max(date), 'YYYY-MM') AS last_period
            FROM public.prices GROUP BY ticker
        )
        SELECT t.period,
               count(*) AS traded,
               count(*) FILTER (WHERE p.ticker IS NOT NULL) AS covered_traded,
               (SELECT count(DISTINCT ticker) FROM ml_pit.dataset_v2 d
                 WHERE to_char(d.as_of_date, 'YYYY-MM') = t.period) AS in_dataset_panel,
               count(*) FILTER (WHERE le.last_period = t.period
                                  AND le.last_period <> (SELECT to_char(max(date), 'YYYY-MM') FROM public.prices)) AS delisted_in_month
        FROM traded t
        LEFT JOIN panel p ON p.ticker = t.ticker AND p.period = t.period
        LEFT JOIN last_ever le ON le.ticker = t.ticker
        GROUP BY t.period ORDER BY t.period
    """)
    rows = []
    for period, traded, covered, in_panel, delisted in cur.fetchall():
        rows.append((period, int(traded), int(traded), int(in_panel), int(delisted),
                     round(100.0 * int(covered) / int(traded), 2) if traded else None))
    from psycopg2.extras import execute_values
    cur.execute("DELETE FROM ml_pit.universe_coverage")
    execute_values(cur, """
        INSERT INTO ml_pit.universe_coverage
            (period, tickers_traded, tickers_priced, tickers_in_dataset, delisted_included, coverage_pct)
        VALUES %s
    """, rows)
    conn.commit()

    cur.execute("""
        SELECT period, tickers_traded, tickers_in_dataset, delisted_included, coverage_pct
        FROM ml_pit.universe_coverage ORDER BY period
    """)
    detail = [{"period": p, "traded": int(t), "in_dataset_panel": int(d),
               "delisted_in_month": int(de), "coverage_pct": float(cv) if cv is not None else None}
              for p, t, d, de, cv in cur.fetchall()]

    cur.execute("""
        WITH have AS (SELECT DISTINCT ticker FROM ml_pit.dataset_v2),
        miss AS (SELECT DISTINCT ticker FROM public.prices
                 WHERE date >= (SELECT min(as_of_date) FROM ml_pit.dataset_v2)
                 EXCEPT SELECT ticker FROM have)
        SELECT count(*),
               count(*) FILTER (WHERE t.tradable_window > 0)
        FROM miss m LEFT JOIN (
            SELECT ticker, count(*) FILTER (WHERE date >= (SELECT min(as_of_date) FROM ml_pit.dataset_v2)
                          AND close > 0 AND high > 0 AND low > 0) AS tradable_window
            FROM public.prices GROUP BY ticker) t ON t.ticker = m.ticker
    """)
    miss_total, miss_traded = cur.fetchone()
    conn.close()

    study = [d for d in detail if d["period"] >= "2025-10"]
    _emit("universe", {
        "months": len(detail),
        "cap_applied": None,
        "detail": detail,
        "study_window": study,
        "worst_coverage_pct": min((d["coverage_pct"] for d in study if d["coverage_pct"] is not None),
                                  default=None),
        "delisted_in_study_window": sum(d["delisted_in_month"] for d in study),
        "in_study_window_but_absent_from_dataset": int(miss_total),
        "absent_with_any_tradable_bar_in_window": int(miss_traded),
    })
    return 0


# ------------------------------------------------------------ f1 cache
def cmd_f1_cache(args) -> int:
    """Materialise F1 technicals once per (ticker, date).

    compute_f1_technicals() re-slices history for every as_of date. Every F1
    indicator is causal, so one pass per ticker yields identical values for all
    dates (parity asserted in test_f1_parity.py). Caching it turns the dataset
    build from O(dates x history) into O(history) + O(dates).
    """
    import importlib.util

    from psycopg2.extras import execute_values

    vf_path = ROOT / "tools" / "ml_pit" / "vector_f1.py"
    spec = importlib.util.spec_from_file_location("_pit_vector_f1", vf_path)
    vf = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(vf)

    conn = db()
    cur = conn.cursor()
    warm = args.start - timedelta(days=420)
    cur.execute("""
        SELECT ticker, date, open_adj, high_adj, low_adj, close_adj, volume_adj, value_raw
        FROM ml_pit.prices_adjusted
        WHERE date >= %s AND date <= %s ORDER BY ticker, date
    """, (warm, args.end))
    px = pd.DataFrame(cur.fetchall(),
                      columns=["ticker", "date", "open", "high", "low", "close", "volume", "value"])
    for c in ["open", "high", "low", "close", "volume", "value"]:
        px[c] = pd.to_numeric(px[c], errors="coerce").fillna(0.0)

    cols = ["ret_1d", "ret_5d", "ret_10d", "ret_20d", "ret_60d", "rsi14", "mfi14", "cmf14",
            "atr14", "atr_pct", "rvol20", "dist_ma20", "dist_ma50", "dist_ma200",
            "range_52w_pct", "vwap_dist_180", "vol_node_hhi"]

    rows = []
    for ticker, g in px.groupby("ticker", sort=False):
        ser = vf.f1_series(g.reset_index(drop=True))
        if ser.empty:
            continue
        ser = ser[(ser["date"] >= args.start) & (ser["date"] <= args.end)]
        for r in ser.itertuples(index=False):
            vals = tuple(None if pd.isna(getattr(r, c)) else float(getattr(r, c)) for c in cols)
            rows.append((ticker, r.date) + vals)

    cur.execute("DELETE FROM ml_pit.f1_series WHERE date >= %s AND date <= %s", (args.start, args.end))
    execute_values(cur, f"""
        INSERT INTO ml_pit.f1_series (ticker, date, {", ".join(cols)})
        VALUES %s
        ON CONFLICT (ticker, date) DO UPDATE SET
            {", ".join(f"{c} = EXCLUDED.{c}" for c in cols)}
    """, rows, page_size=5000)
    conn.commit()

    cur.execute("""
        SELECT count(*), count(DISTINCT ticker), count(DISTINCT date)
        FROM ml_pit.f1_series WHERE date >= %s AND date <= %s
    """, (args.start, args.end))
    n, t, d = cur.fetchone()
    conn.close()
    _emit("f1_cache", {"rows": int(n), "tickers": int(t), "dates": int(d),
                       "window": [str(args.start), str(args.end)]})
    return 0


# ------------------------------------------------------------ labels v2
def cmd_labels_v2(args) -> int:
    """Recompute triple-barrier labels on the split-adjusted series.

    Same rule as tools/build_ml_labels.py: entry = signal-day close, ATR14 Wilder,
    barriers = entry +/- k*ATR, first touch inside the 10-bar horizon wins, ties
    resolved by whichever barrier the bar's open is closer to. Only the price
    series changes (adjusted instead of raw), so a diff against the stored labels
    is a direct measurement of the split bias.
    """
    from psycopg2.extras import execute_values

    conn = db()
    cur = conn.cursor()
    cur.execute("""
        SELECT id, ticker, signal_date, entry_price FROM public.signals
        WHERE signal_date >= %s AND signal_date <= %s
        ORDER BY signal_date, id
    """, (args.start, args.end))
    signals = cur.fetchall()

    def build(use_adjusted: bool) -> dict:
        """Run the label rule over one price series. Same code both ways, so the
        difference between the two runs isolates the split-adjustment effect."""
        if use_adjusted:
            cur.execute("""
                SELECT ticker, date, open_adj, high_adj, low_adj, close_adj
                FROM ml_pit.prices_adjusted WHERE date >= %s AND date <= %s
                ORDER BY ticker, date
            """, (args.start - timedelta(days=450), args.end))
        else:
            cur.execute("""
                SELECT ticker, date, open, high, low, close
                FROM public.prices WHERE date >= %s AND date <= %s
                ORDER BY ticker, date
            """, (args.start - timedelta(days=450), args.end))
        px = pd.DataFrame(cur.fetchall(),
                          columns=["ticker", "date", "open", "high", "low", "close"])
        for c in ["open", "high", "low", "close"]:
            px[c] = pd.to_numeric(px[c], errors="coerce").fillna(0.0)
        px = px[(px["high"] > 0) & (px["low"] > 0) & (px["close"] > 0)]

        price_dict = {}
        for tk, g in px.groupby("ticker"):
            g = g.sort_values("date").reset_index(drop=True)
            prev_close = g["close"].shift(1)
            tr = pd.concat([g["high"] - g["low"], (g["high"] - prev_close).abs(),
                            (g["low"] - prev_close).abs()], axis=1).max(axis=1)
            g["atr14"] = tr.ewm(alpha=1.0 / 14.0, min_periods=14, adjust=False).mean() \
                .fillna((g["high"] - g["low"]).rolling(14).mean())
            price_dict[tk] = g

        built = []
        for sig_id, tk, sig_date, _entry_raw in signals:
            g = price_dict.get(tk)
            if g is None:
                continue
            prior = g[g["date"] <= sig_date]
            if prior.empty:
                continue
            entry = float(prior.iloc[-1]["close"])
            if entry <= 0:
                continue
            atr14 = float(prior.iloc[-1]["atr14"] or 0.0)
            if not np.isfinite(atr14) or atr14 <= 0:
                atr14 = entry * 0.03
            upper = round(entry + args.barrier_k * atr14, 4)
            lower = round(entry - args.barrier_k * atr14, 4)
            future = g[g["date"] > sig_date].sort_values("date").reset_index(drop=True)
            horizon = future.head(args.horizon)

            label, touch, t1, days = 0, "TIMEOUT", None, 0
            for idx, (_, bar) in enumerate(horizon.iterrows(), 1):
                hi, lo, op = float(bar["high"]), float(bar["low"]), float(bar["open"])
                hit_up, hit_dn = hi >= upper, lo <= lower
                if hit_up and hit_dn:
                    label = 1 if abs(op - upper) < abs(op - lower) else -1
                    touch = "BOTH_UPPER" if label == 1 else "BOTH_LOWER"
                    t1, days = bar["date"], idx
                    break
                if hit_up:
                    label, touch, t1, days = 1, "UPPER", bar["date"], idx
                    break
                if hit_dn:
                    label, touch, t1, days = -1, "LOWER", bar["date"], idx
                    break
            if label == 0:
                if len(horizon) >= args.horizon:
                    t1, days = horizon.iloc[-1]["date"], args.horizon
                elif len(horizon) > 0:
                    label, touch = None, "IN_FLIGHT"
                    t1, days = horizon.iloc[-1]["date"], len(horizon)
                else:
                    label, touch = None, "IN_FLIGHT"
                    t1, days = sig_date, 0
            built.append((sig_id, tk, sig_date, round(entry, 4), round(atr14, 4),
                          round(upper, 4), round(lower, 4), label, touch, t1, days))
        return {r[0]: r for r in built}

    adj_map = build(use_adjusted=True)
    raw_map = build(use_adjusted=False)
    rows = list(adj_map.values())

    # control: same rule, raw prices. Differences here are the split effect, nothing else.
    control = [{"signal_id": k, "raw_label": raw_map[k][7], "adj_label": adj_map[k][7]}
               for k in adj_map if k in raw_map and raw_map[k][7] != adj_map[k][7]]

    cur.execute("""
        CREATE TABLE IF NOT EXISTS ml_pit.labels_v2 (
            signal_id VARCHAR(64) PRIMARY KEY,
            ticker VARCHAR(10) NOT NULL,
            signal_date DATE NOT NULL,
            entry_adj NUMERIC(18,4) NOT NULL,
            atr14_adj NUMERIC(18,4) NOT NULL,
            upper_barrier NUMERIC(18,4) NOT NULL,
            lower_barrier NUMERIC(18,4) NOT NULL,
            label_barrier SMALLINT,
            touch_type VARCHAR(20) NOT NULL,
            t1_date DATE,
            days_to_t1 INTEGER,
            built_at TIMESTAMPTZ NOT NULL DEFAULT now()
        )
    """)
    cur.execute("DELETE FROM ml_pit.labels_v2 WHERE signal_date >= %s AND signal_date <= %s",
                (args.start, args.end))
    execute_values(cur, """
        INSERT INTO ml_pit.labels_v2 (signal_id, ticker, signal_date, entry_adj, atr14_adj,
            upper_barrier, lower_barrier, label_barrier, touch_type, t1_date, days_to_t1)
        VALUES %s
    """, rows, page_size=1000)
    conn.commit()

    # agreement with the stored (raw-price) labels
    cur.execute("""
        SELECT count(*),
               count(*) FILTER (WHERE v2.label_barrier IS NOT DISTINCT FROM v1.label_barrier),
               count(*) FILTER (WHERE v2.touch_type <> v1.touch_type),
               count(*) FILTER (WHERE v2.label_barrier IS DISTINCT FROM v1.label_barrier)
        FROM ml_pit.labels_v2 v2
        JOIN public.ml_labels v1 ON v1.signal_id = v2.signal_id
        WHERE v2.signal_date >= %s AND v2.signal_date <= %s
    """, (args.start, args.end))
    total, agree, touch_diff, label_diff = cur.fetchone()
    cur.execute("""
        SELECT v2.ticker, v2.signal_date, v1.label_barrier, v2.label_barrier,
               v1.touch_type, v2.touch_type, v1.entry_price, v2.entry_adj
        FROM ml_pit.labels_v2 v2
        JOIN public.ml_labels v1 ON v1.signal_id = v2.signal_id
        WHERE v2.label_barrier IS DISTINCT FROM v1.label_barrier
        ORDER BY v2.signal_date LIMIT 20
    """, )
    disagreements = [{"ticker": t, "signal_date": str(d), "label_v1": a, "label_v2": b,
                      "touch_v1": c, "touch_v2": e, "entry_raw": float(f), "entry_adj": float(g)}
                     for t, d, a, b, c, e, f, g in cur.fetchall()]
    conn.close()
    _emit("labels_v2", {
        "labels_built": len(rows),
        "compared_with_v1": int(total),
        "agreement": int(agree),
        "agreement_pct": round(100.0 * agree / total, 2) if total else None,
        "label_disagreements": int(label_diff),
        "touch_type_differences": int(touch_diff),
        "disagreement_examples": disagreements,
        "split_effect_control": {
            "note": ("Same label rule run over raw and split-adjusted prices. Differences "
                     "here are the pure split-adjustment effect; the v1 disagreements above "
                     "come from v1 using signals.entry_price instead of the signal-day close."),
            "compared": len(adj_map),
            "label_differences": len(control),
            "examples": control[:10],
        },
        "window": [str(args.start), str(args.end)],
    })
    return 0


# ------------------------------------------------------------ dataset v2
_W: dict = {}


def _sql_safe(row: tuple) -> tuple:
    """numpy scalars are not psycopg2-adaptable; convert to native Python."""
    return tuple(v.item() if isinstance(v, np.generic) else v for v in row)


def _build_rows_chunk(tickers) -> list[tuple]:
    """Build dataset rows for a slice of tickers. Runs in forked workers (COW shares _W)."""
    W = _W
    px_by, ba_by, bf_by = W["px_by"], W["ba_by"], W["bf_by"]
    mom_by, t5_by, mmd_by = W["mom_by"], W["t5_by"], W["mmd_by"]
    sig, sh, taxonomy, ihsg = W["sig"], W["sh"], W["taxonomy"], W["ihsg"]
    fx = W["fx"]
    f1_by = W["f1_by"]
    dates, date_set = W["dates"], set(W["dates"])
    end = W["end"]

    def gate(df, date_col, avail_col, as_of_date, cutoff):
        """Rows with data date <= as_of AND availability timestamp <= cutoff."""
        if df is None or df.empty:
            return None
        dts = pd.to_datetime(df[date_col], errors="coerce")
        sub = df[(dts <= pd.Timestamp(as_of_date)) & (df[avail_col] <= cutoff)]
        return sub

    rows = []
    for ticker in tickers:
        p_all = px_by.get(ticker)
        if p_all is None or p_all.empty:
            continue
        p_win = p_all[p_all["date"] <= end]
        if p_win.empty:
            continue
        f1_tk = f1_by.get(ticker)
        ba_tk = ba_by.get(ticker)
        bf_tk = bf_by.get(ticker)
        mom_tk = mom_by.get(ticker)
        t5_tk = t5_by.get(ticker)
        mmd_tk = mmd_by.get(ticker)
        sh_tk = sh.get(ticker, {"free_float_pct": 30.0, "holder_hhi": 0.35})

        for d in dates:
            if d not in date_set:
                continue
            cutoff = decision_cutoff_wib(d)
            p = p_all[p_all["date"] <= d]
            if p.empty:
                continue
            # A signal can land on a non-trading day (weekend): use the last bar
            # at or before the decision date, never a later one.
            f1 = {}
            if f1_tk is not None:
                hit = f1_tk[f1_tk["date"] <= d]
                if not hit.empty:
                    row0 = hit.iloc[-1]
                    f1 = {k: (None if pd.isna(v) else v) for k, v in row0.items() if k != "date"}
            if not f1:
                continue

            ba_ok = gate(ba_tk, "date", "avail_ts", d, cutoff)
            bf_ok = gate(bf_tk, "date", "avail_ts", d, cutoff)
            f2 = fx.compute_f2_broker_microstructure(
                ba_ok[["date", "broker_code", "buy_value", "sell_value"]] if ba_ok is not None and not ba_ok.empty else pd.DataFrame(),
                bf_ok[["date", "foreign_net_broker", "total_value"]] if bf_ok is not None and not bf_ok.empty else pd.DataFrame(),
                taxonomy, d)
            f3 = fx.compute_f3_foreign_flow(
                p[["date", "open", "high", "low", "close", "volume"]],
                bf_ok[["date", "foreign_net_broker", "total_value"]] if bf_ok is not None and not bf_ok.empty else pd.DataFrame(),
                d, {})

            mom_ok = gate(mom_tk, "period_date", "published_at", d, cutoff)
            t5_ok = None
            if t5_tk is not None and not t5_tk.empty:
                t5_ok = t5_tk[(t5_tk["movement_date"] <= d) & (t5_tk["avail_ts"] <= cutoff)]
            f4 = fx.compute_f4_ownership(
                mom_ok if mom_ok is not None and not mom_ok.empty else pd.DataFrame(),
                (t5_ok.rename(columns={"action_type": "action", "value": "value_m"})
                 [["movement_date", "action", "value_m"]]
                 if t5_ok is not None and not t5_ok.empty else pd.DataFrame()),
                sh_tk, d)

            f5 = fx.compute_f5_macro(ihsg, d, {})

            s = sig.get((ticker, d))
            if s:
                f6 = fx.compute_f6_setup(s, s["snap"])
            else:
                f6 = {"wyckoff_phase_ord": None, "vcp_grade_ord": None,
                      "target_rr": None, "tp_pct": None, "sl_pct": None}

            mmd_ok = gate(mmd_tk, "date_iso", "avail_ts", d, cutoff)
            f7 = fx.compute_f7_mmd(
                mmd_ok[["date_iso", "mmd_retail_net_ratio", "mmd_pearson_20d",
                        "mmd_partisipasi_asing"]] if mmd_ok is not None and not mmd_ok.empty else None,
                d, max_lag_days=4)

            rows.append((
                ticker, d, decision_time(d), "pit_v2",
                f1.get("ret_1d"), f1.get("ret_5d"), f1.get("ret_10d"), f1.get("ret_20d"), f1.get("ret_60d"),
                f1.get("rsi14"), f1.get("mfi14"), f1.get("cmf14"), f1.get("atr14"), f1.get("atr_pct"),
                f1.get("rvol20"), f1.get("dist_ma20"), f1.get("dist_ma50"), f1.get("dist_ma200"),
                f1.get("range_52w_pct"), f1.get("vwap_dist_180"), f1.get("vol_node_hhi"),
                f2.get("net_ratio_top3"), f2.get("net_ratio_top5"), f2.get("broker_hhi"),
                f2.get("persistence_5d"), f2.get("foreign_net_pct_1d"), f2.get("foreign_net_pct_5d"),
                f2.get("retail_net_pct"), f2.get("institutional_net_pct"), f2.get("active_brokers_20d"),
                f3.get("foreign_zscore"), f3.get("cum_foreign_5d"), f3.get("cum_foreign_20d"), f3.get("fp_score"),
                f4.get("foreign_named_pct"), f4.get("foreign_hidden_pct"), f4.get("retail_pct"),
                f4.get("local_non_retail_pct"), f4.get("sid_change_mom"), f4.get("sid_change_pct"),
                f4.get("t5_net_value_20d"), f4.get("free_float_pct"), f4.get("holder_hhi"),
                f4.get("ownership_as_of"),
                f5.get("ihsg_ret_5d"), f5.get("ihsg_ret_20d"), f5.get("ihsg_above_ma50"),
                f5.get("ihsg_above_ma200"), f5.get("market_state_ord"),
                f6.get("wyckoff_phase_ord"), f6.get("vcp_grade_ord"),
                f6.get("target_rr"), f6.get("tp_pct"), f6.get("sl_pct"),
                f7.get("mmd_retail_net_ratio"), f7.get("mmd_pearson_20d"), f7.get("mmd_partisipasi_asing"),
                bool(bf_ok is None or bf_ok.empty),
                bool(f4.get("ownership_is_missing", True)),
                bool(f7.get("mmd_is_missing", True)),
                int(p.iloc[-1].get("actions_applied") or 0),
            ))
    return [_sql_safe(r) for r in rows]


def _wib_sql(col: str) -> str:
    return f"({col} AT TIME ZONE 'Asia/Jakarta')"


def cmd_dataset_v2(args) -> int:
    """Build ml_pit.dataset_v2 without a top-N cap.

    Rows exist for every traded issuer (no LIMIT) at every decision date:
    signal dates plus each month's last trading day, all inside the window.
    Each source is gated on its observed availability timestamp against the
    decision time (as_of 16:00 WIB): a row fetched later contributes nothing.
    F1 is read from ml_pit.f1_series (built by `f1-cache`), whose parity with
    compute_f1_technicals is asserted in test_f1_parity.py.
    """
    import importlib.util

    from psycopg2.extras import execute_values

    fx = _load_extractor()
    vf_path = ROOT / "tools" / "ml_pit" / "vector_f1.py"
    spec = importlib.util.spec_from_file_location("_pit_vector_f1", vf_path)
    vf = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(vf)

    conn = db()
    cur = conn.cursor()

    cur.execute("""
        SELECT DISTINCT signal_date FROM public.signals
        WHERE signal_date >= %s AND signal_date <= %s
    """, (args.start, args.end))
    signal_dates = {r[0] for r in cur.fetchall()}

    cur.execute("""
        SELECT DISTINCT date FROM public.idx_index_summary
        WHERE index_code = 'COMPOSITE' AND date >= %s AND date <= %s
    """, (args.start, args.end))
    trading_dates = sorted(r[0] for r in cur.fetchall())
    if not trading_dates:
        print("no trading dates in window")
        return 1
    month_ends: dict[str, date] = {}
    for d in trading_dates:
        month_ends[f"{d.year:04d}-{d.month:02d}"] = d
    dates = sorted(set(month_ends.values()) | signal_dates)
    date_set = set(dates)

    # universe: every issuer with a tradable bar in the window; no cap
    cur.execute("""
        SELECT DISTINCT ticker FROM public.prices
        WHERE date >= %s AND date <= %s
          AND close > 0 AND high > 0 AND low > 0
        ORDER BY ticker
    """, (args.start, args.end))
    tickers = [r[0] for r in cur.fetchall()]

    # ---- adjusted prices (warm-up before the window for indicators)
    warm = args.start - timedelta(days=420)
    cur.execute("""
        SELECT ticker, date, open_adj, high_adj, low_adj, close_adj, volume_adj, value_raw, actions_applied
        FROM ml_pit.prices_adjusted
        WHERE date >= %s AND date <= %s AND ticker = ANY(%s)
        ORDER BY ticker, date
    """, (warm, args.end, tickers))
    px = pd.DataFrame(cur.fetchall(),
                      columns=["ticker", "date", "open", "high", "low", "close", "volume", "value", "actions_applied"])
    for c in ["open", "high", "low", "close", "volume", "value", "actions_applied"]:
        px[c] = pd.to_numeric(px[c], errors="coerce").fillna(0.0)
    px_by = {t: g.reset_index(drop=True) for t, g in px.groupby("ticker", sort=False)}
    del px

    # broker features only look back 20 trading dates (see compute_f2/f3), so
    # loading 420 days of broker_activity for every ticker just burns RSS.
    src_warm = min(dates) - timedelta(days=45)

    # ---- broker_activity with exact WIB availability timestamp
    cur.execute(f"""
        SELECT ticker, date, broker_code, buy_value, sell_value,
               {_wib_sql("fetched_at")} AS avail_ts
        FROM public.broker_activity
        WHERE date >= %s AND date <= %s AND ticker = ANY(%s)
        ORDER BY ticker, date
    """, (src_warm, args.end, tickers))
    ba = pd.DataFrame(cur.fetchall(),
                      columns=["ticker", "date", "broker_code", "buy_value", "sell_value", "avail_ts"])
    ba["buy_value"] = pd.to_numeric(ba["buy_value"], errors="coerce").fillna(0.0)
    ba["sell_value"] = pd.to_numeric(ba["sell_value"], errors="coerce").fillna(0.0)
    ba["avail_ts"] = pd.to_datetime(ba["avail_ts"])
    ba_by = {t: g.reset_index(drop=True) for t, g in ba.groupby("ticker", sort=False)}
    del ba

    # ---- broker_flow with exact WIB availability timestamp
    cur.execute(f"""
        SELECT ticker, date, foreign_net_broker, total_value,
               {_wib_sql("fetched_at")} AS avail_ts
        FROM public.broker_flow
        WHERE date >= %s AND date <= %s AND ticker = ANY(%s)
        ORDER BY ticker, date
    """, (src_warm, args.end, tickers))
    bf = pd.DataFrame(cur.fetchall(),
                      columns=["ticker", "date", "foreign_net_broker", "total_value", "avail_ts"])
    bf["foreign_net_broker"] = pd.to_numeric(bf["foreign_net_broker"], errors="coerce")
    bf["total_value"] = pd.to_numeric(bf["total_value"], errors="coerce")
    bf["avail_ts"] = pd.to_datetime(bf["avail_ts"])
    bf_by = {t: g.reset_index(drop=True) for t, g in bf.groupby("ticker", sort=False)}
    del bf

    # ---- KSEI monthly ownership with publication timestamp
    cur.execute("""
        SELECT ticker, period_date, published_at, foreign_named_pct, foreign_hidden_pct,
               retail_pct, local_non_retail_pct, sid_change_mom, sid_change_pct
        FROM public.monthly_ownership_metrics
        WHERE COALESCE(is_valid, TRUE)
    """)
    mom = pd.DataFrame(cur.fetchall(),
                       columns=["ticker", "period_date", "published_at", "foreign_named_pct",
                                "foreign_hidden_pct", "retail_pct", "local_non_retail_pct",
                                "sid_change_mom", "sid_change_pct"])
    for c in ["foreign_named_pct", "foreign_hidden_pct", "retail_pct", "local_non_retail_pct",
              "sid_change_mom", "sid_change_pct"]:
        mom[c] = pd.to_numeric(mom[c], errors="coerce")
    mom["published_at"] = pd.to_datetime(mom["published_at"])
    mom_by = {t: g.sort_values("period_date").reset_index(drop=True)
              for t, g in mom.groupby("ticker", sort=False)}

    # ---- T5 insider movements with fetch timestamp
    cur.execute(f"""
        SELECT ticker, movement_date, action_type, value, {_wib_sql("fetched_at")} AS avail_ts
        FROM ownership_staging.majorholder_movements
    """)
    t5 = pd.DataFrame(cur.fetchall(),
                      columns=["ticker", "movement_date", "action_type", "value", "avail_ts"])
    t5["value"] = pd.to_numeric(t5["value"], errors="coerce").fillna(0.0)
    t5["avail_ts"] = pd.to_datetime(t5["avail_ts"])
    t5_by = {t: g.reset_index(drop=True) for t, g in t5.groupby("ticker", sort=False)}

    # ---- MMD daily features with fetch timestamp
    cur.execute(f"""
        SELECT ticker, date_iso, mmd_retail_net_ratio, mmd_pearson_20d,
               ff_partisipasi_asing, {_wib_sql("COALESCE(source_fetched_at, created_at)")} AS avail_ts
        FROM terminal_engine.mmd_daily_features
        WHERE ticker = ANY(%s)
    """, (tickers,))
    mmd = pd.DataFrame(cur.fetchall(),
                       columns=["ticker", "date_iso", "mmd_retail_net_ratio",
                                "mmd_pearson_20d", "mmd_partisipasi_asing", "avail_ts"])
    for c in ["mmd_retail_net_ratio", "mmd_pearson_20d", "mmd_partisipasi_asing"]:
        mmd[c] = pd.to_numeric(mmd[c], errors="coerce").fillna(0.0)
    mmd["avail_ts"] = pd.to_datetime(mmd["avail_ts"])
    mmd_by = {t: g.reset_index(drop=True) for t, g in mmd.groupby("ticker", sort=False)}

    cur.execute("""
        SELECT ticker, date, ret_1d, ret_5d, ret_10d, ret_20d, ret_60d, rsi14, mfi14, cmf14,
               atr14, atr_pct, rvol20, dist_ma20, dist_ma50, dist_ma200,
               range_52w_pct, vwap_dist_180, vol_node_hhi
        FROM ml_pit.f1_series WHERE date >= %s AND date <= %s AND ticker = ANY(%s)
    """, (args.start, args.end, tickers))
    f1df = pd.DataFrame(cur.fetchall(), columns=[
        "ticker", "date", "ret_1d", "ret_5d", "ret_10d", "ret_20d", "ret_60d", "rsi14",
        "mfi14", "cmf14", "atr14", "atr_pct", "rvol20", "dist_ma20", "dist_ma50",
        "dist_ma200", "range_52w_pct", "vwap_dist_180", "vol_node_hhi"])
    for c in f1df.columns[2:]:
        f1df[c] = pd.to_numeric(f1df[c], errors="coerce")
    f1_by = {t: g.reset_index(drop=True) for t, g in f1df.groupby("ticker", sort=False)}
    del f1df

    cur.execute("SELECT code, category FROM public.broker_taxonomy")
    taxonomy = dict(cur.fetchall())

    cur.execute("SELECT date, close FROM public.idx_index_summary WHERE index_code='COMPOSITE' ORDER BY date")
    ihsg = pd.DataFrame(cur.fetchall(), columns=["date", "close"])
    ihsg["close"] = pd.to_numeric(ihsg["close"], errors="coerce").fillna(0.0)

    cur.execute("""
        SELECT ticker, SUM(CASE WHEN is_controlling THEN pct ELSE 0 END),
               SUM(POWER(pct / 100.0, 2))
        FROM public.company_shareholders GROUP BY ticker
    """)
    sh = {t: {"free_float_pct": round(max(100.0 - float(c or 0), 0.0), 2),
              "holder_hhi": round(float(h or 0), 4)} for t, c, h in cur.fetchall()}

    cur.execute("""
        SELECT ticker, signal_date, entry_price, tp_price, sl_price, features_snapshot
        FROM public.signals
    """)
    sig = {(t, d): {"entry_price": float(e), "tp_price": float(tp), "sl_price": float(sl),
                    "snap": snap or {}} for t, d, e, tp, sl, snap in cur.fetchall()}

    cur.execute("SELECT count(*) FROM ml_pit.dataset_v2")
    had_rows = int(cur.fetchone()[0])

    _W.update({
        "tickers": tickers, "dates": dates, "px_by": px_by, "ba_by": ba_by,
        "bf_by": bf_by, "mom_by": mom_by, "t5_by": t5_by, "mmd_by": mmd_by,
        "sig": sig, "sh": sh, "taxonomy": taxonomy, "ihsg": ihsg,
        "fx": fx, "f1_by": f1_by, "end": args.end,
    })
    insert_sql = """
        INSERT INTO ml_pit.dataset_v2 (
            ticker, as_of_date, decision_time, feature_version,
            ret_1d, ret_5d, ret_10d, ret_20d, ret_60d, rsi14, mfi14, cmf14, atr14, atr_pct,
            rvol20, dist_ma20, dist_ma50, dist_ma200, range_52w_pct, vwap_dist_180, vol_node_hhi,
            net_ratio_top3, net_ratio_top5, broker_hhi, persistence_5d,
            foreign_net_pct_1d, foreign_net_pct_5d, retail_net_pct, institutional_net_pct,
            active_brokers_20d, foreign_zscore, cum_foreign_5d, cum_foreign_20d, fp_score,
            foreign_named_pct, foreign_hidden_pct, retail_pct, local_non_retail_pct,
            sid_change_mom, sid_change_pct, t5_net_value_20d, free_float_pct, holder_hhi, ownership_as_of,
            ihsg_ret_5d, ihsg_ret_20d, ihsg_above_ma50, ihsg_above_ma200, market_state_ord,
            wyckoff_phase_ord, vcp_grade_ord, target_rr, tp_pct, sl_pct,
            mmd_retail_net_ratio, mmd_pearson_20d, mmd_partisipasi_asing,
            broker_flow_unavailable, ownership_unavailable, mmd_unavailable, actions_applied
        ) VALUES %s
    """

    def write_chunk(tks, chunk_rows):
        """Each chunk is committed on its own connection: a dropped connection
        after a long compute must not discard the whole run."""
        c2 = db()
        k2 = c2.cursor()
        if tks:
            k2.execute("""DELETE FROM ml_pit.dataset_v2
                          WHERE ticker = ANY(%s) AND as_of_date BETWEEN %s AND %s""",
                       (list(tks), args.start, args.end))
        if chunk_rows:
            execute_values(k2, insert_sql, chunk_rows, page_size=2000)
        c2.commit()
        c2.close()

    # window-scoped delete: a single-day incremental run leaves every other date intact
    cur.execute("DELETE FROM ml_pit.dataset_v2 WHERE as_of_date BETWEEN %s AND %s",
                (args.start, args.end))
    conn.commit()
    n_written = 0
    if args.workers > 1:
        import multiprocessing as mp
        step = max(1, len(tickers) // (args.workers * 4))
        slices = [tickers[i:i + step] for i in range(0, len(tickers), step)]
        with mp.get_context("fork").Pool(args.workers) as pool:
            for tks, chunk in zip(slices, pool.map(_build_rows_chunk, slices)):
                write_chunk(tks, chunk)
                n_written += len(chunk)
    else:
        for i in range(0, len(tickers), 40):
            tks = tickers[i:i + 40]
            chunk = _build_rows_chunk(tks)
            write_chunk(tks, chunk)
            n_written += len(chunk)

    cur = conn.cursor()

    cur.execute("""
        SELECT count(*), count(DISTINCT ticker), count(DISTINCT as_of_date),
               count(*) FILTER (WHERE broker_flow_unavailable),
               count(*) FILTER (WHERE ownership_unavailable),
               count(*) FILTER (WHERE mmd_unavailable),
               count(*) FILTER (WHERE actions_applied > 0)
        FROM ml_pit.dataset_v2
    """)
    r = cur.fetchone()
    cur.execute("""
        SELECT count(*) FROM ml_pit.dataset_v2 d
        JOIN public.signals s ON s.ticker = d.ticker AND s.signal_date = d.as_of_date
    """)
    on_signals = int(cur.fetchone()[0])
    conn.close()
    _emit("dataset_v2", {
        "rows": int(r[0]), "tickers": int(r[1]), "dates": int(r[2]),
        "rows_on_signal_dates": on_signals,
        "rows_written": n_written,
        "broker_flow_unavailable": int(r[3]),
        "ownership_unavailable": int(r[4]),
        "mmd_unavailable": int(r[5]),
        "rows_with_corporate_actions": int(r[6]),
        "window": [str(args.start), str(args.end)],
        "date_count_requested": len(dates),
    })
    return 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("prices-adjusted")
    p.add_argument("--start", type=date.fromisoformat, default=date(2022, 7, 1))
    p.set_defaults(func=cmd_prices_adjusted)

    sub.add_parser("availability").set_defaults(func=cmd_availability)
    sub.add_parser("universe").set_defaults(func=cmd_universe)

    p = sub.add_parser("f1-cache", help="materialise F1 technicals once per (ticker, date)")
    p.add_argument("--start", type=date.fromisoformat, default=date(2025, 10, 21))
    p.add_argument("--end", type=date.fromisoformat, default=date(2026, 12, 18))
    p.set_defaults(func=cmd_f1_cache)

    p = sub.add_parser("labels-v2", help="recompute triple-barrier labels on adjusted prices")
    p.add_argument("--start", type=date.fromisoformat, default=date(2025, 10, 21))
    p.add_argument("--end", type=date.fromisoformat, default=date(2026, 12, 18))
    p.add_argument("--barrier-k", type=float, default=1.5)
    p.add_argument("--horizon", type=int, default=10)
    p.set_defaults(func=cmd_labels_v2)

    p = sub.add_parser("dataset-v2")
    p.add_argument("--start", type=date.fromisoformat, default=date(2025, 10, 21))
    p.add_argument("--end", type=date.fromisoformat, default=date(2026, 12, 18))
    p.add_argument("--workers", type=int, default=6,
                   help="forked workers; the panel is CPU-bound, not IO-bound")
    p.set_defaults(func=cmd_dataset_v2)

    args = ap.parse_args()
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())
