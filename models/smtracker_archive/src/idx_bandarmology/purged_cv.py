#!/usr/bin/env python3
"""
Purged Walk-Forward Time-Series Split Engine & Purged Calibrated Classifier
=============================================================================
Implementasi validasi silang (Cross-Validation) finansial berbasis prinsip
Marcos López de Prado (Advances in Financial Machine Learning, Ch. 7):

1. Walk-Forward Expanding/Rolling Window:
   Menghormati panah waktu (Arrow of Time) dengan batas fold yang sejajar
   pada tanggal sinyal unik (tidak pernah memotong tanggal yang sama).

2. Purging (Pembersihan Tumpang Tindih + Episode Exclusion):
   Menghapus sampel latih (train) yang tanggal penyelesaiannya (t1_date /
   exit_date / business-day horizon) tumpang tindih dengan awal periode uji
   (test_start_date), serta menghapus sinyal episode_id yang sama.

3. Embargoing (Masa Tenggang Walk-Forward):
   Dalam walk-forward CV, train selalu mendahului test (tidak ada sampel
   post-test yang perlu di-embargo). Parameter `embargo_days` opsional
   menambah jarak sebelum `test_start_date` untuk eliminasi autokorelasi.
"""

from __future__ import annotations

from typing import Any, Generator
import numpy as np
import pandas as pd
from sklearn.base import BaseEstimator, ClassifierMixin, clone
from sklearn.isotonic import IsotonicRegression
from sklearn.linear_model import LogisticRegression


def _resolve_trade_end_dates(df_sorted: pd.DataFrame, signal_dates: pd.Series, purge_days: int) -> np.ndarray:
    """Menentukan tanggal penyelesaian label (t1_date) per baris pada df_sorted."""
    n = len(df_sorted)
    end_dates = np.full(n, np.datetime64("NaT", "ns"), dtype="datetime64[ns]")

    if "t1_date" in df_sorted.columns:
        t1_parsed = pd.to_datetime(df_sorted["t1_date"], errors="coerce").to_numpy(dtype="datetime64[ns]")
        valid = ~np.isnat(t1_parsed)
        end_dates[valid] = t1_parsed[valid]

    if "exit_date" in df_sorted.columns:
        missing = np.isnat(end_dates)
        if np.any(missing):
            exit_parsed = pd.to_datetime(df_sorted["exit_date"], errors="coerce").to_numpy(dtype="datetime64[ns]")
            fill_mask = missing & (~np.isnat(exit_parsed))
            end_dates[fill_mask] = exit_parsed[fill_mask]

    missing = np.isnat(end_dates)
    if np.any(missing):
        if "days_held" in df_sorted.columns:
            bars = pd.to_numeric(df_sorted["days_held"], errors="coerce").fillna(purge_days).to_numpy()
        elif "days_to_t1" in df_sorted.columns:
            bars = pd.to_numeric(df_sorted["days_to_t1"], errors="coerce").fillna(purge_days).to_numpy()
        else:
            bars = np.full(n, purge_days, dtype=float)
        bars_int = np.maximum(0, np.rint(bars)).astype(int)
        sig_d64 = signal_dates.to_numpy(dtype="datetime64[D]")
        bday_end = np.busday_offset(sig_d64[missing], bars_int[missing], roll="forward")
        end_dates[missing] = bday_end.astype("datetime64[ns]")

    return end_dates


def _snap_date_boundaries(signal_dates_ns: np.ndarray, n_samples: int, n_splits: int) -> list[int]:
    """Menentukan batas split pada awal tanggal sinyal unik agar tanggal yang sama tidak terbelah."""
    # Posisi awal setiap tanggal unik dalam array terurut
    _, first_idx = np.unique(signal_dates_ns, return_index=True)
    date_starts = np.sort(first_idx)
    if len(date_starts) < 2:
        return []

    candidates = date_starts[1:]  # batas valid > 0 dan < n_samples
    if len(candidates) == 0:
        return []

    boundaries: list[int] = []
    prev_b = 0
    for k in range(1, n_splits + 1):
        target = int(round(n_samples * k / (n_splits + 1)))
        valid_cands = candidates[candidates > prev_b]
        if len(valid_cands) == 0:
            break
        # Pilih batas tanggal unik terdekat dengan target
        nearest_idx = int(np.argmin(np.abs(valid_cands - target)))
        chosen = int(valid_cands[nearest_idx])
        # Sisakan minimal 1 tanggal untuk fold berikutnya bila memungkinkan
        remaining_splits = n_splits - k
        if remaining_splits > 0 and chosen >= valid_cands[-1]:
            # Jika masih ada kandidat lebih awal, mundur agar fold berikutnya tidak kosong
            earlier = valid_cands[valid_cands < valid_cands[-1]]
            if len(earlier) > 0:
                chosen = int(earlier[-1])
        if chosen > prev_b and chosen < n_samples:
            boundaries.append(chosen)
            prev_b = chosen

    return boundaries


class PurgedTimeSeriesSplit:
    """
    Purged & Embargoed Walk-Forward Time-Series Splitter.

    Kompatibel dengan arsitektur scikit-learn cross-validation splitter.
    Menghasilkan indeks posisional (0..n-1) yang valid untuk `.iloc` dan NumPy.
    """

    def __init__(
        self,
        n_splits: int = 5,
        purge_days: int = 20,
        embargo_pct: float = 0.01,
        max_train_size: int | None = None,
        embargo_days: int = 0,
    ) -> None:
        if n_splits < 2:
            raise ValueError("n_splits minimal harus bernilai 2.")
        self.n_splits = n_splits
        self.purge_days = purge_days
        self.embargo_pct = embargo_pct
        self.max_train_size = max_train_size
        self.embargo_days = max(0, int(embargo_days))

    def get_n_splits(self, X: pd.DataFrame | None = None, y: Any = None, groups: Any = None) -> int:
        return self.n_splits

    def split(
        self,
        X: pd.DataFrame,
        y: Any = None,
        groups: Any = None,
    ) -> Generator[tuple[np.ndarray, np.ndarray], None, None]:
        """
        Menghasilkan tuple indeks posisional (train_indices, test_indices) untuk setiap fold.

        X WAJIB memiliki kolom 'signal_date'. Jika memiliki kolom 't1_date', purging
        memakai tanggal penyelesaian aktual `t1_date < test_start_date`. Jika memiliki
        kolom 'episode_id' (atau `groups` diberikan), episode yang muncul di test
        akan dikeluarkan dari train.
        """
        if not isinstance(X, pd.DataFrame):
            raise TypeError("X harus berupa pandas DataFrame dengan kolom 'signal_date'.")
        if "signal_date" not in X.columns:
            raise KeyError("X wajib memiliki kolom 'signal_date' untuk partisi berbasis waktu.")

        n_samples = len(X)
        if n_samples < self.n_splits * 2:
            raise ValueError(f"Jumlah sampel ({n_samples}) terlalu sedikit untuk {self.n_splits} fold.")

        signal_dates_raw = pd.to_datetime(X["signal_date"]).to_numpy(dtype="datetime64[ns]")
        order = np.argsort(signal_dates_raw, kind="mergesort")
        df_sorted = X.iloc[order].reset_index(drop=True)
        signal_dates = pd.to_datetime(df_sorted["signal_date"])
        signal_dates_ns = signal_dates.to_numpy(dtype="datetime64[ns]")

        trade_end_dates = _resolve_trade_end_dates(df_sorted, signal_dates, self.purge_days)

        # Episode / group identifier untuk mencegah episode yang sama bocor antar fold
        if groups is not None:
            group_arr = np.asarray(groups)[order]
        elif "episode_id" in df_sorted.columns:
            group_arr = df_sorted["episode_id"].to_numpy()
        else:
            group_arr = None

        boundaries = _snap_date_boundaries(signal_dates_ns, n_samples, self.n_splits)
        if not boundaries:
            return

        # Walk-forward: dalam expanding/rolling window, train selalu mendahului test
        # sehingga tidak ada sampel post-test yang perlu dipotong via embargo_pct.
        embargo_delta = np.timedelta64(self.embargo_days, "D")

        for idx_b, test_start_idx in enumerate(boundaries):
            test_end_idx = boundaries[idx_b + 1] if idx_b + 1 < len(boundaries) else n_samples
            if test_end_idx <= test_start_idx:
                continue

            test_idx_array = np.arange(test_start_idx, test_end_idx)
            test_start_date = signal_dates_ns[test_start_idx]
            purge_cutoff = test_start_date - embargo_delta

            raw_train_idx = np.arange(0, test_start_idx)
            if self.max_train_size is not None and len(raw_train_idx) > self.max_train_size:
                raw_train_idx = raw_train_idx[-self.max_train_size:]

            # 1. PURGING PROTOCOL:
            # - signal_date train harus ketat sebelum test_start_date
            # - trade_end_date (t1_date) train harus ketat sebelum purge_cutoff
            purged_mask = (
                (signal_dates_ns[raw_train_idx] < test_start_date)
                & (trade_end_dates[raw_train_idx] < purge_cutoff)
            )

            # 2. EPISODE EXCLUSION PROTOCOL:
            if group_arr is not None:
                test_groups = {
                    g for g in group_arr[test_idx_array]
                    if g is not None and not (isinstance(g, float) and np.isnan(g)) and not pd.isna(g)
                }
                if test_groups:
                    ep_mask = np.array(
                        [g not in test_groups for g in group_arr[raw_train_idx]],
                        dtype=bool,
                    )
                    purged_mask = purged_mask & ep_mask

            clean_train_idx = raw_train_idx[purged_mask]
            if len(clean_train_idx) == 0:
                continue

            yield order[clean_train_idx], order[test_idx_array]

    def summary_folds(self, X: pd.DataFrame, target_col: str = "target_win") -> pd.DataFrame:
        """Menghasilkan tabel ringkasan diagnostik & verifikasi 0 leakage per fold."""
        rows = []
        sig_all = pd.to_datetime(X["signal_date"])
        has_t1 = "t1_date" in X.columns
        t1_all = pd.to_datetime(X["t1_date"], errors="coerce") if has_t1 else None

        for fold, (train_idx, test_idx) in enumerate(self.split(X), 1):
            train_sub = X.iloc[train_idx]
            test_sub = X.iloc[test_idx]

            train_sig = sig_all.iloc[train_idx]
            test_sig = sig_all.iloc[test_idx]

            train_min_date = str(train_sig.min().date())
            train_max_date = str(train_sig.max().date())
            test_min_date = str(test_sig.min().date())
            test_max_date = str(test_sig.max().date())

            total_candidate = int((sig_all < test_sig.min()).sum())
            purged_count = max(0, total_candidate - len(train_sub))

            if t1_all is not None:
                train_t1 = t1_all.iloc[train_idx]
                max_train_t1 = str(train_t1.max().date()) if train_t1.notna().any() else "N/A"
                leakage_n = int((train_t1 >= test_sig.min()).sum())
            else:
                max_train_t1 = "N/A"
                leakage_n = 0

            train_wr = (train_sub[target_col] == 1).mean() * 100 if target_col in train_sub else 0.0
            test_wr = (test_sub[target_col] == 1).mean() * 100 if target_col in test_sub else 0.0

            rows.append({
                "Fold": fold,
                "Train N": len(train_sub),
                "Purged N": purged_count,
                "Test N": len(test_sub),
                "Train Dates": f"{train_min_date} .. {train_max_date}",
                "Max Train t1": max_train_t1,
                "Test Dates": f"{test_min_date} .. {test_max_date}",
                "Leakage N": leakage_n,
                "Train Win%": f"{train_wr:.1f}%",
                "Test Win%": f"{test_wr:.1f}%",
            })

        return pd.DataFrame(rows)


class PurgedCalibratedClassifier(BaseEstimator, ClassifierMixin):
    """
    Wrapper kalibrasi probabilitas menggunakan inner PurgedTimeSeriesSplit.

    Menghindari kebocoran kalibrasi (unpurged K-fold / future leakage) serta
    menyimpan `oof_probs_` dari inner purged OOF untuk nested threshold tuning.
    """

    def __init__(
        self,
        base_estimator: Any,
        method: str = "sigmoid",
        inner_splits: int = 3,
        purge_days: int = 10,
    ) -> None:
        self.base_estimator = base_estimator
        self.method = method
        self.inner_splits = inner_splits
        self.purge_days = purge_days

    @staticmethod
    def _extract_pos_prob(est: Any, X: Any) -> np.ndarray:
        probs = est.predict_proba(X)
        return np.asarray(probs[:, 1], dtype=float)

    @staticmethod
    def _to_logit(p: np.ndarray) -> np.ndarray:
        clipped = np.clip(p, 1e-6, 1.0 - 1e-6)
        return np.log(clipped / (1.0 - clipped))

    def fit(
        self,
        X: Any,
        y: np.ndarray,
        sample_weight: np.ndarray | None = None,
        meta_df: pd.DataFrame | None = None,
    ) -> "PurgedCalibratedClassifier":
        y_arr = np.asarray(y, dtype=int)
        n = len(y_arr)
        w_arr = np.asarray(sample_weight, dtype=float) if sample_weight is not None else None
        self.classes_ = np.array([0, 1], dtype=int)
        self.oof_probs_ = np.full(n, np.nan, dtype=float)
        self.calibrator_: Any = None
        self.is_calibrated_: bool = False
        self.inner_oof_valid_: int = 0

        raw_prior = float(np.average(y_arr, weights=w_arr)) if w_arr is not None else float(np.mean(y_arr))
        self.train_prior_: float = float(np.clip(raw_prior, 1e-6, 1.0 - 1e-6))

        oof_prior = np.full(n, np.nan, dtype=float)
        if meta_df is not None and "signal_date" in meta_df.columns and n >= max(20, self.inner_splits * 4):
            meta_reset = meta_df.reset_index(drop=True)
            inner_cv = PurgedTimeSeriesSplit(
                n_splits=self.inner_splits,
                purge_days=self.purge_days,
            )
            oof_raw = np.full(n, np.nan, dtype=float)
            for tr_idx, te_idx in inner_cv.split(meta_reset):
                if len(np.unique(y_arr[tr_idx])) < 2:
                    continue
                est_inner = clone(self.base_estimator)
                X_tr = X.iloc[tr_idx] if hasattr(X, "iloc") else X[tr_idx]
                X_te = X.iloc[te_idx] if hasattr(X, "iloc") else X[te_idx]
                w_tr = w_arr[tr_idx] if w_arr is not None else None
                if w_tr is not None:
                    est_inner.fit(X_tr, y_arr[tr_idx], sample_weight=w_tr)
                    in_prior = float(np.average(y_arr[tr_idx], weights=w_tr))
                else:
                    est_inner.fit(X_tr, y_arr[tr_idx])
                    in_prior = float(np.mean(y_arr[tr_idx]))
                oof_raw[te_idx] = self._extract_pos_prob(est_inner, X_te)
                oof_prior[te_idx] = float(np.clip(in_prior, 1e-6, 1.0 - 1e-6))

            self.oof_probs_ = oof_raw
            valid = ~np.isnan(oof_raw)
            n_valid = int(valid.sum())
            self.inner_oof_valid_ = n_valid
            if n_valid >= 30:
                y_oof = y_arr[valid]
                p_oof = oof_raw[valid]
                n_pos = int((y_oof == 1).sum())
                n_neg = int((y_oof == 0).sum())
                if n_pos >= 5 and n_neg >= 5:
                    w_oof = w_arr[valid] if w_arr is not None else None
                    if self.method == "isotonic":
                        iso = IsotonicRegression(y_min=1e-6, y_max=1.0 - 1e-6, out_of_bounds="clip")
                        iso.fit(p_oof, y_oof, sample_weight=w_oof)
                        self.calibrator_ = iso
                    else:
                        x_cal = (self._to_logit(p_oof) - self._to_logit(oof_prior[valid])).reshape(-1, 1)
                        lr = LogisticRegression(C=1.0, solver="lbfgs", max_iter=1000)
                        lr.fit(x_cal, y_oof, sample_weight=w_oof)
                        if float(lr.coef_[0, 0]) > 0.0:
                            self.calibrator_ = lr
                    self.is_calibrated_ = self.calibrator_ is not None

        # Fit model utama pada seluruh data latih fold
        self.estimator_ = clone(self.base_estimator)
        if w_arr is not None:
            self.estimator_.fit(X, y_arr, sample_weight=w_arr)
        else:
            self.estimator_.fit(X, y_arr)

        # Jika inner OOF tersedia dan calibrator terpasang, kalibrasi juga oof_probs_ dengan prior masing-masing inner fold
        if self.calibrator_ is not None:
            valid = ~np.isnan(self.oof_probs_)
            if np.any(valid):
                self.oof_probs_[valid] = self._apply_calibrator(self.oof_probs_[valid], prior=oof_prior[valid])

        return self

    def _apply_calibrator(self, p_raw: np.ndarray, prior: float | np.ndarray | None = None) -> np.ndarray:
        if self.calibrator_ is None:
            return np.clip(p_raw, 1e-6, 1.0 - 1e-6)
        if isinstance(self.calibrator_, IsotonicRegression):
            p_cal = self.calibrator_.predict(np.clip(p_raw, 1e-6, 1.0 - 1e-6))
        else:
            prior_val = getattr(self, "train_prior_", 0.5) if prior is None else prior
            prior_arr = np.asarray(prior_val, dtype=float)
            x_cal = (self._to_logit(p_raw) - self._to_logit(prior_arr)).reshape(-1, 1)
            p_cal = self.calibrator_.predict_proba(x_cal)[:, 1]
        return np.clip(np.asarray(p_cal, dtype=float), 1e-6, 1.0 - 1e-6)

    def predict_proba(self, X: Any) -> np.ndarray:
        p_raw = self._extract_pos_prob(self.estimator_, X)
        p_cal = self._apply_calibrator(p_raw)
        return np.column_stack([1.0 - p_cal, p_cal])

    def predict(self, X: Any) -> np.ndarray:
        return (self.predict_proba(X)[:, 1] >= 0.5).astype(int)


if __name__ == "__main__":
    from pathlib import Path
    data_path = Path(__file__).resolve().parent.parent.parent / "data" / "ml_dataset_clean.parquet"
    if not data_path.exists():
        print(f"File data tidak ditemukan di {data_path}. Jalankan export_ml_dataset.py terlebih dahulu.")
    else:
        df = pd.read_parquet(data_path)
        print(f"📊 Menguji PurgedTimeSeriesSplit pada dataset {len(df)} baris:")
        cv = PurgedTimeSeriesSplit(n_splits=5, purge_days=20)
        summary = cv.summary_folds(df)
        print(summary.to_string(index=False))
