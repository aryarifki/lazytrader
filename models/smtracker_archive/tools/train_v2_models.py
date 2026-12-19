#!/usr/bin/env python3
"""
SMtracker ML Engine — V2 Meta-Labeling & Risk Regressors Training Pipeline
=============================================================================
Implementasi arsitektur Model Machine Learning v2.0 (POIN 3 & POIN 4 Blueprint):
1. Ingestion: Mengambil data point-in-time dari public.ml_features JOIN public.ml_labels.
2. Layer 2: Meta-Labeling Classifier (HistGradientBoostingClassifier) terkalibrasi.
   - Target: label_barrier (+1 vs -1; timeout/0 diabaikan).
   - Sample Weight: uniqueness × class_weight (AFML Ch. 4).
3. Layer 3: Risk Regressors (target_mfe dan target_mae).
4. Validasi Finansial: Purged Walk-Forward Time-Series Split (AFML Ch. 7).
5. Acceptance Gate Honest: Evaluasi Statistik (ROC, PR, Brier, ECE, Slope) +
   Ekonomi (Expectancy > +0.5%, Profit Factor > 1.2 setelah komisi & slippage).
6. Model Registry: Pencatatan otomatis ke PostgreSQL public.ml_model_registry.

Kontrak CLI:
- Exit Code 0: Model lolos gate & disimpan/dipromosikan ke shadow mode.
- Exit Code 2: Argumen CLI tidak valid.
- Exit Code 3: Model ditolak oleh Acceptance Gate (artifak aktif tidak tertimpa).
"""

from __future__ import annotations

import argparse
import json
import logging
import math
import os
import sys
import time
from datetime import datetime
from pathlib import Path
from typing import Any

import joblib
import numpy as np
import pandas as pd
import psycopg2
from dotenv import load_dotenv
from sklearn.calibration import calibration_curve
from sklearn.ensemble import HistGradientBoostingClassifier, HistGradientBoostingRegressor
from sklearn.linear_model import LogisticRegression
from sklearn.metrics import (
    average_precision_score,
    brier_score_loss,
    f1_score,
    mean_absolute_error,
    precision_score,
    r2_score,
    recall_score,
    roc_auc_score,
)

# Setup Path
_ROOT = Path(__file__).resolve().parent.parent
_SRC = _ROOT / "src"
if str(_SRC) not in sys.path:
    sys.path.insert(0, str(_SRC))

from idx_bandarmology.purged_cv import PurgedCalibratedClassifier, PurgedTimeSeriesSplit

load_dotenv(_ROOT / ".env")

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
    datefmt="%H:%M:%S",
)
logger = logging.getLogger("SMtracker.TrainV2")

# Kontrak CLI
TRAIN_EXIT_OK: int = 0
TRAIN_EXIT_USAGE: int = 2
TRAIN_EXIT_REJECTED: int = 3

# Prasyarat Sampel & Ambang Gate (POIN 3 & POIN 4)
MIN_TRAIN_SAMPLES: int = 200
MIN_ROC_AUC: float = 0.55
MAX_ECE: float = 0.05
MIN_CALIB_SLOPE: float = 0.80
MAX_CALIB_SLOPE: float = 1.20
MAX_FOLD_ROC_STD: float = 0.08

# Ambang Ekonomi (Setelah Biaya 0.40% komisi round-trip + 0.20% slippage = 0.60%)
DEFAULT_FRICTION: float = 0.0060
MIN_EXPECTANCY_NET: float = 0.0050  # +0.5% net per trade
MIN_PROFIT_FACTOR: float = 1.20
MAX_DRAWDOWN: float = 0.15          # < 15%
MIN_OOS_TRADES: int = 100
MIN_SHARPE_ANNUALIZED: float = 0.50
MIN_SHARPE_TRADE: float = MIN_SHARPE_ANNUALIZED

# Fitur-fitur kurasi dari public.ml_features (49 Fitur Point-in-Time)
FEATURE_COLUMNS = [
    # 1. Momentum & Teknikal
    "ret_1d", "ret_5d", "ret_10d", "ret_20d", "ret_60d",
    "rsi14", "mfi14", "cmf14", "atr14", "atr_pct", "rvol20",
    "dist_ma20", "dist_ma50", "dist_ma200", "range_52w_pct", "vwap_dist_180", "vol_node_hhi",
    # 2. Bandarmology & Broker Flow
    "net_ratio_top3", "net_ratio_top5", "broker_hhi", "persistence_5d",
    "foreign_net_pct_1d", "foreign_net_pct_5d", "retail_net_pct", "institutional_net_pct",
    "active_brokers_20d", "foreign_zscore", "cum_foreign_5d", "cum_foreign_20d",
    "broker_flow_is_missing",
    # 3. Smart Money / Foreign Participation
    "fp_score",
    # 4. KSEI Ownership & Demographics
    "foreign_named_pct", "foreign_hidden_pct", "retail_pct", "local_non_retail_pct",
    "sid_change_mom", "sid_change_pct", "t5_net_value_20d", "free_float_pct", "holder_hhi",
    "ownership_is_missing",
    # 5. Macro Regime & Wyckoff / VCP
    "ihsg_ret_5d", "ihsg_ret_20d", "market_state_ord", "wyckoff_phase_ord", "vcp_grade_ord",
    # 6. Setup Geometry
    "target_rr", "tp_pct", "sl_pct",
    # 7. Avenium MMD & Foreign Participation (Fase T1/T2)
    "mmd_retail_net_ratio", "mmd_pearson_20d", "mmd_partisipasi_asing", "mmd_is_missing",
]

# Monotonic constraints per Cetak Biru Kuantitatif Avenium ML (Poin 3 & Poin 4):
# - mmd_retail_net_ratio: -1 (higher retail net buying -> lower win probability)
# - retail_net_pct: -1
# - foreign_zscore: +1 (higher foreign accumulation -> higher win probability)
# - persistence_5d: +1 (higher consistency -> higher win probability)
# - mmd_partisipasi_asing: +1 (higher foreign participation -> higher win probability)
MONOTONIC_MAP = {
    "mmd_retail_net_ratio": -1,
    "retail_net_pct": -1,
    "foreign_zscore": 1,
    "persistence_5d": 1,
    "mmd_partisipasi_asing": 1,
}
MONOTONIC_CONSTRAINTS = [MONOTONIC_MAP.get(col, 0) for col in FEATURE_COLUMNS]


def get_db_connection():
    """Membuka koneksi PostgreSQL bandarmology."""
    return psycopg2.connect(
        host=os.getenv("DB_HOST", "localhost"),
        port=os.getenv("DB_PORT", "5432"),
        dbname=os.getenv("DB_NAME", "bandarmology"),
        user=os.getenv("DB_USER", "postgres"),
        password=os.getenv("DB_PASSWORD", ""),
    )


def load_dataset_from_db(exclude_weekends: bool = True) -> pd.DataFrame:
    """
    Memuat dataset gabungan fitur point-in-time dan label triple barrier dari PostgreSQL.
    Hanya mengambil sinyal yang sudah selesai (touch_type != 'IN_FLIGHT').
    Secara default menyaring sinyal artifak akhir pekan (Sabtu/Minggu).
    """
    conn = get_db_connection()
    weekend_filter = "AND EXTRACT(DOW FROM l.signal_date) NOT IN (0, 6)" if exclude_weekends else ""
    query = f"""
        SELECT 
            f.ticker,
            f.as_of_date,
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
            f.ihsg_ret_5d, f.ihsg_ret_20d,
            f.market_state_ord, f.wyckoff_phase_ord, f.vcp_grade_ord,
            f.target_rr, f.tp_pct, f.sl_pct,
            f.mmd_retail_net_ratio, f.mmd_pearson_20d, f.mmd_partisipasi_asing, f.mmd_is_missing,
            s.is_confirmation, s.episode_id, s.episode_seq,
            l.signal_id,
            l.signal_date,
            l.t1_date,
            l.entry_price,
            l.upper_barrier,
            l.lower_barrier,
            l.label_barrier,
            l.touch_type,
            l.uniqueness,
            l.days_to_t1,
            l.target_mfe,
            l.target_mae,
            l.return_5d,
            l.return_10d,
            CASE 
                WHEN l.touch_type = 'UPPER' THEN (l.upper_barrier - l.entry_price) / NULLIF(l.entry_price, 0)
                WHEN l.touch_type IN ('LOWER', 'BOTH_LOWER') THEN (l.lower_barrier - l.entry_price) / NULLIF(l.entry_price, 0)
                ELSE COALESCE(l.return_10d / 100.0, 0.0)
            END as decimal_trade_return
        FROM ml_features f
        JOIN ml_labels l ON f.ticker = l.ticker AND f.as_of_date = l.signal_date
        LEFT JOIN signals s ON l.signal_id = s.id
        WHERE l.touch_type != 'IN_FLIGHT'
          {weekend_filter}
        ORDER BY l.signal_date, f.ticker
    """
    df = pd.read_sql(query, conn)
    conn.close()

    logger.info(f"Dataset dimuat dari DB: {len(df)} total baris observasi.")
    return df


def compute_ece(y_true: np.ndarray, y_prob: np.ndarray, n_bins: int = 10) -> float:
    """
    Menghitung Expected Calibration Error (ECE) terbobot bin:
    ECE = sum_{b=1}^B (N_b / N) * |acc(b) - conf(b)|
    """
    bin_boundaries = np.linspace(0.0, 1.0, n_bins + 1)
    ece = 0.0
    total_samples = len(y_true)
    if total_samples == 0:
        return 0.0

    for i in range(n_bins):
        bin_lower = bin_boundaries[i]
        bin_upper = bin_boundaries[i + 1]
        if i < n_bins - 1:
            mask = (y_prob >= bin_lower) & (y_prob < bin_upper)
        else:
            mask = (y_prob >= bin_lower) & (y_prob <= bin_upper)

        bin_count = np.sum(mask)
        if bin_count > 0:
            bin_acc = float(np.mean(y_true[mask]))
            bin_conf = float(np.mean(y_prob[mask]))
            ece += (bin_count / total_samples) * abs(bin_acc - bin_conf)

    return float(ece)


def compute_calibration_slope(y_true: np.ndarray, y_prob: np.ndarray, n_bins: int = 10) -> float:
    """
    Menghitung Cox Logistic Calibration Slope pada log-odds prediksi:
    logit(P(Y=1)) = a + b * logit(p_pred). Ideal = 1.0 (0.8 - 1.2 diterima).
    Tahan terhadap bin ekor berpopulasi kecil dibanding regresi linear unweighted.
    """
    y = np.asarray(y_true, dtype=int)
    p = np.clip(np.asarray(y_prob, dtype=float), 1e-6, 1.0 - 1e-6)
    if len(np.unique(y)) < 2 or float(np.std(p)) < 1e-9:
        return 1.0
    try:
        logit_p = np.log(p / (1.0 - p)).reshape(-1, 1)
        lr = LogisticRegression(C=10.0, solver="lbfgs", max_iter=1000)
        lr.fit(logit_p, y)
        return float(lr.coef_[0, 0])
    except Exception:
        return 1.0


def compute_economic_metrics(
    trade_returns: np.ndarray,
    friction: float = DEFAULT_FRICTION,
    signal_dates: np.ndarray | pd.Series | None = None,
    position_fraction: float = 0.10,
) -> dict[str, Any]:
    """
    Menghitung metrik performa ekonomi out-of-sample setelah biaya transaksi & slippage
    dengan portfolio position sizing (maks 100% gross exposure harian) & Sharpe annualized.
    """
    net_returns = np.asarray(trade_returns, dtype=float) - friction
    n_trades = int(len(net_returns))
    if n_trades == 0:
        return {
            "n_trades": 0,
            "expectancy": 0.0,
            "profit_factor": 0.0,
            "max_drawdown": 0.0,
            "sharpe": 0.0,
            "sharpe_per_trade": 0.0,
            "win_rate": 0.0,
            "avg_win": 0.0,
            "avg_loss": 0.0,
            "identity": 0.0,
        }

    expectancy = float(np.mean(net_returns))
    wins = net_returns[net_returns > 0]
    losses = net_returns[net_returns < 0]
    gross_win = float(np.sum(wins)) if len(wins) > 0 else 0.0
    gross_loss = float(np.abs(np.sum(losses))) if len(losses) > 0 else 1e-9
    profit_factor = float(gross_win / gross_loss)

    std = float(np.std(net_returns))
    sharpe_per_trade = float(expectancy / (std + 1e-9)) if std > 0 else 0.0

    # Kurva ekuitas portofolio realistis (tidak meng-compound 100% per sinyal simultan)
    if signal_dates is not None and len(signal_dates) == n_trades:
        dt_series = pd.to_datetime(signal_dates).normalize()
        port_df = pd.DataFrame({"dt": dt_series, "ret": net_returns})
        daily_groups = port_df.groupby("dt", sort=True)["ret"]
        daily_rets_list: list[float] = []
        unique_dts: list[pd.Timestamp] = []
        for dt_val, grp in daily_groups:
            k = len(grp)
            w = min(position_fraction, 1.0 / max(k, 1))
            daily_rets_list.append(float(np.sum(grp.to_numpy() * w)))
            unique_dts.append(dt_val)
        daily_rets_arr = np.asarray(daily_rets_list, dtype=float)
        equity = np.cumprod(1.0 + daily_rets_arr)
        if len(daily_rets_arr) >= 2 and float(np.std(daily_rets_arr, ddof=1)) > 0.0:
            span_days = max((unique_dts[-1] - unique_dts[0]).days, 1)
            effective_years = max(span_days / 365.25, 0.5)
            periods_per_year = min(252.0, len(daily_rets_arr) / effective_years)
            sharpe = float(
                (np.mean(daily_rets_arr) / np.std(daily_rets_arr, ddof=1))
                * np.sqrt(periods_per_year)
            )
        else:
            sharpe = 0.0
    else:
        equity = np.cumprod(1.0 + net_returns * position_fraction)
        sharpe = float(sharpe_per_trade * np.sqrt(min(n_trades, 50))) if n_trades >= 2 and std > 0 else 0.0

    equity_curve = np.concatenate(([1.0], equity))
    peak = np.maximum.accumulate(equity_curve)
    drawdowns = (peak - equity_curve) / np.maximum(peak, 1e-9)
    max_drawdown = float(np.max(drawdowns)) if len(drawdowns) > 0 else 0.0

    win_rate = float(len(wins) / n_trades)
    avg_win = float(np.mean(wins)) if len(wins) > 0 else 0.0
    loss_rate = float(len(losses) / n_trades)
    avg_loss = float(np.mean(np.abs(losses))) if len(losses) > 0 else 0.0
    identity = float(win_rate * avg_win - loss_rate * avg_loss)

    return {
        "n_trades": n_trades,
        "expectancy": round(expectancy, 6),
        "profit_factor": round(profit_factor, 4),
        "max_drawdown": round(max_drawdown, 4),
        "sharpe": round(sharpe, 4),
        "sharpe_per_trade": round(sharpe_per_trade, 4),
        "win_rate": round(win_rate, 4),
        "avg_win": round(avg_win, 6),
        "avg_loss": round(avg_loss, 6),
        "identity": round(identity, 6),
    }


def evaluate_purged_walk_forward(
    df: pd.DataFrame,
    n_splits: int = 5,
    purge_days: int = 10,
    calibrate_method: str = "sigmoid",
) -> dict[str, Any]:
    """
    Menjalankan validasi Purged Walk-Forward Time-Series Split untuk:
    - Layer 2 Meta-Labeling Classifier
    - Layer 3 Risk Regressors (target_mfe & target_mae)
    """
    # Filter hanya sampel directional (+1 vs -1) untuk Lapis 2
    directional_mask = df["label_barrier"].isin([1, -1])
    df_dir = df[directional_mask].copy().reset_index(drop=True)

    n_samples = len(df_dir)
    logger.info(f"Sampel terarah (directional +1/-1): {n_samples} baris.")

    if n_samples < MIN_TRAIN_SAMPLES:
        raise ValueError(
            f"Jumlah sampel ({n_samples}) kurang dari batas minimum {MIN_TRAIN_SAMPLES} (POIN 3). "
            "Pelatihan tidak diizinkan."
        )

    # Persiapkan Target & Fitur
    y_win = (df_dir["label_barrier"] == 1).astype(int).to_numpy()
    y_mae = pd.to_numeric(df_dir["target_mae"], errors="coerce").fillna(0.0).to_numpy()
    y_mfe = pd.to_numeric(df_dir["target_mfe"], errors="coerce").fillna(0.0).to_numpy()
    trade_returns = pd.to_numeric(df_dir["decimal_trade_return"], errors="coerce").fillna(0.0).to_numpy()

    # Hitung bobot sampel: AFML uniqueness ONLY (tanpa class_weight yang mendistorsi
    # probabilitas terkalibrasi dan regresi MAE/MFE).
    uniqueness = pd.to_numeric(df_dir["uniqueness"], errors="coerce").fillna(1.0).to_numpy()
    n_win = int((y_win == 1).sum())
    n_loss = int((y_win == 0).sum())
    sample_weights = uniqueness

    X_mat = df_dir[FEATURE_COLUMNS].copy()
    for col in FEATURE_COLUMNS:
        X_mat[col] = pd.to_numeric(X_mat[col], errors="coerce")

    # Purged Walk-Forward Split
    df_dir["days_held"] = df_dir["days_to_t1"].fillna(purge_days)
    meta_cols = [c for c in ("signal_date", "t1_date", "days_held", "episode_id") if c in df_dir.columns]
    cv = PurgedTimeSeriesSplit(n_splits=n_splits, purge_days=purge_days)

    oos_probs = np.full(n_samples, np.nan)
    oos_mae = np.full(n_samples, np.nan)
    oos_mfe = np.full(n_samples, np.nan)
    oos_selected = np.zeros(n_samples, dtype=bool)
    fold_aucs: list[float] = []
    fold_thresholds: list[float] = []
    calibrated_folds = 0

    fold = 1
    for train_idx, test_idx in cv.split(df_dir):
        y_train = y_win[train_idx]
        if len(np.unique(y_train)) < 2:
            logger.warning(f"Fold {fold}: Dilewati karena hanya ada 1 kelas di train set.")
            fold += 1
            continue

        X_tr = X_mat.iloc[train_idx]
        w_tr = sample_weights[train_idx]
        meta_tr = df_dir.iloc[train_idx][meta_cols]
        X_te = X_mat.iloc[test_idx]

        # Inisialisasi Model Lapis 2 & Lapis 3
        base_clf = HistGradientBoostingClassifier(
            max_iter=80,
            max_depth=3,
            learning_rate=0.03,
            min_samples_leaf=10,
            monotonic_cst=MONOTONIC_CONSTRAINTS,
            random_state=42,
        )
        # Kalibrasi probabilitas dengan inner PurgedTimeSeriesSplit (zero leakage)
        cal_clf = PurgedCalibratedClassifier(
            base_estimator=base_clf,
            method=calibrate_method,
            inner_splits=3,
            purge_days=purge_days,
        )
        reg_mae = HistGradientBoostingRegressor(
            max_iter=80,
            max_depth=3,
            learning_rate=0.03,
            min_samples_leaf=10,
            random_state=42,
        )
        reg_mfe = HistGradientBoostingRegressor(
            max_iter=80,
            max_depth=3,
            learning_rate=0.03,
            min_samples_leaf=10,
            random_state=42,
        )

        cal_clf.fit(X_tr, y_train, sample_weight=w_tr, meta_df=meta_tr)
        reg_mae.fit(X_tr, y_mae[train_idx], sample_weight=w_tr)
        reg_mfe.fit(X_tr, y_mfe[train_idx], sample_weight=w_tr)
        if getattr(cal_clf, "is_calibrated_", False):
            calibrated_folds += 1

        # Nested threshold tuning strictly on inner purged OOF (zero OOS snooping)
        fold_th = 0.50
        oof_inner = cal_clf.oof_probs_
        inner_valid = ~np.isnan(oof_inner)
        if int(inner_valid.sum()) >= 20:
            inner_probs = oof_inner[inner_valid]
            inner_rets = trade_returns[train_idx][inner_valid]
            min_inner_trades = max(10, int(0.10 * len(inner_probs)))
            fixed_grid = np.linspace(0.40, 0.70, 31)
            adaptive_grid = np.clip(np.quantile(inner_probs, np.linspace(0.20, 0.90, 15)), 0.15, 0.85)
            candidate_ths = np.unique(np.round(np.concatenate([fixed_grid, adaptive_grid]), 4))
            best_inner_exp = -1e9
            for th in candidate_ths:
                mask_in = inner_probs >= th
                if int(mask_in.sum()) >= min_inner_trades:
                    econ_in = compute_economic_metrics(inner_rets[mask_in])
                    if econ_in["expectancy"] > best_inner_exp:
                        best_inner_exp = econ_in["expectancy"]
                        fold_th = float(th)
            if best_inner_exp == -1e9:
                fold_th = float(np.clip(np.median(inner_probs), 0.25, 0.50))
        fold_thresholds.append(fold_th)

        # Prediksi Out-of-Sample
        probs = cal_clf.predict_proba(X_te)[:, 1]
        oos_probs[test_idx] = probs
        oos_mae[test_idx] = reg_mae.predict(X_te)
        oos_mfe[test_idx] = reg_mfe.predict(X_te)
        oos_selected[test_idx] = probs >= fold_th

        if len(np.unique(y_win[test_idx])) > 1:
            auc = float(roc_auc_score(y_win[test_idx], probs))
            fold_aucs.append(auc)
            logger.info(
                f"Fold {fold}: Train N={len(train_idx)}, Test N={len(test_idx)}, "
                f"cal={bool(getattr(cal_clf, 'is_calibrated_', False))}, "
                f"inner_oof={int(getattr(cal_clf, 'inner_oof_valid_', 0))}, "
                f"th={fold_th:.2f}, ROC-AUC={auc:.4f}, PR-AUC={average_precision_score(y_win[test_idx], probs):.4f}"
            )
        fold += 1

    valid_mask = ~np.isnan(oos_probs)
    n_valid = int(valid_mask.sum())
    if n_valid == 0:
        raise RuntimeError("Validasi Purged CV tidak menghasilkan prediksi OOS yang valid.")

    y_val = y_win[valid_mask]
    p_val = oos_probs[valid_mask]
    mae_val = oos_mae[valid_mask]
    mfe_val = oos_mfe[valid_mask]
    ret_val = trade_returns[valid_mask]
    sig_dates_val = df_dir["signal_date"].to_numpy()[valid_mask]
    sel_mask = oos_selected[valid_mask]

    # Evaluasi Statistik
    roc_auc = float(roc_auc_score(y_val, p_val))
    pr_auc = float(average_precision_score(y_val, p_val))
    brier = float(brier_score_loss(y_val, p_val))
    base_rate = float(np.mean(y_val))
    baseline_brier = float(base_rate * (1.0 - base_rate))
    ece = compute_ece(y_val, p_val, n_bins=10)
    calib_slope = compute_calibration_slope(y_val, p_val, n_bins=10)
    roc_std = float(np.std(fold_aucs)) if len(fold_aucs) > 1 else 0.0

    # Evaluasi Lapis 3 Regressors
    mae_error = float(mean_absolute_error(y_mae[valid_mask], mae_val))
    mae_r2 = float(r2_score(y_mae[valid_mask], mae_val))
    mfe_error = float(mean_absolute_error(y_mfe[valid_mask], mfe_val))
    mfe_r2 = float(r2_score(y_mfe[valid_mask], mfe_val))

    # Evaluasi Ekonomi OOS murni dari nested threshold per fold (tanpa OOS snooping)
    best_th = float(np.median(fold_thresholds)) if fold_thresholds else 0.50
    best_econ = compute_economic_metrics(ret_val[sel_mask], signal_dates=sig_dates_val[sel_mask])

    # Baseline rule-only (tanpa ML) pada OOS yang sama
    baseline_econ = compute_economic_metrics(ret_val, signal_dates=sig_dates_val)

    return {
        "n_samples": n_samples,
        "n_valid_oos": n_valid,
        "n_win": n_win,
        "n_loss": n_loss,
        "base_rate": round(base_rate, 4),
        "baseline_brier": round(baseline_brier, 4),
        "roc_auc": round(roc_auc, 4),
        "pr_auc": round(pr_auc, 4),
        "brier_score": round(brier, 4),
        "ece": round(ece, 4),
        "calibration_slope": round(calib_slope, 4),
        "fold_roc_std": round(roc_std, 4),
        "fold_aucs": [round(a, 4) for a in fold_aucs],
        "mean_fold_roc_auc": round(float(np.mean(fold_aucs)), 4) if fold_aucs else 0.0,
        "calibrated_folds": calibrated_folds,
        "fold_thresholds": [round(t, 4) for t in fold_thresholds],
        "regressor_mae": {"mae": round(mae_error, 4), "r2": round(mae_r2, 4)},
        "regressor_mfe": {"mae": round(mfe_error, 4), "r2": round(mfe_r2, 4)},
        "best_threshold": round(best_th, 4),
        "economic_metrics": best_econ,
        "baseline_rule_only": baseline_econ,
    }


def evaluate_acceptance_gates(metrics: dict[str, Any]) -> dict[str, Any]:
    """
    Evaluasi Acceptance Gate Honest (Statistik + Ekonomi per POIN 4).
    Setiap syarat wajib lulus untuk mendapatkan status PASS.
    """
    roc_auc = metrics["roc_auc"]
    pr_auc = metrics["pr_auc"]
    brier = metrics["brier_score"]
    base_rate = metrics["base_rate"]
    baseline_brier = metrics["baseline_brier"]
    ece = metrics["ece"]
    slope = metrics["calibration_slope"]
    roc_std = metrics["fold_roc_std"]

    econ = metrics["economic_metrics"]
    exp_net = econ["expectancy"]
    pf = econ["profit_factor"]
    mdd = econ["max_drawdown"]
    n_trades = econ["n_trades"]
    sharpe = econ["sharpe"]

    checks: dict[str, dict[str, Any]] = {
        # A. Syarat Statistik
        "stat_roc_auc": {
            "value": roc_auc,
            "required": f"> {MIN_ROC_AUC}",
            "passed": roc_auc > MIN_ROC_AUC,
        },
        "stat_pr_auc": {
            "value": pr_auc,
            "required": f"> {base_rate:.4f} (base rate)",
            "passed": pr_auc > base_rate,
        },
        "stat_brier": {
            "value": brier,
            "required": f"< {baseline_brier:.4f} (p(1-p))",
            "passed": brier < baseline_brier,
        },
        "stat_calib_slope": {
            "value": slope,
            "required": f"between {MIN_CALIB_SLOPE} and {MAX_CALIB_SLOPE}",
            "passed": MIN_CALIB_SLOPE <= slope <= MAX_CALIB_SLOPE,
        },
        "stat_ece": {
            "value": ece,
            "required": f"< {MAX_ECE}",
            "passed": ece < MAX_ECE,
        },
        "stat_fold_stability": {
            "value": roc_std,
            "required": f"< {MAX_FOLD_ROC_STD}",
            "passed": roc_std < MAX_FOLD_ROC_STD,
        },
        # B. Syarat Ekonomi (Setelah Komisi & Slippage)
        "econ_expectancy": {
            "value": exp_net,
            "required": f"> {MIN_EXPECTANCY_NET} (+0.5%)",
            "passed": exp_net > MIN_EXPECTANCY_NET,
        },
        "econ_profit_factor": {
            "value": pf,
            "required": f"> {MIN_PROFIT_FACTOR}",
            "passed": pf > MIN_PROFIT_FACTOR,
        },
        "econ_max_drawdown": {
            "value": mdd,
            "required": f"< {MAX_DRAWDOWN} (15%)",
            "passed": mdd < MAX_DRAWDOWN,
        },
        "econ_min_trades": {
            "value": n_trades,
            "required": f">= {MIN_OOS_TRADES}",
            "passed": n_trades >= MIN_OOS_TRADES,
        },
        "econ_sharpe": {
            "value": sharpe,
            "required": f"> {MIN_SHARPE_TRADE}",
            "passed": sharpe > MIN_SHARPE_TRADE,
        },
    }

    all_passed = all(c["passed"] for c in checks.values())
    failed_reasons = [f"{k}: {c['value']} (wajib {c['required']})" for k, c in checks.items() if not c["passed"]]

    return {
        "passed": all_passed,
        "gate_status": "PASS" if all_passed else "FAIL",
        "checks": checks,
        "failed_reasons": failed_reasons,
    }


def record_model_in_registry(
    version: str,
    feature_version: str,
    train_rows: int,
    oos_rows: int,
    metrics: dict[str, Any],
    gate_status: str,
    artifact_path: str | None,
    notes: str,
) -> None:
    """Mencatat model dan seluruh metrik audit ke tabel public.ml_model_registry."""
    conn = get_db_connection()
    cur = conn.cursor()
    cur.execute(
        """
        INSERT INTO public.ml_model_registry (
            version, trained_at, feature_version, train_rows, oos_rows,
            metrics, gate_status, artifact_path, is_active, notes
        )
        VALUES (
            %s, CURRENT_TIMESTAMP, %s, %s, %s, %s, %s, %s, FALSE, %s
        )
        ON CONFLICT (version) DO UPDATE SET
            feature_version = EXCLUDED.feature_version,
            train_rows = EXCLUDED.train_rows,
            oos_rows = EXCLUDED.oos_rows,
            metrics = EXCLUDED.metrics,
            gate_status = EXCLUDED.gate_status,
            artifact_path = EXCLUDED.artifact_path,
            is_active = FALSE,
            notes = EXCLUDED.notes,
            updated_at = CURRENT_TIMESTAMP
    """,
        (
            version,
            feature_version,
            train_rows,
            oos_rows,
            json.dumps(metrics),
            gate_status,
            artifact_path,
            notes,
        ),
    )
    conn.commit()
    conn.close()
    logger.info(f"💾 Model berhasil dicatat ke public.ml_model_registry: {version} (Status: {gate_status})")


def train_and_serialize_production(
    df: pd.DataFrame,
    output_dir: Path,
    version: str,
    calibrate_method: str = "sigmoid",
    metrics: dict[str, Any] | None = None,
    gate: dict[str, Any] | None = None,
) -> None:
    """
    Melatih model final pada seluruh sampel directional dan menyimpan artifak joblib
    beserta kontrak metadata terpadu yang kompatibel dengan scanner.
    """
    output_dir.mkdir(parents=True, exist_ok=True)

    directional_mask = df["label_barrier"].isin([1, -1])
    df_dir = df[directional_mask].copy().reset_index(drop=True)

    y_win = (df_dir["label_barrier"] == 1).astype(int).to_numpy()
    y_mae = pd.to_numeric(df_dir["target_mae"], errors="coerce").fillna(0.0).to_numpy()
    y_mfe = pd.to_numeric(df_dir["target_mfe"], errors="coerce").fillna(0.0).to_numpy()

    uniqueness = pd.to_numeric(df_dir["uniqueness"], errors="coerce").fillna(1.0).to_numpy()
    sample_weights = uniqueness

    X_mat = df_dir[FEATURE_COLUMNS].copy()
    for col in FEATURE_COLUMNS:
        X_mat[col] = pd.to_numeric(X_mat[col], errors="coerce")

    meta_cols = [c for c in ("signal_date", "t1_date", "days_to_t1", "episode_id") if c in df_dir.columns]
    meta_df = df_dir[meta_cols] if meta_cols else None

    logger.info("🚀 Melatih model produksi final (100% sampel terarah)...")
    base_clf = HistGradientBoostingClassifier(
        max_iter=80,
        max_depth=3,
        learning_rate=0.03,
        min_samples_leaf=10,
        monotonic_cst=MONOTONIC_CONSTRAINTS,
        random_state=42,
    )
    final_clf = PurgedCalibratedClassifier(
        base_estimator=base_clf,
        method=calibrate_method,
        inner_splits=3,
        purge_days=10,
    )
    final_reg_mae = HistGradientBoostingRegressor(
        max_iter=80,
        max_depth=3,
        learning_rate=0.03,
        min_samples_leaf=10,
        random_state=42,
    )
    final_reg_mfe = HistGradientBoostingRegressor(
        max_iter=80,
        max_depth=3,
        learning_rate=0.03,
        min_samples_leaf=10,
        random_state=42,
    )

    final_clf.fit(X_mat, y_win, sample_weight=sample_weights, meta_df=meta_df)
    final_reg_mae.fit(X_mat, y_mae, sample_weight=sample_weights)
    final_reg_mfe.fit(X_mat, y_mfe, sample_weight=sample_weights)

    joblib.dump(final_clf, output_dir / "classifier_win_prob.joblib")
    joblib.dump(final_reg_mae, output_dir / "regressor_mae.joblib")
    joblib.dump(final_reg_mfe, output_dir / "regressor_mfe.joblib")

    metrics_dict = metrics or {}
    gate_dict = gate or {}
    econ = metrics_dict.get("economic_metrics", {})

    feature_stats: dict[str, dict[str, float]] = {}
    for stat_col in ("foreign_zscore", "cmf14", "rsi14", "persistence_5d", "atr_pct", "fp_score"):
        if stat_col in X_mat.columns:
            s_col = X_mat[stat_col].dropna()
            if not s_col.empty:
                feature_stats[stat_col] = {
                    "mean": round(float(s_col.mean()), 6),
                    "std": round(float(s_col.std(ddof=1)) if len(s_col) > 1 else 0.0, 6),
                    "min": round(float(s_col.min()), 6),
                    "max": round(float(s_col.max()), 6),
                }

    meta = {
        "model_version": version,
        "version": version,
        "feature_version": "fs_v1",
        "trained_at": datetime.now().isoformat(),
        "n_samples": len(df_dir),
        "features": FEATURE_COLUMNS,
        "feature_columns": FEATURE_COLUMNS,
        "feature_stats": feature_stats,
        "calibration_method": calibrate_method,
        "gate_status": gate_dict.get("gate_status", "UNKNOWN"),
        "gate_passed": bool(gate_dict.get("passed", False)),
        "metrics_oos": {
            "roc_auc": float(metrics_dict.get("roc_auc", 0.0)),
            "pr_auc": float(metrics_dict.get("pr_auc", 0.0)),
            "brier_score": float(metrics_dict.get("brier_score", 0.0)),
            "calibration_slope": float(metrics_dict.get("calibration_slope", 0.0)),
            "ece": float(metrics_dict.get("ece", 0.0)),
            "optimal_threshold": float(metrics_dict.get("best_threshold", 0.50)),
            "expectancy": float(econ.get("expectancy", 0.0)),
            "profit_factor": float(econ.get("profit_factor", 0.0)),
            "max_drawdown": float(econ.get("max_drawdown", 0.0)),
            "n_trades": int(econ.get("n_trades", 0)),
        },
    }
    with open(output_dir / "model_metadata.json", "w", encoding="utf-8") as f:
        json.dump(meta, f, indent=2)

    logger.info(f"✨ Artifak model tersimpan di: {output_dir}")


def build_arg_parser() -> argparse.ArgumentParser:
    """Parser CLI `tools/train_v2_models.py`.

    Kontrak ini dipakai `auto_retrain.py`; perubahan flag wajib disertai
    pembaruan `auto_retrain.build_train_command` + test kontraknya.
    """
    parser = argparse.ArgumentParser(description="SMtracker ML V2 Meta-Labeling Training Pipeline")
    parser.add_argument(
        "--output-dir",
        type=Path,
        default=_ROOT / "models" / "v2.0",
        help="Direktori penyimpanan artifak model v2.0",
    )
    parser.add_argument("--n-splits", type=int, default=5, help="Jumlah fold Purged CV")
    parser.add_argument("--purge-days", type=int, default=10, help="Jendela purge hari")
    parser.add_argument(
        "--calibrate-method",
        type=str,
        default="sigmoid",
        choices=["sigmoid", "isotonic"],
        help="Metode kalibrasi probabilitas",
    )
    parser.add_argument(
        "--force-save",
        action="store_true",
        help="Simpan artifak model ke output-dir meskipun gagal acceptance gate",
    )
    parser.add_argument(
        "--version-name",
        type=str,
        default="",
        help="Nama versi model (default: v2.0-meta-hgb-YYYYMMDD_HHMMSS)",
    )
    parser.add_argument(
        "--include-weekends",
        action="store_true",
        help="Sertakan sinyal artifak Sabtu/Minggu saat memuat dataset (default: disaring)",
    )
    return parser


def main() -> int:
    args = build_arg_parser().parse_args()

    timestamp_str = time.strftime("%Y%m%d_%H%M%S")
    version = args.version_name or f"v2.0-meta-hgb-{timestamp_str}"

    logger.info("=" * 68)
    logger.info(f"🧠 SMtracker ML Engine V2.0 — Memulai Pelatihan ({version})")
    logger.info("=" * 68)

    # 1. Muat dataset
    try:
        df = load_dataset_from_db(exclude_weekends=not args.include_weekends)
    except Exception as exc:
        logger.error(f"❌ Gagal memuat dataset dari database: {exc}")
        return TRAIN_EXIT_USAGE

    # 2. Evaluasi Purged Walk-Forward CV
    try:
        metrics = evaluate_purged_walk_forward(
            df=df,
            n_splits=args.n_splits,
            purge_days=args.purge_days,
            calibrate_method=args.calibrate_method,
        )
    except Exception as exc:
        logger.error(f"❌ Evaluasi Purged CV gagal: {exc}")
        return TRAIN_EXIT_REJECTED

    # 3. Evaluasi Acceptance Gate
    gate = evaluate_acceptance_gates(metrics)
    metrics["acceptance_gate"] = gate

    logger.info("\n" + "=" * 68)
    logger.info("🏆 HASIL EVALUASI OUT-OF-SAMPLE (PURGED CV & KALIBRASI)")
    logger.info("=" * 68)
    logger.info(f"  • Classifier ROC-AUC      : {metrics['roc_auc']:.4f}")
    logger.info(f"  • Classifier PR-AUC       : {metrics['pr_auc']:.4f} (Base Rate: {metrics['base_rate']:.4f})")
    logger.info(f"  • Brier Calibration Score : {metrics['brier_score']:.4f} (Baseline: {metrics['baseline_brier']:.4f})")
    logger.info(f"  • Expected Calib Error    : {metrics['ece']:.4f}")
    logger.info(f"  • Calibration Slope       : {metrics['calibration_slope']:.4f}")
    logger.info(f"  • Fold ROC-AUC Std Dev    : {metrics['fold_roc_std']:.4f}")
    logger.info(f"  • Regressor MAE Error     : ±{metrics['regressor_mae']['mae']:.2f}% (R2: {metrics['regressor_mae']['r2']:.3f})")
    logger.info(f"  • Regressor MFE Error     : ±{metrics['regressor_mfe']['mae']:.2f}% (R2: {metrics['regressor_mfe']['r2']:.3f})")
    logger.info("  ------------------------------------------------------------")
    logger.info(f"  • Ambang Probabilitas Opt : {metrics['best_threshold']:.2f}")
    logger.info(f"  • Net Expectancy per Trade: {metrics['economic_metrics']['expectancy']*100:+.2f}%")
    logger.info(f"  • Profit Factor (Net)     : {metrics['economic_metrics']['profit_factor']:.2f}")
    logger.info(f"  • Max Drawdown            : {metrics['economic_metrics']['max_drawdown']*100:.2f}%")
    logger.info(f"  • Jumlah Trade OOS        : {metrics['economic_metrics']['n_trades']}")
    logger.info("=" * 68 + "\n")

    logger.info("🚦 ACCEPTANCE GATE EVALUATION (POIN 4):")
    for name, chk in gate["checks"].items():
        icon = "✅" if chk["passed"] else "❌"
        logger.info(f"   {icon} {name:<22}: {chk['value']} (wajib {chk['required']})")

    notes = ""
    artifacts_saved = False
    if gate["passed"]:
        logger.info("🎉 ACCEPTANCE GATE LULUS! Model layak masuk Shadow Mode.")
        notes = "Lulus seluruh kriteria statistik & ekonomi. Direkomendasikan untuk Shadow Mode 20 sesi."
        train_and_serialize_production(df, args.output_dir, version, args.calibrate_method, metrics=metrics, gate=gate)
        artifacts_saved = True
    else:
        logger.warning("❌ ACCEPTANCE GATE GAGAL — Model ditolak untuk promosi ke produksi.")
        notes = f"Ditolak acceptance gate: {'; '.join(gate['failed_reasons'])}"
        if args.force_save:
            logger.info("⚠️ Flag --force-save aktif: Menyimpan artifak riset untuk audit.")
            train_and_serialize_production(df, args.output_dir, version, args.calibrate_method, metrics=metrics, gate=gate)
            artifacts_saved = True

    # 4. Simpan ke Model Registry
    # Jangan klaim artifact_path bila artifak tidak ditulis: model yang ditolak
    # gate tanpa --force-save hanya menyisakan metrik, bukan file baru.
    record_model_in_registry(
        version=version,
        feature_version="fs_v1",
        train_rows=metrics["n_samples"],
        oos_rows=metrics["n_valid_oos"],
        metrics=metrics,
        gate_status=gate["gate_status"],
        artifact_path=(
            str(args.output_dir / "classifier_win_prob.joblib") if artifacts_saved else None
        ),
        notes=notes,
    )

    if not gate["passed"]:
        return TRAIN_EXIT_REJECTED

    return TRAIN_EXIT_OK


if __name__ == "__main__":
    sys.exit(main())
