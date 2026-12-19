# SMtracker ML artifact archive (read-only)

Frozen copy of every SMtracker ML artifact needed to reproduce its training pipeline.
Copied 2026-12-19 from `/root/SMtracker` before any LazyTrader-side ML work.
Originals untouched; nothing deleted.

- `MANIFEST.json` — sha256 + size + mtime + source path for every file (43 artifacts, 4,648,418 bytes).
- `db_*.json` — JSON exports of `ml_model_registry` (5 rows), `ml_feature_registry` (53 rows),
  `ml_feature_monitoring_logs` (91 rows), taken from `bandarmology` at archive time.

## Verify

```sh
python3 models/smtracker_archive/verify.py
```

Exit 0 = every file present and sha256 matches the manifest. Exit 1 = list of failures.

## Provenance notes

- `models/` = active v1.5 artifacts (2026-10-19). `models/v2.0/` = v2 experiment (2026-11-05, `gate_status: FAIL`).
- `models_backup_v1.5/` is byte-identical to `models/` (same sha256) — kept because SMtracker's
  `auto_retrain.py` rollback path expects it.
- `data/*.parquet|csv` are gitignored in SMtracker (`data/*.parquet`, `data/*.csv`); this archive is
  the only versioned copy.
- `.joblib` files require `scikit-learn` to load; `models/hgb_v15.json` in the parent dir is the
  JSON export and needs no pickle.
