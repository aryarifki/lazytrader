# ML Validation Discipline — Hasil Audit & Gerbang

> **Tanggal:** 2026-12-20 · **Basis:** arsip read-only `/root/SMtracker` (commit arsip `7fadb8e`)
> **Harness:** `tools/ml_validation/validate_ml.py` (8 subperintah, read-only ke DB kecuali `ml_ops`)
> **Bukti mentah:** `reports/ml_validation/*.json` (di-commit paksa; `reports/` gitignored)

---

## 1. Inventaris artefak + checksum

43 → **45 artefak**, **4.673.176 byte**, sha256 per file di `models/smtracker_archive/MANIFEST.json`.
Verifikasi ulang: `python3 models/smtracker_archive/verify.py` → `OK 45 artifacts, 4673176 bytes`, exit 0.

Isi: model v1.5 (4), v2.0 (4), `models_backup_v1.5` (4, byte-identik v1.5), `models_backup_v2.0` (4),
dataset `ml_dataset_clean.{parquet,csv}`, `ml_dataset_legacy_backup.parquet`, `expanded_labels.parquet`,
`ml_dataset_manifest.json`, `data/backups/ml_labels_pre_wilder_20261127.csv`, 9 skrip pipeline,
2 modul `src` (`purged_cv.py`, `ml_feature_extractor.py` + `__init__.py`), 7 migrasi ML, 2 log cron,
3 ekspor JSON tabel registry (`ml_model_registry` 5 baris, `ml_feature_registry` 53, `ml_feature_monitoring_logs` 91).

Asli tidak disentuh, tidak ada yang dihapus, tidak ada artefak hilang.

---

## 2. PIT audit — data-date vs available-date

`reports/ml_validation/pit_audit.json`

| Input | Temuan | Status |
| :--- | :--- | :---: |
| `broker_flow` | 152.980 baris; 51.400 tersedia ≤ H+1; **101.580 backfilled belakangan**; lag maks **342 hari**, rata-rata **87,2 hari** | **BOCOR** |
| `broker_flow` dipakai feature store | 35.763 baris dipakai; **25.383 (70,98%)** dikonsumsi sebelum tersedia; 23.911 (66,86%) telat >1 hari | **BOCOR** |
| Set latih berlabel | 602 baris; **227 (37,71%)** memakai `broker_flow` yang baru di-fetch setelah tanggal sinyal | **BOCOR** |
| KSEI bulanan | lag publikasi seragam **10 hari**; 10.050 baris ditandai `published_at_is_estimated`; 11 baris `published_at` NULL | Wajar |
| `ownership_as_of` | **0** baris `ownership_as_of > as_of_date` (filter `published_at <= as_of_date` benar) | LULUS |
| Label | 604 baris; 576 dibuat setelah barrier selesai (wajar, backfill 2026-11-05); lag maks 47 hari | Wajar |
| Corporate action | 6 split ≥ 2025-10-21; **6/6 harga TIDAK disesuaikan** (mis. DSSA 67.000 → 3.120, rasio 0,0466) | **BOCOR** |

Akar masalah `broker_flow`: extractor memfilter `date <= as_of_date` saja, tanpa `fetched_at <= as_of_date`.
Akar masalah split: `prices` menyimpan harga apa adanya; tidak ada penyesuaian split di `ml_features`/`ml_labels`.

Dampak terukur pada fitur: RMKE per 2026-07-17 punya `ret_1d = -0,821`, `atr_pct = 64,9` — murni artefak split 5:1, bukan pergerakan pasar.

---

## 3. Uji kebocoran (mutasi data masa depan)

`reports/ml_validation/leakage.json`

**Level bar (hapus/ubah data masa depan):** LULUS.
3 kasus (PRDA 2026-10-22, BBCA 2026-11-25, RMKE 2026-07-17), 58 fitur dibandingkan per kasus.
Hapus seluruh baris setelah `as_of_date` → **0 selisih**. Ubah harga masa depan ×10 dan volume ×100 → **0 selisih**.

**Level ketersediaan (yang benar-benar bocor):** GAGAL, 1 dari 3 kasus terkontaminasi.
RMKE 2026-07-17: pipeline memakai 67 baris `broker_flow`, **0 di antaranya sudah tersedia** pada tanggal itu.
Selisih 6 fitur: `cum_foreign_20d`, `cum_foreign_5d`, `foreign_net_pct_1d`, `foreign_net_pct_5d`, `foreign_zscore`, `persistence_5d` — semuanya berisi angka di baseline, `null` bila dihitung jujur.

---

## 4. Purged walk-forward, metrik per fold

`reports/ml_validation/walkforward.json` · 514 label usable (timeout & IN_FLIGHT dibuang), **35 tanggal sinyal unik**, `purge_days=10`, preprocessing (imputer median) di-fit **hanya** pada train fold.

| Fold | Train | Test | Tanggal test | ROC-AUC | PR-AUC | Brier | Kandidat dipurge | Label immature dibuang | Kebocoran t1 di train |
| :---: | ---: | ---: | :--- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 45 | 145 | 2026-09-23..24 | 0,6332 | 0,3326 | 0,2968 | 144 | 99 | 0 |
| 2 | 83 | 38 | 2026-09-25 | 0,5060 | 0,3709 | 0,4152 | 289 | 206 | 0 |
| 3 | 144 | 120 | 2026-09-26..29 | 0,6175 | 0,5383 | 0,3275 | 327 | 183 | 0 |
| 4 | 285 | 67 | 2026-09-30..12-10 | 0,3864 | 0,2916 | 0,3606 | 447 | 162 | 0 |

Rata-rata **0,5358** · std **0,0992** · min **0,3864** · max **0,6332** · Brier rata-rata **0,35**.
Tidak ada angka pooled — pooling menyembunyikan ketidakstabilan antar fold.

Purging terbukti bekerja: 99–206 baris per fold dibuang karena `t1_date` belum selesai sebelum test dibuka; 0 kebocoran tersisa.

**Sensitivitas embargo** (gap tambahan sebelum test): embargo 0 → 4 fold; 3 hari → 3 fold; 5 hari → 1 fold; **10 hari (satu horizon label penuh) → 0 fold**.
Dengan 35 tanggal sinyal unik, disiplin penuh tidak bisa dijalankan pada ukuran sampel ini.

---

## 5. Backtest event-driven — costed vs costless

`reports/ml_validation/backtest.json` · masuk di **open T+1**, keluar di sentuhan barrier pertama atau close horizon. Biaya: komisi 0,15%/sisi + slippage 0,20%/sisi = **0,70% round-trip**; lot 100 lembar; tick IDX pasca-2021; ARA/ARB dicek; modal Rp10 jt/trade.

| Metrik | Costless | Costed |
| :--- | ---: | ---: |
| Trade tereksekusi | 560 | 560 |
| Win rate | 27,86% | 26,96% |
| Rata-rata return | **−2,6852%** | **−3,3852%** |
| Median return | −4,3873% | −5,0873% |
| Expectancy | −2,6852% | −3,3852% |
| Profit factor | 0,3977 | 0,3181 |
| Total PnL (Rp) | −149.419.100 | −187.667.921 |
| Return kumulatif | −1503,72% | −1895,72% |
| Max drawdown | −1498,71% | −1890,01% |
| Trade terburuk | −23,96% | −24,66% |

**42 sinyal tidak tereksekusi** dan dicatat: 41 `t1_open_not_tradable` (open T+1 nol — suspensi), 1 `t1_open_at_arb_locked`.
Rincian exit: 360 lower barrier (rata-rata −7,36%), 134 upper barrier (+6,31%), 66 horizon end (−1,35%).

Biaya menambah kerugian 0,70 poin per trade; sinyal sudah rugi **sebelum** biaya.

---

## 6. Survivorship

`reports/ml_validation/survivorship.json`

- 984 ticker di `prices` (984.901 baris), 968 di antaranya diperdagangkan pada jendela studi 2025-10-21..2026-12-18.
- **636 dari 968 (65,7%) tidak pernah masuk feature store** → inilah jumlah emiten yang hilang karena hanya ticker likuid/aktif yang diambil.
- 275 dari 636 sebenarnya **lolos** filter likuiditas (≥120 hari & rata-rata nilai ≥Rp500 jt) tetapi tetap absen karena batas keras `LIMIT 200`.
- 361 sisanya ilikuid/delisted; 38 ticker berhenti diperdagangkan sebelum Des 2026 (17 sebelum Jun 2026), 19 di antaranya `is_active=false` di tabel `tickers`.
- 748 dari 968 ticker tidak pernah muncul di `signals`.
- Feature store hanya mencakup 332 ticker; `signals` 220 ticker; 112 ticker hanya dari jalur universe.

---

## 7. Registry & gerbang promosi

Migrasi `migrations/0006_ml_ops.sql` (schema `ml_ops`, terpisah dari `public.ml_model_registry` SMtracker agar tidak bertabrakan):
`model_registry` (satu model aktif maksimum, dijaga unique partial index), `forward_predictions`, `feature_drift`.

**Percobaan promosi `lazytrader-hgb-20261220` → `gate_status = FAIL`, `is_active = false`, tidak dipromosikan.**

Alasan tercatat apa adanya:
1. mean OOS ROC-AUC **0,5358** < 0,55
2. std ROC-AUC antar fold **0,0992** > 0,08
3. hanya **35** tanggal sinyal unik → fold walk-forward runtuh

Model lama tetap jalan; kegagalan dilaporkan, bukan disembunyikan. `decide_gate()` adalah fungsi murni yang diuji (`tools/ml_validation/test_validate_ml.py`, 8/8 lulus) — termasuk membuktikan model bagus **dipromosikan** dan model buruk **ditolak**.

**Studi forward dibekukan:** `forward-log` menolak versi non-aktif secara default. Untuk membuktikan jalur pipa, 2 prediksi 2026-12-18 (BBCA `prob_win=0,414628`, VICI `0,408764`, keduanya `would_trade=false`) dicatat dengan `--allow-unpromoted` dan ditandai dev history, **bukan** bukti OOS. `forward-resolve` mengisi outcome hanya setelah label matang (`touch_type <> 'IN_FLIGHT'`).

---

## 8. Yang sudah ada dan dibuktikan, bukan dibangun ulang

`PurgedCalibratedClassifier` (kalibrasi via inner purged split, threshold dari OOF inner saja) sudah ada di SMtracker dan lulus suite-nya:
`tests/test_purged_cv_wave3.py`, `tests/test_train_v2_wave3.py`, `tests/test_ml_model_v2_and_registry.py`, `tests/test_ml_features_poin2.py` → **26 passed**.

Yang tidak ada dan sekarang ada: audit data-date vs available-date, uji mutasi data masa depan, backtest berbiaya dengan tick/lot/ARA-ARB, hitungan survivorship, registry bergerbang, studi forward beku.

---

## 9. Kesimpulan

Model ML SMtracker **belum layak dipromosikan**. Tiga sebab independen, semuanya terukur:

1. **Kebocoran nyata** pada `broker_flow` (70,98% baris dipakai sebelum tersedia) dan harga tak disesuaikan split (6/6 split).
2. **Kinerja negatif bahkan tanpa biaya**: expectancy −2,69% per trade, profit factor 0,40, dari 560 trade.
3. **Sampel terlalu tipis** untuk walk-forward yang jujur: 35 tanggal sinyal unik, embargo satu horizon label menyisakan 0 fold.

Urutan perbaikan yang masuk akal: (a) tambahkan `fetched_at <= as_of_date` di `build_ml_features.py` dan sesuaikan split di `prices`; (b) kumpulkan ≥60 tanggal sinyal unik sebelum menilai ulang; (c) jalankan ulang `register` dan biarkan gerbang yang memutuskan.
