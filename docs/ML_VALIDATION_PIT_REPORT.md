# ML Validation — Point-in-Time Foundation & Dataset v2

Tanggal: 2026-12-20 · Lingkup: LazyTrader `ml_pit` + `tools/ml_validation` (SMtracker tidak diubah, cron Tahap 5 tidak disentuh).
Model lama tetap jalan. Tidak ada promosi: semua gerbang v2 **FAIL**.

## Ringkasan angka

| Butir | Hasil v2 | Pembanding v1 | Status |
|---|---|---|---|
| Kolom ketersediaan jujur | 10 sumber, lag terukur (Tabel 1) | tidak ada | selesai |
| Harga disesuaikan + provenance | 984.901 baris · 984 ticker · 43 split · 210 dividen | raw mentah | selesai |
| DSSA 67.000→3.120 | raw −95,34% → adjusted **+16,42%** | terbaca kejatuhan | diperbaiki |
| Semesta historis tanpa `LIMIT 200` | 54 bulan, coverage traded **99,77–100%** | cap 200 | selesai |
| Dataset v2 PIT | **43.383 baris · 890 ticker · 49 tanggal · 604 baris sinyal** | `ml_features` tanpa gate | selesai |
| Label v2 (adjusted) | 604 label · 602 usable · **37 tanggal sinyal unik** | 604 / 37 | selesai |
| Uji bocor dua level | L1 0 selisih · L2 0 survivor (108 fitur terbukti NULL) | tidak ada | **LULUS** |
| Walk-forward v2 | mean AUC **0,5483** · std 0,1062 · 4 fold | 0,5358 / 0,0992 / 4 fold | FAIL |
| Backtest v2 | costless −2,6607% · costed −3,3607% · PF 0,3195 | −2,6852% / −3,3852% / 0,3181 | negatif |
| Register v2 | gate FAIL, tidak dipromosikan | FAIL | tidak berubah |
| Forward study | beku (sha256 `72fc615a…`, 246.601 B) | — | menunggu 60 tanggal |

## 1. Kolom ketersediaan (`ml_pit.availability`, 3.226 baris)

Basis waktu dibedakan per sumber; `available_at` adalah waktu observasi nyata (WIB), bukan tanggal bursa.

| sumber | rata-rata lag (hari) | lag maks | tanggal | basis |
|---|---:|---:|---:|---|
| broker_flow | 132,3 | 342 | 296 | `fetched_at` |
| broker_activity | 132,3 | 342 | 296 | `fetched_at` |
| bae_monthly | 209,4 | 421 | 15 | `published_at` |
| t5_movements | 103,1 | 247 | 199 | `fetched_at` |
| mmd_features | 49,8 | 119 | 103 | `COALESCE(source_fetched_at, created_at)` |
| ksei_monthly | 10,0 | 10 | 11 | `published_at` |
| broker_flow_cts_derived | 0,0 | 0 | 5 | tanggal ingestion (eksplisit, bukan tanggal bursa) |
| corporate_action_splits | 0,0 | 0 | 151 | `ex_date` (**estimated=TRUE**, sumber tidak punya kolom pengumuman) |
| prices / ihsg_index | 0,0 | 0 | 1.075 | bar close |

Konsekuensi di dataset v2: `mmd_unavailable` = **43.383/43.383 (100%)** karena crawl MMD baru mulai 2026-11-23 (sumber memang belum ada saat keputusan historis — bukan bug); `broker_flow_unavailable` 9.784; `ownership_unavailable` 5.576; `rows_with_corporate_actions` 11.412.

## 2. Harga disesuaikan + provenance

- `ml_pit.prices_adjusted`: 984.901 baris, 984 ticker, 2022-07-01..2026-12-18, kolom raw + adj berdampingan, `split_factor`, `dividend_factor`, `adj_factor`, `actions_applied`.
- 43 split, 210 dividen dalam jendela. Kontrol 6/6 split (DSSA, MLPT, RMKE, RAJA, PBSA, BUAH): gap mentah −50,7% s.d. −95,3% menjadi −10,5% s.d. +25,2% setelah adjusted.
- DSSA 2026-04-08→04-09: raw 67.000→3.120 (−95,34%), adjusted 2.680→3.120 (**+16,42%**).

## 3. Semesta historis tanpa cap

- 54 bulan (2022-07..2026-12), `cap_applied: null`.
- Coverage ticker yang benar-benar traded per bulan: **99,77%** terendah (2025-10: 865/867), **100,0%** untuk 14 bulan sisanya di jendela studi.
- 77 ticker di jendela studi yang tidak masuk dataset semuanya punya **0 bar tradable** di jendela (suspensi/tidak diperdagangkan) — bukan survivor bias.
- Tidak ada ticker delisted yang dipotong selama jendela; ticker tetap dihitung di bulan-bulan ia trading.

## 4. Dataset v2 (`ml_pit.dataset_v2`)

- 43.383 baris · 890 ticker · 49 tanggal (37 tanggal sinyal + 12 akhir bulan tambahan yang bukan tanggal sinyal) · 604 baris pada tanggal sinyal (604/604 sinyal).
- `available_at <= decision_time` dengan cutoff **16:00 WIB** (`decision_cutoff_wib`); F1 diambil dari `ml_pit.f1_series` (238.161 baris, 890 ticker, 282 tanggal, paritas vs `compute_f1_technicals` lulus 72/72 kasus).
- Tanggal sinyal non-bursa (2026-09-19, 09-20, 09-26) memakai bar terakhir ≤ tanggal itu, tidak pernah bar masa depan.
- 604 dari 604 sinyal punya baris dataset (termasuk 3 tanggal non-bursa).

## 5. Label jujur (`ml_pit.labels_v2`)

- 604 label dibangun ulang dari harga adjusted (aturan triple-barrier sama: entry = close hari sinyal, ATR14 Wilder, barrier ±1,5 ATR, horizon 10 bar).
- 602 label usable (label_barrier terisi); 2 `IN_FLIGHT`. 37 tanggal sinyal unik (36 tanggal punya label_barrier terisi).
- vs label v1 (raw): cocok 588/604 (**97,35%**). 16 selisih semuanya 2026-09-23 karena v1 memakai `signals.entry_price`, bukan close hari sinyal.
- Kontrol isolasi split: jalur kode sama dijalankan pada raw vs adjusted → **0/604 selisih**. Jadi split bukan penyebab 16 selisih itu.
- Target gerbang: minimal **60 tanggal sinyal unik** sebelum gerbang promosi dibuka. Sekarang **37 → kurang 23 tanggal**.
- Laju: Sep 10, Okt 14, Nov 7, Des 6 (s.d. 18 Des) → 3 bulan terakhir rata-rata 10,3 tanggal/bulan → perkiraan **~2,2 bulan lagi (akhir Feb–awal Mar 2027)**. Forward study harus terus mencatat harian sampai minimal 60 tanggal sinyal.

## 6. Uji kebocoran dua level (`tools/ml_pit/test_leakage_v2.py`)

- 6 kasus (ticker, tanggal) dengan sumber terisi, 18 fitur per kasus.
- **Level 1** (drop/hapus bar masa depan, mutate bar setelah tanggal keputusan): **0 selisih** dari semua fitur — bukti matematika indikator kausal.
- **Level 2** (semua timestamp ketersediaan sumber didorong ke 2099): **0 survivor** dari 108 fitur yang terisi baseline — semua berubah NULL. Sumber yang memang tidak tersedia (mis. MMD dengan `mmd_is_missing`) dikecualikan dari hitungan karena bukan nilai terisi.
- Hasil: `reports/ml_pit/leakage_v2.json` → `overall_passed: true`.

## 7. Walk-forward purged v2 (`validate_ml.py walkforward --dataset v2`)

- 514 label biner usable (TIMEOUT dibuang), 35 tanggal sinyal unik, 4 fold dievaluasi dari 5 diminta.
- v2: mean ROC-AUC **0,5483** · std **0,1062** · min 0,3686 · max 0,6448 · Brier 0,3186.
- v1: mean 0,5358 · std 0,0992 · min 0,3864 · max 0,6332 · Brier 0,35.
- v2 sedikit lebih tinggi di mean (+0,0125) tetapi std lebih buruk; **gate FAIL** (threshold mean ≥ 0,55, std ≤ 0,08). Embargo 10 hari → 0 fold (data terlalu sedikit).
- Bukti: `reports/ml_pit/walkforward_v2.json`; baseline v1 tidak ditimpa (`reports/ml_validation/walkforward.json` utuh).

## 8. Backtest berbiaya v2 (`validate_ml.py backtest --dataset v2`)

- Menggunakan `ml_pit.labels_v2` + `ml_pit.prices_adjusted`; entry T+1 open, exit barrier touch / close horizon, tick IDX post-2021, friksi 0,70% round-trip.
- 560 trade tereksekusi, 42 tak terisi (41 `t1_open_not_tradable`, 1 `t1_open_at_arb_locked`).
- Costless expectancy: v2 **−2,6607%** vs v1 −2,6852% (win 28,04% vs 27,86%).
- Costed expectancy: v2 **−3,3607%** vs v1 −3,3852% (PF 0,3195 vs 0,3181).
- Perbaikan bersih ~0,025 pp di kedua metrik, tetapi **masih sangat negatif**. Tidak ada alasan promosi.
- Bukti: `reports/ml_pit/backtest_v2.json`.

## 9. Register & gerbang

- `validate_ml.py register --dataset v2 --version lazytrader-hgb-pit-20261220`:
  - gate_status **FAIL**; alasan: mean AUC 0,5483 < 0,55; std fold 0,1062 > 0,08; hanya 35 tanggal sinyal unik.
  - `promoted: false`; `is_active` tetap `false` untuk semua baris; model lama tidak disentuh.
  - registry: `lazytrader-hgb-20261220` (FAIL, inactive), `lazytrader-hgb-pit-20261220` (FAIL, inactive).
- Artefak dilatih hanya untuk keperluan forward study: `models/ml_ops/lazytrader-hgb-pit-20261220.joblib` (246.601 B, sha256 `72fc615a83b1a3fe133090316f2d7cc4ae7f0d6da3b9c4b5365f07052d8124a5`).

## 10. Forward study beku

- Manifest: `reports/ml_pit/forward_freeze.json` — versi, sha256 artefak, hash dataset latih (`893ef13f…`), aturan (prediksi dicatat `resolved_at IS NULL` sebelum hasil ada; resolusi hanya dari `ml_pit.labels_v2` setelah label matang; tanpa refit, tanpa promosi).
- Harness `tools/ml_pit/forward_pit.py`:
  - `log --version … --date … --shadow`: membaca `ml_pit.dataset_v2` tanggal itu, skor dengan artefak beku, tulis ke `ml_ops.forward_predictions`.
  - `resolve --version …`: isi `label_barrier/touch_type/t1_date/realized_return` hanya untuk label yang sudah ada di `ml_pit.labels_v2` dan `t1_date <= as_of`; baris terisi tidak pernah ditimpa.
- Uji plumbing: 2026-12-17 → 837 prediksi tercatat, 314 `would_trade`, resolve 0 (belum ada label). Baris uji dan baris dataset 2026-12-17 sudah dihapus kembali; dataset beku tetap 43.383/49/890.
- `build_pit.py dataset-v2` sekarang menghapus per jendela tanggal (bukan seluruh tabel) sehingga bisa dipanggil harian tanpa merusak 49 tanggal beku.

### Usulan cron (BELUM dipasang — proposal, menunggu persetujuan)

Cron Tahap 5 tidak diubah. Usulan dua entri (WIB, Sen–Jum):

```cron
30 17 * * 1-5 cd /root/lazytrader && /root/SMtracker/venv/bin/python3 tools/ml_pit/build_pit.py prices-adjusted --start 2025-06-01 && /root/SMtracker/venv/bin/python3 tools/ml_pit/build_pit.py f1-cache --start $(date +\%F) --end $(date +\%F) && /root/SMtracker/venv/bin/python3 tools/ml_pit/build_pit.py dataset-v2 --start $(date +\%F) --end $(date +\%F) --workers 2 && /root/SMtracker/venv/bin/python3 tools/ml_pit/forward_pit.py log --version lazytrader-hgb-pit-20261220 --date $(date +\%F) --shadow >> /var/tmp/forward_pit.log 2>&1
45 17 * * 1-5 cd /root/lazytrader && /root/SMtracker/venv/bin/python3 tools/ml_pit/build_pit.py labels-v2 --start $(date -d '45 days ago' +\%F) --end $(date +\%F) && /root/SMtracker/venv/bin/python3 tools/ml_pit/forward_pit.py resolve --version lazytrader-hgb-pit-20261220 >> /var/tmp/forward_pit.log 2>&1
```

Catatan: build satu hari terukur 3m13s dengan 2 worker; `prices-adjusted --start 2025-06-01` perlu diverifikasi ulang waktunya sebelum usulan ini diadopsi.

## 11. Verifikasi yang dijalankan

- `test_f1_parity.py` → OK, 72/72 pasang, 0 selisih.
- `test_leakage_v2.py` → exit 0, L1 true, L2 true, 0 survivor.
- `build_pit.py universe` → exit 0; `build_pit.py labels-v2` → exit 0 (control 0/604).
- `validate_ml.py walkforward/backtest/register --dataset v2` → exit 0 semua (gate FAIL dilaporkan).
- `forward_pit.py log/resolve` → exit 0; baris uji sudah dibersihkan.
- Dataset v2 live count: 43.383 baris · 890 ticker · 49 tanggal (setelah uji incremental dibersihkan).

## 12. Commit

- `a6eda26` schema ml_pit (`migrations/0007_ml_pit.sql`)
- `03cbe21` PIT builder + F1 parity + uji kebocoran dua level
- `f84126e` harness forward study beku
- `d92dbe0` dukungan dataset v2 di `validate_ml.py` (baseline v1 tidak ditimpa)
- laporan ini di-commit terpisah setelahnya.

Tidak ada push: gerbang belum lulus (aturan keras sesi sebelumnya).
