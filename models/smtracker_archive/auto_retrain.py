#!/usr/bin/env python3
"""
auto_retrain.py — Automated Retraining Manager & Lifecycle Watcher
===================================================================
Memantau dan mengeksekusi siklus hidup retraining Machine Learning
secara 100% otomatis berdasarkan Standard Operating Procedure (SOP):
1. Pemicu Akumulasi Sampel: delta sinyal closed >= 250 sejak training terakhir.
2. Pemicu Triwulanan: Akhir Kuartal kalender bursa (Maret, Juni, September, Desember).
3. Pemicu Paksa (--force): Override manual untuk eksperimen kuantitatif.

Penggunaan:
    python auto_retrain.py --check          # Hanya cek status pemicu (tanpa eksekusi)
    python auto_retrain.py                  # Evaluasi pemicu, jika terpenuhi jalankan retrain
    python auto_retrain.py --force          # Jalankan pipeline retraining sekarang juga
"""

from __future__ import annotations

import argparse
import json
import shutil
import subprocess
import sys
import tempfile
from datetime import datetime, date
from pathlib import Path
from typing import Any

from sqlalchemy import text

# ── PATH SETUP ──
_ROOT = Path(__file__).resolve().parent
_SRC = _ROOT / "src"
if str(_SRC) not in sys.path:
    sys.path.insert(0, str(_SRC))

from idx_bandarmology import storage
from idx_bandarmology.feature_flags import get_flag
import telegram_bot

METADATA_FILE = _ROOT / "models" / "v2.0" / "model_metadata.json"
LEGACY_METADATA_FILE = _ROOT / "models" / "model_metadata.json"
MODELS_DIR = _ROOT / "models"
MODELS_V2_DIR = _ROOT / "models" / "v2.0"
TRIGGER_NEW_SAMPLES = 250
TRIGGER_MAX_DAYS = 95  # Sekitar 1 kuartal (3 bulan)

# ── KONTRAK EXIT CODE tools/train_v2_models.py (P0-8) ──
TRAIN_EXIT_OK = 0         # model diterima & dipromosikan
TRAIN_EXIT_REJECTED = 3   # ditolak acceptance gate — bukan crash, artifak aktif utuh


def build_train_command(python_bin: str, root: Path = _ROOT) -> list[str]:
    """Perintah retraining kanonik: pipeline v2 (meta-labeling, 53 fitur).

    `train_models.py` adalah pipeline legacy 31 fitur yang membaca parquet v2
    dan gagal `KeyError` karena 18 kolomnya sudah tidak diekspor. Pipeline v2
    membaca langsung `ml_features JOIN ml_labels`, menulis registry, dan
    memakai kontrak exit code yang sama (0 = lulus, 3 = ditolak gate).
    """
    return [
        python_bin,
        str(root / "tools" / "train_v2_models.py"),
        "--output-dir", str(root / "models" / "v2.0"),
    ]


def build_legacy_train_command(python_bin: str, root: Path = _ROOT) -> list[str]:
    """Perintah lama (rusak) — hanya untuk rollback `AUTO_RETRAIN_FIXED=false`."""
    return [
        python_bin,
        str(root / "train_models.py"),
        "--model-type", "all",
        "--calibrate",
        "--export",
    ]


def classify_train_exit(returncode: int) -> str:
    """SUCCESS | REJECTED (acceptance gate) | FAILED (crash / argumen salah)."""
    if returncode == TRAIN_EXIT_OK:
        return "SUCCESS"
    if returncode == TRAIN_EXIT_REJECTED:
        return "REJECTED"
    return "FAILED"


def snapshot_models(models_dir: Path = MODELS_DIR) -> Path | None:
    """Snapshot artifak model aktif sebelum training (dasar rollback otomatis)."""
    if not (models_dir / "model_metadata.json").exists():
        return None
    dest = Path(tempfile.mkdtemp(prefix="smtracker_models_snapshot_"))
    shutil.copytree(models_dir, dest / "models")
    return dest / "models"


def restore_models(snapshot: Path | None, models_dir: Path = MODELS_DIR) -> bool:
    """Pulihkan artifak model dari snapshot. Menolak snapshot yang tidak valid."""
    if snapshot is None or not (snapshot / "model_metadata.json").exists():
        return False
    if models_dir.exists():
        shutil.rmtree(models_dir)
    shutil.copytree(snapshot, models_dir)
    return True


def load_model_metadata() -> dict[str, Any]:
    """Baca metadata model terbaru dari public.ml_model_registry; fallback ke file disk."""
    try:
        q = text("""
            SELECT version, trained_at, train_rows, metrics, gate_status, is_active
            FROM public.ml_model_registry
            WHERE is_active = TRUE OR version LIKE 'v2%'
            ORDER BY is_active DESC, trained_at DESC
            LIMIT 1
        """)
        with storage.engine.connect() as conn:
            row = conn.execute(q).fetchone()
        if row is not None:
            trained_at = row[1].isoformat() if hasattr(row[1], "isoformat") else str(row[1] or "")
            metrics = row[3] if isinstance(row[3], dict) else (json.loads(row[3]) if row[3] else {})
            gate_status = str(row[4] or "UNKNOWN").upper()
            return {
                "model_version": str(row[0]),
                "version": str(row[0]),
                "trained_at": trained_at,
                "created_at": trained_at,
                "n_samples": int(row[2] or 0),
                "gate_status": gate_status,
                "gate_passed": gate_status == "PASS",
                "is_active": bool(row[5]),
                "metrics_oos": metrics,
                "source": "ml_model_registry",
            }
    except Exception as e:
        print(f"⚠️ Gagal membaca public.ml_model_registry ({e}); fallback ke file disk.")

    for path in (METADATA_FILE, LEGACY_METADATA_FILE):
        if not path.exists():
            continue
        try:
            with open(path, "r") as f:
                return json.load(f)
        except Exception as e:
            print(f"⚠️ Gagal membaca {path}: {e}")
    return {}


def get_current_closed_samples() -> int:
    """Hitung total sinyal historis yang sudah selesai (WIN/LOSS/EXPIRED)."""
    q = text("""
        SELECT COUNT(*) 
        FROM signals 
        WHERE status IN ('WIN', 'LOSS', 'EXPIRED')
    """)
    with storage.engine.connect() as conn:
        return int(conn.execute(q).scalar() or 0)


def get_current_directional_samples() -> int:
    """Hitung total sampel terarah (+1/-1) pada ml_labels JOIN ml_features (paritas train_v2_models)."""
    q = text("""
        SELECT COUNT(*)
        FROM ml_features f
        JOIN ml_labels l ON f.ticker = l.ticker AND f.as_of_date = l.signal_date
        WHERE l.touch_type != 'IN_FLIGHT'
          AND l.label_barrier IN (1, -1)
    """)
    with storage.engine.connect() as conn:
        return int(conn.execute(q).scalar() or 0)


def is_end_of_quarter(today: date) -> bool:
    """Cek apakah hari ini berada di minggu terakhir kuartal kalender."""
    # Akhir Maret (Q1), Juni (Q2), September (Q3), Desember (Q4)
    if today.month in (3, 6, 9, 12) and today.day >= 24:
        return True
    return False


def check_concept_drift() -> tuple[bool, str]:
    """
    Deteksi Concept Drift:
    Bandingkan rata-rata predicted win rate dengan realized win rate sinyal 30 hari terakhir.
    """
    q = text("""
        SELECT s.status, ads.ml_win_prob
        FROM signals s
        JOIN analytics_daily_signals ads ON s.ticker = ads.ticker AND s.signal_date = ads.date
        WHERE s.status IN ('WIN', 'LOSS')
          AND s.signal_date >= CURRENT_DATE - INTERVAL '30 days'
          AND ads.ml_win_prob IS NOT NULL
    """)
    try:
        with storage.engine.connect() as conn:
            rows = conn.execute(q).fetchall()
        if len(rows) < 15:
            return False, f"Sampel 30d belum cukup untuk drift test ({len(rows)}/15 sinyal)"

        import numpy as np
        wins = sum(1 for r in rows if r[0] == "WIN")
        realized_wr = (wins / len(rows)) * 100.0
        predicted_wr = float(np.mean([float(r[1]) for r in rows]))

        drift_gap = predicted_wr - realized_wr
        if drift_gap > 20.0:
            return True, f"Concept Drift: Prediksi ({predicted_wr:.1f}%) vs Realisasi ({realized_wr:.1f}%) [Gap: {drift_gap:+.1f}%]"
        return False, f"Normal: Prediksi ({predicted_wr:.1f}%) vs Realisasi ({realized_wr:.1f}%) [Gap: {drift_gap:+.1f}%]"
    except Exception as e:
        return False, f"Gagal evaluasi concept drift: {e}"


def check_feature_drift(meta: dict[str, Any]) -> tuple[bool, list[str]]:
    """
    Deteksi Feature Drift (Data Skew):
    Bandingkan nilai mean fitur 14 hari terakhir pada public.ml_features terhadap baseline
    training (Z > 3.0σ), atau laporkan status PSI terbaru dari ml_feature_monitoring_logs.
    """
    stats = meta.get("feature_stats", {})
    if not stats:
        try:
            q_log = text("""
                SELECT as_of_date, jsonb_array_length(COALESCE(psi_drift_violations, '[]'::jsonb)) AS n_psi
                FROM public.ml_feature_monitoring_logs
                ORDER BY log_id DESC
                LIMIT 1
            """)
            with storage.engine.connect() as conn:
                row = conn.execute(q_log).fetchone()
            if row:
                return False, [f"Info PSI monitor ({row[0]}): {int(row[1] or 0)} fitur drift; baseline feature_stats belum tersedia di metadata"]
        except Exception:
            pass
        return False, ["Baseline feature stats belum tersedia di metadata"]

    stat_key_aliases = {
        "foreign_zscore": ("foreign_zscore", "foreign_zscore"),
        "cmf14": ("cmf14", "cmf"),
        "rsi14": ("rsi14", "rsi"),
        "persistence_5d": ("persistence_5d", "persistence_5d"),
        "atr_pct": ("atr_pct", "atr_pct"),
        "fp_score": ("fp_score", "fp_score"),
        "score": ("score", "composite_score"),
    }
    drift_alerts: list[str] = []

    q_feat = text("""
        SELECT
            AVG(foreign_zscore) AS foreign_zscore,
            AVG(cmf14) AS cmf14,
            AVG(rsi14) AS rsi14,
            AVG(persistence_5d) AS persistence_5d,
            AVG(atr_pct) AS atr_pct,
            AVG(fp_score) AS fp_score
        FROM public.ml_features
        WHERE as_of_date >= (SELECT MAX(as_of_date) FROM public.ml_features) - INTERVAL '14 days'
    """)
    q_score = text("""
        SELECT AVG(composite_score) AS score
        FROM public.analytics_daily_signals
        WHERE date >= (SELECT MAX(date) FROM public.analytics_daily_signals) - INTERVAL '14 days'
    """)
    try:
        with storage.engine.connect() as conn:
            row_feat = conn.execute(q_feat).mappings().first()
            row_score = conn.execute(q_score).mappings().first()
        live_vals: dict[str, Any] = {}
        if row_feat:
            live_vals.update(dict(row_feat))
        if row_score:
            live_vals.update(dict(row_score))
        if not live_vals:
            return False, ["Belum ada data 14 hari terakhir"]

        for live_col, (primary_key, alt_key) in stat_key_aliases.items():
            live_val = live_vals.get(live_col)
            if live_val is None:
                continue
            live_val = float(live_val)
            t_stat = stats.get(primary_key) or stats.get(alt_key)
            if not t_stat or t_stat.get("std", 0) <= 0:
                continue

            t_mean = t_stat["mean"]
            t_std = t_stat["std"]
            z_score = abs(live_val - t_mean) / t_std

            if z_score > 3.0:
                drift_alerts.append(f"{live_col}: Deviasi {z_score:.2f}σ dari baseline (Live: {live_val:.2f}, Train: {t_mean:.2f})")

        return (len(drift_alerts) > 0), drift_alerts
    except Exception as e:
        return False, [f"Gagal evaluasi feature drift: {e}"]


def is_canary_active() -> tuple[bool, str]:
    """Cek apakah fase Canary Exodus sedang aktif untuk melindungi model dari retraining dini."""
    snapshot_file = _ROOT / "docs" / "STATE_SNAPSHOT.json"
    if snapshot_file.exists():
        try:
            with open(snapshot_file, encoding="utf-8") as f:
                data = json.load(f)
            # Mandat 2026-11-05: P1 dan ML retraining sudah didecouple dari Canary Makro
            scope = data.get("scope") or {}
            if scope.get("p1_allowed", False) or data.get("p1_allowed", False):
                return False, "Canary Makro decoupled dari ML retraining (scope.p1_allowed=true)"
            canary = data.get("canary") or {}
            gate = canary.get("gate") or {}
            verdict = canary.get("estimated_verdict_date", {}).get("date", "~2026-12-15")
            if gate.get("overall") == "WAIT":
                sessions = gate.get("sessions_live", 0)
                req = gate.get("sessions_required", 40)
                return True, f"Canary Exodus aktif ({sessions}/{req} sesi, target verdict: {verdict})"
        except Exception:
            pass
    return False, ""


def evaluate_retrain_triggers(force: bool = False) -> dict[str, Any]:
    """Evaluasi apakah kondisi saat ini memenuhi SOP Retraining."""
    meta = load_model_metadata()
    current_closed = get_current_closed_samples()
    current_directional = get_current_directional_samples()
    today = date.today()

    model_version = str(meta.get("model_version", "unknown"))
    is_v2_meta = ("n_samples" in meta) or ("v2" in model_version.lower())
    prev_samples = meta.get("n_samples") if is_v2_meta else (meta.get("sample_size") or 0)
    prev_samples = int(prev_samples or 0)
    current_comparable = current_directional if is_v2_meta else current_closed
    delta_samples = max(0, current_comparable - prev_samples)

    created_at_str = str(meta.get("created_at") or meta.get("trained_at") or "")
    days_since_train = 999
    if created_at_str:
        raw_date = created_at_str.replace(" WIB", "")
        last_date = None
        try:
            last_date = datetime.fromisoformat(raw_date).date()
        except ValueError:
            try:
                last_date = datetime.strptime(raw_date, "%Y-%m-%d %H:%M:%S").date()
            except ValueError:
                pass
        if last_date is not None:
            days_since_train = (today - last_date).days

    quarter_trigger = is_end_of_quarter(today) and days_since_train >= 60
    sample_trigger = delta_samples >= TRIGGER_NEW_SAMPLES
    time_trigger = days_since_train >= TRIGGER_MAX_DAYS

    # Evaluasi MLOps Drift Triggers (hanya aktif jika model sudah live minimal 7 hari)
    concept_drift_hit, concept_drift_desc = check_concept_drift()
    feature_drift_hit, feature_drift_descs = check_feature_drift(meta)

    # Concept drift hanya memicu jika model telah aktif di live market >= 7 hari
    valid_concept_drift = concept_drift_hit and days_since_train >= 7
    valid_feature_drift = feature_drift_hit and days_since_train >= 3

    should_retrain = force or sample_trigger or quarter_trigger or time_trigger or valid_concept_drift or valid_feature_drift

    reasons = []
    if force:
        reasons.append("Manual Override (--force)")
    if sample_trigger:
        reasons.append(f"Penambahan Sampel Baru >= {TRIGGER_NEW_SAMPLES} (+{delta_samples} sinyal)")
    if quarter_trigger:
        reasons.append(f"Jadwal Triwulanan Akhir Kuartal (Usia model: {days_since_train} hari)")
    if time_trigger:
        reasons.append(f"Model Kedaluwarsa > {TRIGGER_MAX_DAYS} Hari ({days_since_train} hari)")
    if valid_concept_drift:
        reasons.append(concept_drift_desc)
    if valid_feature_drift:
        for fd in feature_drift_descs:
            reasons.append(f"Feature Drift: {fd}")

    return {
        "should_retrain": should_retrain,
        "reasons": reasons,
        "current_closed": current_closed,
        "current_directional": current_directional,
        "prev_samples": prev_samples,
        "delta_samples": delta_samples,
        "days_since_train": days_since_train,
        "model_version": meta.get("model_version", "unknown"),
        "created_at": created_at_str,
        "gate_status": meta.get("gate_status"),
        "gate_passed": meta.get("gate_passed"),
        "concept_drift_status": concept_drift_desc,
        "feature_drift_status": feature_drift_descs if feature_drift_hit else "Normal (Z <= 3.0σ)",
    }


def execute_retraining_pipeline() -> str:
    """Jalankan pipeline retraining v2 sesuai SOP resmi.

    Return: 'SUCCESS' | 'REJECTED' (acceptance gate) | 'FAILED'.
    """
    python_bin = sys.executable
    fixed = bool(get_flag("AUTO_RETRAIN_FIXED", False))

    print("\n" + "=" * 60)
    print("🚀 [SOP Step 1/4] Menyegarkan Seluruh Forward Outcomes...")
    print("=" * 60)
    res1 = subprocess.run([python_bin, str(_ROOT / "backfill_outcomes.py"), "--all"], cwd=str(_ROOT))
    if res1.returncode != 0:
        print("❌ Gagal pada backfill_outcomes.py")
        return "FAILED"

    print("\n" + "=" * 60)
    print("🚀 [SOP Step 2/4] Membangun Ulang Triple-Barrier Labels...")
    print("=" * 60)
    res2 = subprocess.run([python_bin, str(_ROOT / "tools" / "build_ml_labels.py")], cwd=str(_ROOT))
    if res2.returncode != 0:
        print("❌ Gagal pada tools/build_ml_labels.py")
        return "FAILED"

    print("\n" + "=" * 60)
    print("🚀 [SOP Step 3/4] Menyegarkan Fitur Point-in-Time...")
    print("=" * 60)
    res3 = subprocess.run([python_bin, str(_ROOT / "tools" / "build_ml_features.py")], cwd=str(_ROOT))
    if res3.returncode != 0:
        print("❌ Gagal pada tools/build_ml_features.py")
        return "FAILED"

    print("\n" + "=" * 60)
    print("🚀 [SOP Step 4/4] Melatih Ulang Model AI V2 (Purged CV + Acceptance Gate)...")
    print("=" * 60)
    cmd = build_train_command(python_bin) if fixed else build_legacy_train_command(python_bin)
    snapshot = snapshot_models(MODELS_V2_DIR) if fixed else None
    res4 = subprocess.run(cmd, cwd=str(_ROOT))

    status = classify_train_exit(res4.returncode)

    if status == "SUCCESS":
        if snapshot is not None:
            shutil.rmtree(snapshot.parent, ignore_errors=True)
        print("\n✅ Seluruh Pipeline Retraining Berhasil Diselesaikan!")
        return "SUCCESS"

    if status == "REJECTED":
        restore_models(snapshot, MODELS_V2_DIR)
        print("\n🛑 Model baru DITOLAK acceptance gate (kualitas metrik / dataset belum memadai).")
        print("   Model produksi sebelumnya dipertahankan — tidak ada artifak yang ditimpa.")
        return "REJECTED"

    if fixed and restore_models(snapshot, MODELS_V2_DIR):
        print("\n↩️ Rollback otomatis: artifak model v2 dipulihkan dari snapshot pra-training.")
    print("❌ Gagal pada tools/train_v2_models.py")
    return "FAILED"


def main() -> int:
    parser = argparse.ArgumentParser(description="Automated Retraining Manager & Lifecycle Watcher")
    parser.add_argument("--check", action="store_true", help="Hanya evaluasi pemicu tanpa mengeksekusi")
    parser.add_argument("--force", action="store_true", help="Paksa retraining sekarang juga")
    parser.add_argument("--notify", action="store_true", help="Kirim notifikasi Telegram saat evaluasi/retrain selesai")
    parser.add_argument("--report", action="store_true", help="Kirim laporan status siklus hidup AI saat ini ke Telegram tanpa retraining")
    args = parser.parse_args()

    if args.report:
        args.check = True
        args.notify = True

    print(f"\n{'='*60}")
    print(f"🤖 [AI Lifecycle Watcher] {datetime.now().strftime('%Y-%m-%d %H:%M:%S WIB')}")
    print(f"{'='*60}")

    status = evaluate_retrain_triggers(force=args.force)

    print(f"• Versi Model Aktif   : {status['model_version']}")
    print(f"• Terakhir Dilatih    : {status['created_at']} ({status['days_since_train']} hari lalu)")
    print(f"• Sampel Latih Lama   : {status['prev_samples']}")
    print(f"• Sampel Closed Kini  : {status['current_closed']} (+{status['delta_samples']} sampel baru)")
    print(f"• Target Pemicu Sampel: +{TRIGGER_NEW_SAMPLES} sampel baru")
    print(f"• Concept Drift Status: {status['concept_drift_status']}")
    print(f"• Feature Drift Status: {status['feature_drift_status']}")
    print("-" * 60)

    if not status["should_retrain"]:
        if status.get("gate_status") == "FAIL" or status.get("gate_passed") is False:
            print(
                f"🟡 KESIMPULAN: Pemicu retraining belum terpenuhi "
                f"(+{status['delta_samples']}/{TRIGGER_NEW_SAMPLES} sampel), namun model v2 terakhir "
                f"masih FAIL acceptance gate (runtime tetap shadow/rule-based)."
            )
            print("   >> Tidak perlu retraining saat ini.")
        else:
            print("🟢 KESIMPULAN: Model Machine Learning masih SEGAR & OPTIMAL.")
            print(f"   (Pemicu belum terpenuhi: penambahan sampel baru {status['delta_samples']}/{TRIGGER_NEW_SAMPLES})")
            print("   >> Tidak perlu retraining saat ini.")
        print("=" * 60 + "\n")
        if args.notify:
            try:
                meta = load_model_metadata()
                msg = telegram_bot.format_retrain_report(
                    status_type="SKIPPED",
                    status_info=status,
                    meta=meta
                )
                sent = telegram_bot.send_message(msg, topic="stats_audit")
                if sent:
                    print("📱 Laporan status siklus hidup AI (Model Segar) berhasil dikirim ke Telegram (Topik stats & audit).")
                else:
                    print("⚠️ Gagal mengirim laporan Telegram.")
            except Exception as e:
                print(f"⚠️ Gagal kirim notifikasi Telegram: {e}")
        return 0

    print("⚠️ KESIMPULAN: Pemicu Retraining Terpenuhi!")
    for r in status["reasons"]:
        print(f"   👉 Alasan: {r}")

    if args.check:
        print("\nℹ️ Mode --check aktif: Pipeline retraining dilewati.")
        print("=" * 60 + "\n")
        if args.notify:
            try:
                meta = load_model_metadata()
                msg = telegram_bot.format_retrain_report(
                    status_type="CHECK_ONLY",
                    status_info=status,
                    meta=meta
                )
                sent = telegram_bot.send_message(msg, topic="stats_audit")
                if sent:
                    print("📱 Laporan evaluasi pemicu AI berhasil dikirim ke Telegram (Topik stats & audit).")
                else:
                    print("⚠️ Gagal mengirim laporan Telegram.")
            except Exception as e:
                print(f"⚠️ Gagal kirim notifikasi Telegram: {e}")
        return 0

    canary_active, canary_reason = is_canary_active()
    if canary_active and not args.force:
        print(f"\n🛡️ [Canary Gatekeeper] Pemicu retraining terpenuhi, tetapi eksekusi DITAHAN: {canary_reason}")
        print("   Sesuai ADR & P1_HANDOFF, model dibekukan dari retraining selama masa evaluasi canary.")
        print("=" * 60 + "\n")
        if args.notify:
            try:
                meta = load_model_metadata()
                msg = telegram_bot.format_retrain_report(
                    status_type="CANARY_LOCKED",
                    status_info=status,
                    meta=meta,
                    error_msg=canary_reason,
                )
                sent = telegram_bot.send_message(msg, topic="stats_audit")
                if sent:
                    print("📱 Laporan Canary Lock berhasil dikirim ke Telegram (Topik stats & audit).")
                else:
                    print("⚠️ Gagal mengirim laporan Telegram.")
            except Exception as e:
                print(f"⚠️ Gagal kirim notifikasi Telegram: {e}")
        return 0

    print("\nMemulai eksekusi retraining otomatis...")
    result = execute_retraining_pipeline()
    success = result == "SUCCESS"

    if args.notify or not args.force:
        try:
            new_meta = load_model_metadata()
            if result == "REJECTED":
                error_msg = (
                    "Model baru ditolak acceptance gate (kualitas metrik / dataset belum "
                    "memadai) — artifak model aktif dipertahankan"
                )
            elif result == "FAILED":
                error_msg = "Eksekusi pipeline retraining gagal"
            else:
                error_msg = None
            msg = telegram_bot.format_retrain_report(
                status_type=result,
                status_info=status,
                meta=new_meta,
                error_msg=error_msg,
            )
            sent = telegram_bot.send_message(msg, topic="stats_audit")
            if sent:
                print("📱 Laporan hasil retraining AI berhasil dikirim ke Telegram.")
            else:
                print("⚠️ Gagal mengirim laporan Telegram.")
        except Exception as e:
            print(f"⚠️ Gagal kirim notifikasi Telegram: {e}")

    if result == "REJECTED":
        return 3
    return 0 if success else 1


if __name__ == "__main__":
    sys.exit(main())
