#!/usr/bin/env python3
"""
Dataset Extraction & Curation Engine for Machine Learning (v1.5 Foundation)
=============================================================================
Mengekstrak dan mengurasi dataset pelatihan AI dari tabel `signal_outcomes` dan
`analytics_foreign_flow` di PostgreSQL:
1. Menghilangkan censored data bias (hanya mengambil closed trades).
2. Memetakan fitur multi-dimensi (Teknikal, Wyckoff, VCP, Smart Money, Sektor, HMM).
3. Menyusun target prediksi ganda (Klasifikasi: Win/Loss, Regresi: MAE/MFE/PnL).
4. Menyimpan dataset bersih dalam format Parquet dan CSV di folder data/.
"""

from __future__ import annotations

import argparse
import json
import math
import sys
import time
from datetime import date, datetime
from pathlib import Path
from typing import Any

import numpy as np
import pandas as pd
from sqlalchemy import text

# ── SETUP PATH ──
_ROOT = Path(__file__).resolve().parent
_SRC = _ROOT / "src"
if str(_SRC) not in sys.path:
    sys.path.insert(0, str(_SRC))

from idx_bandarmology import storage
from idx_bandarmology.feature_flags import get_flag

# ── P0-6 — SERVING ALIGNMENT ──
# Populasi latih harus = populasi layanan. Lantai threshold layanan saat ini
# adalah 65 (ladder 60/65/70/75); memakai lantai (bukan threshold per-tanggal)
# bersifat konservatif: baris yang tersimpan hanya yang bisa dipancarkan aturan kini.
SERVING_MIN_SCORE: float = 65.0

# Snapshot versi lama (pra-11 Okt) hanya memuat 16 kunci; fitur yang tidak ada
# diisi default oleh exporter (atr_pct=0, vr=1.0, rs_score=50, ...). Baris seperti
# itu tidak boleh masuk pelatihan: model belajar dari nilai karangan.
REQUIRED_SNAPSHOT_FEATURES: tuple[str, ...] = (
    "ts", "vr", "wp", "atr_v", "cmf_v", "mfi_v", "rsi_v", "obv_up",
    "rs_score", "sm_score", "sec_score", "vcp_grade", "vcp_score",
    "phase_bonus", "fund_penalty", "gate_penalty", "market_state",
    "wyckoff_conf", "big_cap_bonus", "persistence_5d", "composite_score",
    "market_state_ord", "regime_multiplier", "daily_foreign_flow_t",
    "cumulative_foreign_flow_t",
)

# Laporan alignment terakhir (dibaca main() untuk manifest & ringkasan).
LAST_ALIGNMENT_REPORT: dict[str, Any] = {}


def is_serving_aligned() -> bool:
    """Mode alignment aktif? (flag `ML_DATASET_SERVING_ALIGNED`)."""
    return bool(get_flag("ML_DATASET_SERVING_ALIGNED", False))


def serving_composite_score(feat: dict[str, Any]) -> float:
    """Skor fitur `composite_score` dengan semantik layanan (raw pasca-P0-1).

    Pra-P0-1 `composite_score` tersimpan setelah dikali multiplier regime; layanan
    kini memakai raw score. Memakai raw membuat fitur latih = fitur inferensi.
    """
    raw = feat.get("raw_score")
    if raw is None:
        raw = feat.get("composite_score")
    return _safe_float(raw, 50.0)


def _parse_snapshot(raw: Any) -> dict[str, Any]:
    """Normalisasi kolom jsonb (dict / str / None) menjadi dict."""
    if isinstance(raw, dict):
        return raw
    if isinstance(raw, str):
        try:
            parsed = json.loads(raw)
        except Exception:
            return {}
        return parsed if isinstance(parsed, dict) else {}
    return {}


def evaluate_serving_alignment(feat: dict[str, Any]) -> tuple[bool, str]:
    """(keep, reason) — apakah baris ini bagian dari populasi layanan?

    Alasan pembuangan: `snapshot_kosong`, `fitur_tidak_lengkap`,
    `skor_tidak_ada`, `di_bawah_lantai_layanan`.
    """
    if not isinstance(feat, dict) or not feat:
        return False, "snapshot_kosong"

    missing = [key for key in REQUIRED_SNAPSHOT_FEATURES if key not in feat]
    if missing:
        return False, "fitur_tidak_lengkap"

    # Pasca-P0-1 skor kelayakan = raw_score. Baris lama tanpa raw_score memakai
    # composite_score (sudah dikalikan multiplier) → proxy konservatif.
    raw = feat.get("raw_score")
    if raw is None:
        raw = feat.get("composite_score")
    if raw is None:
        return False, "skor_tidak_ada"
    try:
        score = float(raw)
    except (TypeError, ValueError):
        return False, "skor_tidak_ada"

    if score < SERVING_MIN_SCORE:
        return False, "di_bawah_lantai_layanan"
    return True, "ok"


def _safe_float(val: Any, default: float = 0.0) -> float:
    """Mengonversi nilai ke float secara aman terhadap None, NaN, dan Inf."""
    if val is None:
        return default
    try:
        f = float(val)
        if math.isnan(f) or math.isinf(f):
            return default
        return f
    except (ValueError, TypeError):
        return default


def extract_from_feature_store(include_neutral: bool = True) -> pd.DataFrame:
    """
    Ekstraksi dataset langsung dari public.ml_features dan public.ml_labels (v2.0 Architecture).
    Menghubungkan feature store point-in-time kurasi dengan label triple barrier simetris (X12).
    """
    storage.init_db()
    touch_filter = "('UPPER', 'LOWER', 'TIMEOUT')" if include_neutral else "('UPPER', 'LOWER')"
    
    query = text(f"""
        SELECT 
            f.ticker,
            f.as_of_date as signal_date,
            f.feature_version,
            f.ret_1d, f.ret_5d, f.ret_10d, f.ret_20d, f.ret_60d,
            f.rsi14, f.mfi14, f.cmf14, f.atr14, f.atr_pct, f.rvol20,
            f.dist_ma20, f.dist_ma50, f.dist_ma200, f.range_52w_pct, f.vwap_dist_180, f.vol_node_hhi,
            f.net_ratio_top3, f.net_ratio_top5, f.broker_hhi, f.persistence_5d,
            f.foreign_net_pct_1d, f.foreign_net_pct_5d, f.retail_net_pct, f.institutional_net_pct,
            f.active_brokers_20d, f.foreign_zscore, f.cum_foreign_5d, f.cum_foreign_20d,
            f.broker_flow_is_missing, f.fp_score,
            f.foreign_named_pct, f.foreign_hidden_pct, f.retail_pct, f.local_non_retail_pct,
            f.sid_change_mom, f.sid_change_pct, f.t5_net_value_20d, f.free_float_pct, f.holder_hhi,
            f.ownership_is_missing,
            f.mmd_retail_net_ratio, f.mmd_pearson_20d, f.mmd_partisipasi_asing, f.mmd_is_missing,
            f.ihsg_ret_5d, f.ihsg_ret_20d, f.ihsg_above_ma50, f.ihsg_above_ma200, f.market_state_ord,
            f.wyckoff_phase_ord, f.vcp_grade_ord, f.target_rr, f.tp_pct, f.sl_pct,
            l.signal_id as id,
            l.entry_price,
            l.upper_barrier,
            l.lower_barrier,
            l.label_barrier,
            l.touch_type,
            l.target_mfe,
            l.target_mae,
            l.uniqueness,
            l.days_to_t1 as days_held,
            l.return_1d,
            l.return_3d,
            l.return_5d,
            l.return_10d,
            l.return_20d,
            l.label_excess_5d,
            l.label_excess_10d,
            l.label_excess_20d,
            CASE 
                WHEN l.label_barrier = 1 THEN 1
                WHEN l.label_barrier = -1 THEN 0
                ELSE 0
            END as target_win,
            CASE 
                WHEN l.label_barrier = 1 THEN 'WIN'
                WHEN l.label_barrier = -1 THEN 'LOSS'
                ELSE 'TIMEOUT'
            END as outcome_label
        FROM public.ml_features f
        JOIN public.ml_labels l ON f.ticker = l.ticker AND f.as_of_date = l.signal_date
        WHERE l.touch_type IN {touch_filter}
        ORDER BY l.signal_date ASC, f.ticker ASC;
    """)

    with storage.engine.connect() as conn:
        df = pd.read_sql(query, conn)

    if df.empty:
        print("⚠️ Tidak ada data di public.ml_features JOIN ml_labels.")
        return pd.DataFrame()

    # Alias kolom agar 100% backward compatible dengan skrip pelatihan dan konsumer legacy
    inv_wyckoff = {0: "UNKNOWN", 1: "A", 2: "B", 3: "C", 4: "D", 5: "E"}
    inv_vcp = {0: "NONE", 1: "C", 2: "B", 3: "A"}
    df["wyckoff_phase"] = df["wyckoff_phase_ord"].map(inv_wyckoff).fillna("UNKNOWN")
    df["vcp_grade"] = df["vcp_grade_ord"].map(inv_vcp).fillna("NONE")
    df["rsi"] = df["rsi14"]
    df["mfi"] = df["mfi14"]
    df["cmf"] = df["cmf14"]
    df["sm_score"] = df["fp_score"].fillna(50.0)
    df["target_realized_pnl"] = df["return_10d"]

    print(f"📦 Ditemukan {len(df)} sampel dari public.ml_features JOIN ml_labels.")
    return df


def extract_curated_ml_dataset(include_neutral: bool = False) -> pd.DataFrame:
    """
    Mengambil data sinyal selesai dari database PostgreSQL,
    menggabungkan fitur-fitur kuantitatif, dan menghasilkan DataFrame bersih.
    """
    storage.init_db()
    
    # 1. Query sinyal closed yang sudah memiliki evaluasi akhir
    # Menggunakan Point-in-Time Rolling Foreign Flow dari broker_flow untuk mencegah Look-Ahead Bias.
    status_filter = "('WIN', 'LOSS', 'EXPIRED')"
    label_filter = "('WIN', 'LOSS', 'NEUTRAL')" if include_neutral else "('WIN', 'LOSS')"
    
    query = text(f"""
        WITH flow_stats AS (
            SELECT 
                ticker,
                date,
                foreign_net_broker,
                AVG(foreign_net_broker) OVER (
                    PARTITION BY ticker 
                    ORDER BY date 
                    ROWS BETWEEN 19 PRECEDING AND CURRENT ROW
                ) as mean_flow,
                STDDEV_POP(foreign_net_broker) OVER (
                    PARTITION BY ticker 
                    ORDER BY date 
                    ROWS BETWEEN 19 PRECEDING AND CURRENT ROW
                ) as std_flow
            FROM broker_flow
        )
        SELECT 
            s.id,
            s.ticker,
            s.signal_date,
            s.entry_price,
            s.tp_price,
            s.sl_price,
            s.target_rr,
            s.return_1d,
            s.return_3d,
            s.return_5d,
            s.return_10d,
            s.return_20d,
            s.max_runup_20d,
            s.max_drawdown_20d,
            s.hit_tp,
            s.hit_sl,
            s.days_to_tp,
            s.days_to_sl,
            s.status,
            s.outcome_label,
            s.realized_pnl_pct,
            s.days_held,
            s.features_snapshot AS outcomes_snapshot,
            sig.features_snapshot AS signal_snapshot,
            CASE 
                WHEN f.std_flow > 0 THEN (f.foreign_net_broker - f.mean_flow) / f.std_flow 
                ELSE 0.0 
            END as pit_foreign_zscore
        FROM signal_outcomes s
        LEFT JOIN signals sig ON sig.id = s.id
        LEFT JOIN LATERAL (
            SELECT date, foreign_net_broker, mean_flow, std_flow
            FROM flow_stats
            WHERE ticker = s.ticker AND date <= s.signal_date
            ORDER BY date DESC
            LIMIT 1
        ) f ON true
        WHERE s.status IN {status_filter}
          AND s.outcome_label IN {label_filter}
        ORDER BY s.signal_date ASC, s.id ASC
    """)
    
    with storage.engine.connect() as conn:
        df_raw = pd.read_sql(query, conn)
        
    if df_raw.empty:
        print("⚠️ Tidak ada data sinyal yang memenuhi kriteria kurasi.")
        return pd.DataFrame()
        
    print(f"📦 Ditemukan {len(df_raw)} sampel closed trades untuk diekstraksi.")
    
    records = []
    serving_aligned = is_serving_aligned()
    drop_reasons: dict[str, int] = {}
    kept: list[dict[str, Any]] = []

    # Categorical Ordinal Mappings (GBDT Optimized; vcp_grade: NONE, C, B, A)
    vcp_map = {"NONE": 0, "C": 1, "B": 2, "A": 3}
    wyckoff_map = {"UNKNOWN": 0, "A": 1, "B": 2, "C": 3, "D": 4, "E": 5}
    
    for _, row in df_raw.iterrows():
        # Snapshot otoritatif = `signals` (ditulis scanner saat emisi). Salinan di
        # `signal_outcomes` lossy (tanpa wyckoff_conf / foreign_zscore /
        # persistence_5d), jadi hanya dipakai sebagai pelengkap (P0-6).
        feat = _parse_snapshot(row.get("outcomes_snapshot"))
        feat.update(_parse_snapshot(row.get("signal_snapshot")))

        # ── P0-6: populasi latih harus = populasi layanan ──
        if serving_aligned:
            keep, reason = evaluate_serving_alignment(feat)
            if not keep:
                drop_reasons[reason] = drop_reasons.get(reason, 0) + 1
                continue
            kept.append(feat)

        # Point-in-Time Foreign Flow (Strict anti-leakage)
        pit_zscore = _safe_float(row.get("pit_foreign_zscore"), 0.0)
        # Jika snapshot memiliki foreign_zscore yang dicatat saat candle live, gunakan itu; jika tidak, gunakan pit_zscore
        foreign_zscore = _safe_float(feat.get("foreign_zscore"), pit_zscore)
        foreign_hhi = _safe_float(feat.get("foreign_hhi"), 0.15)
        persistence_5d = _safe_float(feat.get("persistence_5d"), 0.0)
        
        # HMM Probabilities (Prior Netral jika tidak tersimpan di snapshot point-in-time)
        hmm_acc_prob = _safe_float(feat.get("hmm_acc_prob"), 0.33)
        hmm_dist_prob = _safe_float(feat.get("hmm_dist_prob"), 0.33)
                
        # ── 1. DIMENSI TEKNIKAL & VOLATILITAS ──
        rsi = _safe_float(feat.get("rsi_v") or feat.get("rsi"), 50.0)
        mfi = _safe_float(feat.get("mfi_v") or feat.get("mfi"), 50.0)
        cmf = _safe_float(feat.get("cmf_v") or feat.get("cmf"), 0.0)
        ts_score = _safe_float(feat.get("ts"), 50.0)
        vr = _safe_float(feat.get("vr"), 1.0)
        atr_v = _safe_float(feat.get("atr_v"), 0.0)
        
        # Zero division defense
        raw_entry = _safe_float(row["entry_price"], 1.0)
        safe_entry = max(raw_entry, 1.0)
        atr_pct = (atr_v / safe_entry * 100.0)
        obv_up = 1 if feat.get("obv_up") else 0
        
        # ── 2. DIMENSI WYCKOFF & VCP SETUP ──
        wyckoff_phase = str(feat.get("wp") or feat.get("wyckoff_phase") or "UNKNOWN").upper()
        wyckoff_conf = _safe_float(feat.get("wyckoff_conf"), 50.0)
        wyckoff_phase_ord = wyckoff_map.get(wyckoff_phase, 0)
        
        vcp_grade = str(feat.get("vcp_grade") or "NONE").upper()
        vcp_score = _safe_float(feat.get("vcp_score"), 0.0)
        vcp_grade_ord = vcp_map.get(vcp_grade, 0)
        phase_bonus = _safe_float(feat.get("phase_bonus"), 0.0)
        
        # ── 3. DIMENSI SMART MONEY & FOREIGN FLOW ──
        sm_score = _safe_float(feat.get("sm_score"), 50.0)
        
        # ── 4. DIMENSI SEKTORAL & MAKRO ──
        sec_score = _safe_float(feat.get("sec_score"), 50.0)
        rs_score = _safe_float(feat.get("rs_score"), 50.0)
        regime_mult = _safe_float(feat.get("regime_multiplier"), 1.0)
        composite_score = serving_composite_score(feat)
        gate_penalty = _safe_float(feat.get("gate_penalty"), 0.0)
        fund_penalty = _safe_float(feat.get("fund_penalty"), 0.0)
        big_cap_bonus = _safe_float(feat.get("big_cap_bonus"), 0.0)
        
        # Rezim Pasar Makro & True Foreign Flow (v3.2 Integration)
        market_state_map = {
            "NORMAL": 0, "WARNING": 1, "CRASH": 2, 
            "BOTTOMING": 3, "RECOVERY_TESTING": 4, "CONFIRMED_BOTTOM": 5
        }
        market_state_str = str(feat.get("market_state", "NORMAL")).upper()
        market_state_ord = int(feat.get("market_state_ord", market_state_map.get(market_state_str, 0)))
        cum_flow_t = _safe_float(feat.get("cumulative_foreign_flow_t") or (float(feat.get("cumulative_foreign_flow", 0.0)) / 1e12))
        daily_flow_t = _safe_float(feat.get("daily_foreign_flow_t") or (float(feat.get("daily_foreign_flow", 0.0)) / 1e12))
        
        # ── 5. MANAJEMEN RISIKO TRADE ──
        target_rr = _safe_float(row["target_rr"], 2.0)
        tp_price = _safe_float(row["tp_price"], safe_entry * 1.12)
        sl_price = _safe_float(row["sl_price"], safe_entry * 0.94)
        tp_pct = ((tp_price - safe_entry) / safe_entry * 100.0)
        sl_pct = ((safe_entry - sl_price) / safe_entry * 100.0)
        
        # ── 6. TARGET LABELS & HASIL REALISASI (Y) ──
        outcome_label = str(row["outcome_label"]).upper()
        target_win = 1 if outcome_label == "WIN" else 0
        realized_pnl = _safe_float(row["realized_pnl_pct"], 0.0)
        max_runup = _safe_float(row["max_runup_20d"], 0.0)
        max_drawdown = _safe_float(row["max_drawdown_20d"], 0.0)
        days_held = int(row["days_held"] or 0)
        
        records.append({
            # Metadata Identifier
            "id": row["id"],
            "ticker": row["ticker"],
            "signal_date": pd.to_datetime(row["signal_date"]),
            
            # Fitur Input X: Teknikal
            "rsi": round(rsi, 2),
            "mfi": round(mfi, 2),
            "cmf": round(cmf, 4),
            "ts_score": round(ts_score, 1),
            "vr": round(vr, 2),
            "atr_pct": round(atr_pct, 2),
            "obv_up": obv_up,
            
            # Fitur Input X: Wyckoff & VCP (String + Ordinal Integer)
            "wyckoff_phase": wyckoff_phase,
            "wyckoff_phase_ord": wyckoff_phase_ord,
            "wyckoff_conf": round(wyckoff_conf, 1),
            "vcp_grade": vcp_grade,
            "vcp_grade_ord": vcp_grade_ord,
            "vcp_score": round(vcp_score, 1),
            "phase_bonus": round(phase_bonus, 1),
            
            # Fitur Input X: Smart Money & Foreign Microstructure (True Point-in-Time)
            "sm_score": round(sm_score, 1),
            "foreign_zscore": round(foreign_zscore, 2),
            "foreign_hhi": round(foreign_hhi, 4),
            "hmm_acc_prob": round(hmm_acc_prob, 4),
            "hmm_dist_prob": round(hmm_dist_prob, 4),
            "persistence_5d": round(persistence_5d, 2),
            
            # Fitur Input X: Sektor, Makro, Fundamental
            "sec_score": round(sec_score, 1),
            "rs_score": round(rs_score, 1),
            "regime_mult": round(regime_mult, 2),
            "composite_score": round(composite_score, 1),
            "gate_penalty": round(gate_penalty, 1),
            "fund_penalty": round(fund_penalty, 1),
            "big_cap_bonus": round(big_cap_bonus, 1),
            
            # Fitur Input X: Rezim Pasar Makro & True Foreign Flow (v3.2 Integration)
            "market_state_ord": market_state_ord,
            "cumulative_foreign_flow_t": round(cum_flow_t, 4),
            "daily_foreign_flow_t": round(daily_flow_t, 4),
            
            # Fitur Input X: Rasio Risiko Setup
            "target_rr": round(target_rr, 2),
            "tp_pct": round(tp_pct, 2),
            "sl_pct": round(sl_pct, 2),
            
            # Forward Returns Masa Depan (Untuk Evaluasi)
            "return_1d": _safe_float(row["return_1d"]),
            "return_3d": _safe_float(row["return_3d"]),
            "return_5d": _safe_float(row["return_5d"]),
            "return_10d": _safe_float(row["return_10d"]),
            "return_20d": _safe_float(row["return_20d"]),
            
            # Target Output Y: Mesin Machine Learning
            "target_win": target_win,                    # Y1: Target Klasifikasi Biner (1: WIN, 0: LOSS)
            "target_mae": round(max_drawdown, 2),         # Y2: Target Regresi Drawdown (MAE)
            "target_mfe": round(max_runup, 2),           # Y3: Target Regresi Runup (MFE)
            "target_realized_pnl": round(realized_pnl, 2),# Y4: Realized PnL %
            "days_held": days_held,
            "status": row["status"],
            "outcome_label": outcome_label,
        })
        
    df_clean = pd.DataFrame(records)

    score_samples = []
    for feat in kept:
        raw = feat.get("raw_score", feat.get("composite_score"))
        try:
            score_samples.append(float(raw))
        except (TypeError, ValueError):
            continue

    global LAST_ALIGNMENT_REPORT
    LAST_ALIGNMENT_REPORT = {
        "mode": "serving_aligned" if serving_aligned else "legacy",
        "serving_min_score": SERVING_MIN_SCORE,
        "rows_raw": int(len(df_raw)),
        "rows_kept": int(len(df_clean)),
        "drop_reasons": drop_reasons,
        "score_stats": {
            "p10": round(float(np.percentile(score_samples, 10)), 1),
            "p50": round(float(np.percentile(score_samples, 50)), 1),
            "p90": round(float(np.percentile(score_samples, 90)), 1),
        } if score_samples else {},
        "required_features": list(REQUIRED_SNAPSHOT_FEATURES),
    }
    if serving_aligned:
        drops = ", ".join(f"{k}={v}" for k, v in sorted(drop_reasons.items())) or "-"
        print(
            f"🎯 [P0-6] Alignment layanan: {len(df_clean)}/{len(df_raw)} baris dipertahankan "
            f"(lantai skor {SERVING_MIN_SCORE:.0f}) | dibuang: {drops}"
        )
        if LAST_ALIGNMENT_REPORT["score_stats"]:
            ss = LAST_ALIGNMENT_REPORT["score_stats"]
            print(f"    Skor raw baris tersisa — p10/p50/p90: {ss['p10']}/{ss['p50']}/{ss['p90']}")
    return df_clean


def print_dataset_profile(df: pd.DataFrame):
    """Menampilkan ringkasan profil statistik dataset yang diekstrak."""
    if df.empty:
        return
        
    n_total = len(df)
    n_win = (df["target_win"] == 1).sum()
    n_loss = (df["target_win"] == 0).sum()
    win_rate = (n_win / n_total * 100.0) if n_total > 0 else 0.0
    scale_weight = float(n_loss / max(n_win, 1))
    
    print("\n" + "=" * 68)
    print("🧠 PROFIL DATASET MACHINE LEARNING (SMtracker v1.5)")
    print("=" * 68)
    print(f"  • Total Sampel Bersih    : {n_total:,} trades")
    print(f"  • Rentang Waktu Sinyal   : {df['signal_date'].min().strftime('%Y-%m-%d')} s/d {df['signal_date'].max().strftime('%Y-%m-%d')}")
    print(f"  • Jumlah Emiten Unik     : {df['ticker'].nunique()} emiten")
    print(f"  • Distribusi Target Y1   : {n_win} WIN ({win_rate:.1f}%) | {n_loss} LOSS ({100 - win_rate:.1f}%)")
    print(f"  • Rasio Class Imbalance  : 1 : {scale_weight:.2f}")
    print(f"  • Rekomendasi scale_weight: {scale_weight:.2f} (untuk XGBoost / LightGBM)")
    print("-" * 68)
    print(f"  • Rata-rata Realized PnL : {df['target_realized_pnl'].mean():+.2f}%")
    print(f"  • Rata-rata Max Runup    : +{df['target_mfe'].mean():.2f}% (Peluang Take Profit)")
    print(f"  • Rata-rata Max Drawdown : {df['target_mae'].mean():.2f}% (Risiko Penurunan)")
    print(f"  • Rata-rata Hari Holding : {df['days_held'].mean():.1f} hari bursa")
    print("-" * 68)
    
    print("  • Distribusi Setup Wyckoff:")
    for phase, count in df["wyckoff_phase"].value_counts().items():
        sub_wins = (df[df["wyckoff_phase"] == phase]["target_win"] == 1).sum()
        sub_wr = (sub_wins / count * 100.0) if count > 0 else 0.0
        print(f"      - Fase {phase:<8}: {count:>3} sinyal (Win Rate: {sub_wr:5.1f}%)")
        
    print("  • Distribusi Minervini VCP:")
    for grade, count in df["vcp_grade"].value_counts().items():
        sub_wins = (df[df["vcp_grade"] == grade]["target_win"] == 1).sum()
        sub_wr = (sub_wins / count * 100.0) if count > 0 else 0.0
        print(f"      - Grade {grade:<7}: {count:>3} sinyal (Win Rate: {sub_wr:5.1f}%)")
        
    print("=" * 68 + "\n")


def main():
    parser = argparse.ArgumentParser(description="Ekstraktor Dataset Bersih untuk Machine Learning")
    parser.add_argument("--source", choices=["feature_store", "legacy"], default="feature_store", help="Sumber data: feature_store (v2.0) atau legacy (v1.5)")
    parser.add_argument("--output-dir", default=str(_ROOT / "data"), help="Direktori penyimpanan dataset (default: data/)")
    parser.add_argument("--include-neutral", action="store_true", default=True, help="Pertahankan sinyal berlabel NEUTRAL / TIMEOUT sebagai kelas 0 (default: True)")
    parser.add_argument("--no-neutral", dest="include_neutral", action="store_false", help="Keluarkan sinyal berlabel TIMEOUT/NEUTRAL")
    
    args = parser.parse_args()
    out_dir = Path(args.output_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    
    print(f"🚀 Memulai ekstraksi dataset AI dari database PostgreSQL (mode: {args.source})...")
    t0 = time.time()
    
    if args.source == "feature_store":
        df = extract_from_feature_store(include_neutral=args.include_neutral)
    else:
        df = extract_curated_ml_dataset(include_neutral=args.include_neutral)

    if df.empty:
        sys.exit(1)

    parquet_path = out_dir / "ml_dataset_clean.parquet"
    csv_path = out_dir / "ml_dataset_clean.csv"

    # P0-6: simpan dataset lama sekali sebelum ditimpa mode alignment (jaga bukti).
    legacy_backup = out_dir / "ml_dataset_legacy_backup.parquet"
    if is_serving_aligned() and parquet_path.exists() and not legacy_backup.exists():
        import shutil
        shutil.copy2(parquet_path, legacy_backup)
        print(f"🗄️  Dataset pra-P0-6 disimpan: {legacy_backup}")

    # Simpan dalam format Parquet (Pilihan utama ML, efisien & tipe data presisi)
    df.to_parquet(parquet_path, index=False)
    
    # Simpan juga dalam format CSV untuk kemudahan inspeksi manual
    df.to_csv(csv_path, index=False)
    
    elapsed = time.time() - t0
    print(f"💾 Dataset berhasil disimpan:")
    print(f"   1. Parquet : {parquet_path} ({parquet_path.stat().st_size / 1024:.1f} KB)")
    print(f"   2. CSV     : {csv_path} ({csv_path.stat().st_size / 1024:.1f} KB)")
    print(f"⚡ Proses selesai dalam {elapsed:.2f} detik.")

    # P0-6: manifest alignment (audit trail populasi latih vs populasi layanan).
    try:
        manifest = dict(LAST_ALIGNMENT_REPORT)
        manifest["generated_at"] = datetime.now().strftime("%Y-%m-%d %H:%M:%S WIB")
        manifest["include_neutral"] = bool(args.include_neutral)
        manifest_path = out_dir / "ml_dataset_manifest.json"
        with open(manifest_path, "w", encoding="utf-8") as f:
            json.dump(manifest, f, indent=2)
        print(f"   3. Manifest: {manifest_path}")
    except Exception as exc:
        print(f"⚠️ Gagal menulis manifest alignment: {exc}")

    print_dataset_profile(df)


if __name__ == "__main__":
    main()
