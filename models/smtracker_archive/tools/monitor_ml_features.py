#!/usr/bin/env python3
"""
SMtracker ML Feature & Health Monitoring Engine
=============================================================================
Implementasi sistem monitoring operasional ML (POIN 5 Blueprint):
1. Verifikasi Null Rate per fitur pada populasi recent (20 hari perdagangan
   terakhir) terhadap ambang batas (default 10%).
2. Perhitungan Population Stability Index (PSI) per fitur (ambang batas 0.20).
3. Deteksi Feature Drift & degradasi integritas data.
4. Pelacakan Rolling Expectancy (20 trade terakhir) & Umur Model (> 95 hari).
5. Pencatatan log terstruktur ke PostgreSQL public.ml_feature_monitoring_logs.
6. Opsional: Notifikasi Telegram melalui modul bot bawaan jika ada pelanggaran.

Kontrak CLI:
- Exit Code 0: Semua fitur sehat (dalam ambang batas).
- Exit Code 1: Ditemukan peringatan (null rate tinggi, drift terdeteksi, atau expectancy negatif).
- Exit Code 2: Kesalahan teknis/koneksi database.
"""

from __future__ import annotations

import argparse
import json
import logging
import os
import sys
from datetime import date, datetime, timedelta
from pathlib import Path
from typing import Any

import numpy as np
import pandas as pd
import psycopg2
from dotenv import load_dotenv

_ROOT = Path(__file__).resolve().parent.parent
_SRC = _ROOT / "src"
if str(_SRC) not in sys.path:
    sys.path.insert(0, str(_SRC))
if str(_ROOT) not in sys.path:
    sys.path.insert(0, str(_ROOT))

load_dotenv(_ROOT / ".env")

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
    datefmt="%H:%M:%S",
)
logger = logging.getLogger("SMtracker.FeatureMonitor")

MONITOR_EXIT_OK: int = 0
MONITOR_EXIT_WARN: int = 1
MONITOR_EXIT_ERR: int = 2


def get_db_connection():
    """Membuka koneksi PostgreSQL bandarmology."""
    return psycopg2.connect(
        host=os.getenv("DB_HOST", "localhost"),
        port=os.getenv("DB_PORT", "5432"),
        dbname=os.getenv("DB_NAME", "bandarmology"),
        user=os.getenv("DB_USER", "postgres"),
        password=os.getenv("DB_PASSWORD", ""),
    )


def calculate_psi(baseline: np.ndarray, current: np.ndarray, n_bins: int = 10) -> float:
    """
    Menghitung Population Stability Index (PSI):
    PSI = sum((Actual% - Expected%) * ln(Actual% / Expected%))
    Mendukung fitur kontinu, fitur zero-inflated/sparse, dan fitur biner/ordinal.
    """
    b_arr = np.asarray(baseline, dtype=float)
    c_arr = np.asarray(current, dtype=float)
    b = b_arr[~np.isnan(b_arr)]
    c = c_arr[~np.isnan(c_arr)]
    if len(b) < 10 or len(c) < 10:
        return 0.0

    eps = 1e-4
    unique_vals = np.unique(np.concatenate([b, c]))

    # Fitur biner / boolean / ordinal kardinalitas rendah
    if len(unique_vals) <= n_bins:
        if len(unique_vals) < 2:
            return 0.0
        b_counts = np.array([np.sum(b == v) for v in unique_vals], dtype=float)
        c_counts = np.array([np.sum(c == v) for v in unique_vals], dtype=float)
    else:
        quantiles = np.linspace(0, 100, n_bins + 1)
        bin_edges = np.unique(np.percentile(b, quantiles))
        if len(bin_edges) < 2:
            # Baseline konstan tetapi current bergeser
            ref = b[0]
            b_counts = np.array([np.sum(b == ref), np.sum(b != ref)], dtype=float)
            c_counts = np.array([np.sum(c == ref), np.sum(c != ref)], dtype=float)
        else:
            edges = np.concatenate(([-np.inf], bin_edges[1:-1], [np.inf]))
            b_counts, _ = np.histogram(b, bins=edges)
            c_counts, _ = np.histogram(c, bins=edges)

    b_prop = (b_counts + eps) / (len(b) + eps * len(b_counts))
    c_prop = (c_counts + eps) / (len(c) + eps * len(c_counts))

    psi = np.sum((c_prop - b_prop) * np.log(c_prop / b_prop))
    return float(psi)


def load_registry_and_features() -> tuple[list[dict[str, Any]], pd.DataFrame, pd.DataFrame]:
    """
    Memuat metadata fitur dari ml_feature_registry, tabel ml_features, dan tabel ml_labels.
    """
    conn = get_db_connection()
    cur = conn.cursor()

    cur.execute("""
        SELECT feature_name, group_name, source_table, owner, null_threshold, psi_threshold, is_active
        FROM public.ml_feature_registry
        ORDER BY group_name, feature_name
    """)
    registry = [
        {
            "feature_name": r[0],
            "group_name": r[1],
            "source_table": r[2],
            "owner": r[3],
            "null_threshold": float(r[4]),
            "psi_threshold": float(r[5]),
            "is_active": bool(r[6]),
        }
        for r in cur.fetchall()
    ]

    features_df = pd.read_sql("SELECT * FROM public.ml_features ORDER BY as_of_date", conn)
    labels_df = pd.read_sql("SELECT * FROM public.ml_labels ORDER BY signal_date", conn)

    conn.close()
    return registry, features_df, labels_df


def get_latest_model_info() -> dict[str, Any]:
    """Mengambil status model terbaru dari public.ml_model_registry."""
    conn = get_db_connection()
    cur = conn.cursor()
    cur.execute("""
        SELECT version, trained_at, gate_status, is_active
        FROM public.ml_model_registry
        ORDER BY trained_at DESC
        LIMIT 1
    """)
    row = cur.fetchone()
    conn.close()

    if not row:
        return {"version": "none", "trained_at": None, "age_days": 999, "gate_status": "NONE"}

    trained_at = row[1]
    age_days = (datetime.now(trained_at.tzinfo) - trained_at).days if trained_at else 999
    return {
        "version": row[0],
        "trained_at": trained_at.isoformat() if trained_at else None,
        "age_days": age_days,
        "gate_status": row[2],
        "is_active": row[3],
    }


def compute_rolling_expectancy(labels_df: pd.DataFrame, window: int = 20, friction: float = 0.0060) -> float:
    """Menghitung rolling net expectancy dari N trade terakhir yang sudah selesai."""
    closed = labels_df[labels_df["touch_type"] != "IN_FLIGHT"].copy()
    if len(closed) == 0:
        return 0.0

    recent = closed.tail(window)
    returns = []
    for _, row in recent.iterrows():
        tt = row.get("touch_type")
        ep = float(row.get("entry_price") or 0.0)
        up = float(row.get("upper_barrier") or 0.0)
        lp = float(row.get("lower_barrier") or 0.0)
        ret10 = float(row.get("return_10d") or 0.0) / 100.0

        if ep > 0:
            if tt == "UPPER":
                returns.append((up - ep) / ep)
            elif tt in ("LOWER", "BOTH_LOWER"):
                returns.append((lp - ep) / ep)
            else:
                returns.append(ret10)

    if not returns:
        return 0.0

    net_returns = np.array(returns) - friction
    return float(np.mean(net_returns))


def send_monitor_alert(
    summary: str,
    warning_messages: list[str],
    null_violations: list[dict[str, Any]],
    psi_violations: list[dict[str, Any]],
) -> bool:
    """Kirim ringkasan peringatan ke Telegram (topik stats & audit)."""
    try:
        import telegram_bot

        lines = [
            "🚨 <b>ML FEATURE MONITOR — WARNING</b>",
            summary,
        ]
        if warning_messages:
            lines.extend(f"• {msg}" for msg in warning_messages[:6])
        if null_violations:
            top = ", ".join(item["feature"] for item in null_violations[:5])
            lines.append(f"Null rate: {top}")
        if psi_violations:
            top = ", ".join(item["feature"] for item in psi_violations[:5])
            lines.append(f"PSI drift: {top}")
        return telegram_bot.send_message("\n".join(lines), topic="stats_audit")
    except Exception as exc:  # notifikasi tidak boleh menggagalkan monitoring
        logger.warning(f"⚠️ Gagal mengirim alert Telegram: {exc}")
        return False


def run_feature_health_check(
    as_of: date | None = None, notify: bool = False
) -> tuple[dict[str, Any], int]:
    """
    Menjalankan pemeriksaan komprehensif atas:
    - Null rate per fitur
    - Drift (PSI) per fitur (20 hari terakhir vs baseline sebelumnya)
    - Umur model
    - Rolling expectancy
    """
    registry, features_df, labels_df = load_registry_and_features()
    if features_df.empty:
        logger.warning("Tabel public.ml_features kosong. Pemeriksaan tidak dapat dilanjutkan.")
        return {}, MONITOR_EXIT_WARN

    # Terapkan filter --as-of secara ketat point-in-time bila diberikan
    if as_of is not None:
        feat_dates = pd.to_datetime(features_df["as_of_date"]).dt.date
        features_df = features_df[feat_dates <= as_of].copy()
        if not labels_df.empty:
            sig_dates = pd.to_datetime(labels_df["signal_date"]).dt.date
            labels_mask = sig_dates <= as_of
            if "t1_date" in labels_df.columns:
                t1_dates = pd.to_datetime(labels_df["t1_date"], errors="coerce").dt.date
                labels_mask = labels_mask & (t1_dates.isna() | (t1_dates <= as_of))
            labels_df = labels_df[labels_mask].copy()

    total_signals = len(features_df)
    if total_signals == 0:
        logger.warning("Tabel public.ml_features kosong untuk filter as_of. Pemeriksaan tidak dapat dilanjutkan.")
        return {}, MONITOR_EXIT_WARN

    as_of_date = as_of or pd.to_datetime(features_df["as_of_date"]).dt.date.max()
    logger.info(f"🔍 Menjalankan ML Health Monitor as_of {as_of_date} (Total: {total_signals} baris)")

    # Pisahkan populasi baseline vs recent (20 hari perdagangan terakhir)
    dates_sorted = sorted(features_df["as_of_date"].unique())
    cutoff_idx = max(0, len(dates_sorted) - 20)
    cutoff_date = dates_sorted[cutoff_idx]

    baseline_df = features_df[features_df["as_of_date"] < cutoff_date]
    recent_df = features_df[features_df["as_of_date"] >= cutoff_date]

    null_violations: list[dict[str, Any]] = []
    psi_violations: list[dict[str, Any]] = []

    for item in registry:
        col = item["feature_name"]
        if col not in features_df.columns:
            null_violations.append({
                "feature": col,
                "null_rate": 1.0,
                "threshold": item["null_threshold"],
                "reason": "Kolom tidak ditemukan di ml_features",
            })
            continue

        # Null rate diukur pada populasi recent (20 hari perdagangan terakhir),
        # bukan seluruh histori. Histori memuat periode ketika cakupan tabel
        # sumber belum lengkap (mis. broker_activity sebelum Juli 2026),
        # sehingga null lama akan memicu peringatan selamanya meski data
        # terbaru sehat.
        if recent_df[col].dtype == bool or pd.api.types.is_bool_dtype(recent_df[col]):
            series = recent_df[col].astype(float)
        else:
            series = pd.to_numeric(recent_df[col], errors="coerce")
        null_rate = float(series.isna().mean())
        if null_rate > item["null_threshold"]:
            null_violations.append({
                "feature": col,
                "group": item["group_name"],
                "null_rate": round(null_rate, 4),
                "threshold": item["null_threshold"],
            })

        # Hitung PSI jika ada populasi baseline dan recent
        if len(baseline_df) >= 10 and len(recent_df) >= 10:
            if baseline_df[col].dtype == bool or pd.api.types.is_bool_dtype(baseline_df[col]):
                b_vals = baseline_df[col].astype(float).to_numpy()
                c_vals = recent_df[col].astype(float).to_numpy()
            else:
                b_vals = pd.to_numeric(baseline_df[col], errors="coerce").to_numpy()
                c_vals = pd.to_numeric(recent_df[col], errors="coerce").to_numpy()
            psi_val = calculate_psi(b_vals, c_vals, n_bins=10)
            if psi_val > item["psi_threshold"]:
                psi_violations.append({
                    "feature": col,
                    "group": item["group_name"],
                    "psi": round(psi_val, 4),
                    "threshold": item["psi_threshold"],
                })

    model_info = get_latest_model_info()
    model_age_days = model_info["age_days"]
    rolling_exp = compute_rolling_expectancy(labels_df, window=20)

    alert_triggered = False
    warning_messages: list[str] = []

    if null_violations:
        alert_triggered = True
        warning_messages.append(f"{len(null_violations)} fitur melanggar null rate threshold.")

    if psi_violations:
        alert_triggered = True
        warning_messages.append(f"{len(psi_violations)} fitur mengalami data drift (PSI > threshold).")

    if model_age_days > 95:
        alert_triggered = True
        warning_messages.append(f"Umur model ({model_age_days} hari) melebihi batas 95 hari. Wajib retrain.")

    if rolling_exp < 0.0:
        alert_triggered = True
        warning_messages.append(f"Rolling expectancy 20 trade negatif: {rolling_exp*100:.2f}%.")

    summary = (
        f"Health Status: {'WARNING' if alert_triggered else 'HEALTHY'} | "
        f"Null Violations: {len(null_violations)} | PSI Drift Violations: {len(psi_violations)} | "
        f"Rolling Exp (20): {rolling_exp*100:+.2f}% | Model Age: {model_age_days}d"
    )

    log_entry = {
        "as_of_date": as_of_date,
        "total_signals": total_signals,
        "recent_signals": len(recent_df),
        "null_rate_violations": null_violations,
        "psi_drift_violations": psi_violations,
        "model_age_days": model_age_days,
        "rolling_expectancy_20": round(rolling_exp, 6),
        "alert_triggered": alert_triggered,
        "summary": summary,
        "warning_messages": warning_messages,
    }

    # Catat ke PostgreSQL public.ml_feature_monitoring_logs
    conn = get_db_connection()
    cur = conn.cursor()
    cur.execute("""
        INSERT INTO public.ml_feature_monitoring_logs (
            as_of_date, total_signals, recent_signals, null_rate_violations,
            psi_drift_violations, model_age_days, rolling_expectancy_20,
            alert_triggered, summary
        )
        VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s)
    """, (
        as_of_date,
        total_signals,
        len(recent_df),
        json.dumps(null_violations),
        json.dumps(psi_violations),
        model_age_days,
        round(rolling_exp, 6),
        alert_triggered,
        summary,
    ))
    conn.commit()
    conn.close()

    logger.info("=" * 68)
    logger.info("📊 ML FEATURE & HEALTH MONITORING REPORT")
    logger.info("=" * 68)
    logger.info(f"  • Total Fitur Terdaftar   : {len(registry)}")
    logger.info(f"  • Populasi Total Sinyal   : {total_signals} baris")
    logger.info(f"  • Populasi Recent (20d)   : {len(recent_df)} baris")
    logger.info(f"  • Pelanggaran Null Rate   : {len(null_violations)}")
    logger.info(f"  • Fitur Drift (PSI > 0.20): {len(psi_violations)}")
    logger.info(f"  • Rolling Expectancy (20) : {rolling_exp*100:+.2f}%")
    logger.info(f"  • Umur Model Aktif        : {model_age_days} hari (Status: {model_info['gate_status']})")
    logger.info(f"  • Status Keseluruhan      : {'🚨 PERINGATAN' if alert_triggered else '✅ SEHAT'}")
    logger.info("=" * 68)

    if alert_triggered:
        for msg in warning_messages:
            logger.warning(f"  ⚠️ {msg}")
        if notify:
            sent = send_monitor_alert(summary, warning_messages, null_violations, psi_violations)
            logger.info("📱 Alert Telegram terkirim." if sent else "⚠️ Alert Telegram tidak terkirim.")
        return log_entry, MONITOR_EXIT_WARN

    return log_entry, MONITOR_EXIT_OK


def main() -> int:
    parser = argparse.ArgumentParser(description="SMtracker ML Feature & Health Monitoring")
    parser.add_argument("--as-of", type=str, default="", help="Tanggal evaluasi YYYY-MM-DD")
    parser.add_argument("--notify", action="store_true", help="Kirim alert Telegram bila ada pelanggaran")
    args = parser.parse_args()

    as_of = datetime.strptime(args.as_of, "%Y-%m-%d").date() if args.as_of else None
    try:
        _, exit_code = run_feature_health_check(as_of, notify=args.notify)
        return exit_code
    except Exception as exc:
        logger.error(f"❌ Kesalahan fatal dalam monitoring: {exc}")
        return MONITOR_EXIT_ERR


if __name__ == "__main__":
    sys.exit(main())
