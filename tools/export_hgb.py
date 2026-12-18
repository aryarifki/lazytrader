#!/usr/bin/env python3
"""Ekspor model joblib SMtracker (v1.5 calibrated HGB) ke JSON murni untuk Go.

Tidak mengubah artefak asli; hanya membaca dan menulis satu file JSON di
/root/lazytrader/models/. Dipakai oleh backend/internal/ingestion/scan (AI shadow).
Bentuk JSON:
{
  "version": "...", "gate_status": "...", "optimal_threshold": 0.5,
  "feature_columns": [...],
  "calibrated": [
     {"a": float, "b": float, "baseline": float, "learning_rate": float,
      "bin_thresholds": [[...], ...], "missing_bin": 255,
      "trees": [ {"nodes": [[value, feature_idx, num_threshold, missing_go_to_left, left, right, bin_threshold, is_leaf], ...]} ]}
  ],
  "regressors": {"mae": {...}, "mfe": {...}}
}
"""
from __future__ import annotations
import json
from pathlib import Path
import numpy as np
import joblib

SRC = Path("/root/SMtracker/models")
OUT = Path("/root/lazytrader/models")


def export_hgb(est) -> dict:
    bm = est._bin_mapper
    thr = []
    for f in range(len(bm.bin_thresholds_)):
        t = np.asarray(bm.bin_thresholds_[f], dtype=float)
        thr.append([float(x) for x in t])
    trees = []
    for it in est._predictors:
        for predictor in it:
            nodes = predictor.nodes
            rows = []
            for n in nodes:
                rows.append([
                    float(n["value"]),
                    int(n["feature_idx"]),
                    float(n["num_threshold"]),
                    int(n["missing_go_to_left"]),
                    int(n["left"]),
                    int(n["right"]),
                    int(n["bin_threshold"]),
                    int(n["is_leaf"]),
                ])
            trees.append({"nodes": rows})
    return {
        "baseline": float(np.ravel(est._baseline_prediction)[0]),
        "learning_rate": float(est.learning_rate),
        "bin_thresholds": thr,
        "missing_bin": int(bm.missing_values_bin_idx_),
        "trees": trees,
    }


def main() -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    meta = json.loads((SRC / "model_metadata.json").read_text())
    clf = joblib.load(SRC / "classifier_win_prob.joblib")
    mae = joblib.load(SRC / "regressor_mae.joblib")
    mfe = joblib.load(SRC / "regressor_mfe.joblib")
    calibrated = []
    for cc in clf.calibrated_classifiers_:
        block = export_hgb(cc.estimator)
        block["a"] = float(cc.calibrators[0].a_)
        block["b"] = float(cc.calibrators[0].b_)
        calibrated.append(block)
    payload = {
        "version": str(meta.get("model_version", "v1.5")),
        "gate_status": str(meta.get("gate_status", "UNKNOWN")),
        "optimal_threshold": float(meta.get("metrics_oos", {}).get("optimal_threshold", 0.5)),
        "feature_columns": list(meta.get("feature_columns", [])),
        "calibrated": calibrated,
        "regressors": {"mae": export_hgb(mae), "mfe": export_hgb(mfe)},
    }
    out_path = OUT / "hgb_v15.json"
    out_path.write_text(json.dumps(payload))
    print(f"wrote {out_path} ({out_path.stat().st_size} bytes)")


if __name__ == "__main__":
    main()
