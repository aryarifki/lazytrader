# Tahap 4 — Pipeline turunan LazyTrader stand-alone

Tanggal eksekusi: 2026-12-18 → 2026-12-19. Repo `/root/lazytrader`, branch `main`.

Commit Tahap 4 (berurutan):

| Commit | Isi |
| :--- | :--- |
| `0283936` | `feat(derive)` pipeline turunan CTS (broker_flow, MMD, foreign flow, konglo, IPO) + migrasi provenance `0003` |
| `acc1cd3` | `feat(scan)` port penuh scanner SMtracker ke Go (AI HGB v1.5, gate, regime, portfolio risk) + ekspor model JSON |
| `745048e` | `test(parity)` parity turunan vs SMtracker (MMD, foreign flow, konglo, analitik, sinyal, IPO) |
| `31d8804` | `feat(ops)` audit+self-heal, invalidasi cache Redis SCAN+UNLINK, backup pg_dump rotasi, entrypoint pipeline penuh flock |
| `f4a71c9` | `fix(scan)` RSI seed NaN pada delta pertama (parity scanner 236/236) + parity turunan & scanner lagi |
| `f073dde` | `fix(ops)` ledger run penuh `ingestion_runs` |

Status: **gerbang Tahap 4 lulus** kecuali dua selisih sumber yang dilaporkan apa adanya
(coverage `broker_flow` 18 Des 99,76% dan 2 emiten tanpa baris CTS — lihat §2).
SMtracker **belum dimatikan**; dual-run berlanjut sampai Tahap 5 disetujui Adryan.

## 1. Cakupan `broker_flow` per tanggal (gerbang ≥99% emiten aktif)

| Tanggal | Emiten aktif (volume>0) | Tercover `total_value>0` | Coverage | Emiten bolong |
| :--- | ---: | ---: | ---: | :--- |
| 2026-12-11 | 834 | 833 | 99,88% | `TRUE` |
| 2026-12-14 | 831 | 831 | **100,00%** | — |
| 2026-12-15 | 835 | 833 | 99,76% | `ANDA`, `BUAT` |
| 2026-12-16 | 837 | 837 | **100,00%** | — |
| 2026-12-17 | 837 | 837 | **100,00%** | — |
| 2026-12-18 | 834 | 832 | 99,76% | `PUDP`, `TRUE` |

Celah 14/16/17/18 Des: **tertutup** (14/16/17 Des 100%; 18 Des 99,76%).
Penyebab bolong terverifikasi, bukan bug pipeline: emiten tersebut ada di header CSV CTS
tetapi tidak punya satu pun baris broker (kolom `JB`/`AF` nol) dan tidak punya baris
`public.broker_activity` pada tanggal itu — sumber CTS memang tidak memuat transaksi broker
untuk emiten tersebut. `ANDA`/`BUAT` di 15 Des juga tidak punya baris `broker_activity`
(datang ke DB baru 16 Des).

Sumber provenance: 832/832 baris 18 Des bertanda `source='cts_derived'`; 0 baris NULL;
0 baris `stockbit` pada tanggal itu (Stockbit hanya menyentuh emiten prioritas dan
tidak menimpa baris CTS).

## 2. Parity turunan vs SMtracker (tanggal sama, DB yang sama)

`tools/parity/derived_parity.py` (baca-saja). Semua tabel **PARITY OK** untuk 5 tanggal uji:

| Tanggal | MMD candle | MMD features | Foreign flow | Konglo | Analytics | Signals | IPO |
| :--- | :-: | :-: | :-: | :-: | :-: | :-: | :-: |
| 2026-12-14 | OK (831) | OK (846) | OK (944) | OK (945) | OK (0) | OK (0) | OK (315) |
| 2026-12-15 | OK (835) | OK (847) | OK (945) | OK (945) | OK (0) | OK (0) | OK (316) |
| 2026-12-16 | OK (837) | OK (847) | OK (945) | OK (945) | OK (0) | OK (0) | OK (316) |
| 2026-12-17 | OK (837) | OK (847) | OK (945) | OK (945) | OK (0) | OK (0) | OK (316) |
| 2026-12-18 | OK (834) | OK (834) | OK (945) | OK (945) | OK (236) | OK (0) | OK (315) |

Rincian metrik kunci:

- **MMD candle**: 834 baris harga aktif 18 Des, `close/volume` selisih **0**, candle hilang **0**,
  candle dengan broker map **832** (2 kosong = emiten tanpa broker CTS).
- **MMD features**: 834 baris, selisih `close` **0**, selisih `volume` **0**, baris hilang **0**.
- **Foreign flow daily**: 945 baris, selisih nilai vs rumus SMtracker
  `(foreign_buy−foreign_sell)×close/1e9` **0**, baris hilang **0**.
- **Konglo**: snapshot 18 Des 945 baris, 322 punya grup, 41 grup katalog, selisih harga vs
  `public.prices` **0**, baris hilang **0**.
- **IPO Hunter**: daily 315 baris, master 319, D0 317, holiday 157, forward-fill 5.
- **Analytics/signals**: 236 baris `analytics_daily_signals` 18 Des (230 punya `ml_win_prob`),
  label `SHADOW_REJECTED` 228, `REJECTED` 6, `SUPPRESSED` 2; `signals` baru 0 (tidak ada
  kandidat lolos portfolio risk).

### Parity engine scanner Go vs `scanner.py` (18 Des, 236 ticker)

`tools/parity/scan_parity.py`: **SCAN PARITY OK** — 236/236 ticker sama, seluruh field
numerik & kategorikal identik (`composite_score`, `ts`, `sm`, `sec`, `wp`, `vcp`, `cmf`,
`rsi`, `mfi`, `vr`, `atr`, `lp/sl/tp`, `sl_pct`, `tp_pct`, `rr_ratio`, `rs_score`,
`gate_penalty`, `fund_penalty`, `phase_bonus`, `big_cap_bonus`, `persistence_5d`,
`foreign_zscore`, `wconf`, `ml_win_prob`, `ml_label`).

Dua kelas selisih yang **bukan** cacat dan dinormalisasi eksplisit oleh tool:

1. **`gate_notes` 2 baris** (`BBRI`, `TLKM`): Go menulis catatan portfolio-risk
   (`BLOCKED: CORRELATION_LIMIT …`) langsung ke baris analitik; `scanner.py` menulisnya
   ke `all_calc` sesudah dump diambil. Perilaku produksi Python identik (baris
   `scanner.py:2545-2553`). Tool membandingkan inti gate dan menghitung catatan portfolio
   terpisah (`portfolio_note_only=2`).
2. **`None` Python vs nol Go** pada 6 ticker pump (`RLCO`, `FILM`, `GTRA`, …): perbedaan
   bentuk dump, bukan nilai; didaftar di `shape_only_null_vs_zero`.

Selisih nyata yang ditemukan dan diperbaiki di Tahap 4: **RSI** `TGUK` 46,5 vs 46,3 →
penyebab `pandas s.diff()` menghasilkan NaN di indeks 0, sedangkan Go memulai dari 0.
Perbaikan: seed NaN pada delta pertama (`indicators.go`, commit `f4a71c9`). Sesudah
perbaikan, `ml_win_prob` `TGUK` juga ikut identik.

### Parity AI Score MMD (Stockbit vs CTS)

`cmd/score_parity` 18 Des, 60 ticker volume terbesar:
**0 ticker berpindah bucket**, 5 ticker skor bergeser, `mean_abs_score_delta` **0,2**,
selisih maksimum **5** poin (`PSAB` 54 vs 49, `RAJA` 36 vs 32, sisanya ≤1).
Selisih berasal dari perbedaan broker map hari itu (Stockbit net lot vs CTS gross→net),
bukan dari candle — candle kedua sisi identik.

## 3. Durasi run produksi penuh + idempotensi

`deploy/ingest-full.sh [--date YYYY-MM-DD]` — satu perintah, sesudah bursa tutup:

```
idx → cts → derive(broker_flow,mmd,materialize,foreign_flow,konglo,ipo) → scan → ops(audit,heal,cache,backup)
```

| Run | Tanggal | Durasi | Ledger `ingestion_runs` |
| :--- | :--- | ---: | :--- |
| 1 | 2026-12-18 | 70 s | ledger belum ada |
| 2 | 2026-12-18 | 54 s | ledger belum ada |
| 3 | 2026-12-18 | 63 s | ledger belum ada |
| 4 | 2026-12-18 | 68 s | id 40 `interrupted` (bug ledger) |
| 5 | 2026-12-18 | 47 s | id 45 `interrupted` (bug ledger) |
| 6 | 2026-12-18 | 44 s | id 50 `ok` 44 s |
| 7 | 2026-12-18 | 71 s | id 55 `ok` 70 s |

Maksimum terukur **71 detik**, jauh di bawah batas 30 menit. Rincian satu run
(`debug/full_20261218.log`): idx 2,6 s, cts 3,5 s, derive 18–22 s, scan 6,5–8,4 s,
ops 21–30 s (backup `pg_dump` 165 MB = 20–29 s).

Idempotensi terverifikasi: run berulang pada tanggal sama menghasilkan angka identik
(`broker_flow` 832, MMD 834, features 834, ff 945, analytics 236, IPO 315) dan
5/5 endpoint API byte-identik antar dua run berurutan
(`reports/parity/api_compare_s4_gate_a_to_s4_gate_b.json` → `"regression": false`).
`flock -n` menolak run kedua saat run pertama berjalan:
`ABORT: run lain masih memegang /var/tmp/lazytrader-full.lock`.

## 4. Audit, self-healing, cache, backup

`cmd/ops -steps audit,heal,cache,backup`:

- **Audit** (port `db_daily_audit.py`): freshness `is_synced=true`, `lag_days=0`
  (prices/broker_flow/broker_activity/idx_broker_summary/idx_index_summary semua 2026-12-18);
  coverage 99,76% (832/834); integrity `orphan_flow=0`, `zero_price_anomaly=0`;
  composite 11/11 tanggal bursa tercover, `is_complete=true`.
  Laporan harian ditulis ke `reports/coverage/<tanggal>.json`.
- **Self-heal** (terbatas, idempoten): menandai placeholder `broker_flow` dan mengisi
  `gate_notes` kosong. Run 18 Des: 0 baris perlu diperbaiki (tidak ada placeholder).
- **Cache**: `SCAN`+`UNLINK` pada Redis DB terminal (`REDIS_DB_TERMINAL`), proteksi
  `rate_limit:` dan `setting:`; **tanpa FLUSHDB/FLUSHALL**. Run 18 Des: `scanned=2 deleted=2
  protected=0 ok=true`.
- **Backup**: `pg_dump | gzip` ke `/root/lazytrader/backups/`, rotasi `keep=7`
  (165 MB/run, 20–29 s). Run terakhir memangkas `lazytrader_20261218_232243.sql.gz`.

## 5. Regresi API lama

`tools/parity/api_parity.py`, 5 endpoint legacy
(`mmd/tickers`, `stocks/BBCA/history`, `ipo-hunter/explorer`, `ipo-hunter/list`,
`konglo/groups`):

- Snapshot sesudah vs sesudah pada tanggal bursa sama: **5/5 byte-identik**,
  `"regression": false`.
- Snapshot baseline Tahap 3 vs Tahap 4: berbeda, tetapi seluruh selisih berasal dari
  **hari bursa baru** yang kini ada di DB (bukan perubahan bentuk response):
  `latest_date` 17→18 Des, `total_days` 1→4/5 pada emiten yang datanya baru masuk,
  `last_close`/`price_change` IPO mengikuti harga 18 Des, `day_returns` `None`→0,
  jumlah `konglo_groups` 39→41 (katalog konglo baru terisi), jumlah `mmd_tickers` 849→851.
  Struktur/shape response 5/5 identik.

## 6. Verifikasi build & test

```
go build ./...      → lulus
go vet ./...        → lulus
go test ./...       → 22 paket ok, 0 FAIL
```

Paket baru Tahap 4: `internal/ingestion/{derive,scan,audit,cache,backup}`,
`cmd/{derive,scan,ops}`; model `models/hgb_v15.json` (497.263 byte) diekspor
`tools/export_hgb.py` dan inferensinya identik numerik dengan sklearn 1.7.2.

## 7. Sisa pekerjaan / batas

- **Coverage 18 Des 99,76%**: `PUDP` (volume 100 lot) dan `TRUE` (32,2 juta lot) tidak punya
  baris broker di CSV CTS hari itu. Bukan defek pipeline; kalau Adryan ingin 100%, satu-satunya
  jalur jujur adalah Stockbit untuk dua emiten itu (belum dijadwalkan).
- **Backfill 14–17 Des**: `materialize`/`foreign_flow` dijalankan ulang manual untuk tanggal
  itu agar features/ff terisi (`mmd_daily_features` 846/847/847/847, `foreign_flow_daily`
  944/945/945/945). Jalur produksi normal hanya memproses tanggal terakhir; backfill
  multi-tanggal belum jadi flag entrypoint.
- **`signals` baru 0** pada 18 Des karena 2 kandidat diblokir portfolio risk (korelasi
  dengan posisi OPEN `BBCA`/`SRTG`) dan 2 lainnya SUPPRESSED. Ini perilaku SMtracker,
  bukan kegagalan.
- **SMtracker belum dimatikan.** Cron dual-run dan `run_daily.sh` manual tetap seperti
  sebelumnya; tidak ada cron 22:00 yang dipasang.
