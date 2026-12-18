# LazyTrader Stand-Alone — Rencana Eksekusi (Tahap 0)

Tanggal analisis: 2026-12-18
Repo terverifikasi: LazyTrader `5143fd2`, SMtracker `3c2b62f` (keduanya dengan changes/untracked lokal: `.gitignore` M; `AGENTS.md`, `.agents/`, `.opencode/` untracked).

## 1. Temuan verifikasi konteks (DB `bandarmology`, 2026-12-18)

Terverifikasi terhadap DB dan kode:

- `public.prices`: 945 ticker pada 10–14 Des, 946 pada 15–17 Des; max date 2026-12-17. 943 ticker aktif (`tickers.is_active`) + 3 non-aktif ada di prices 17 Des.
- `public.broker_flow` / `public.broker_activity`: 10 Des 830, 11 Des 576, 14 Des 5, 15 Des 833, 16 Des 450, 17 Des 0 (tidak ada baris). `broker_activity` 15 Des = 19.364 baris, 100% kolom `buy_lot` terisi.
- `terminal_engine.mmd_daily_candles`: 845 emiten/hari; `buy_brokers` non-kosong 14 Des 829, 16 Des 450, 17 Des 835 (17 Des sudah ditambal CTS oleh commit `3c2b62f`, tanpa penanda provenance).
- `terminal_engine.ipo_hunter_daily`: s.d. 2026-12-17 (316 baris); `ipo_hunter_master` 319 baris; `idx_broker_summary` s.d. 17 Des (17.201 baris).
- CTS manifest 2026-12-17 19:45:05: 100 file `daily` (`260729.csv`–`261217.csv`), 105 file total.
- `broker_activity` PK (date, ticker, broker_code); `broker_flow` PK (date, ticker); `prices` PK (date, ticker).
- Handler IPO Hunter Explorer memanggil `query1.finance.yahoo.com` (candle live, tidak menulis DB). Penulisan DB oleh backend Go hanya `public.users` dan `public.app_settings` (auth/user state) — IPO Hunter P1–P5 sendiri confirm tidak menulis data pasar.
- `public.broker_flow` (12 kolom) menyimpan sinyal `bandar_signal`, `bandar_signal_score`, `foreign_signal`, `conclusion_broker`, `conclusion_flow` yang di SMtracker berasal dari hasil analisis Stockbit (`pipeline.py::_broker_flow_rows` dari `fetch_analysis`/watchlist), bukan semata turunan lot.
- SMtracker `broker_api.py` punya: quota guard Redis (`stockbit_quota.py`, hard cap 1.350/18 jam), cooldown throttle 600 s, early stop, retry pass, circuit breaker, rotasi sesi HTTP 120 req, fallback distribution → order-trade/broker, block shuffle liquidity 5 hari.

### Perbedaan/adendum terhadap konteks yang diberikan

1. Rasio coverage ditulis "16 Des 450/837": di DB hanya ada 450 ticker unik (dari 946 ticker di `prices` hari itu). Denominator 837 tidak muncul di data; 835/837 kemungkinan angka emiten watchlist/CTS, bukan tabel DB.
2. `prices` tidak konstan 946 baris/hari: 945 untuk 10–14 Des, 946 untuk 15–17 Des.
3. 17 Des `mmd_daily_candles` sudah berisi `buy_brokers` untuk 835 dari 845 emiten (hasil backfill CTS `populate_mmd_from_ct.py`), meski `broker_activity` dan `broker_flow` 17 Des kosong. Ini memperkuat butuh provenance per baris.
4. `broker_activity` sudah punya kolom `buy_lot`/`sell_lot` terisi penuh (19.364/19.364 pada 15 Des) — dasar parity Tahap 1 langsung tersedia.
5. Backend LazyTrader tidak 100% read-only: menulis `public.users` (6 statement) dan `public.app_settings` (2 statement). Tidak menulis tabel pasar.
6. `broker_flow` kolom sinyal (`bandar_signal*`, `conclusion_*`) bergantung Stockbit; CTS tidak punya label bandar. Tanpa Stockbit, kolom itu harus diturunkan dari CTS+taxonomy (berportensi beda definisi) atau dibiarkan NULL untuk emiten non-prioritas. Keputusan perlu persetujuan Adryan.
7. `terminal_engine.mmd_daily_candles` 14 Des `buy_brokers` non-empty 829/845 (16 baris kosong), 17 Des 835/845.
8. Kedua repo punya working tree kotor (`.gitignore` termodifikasi, `AGENTS.md`/`.agents`/`.opencode` untracked). Commit tahap harus selektif per file.

## 2. Pemetaan tabel yang dibaca LazyTrader ke sumber baru

| Tabel dibaca LazyTrader | Sumber baru | Catatan |
|---|---|---|
| `public.prices` | IDX fetcher (3 req/hari) | Provenance `idx`; 943 aktif + 3 non-aktif |
| `public.tickers` | IDX/company profile | Universe + listing info |
| `public.broker_activity` | CTS harian (lot gross buy/sell per broker, 993 emiten) + Stockbit enrichment emiten prioritas | Provenance per baris: `cts` / `stockbit`; nilai rupiah & avg price & participant_type hanya dari Stockbit |
| `public.broker_flow` | Turunan `broker_activity` + `broker_taxonomy` + `prices`; label sinyal dari Stockbit hanya emiten prioritas | Kolom sinyal non-prioritas: NULL atau heuristik — perlu keputusan |
| `public.broker_taxonomy` | Migrasi sekali (93 baris, `setup_broker_taxonomy.py`) | Statis |
| `public.idx_broker_summary` | IDX fetcher | 17.201 baris, s.d. 17 Des |
| `public.idx_index_summary` | IDX fetcher | OHLC indeks harian |
| `public.company_shares` | IDX profile / S.csv CTS / migrasi riwayat | |
| `public.company_shareholders` | IDX company shareholders / KSEI | 8.910 baris; migrasi riwayat |
| `public.monthly_ownership_metrics` | KSEI/BAE monthly fetcher + turunan | Bulanan |
| `ownership_staging.*` (company_meta, idx_company_profiles, idx_company_shareholders, idx_shareholder_reports, ksei_balancepos_*, ksei_statis_*, composition_*, holders, ubo_*, majorholder_movements, conglomerate_groups, stockbit_conglomerate_catalogs, v_* views) | IDX profile fetcher + KSEI/BAE fetcher + migrasi sekali (katalog konglo, riwayat holder) | View ikut migrasi; katalog konglo statis |
| `ct_baseline.*` (groups, group_members, holders, t5, sid/pct history, ticker_meta, ihsg_*, ohlc_latest) | Migrasi sekali (baseline statis) | Tidak ada sumber ulang |
| `terminal_engine.ipo_hunter_daily/d0/master/holidays/sync_state` | CTS (S.csv, D0.csv, daily CSV, libur_bursa.json) | Sama seperti `populate_real_ipo_hunter.py` |
| `terminal_engine.mmd_daily_candles` | Turunan `prices` + `broker_activity` (lot CTS) | Provenance tiap baris ringkasan broker |
| `terminal_engine.mmd_tickers_meta` | Turunan `mmd_daily_candles`/`prices` | |
| `terminal_engine.mmd_daily_features` | Turunan (materialize fitur) | |
| `terminal_engine.foreign_flow_daily`, `foreign_flow_ihsg_summary`, `foreign_flow_screener` | Turunan `prices` (foreign buy/sell IDX) + ownership | |
| `terminal_engine.konglo_groups`, `konglo_stock_summary` | Turunan katalog konglo + `prices` + company shares | |
| `public.signals`, `analytics_daily_signals`, `signal_outcomes`, `ml_features`, `ml_labels`, `ml_model_registry`, `ml_feature_*` | Turunan scanner/ML; riwayat dimigrasi sekali, artefak model dipindah ke LazyTrader | Training tetap batch terpisah |
| `public.app_settings`, `public.users` | Milik aplikasi LazyTrader | Tidak berubah |
| Yahoo Finance candle live | Tidak masuk DB | Tetap hanya response API |

## 3. Rencana file-per-file

### Tahap 1 — Fondasi ingestion (repo LazyTrader)

Modul Go baru, satu binary CLI `lazytrader-ingest` (tanpa dependency Python di produksi):

- `backend/cmd/ingest/main.go` — CLI: `--source idx|cts|all`, `--date`, `--days`, `--dry-run`, `--mode shadow|active`.
- `backend/internal/ingestion/config.go` — env (`DATABASE_URL`, `CTS_BASE_URL`, flag mode).
- `backend/internal/ingestion/db.go` — pgxpool + transaksi batch.
- `backend/internal/ingestion/provenance.go` — tulis `ingestion_runs` + kolom provenance (usulan migrasi aditif, lihat bawah).
- `backend/internal/ingestion/idx/fetcher.go` — port `idx_api.py` (prices, tickers, idx_index_summary, idx_broker_summary; 3 request/hari).
- `backend/internal/ingestion/cts/manifest.go` — unduh manifest, pilih 100 file daily, urut terbaru dulu.
- `backend/internal/ingestion/cts/parser.go` — parser CSV gross buy/sell + dekripsi divisor tanggal (port `parse_and_decrypt_broker_csv`, tanpa filter IPO).
- `backend/internal/ingestion/cts/writer.go` — upsert ke `broker_activity` dengan provenance `cts` (buy_lot/sell_lot; buy_value/sell_value NULL), dan `ipo_hunter_daily`/`d0`/`master`.
- `backend/internal/ingestion/writer.go` — upsert idempoten (`ON CONFLICT`), urutan tanggal terbaru dulu, dry-run mencetak hitungan tanpa commit.
- `backend/internal/core/freshness/freshness.go` — hitung label kesegaran per emiten dari `max(trade_date)` + provenance; dipakai handler `stocks`, `mmd`, `ipo_hunter` (tambahan field JSON, aditif).
- `backend/internal/domains/terminal/mmd/repository.go`, `backend/internal/domains/investowl/stocks/handler.go`, `backend/internal/domains/terminal/ipo_hunter/handler.go` — sisipkan field `freshness` (non-breaking).
- `migrations/0001_ingestion_provenance.sql` — aditif: tabel `public.ingestion_runs` + kolom nullable `source varchar(16)` dan `source_fetched_at timestamptz` pada `broker_activity`, `broker_flow`, `prices`, `idx_index_summary`, `broker_activity` sudah punya `fetched_at` (pakai itu). Tidak mengubah kolom/PK inti.
- `tools/parity/cts_parity.py` — bandingkan lot CTS vs `broker_activity` 15 Des per emiten (ambang <1%).
- `backend/internal/ingestion/cts/parser_test.go`, `idx/fetcher_test.go` — unit test parser/divisor/idempoten.
- `deploy/lazytrader-ingest.service` + `.timer` (opsional manual dulu sesuai kebiasaan operator).

Gerbang Tahap 1: parity lot per emiten <1% pada hari lengkap (15 Des, 19.364 baris); run harian penuh IDX+CTS <30 menit; dry-run tidak menulis.

### Tahap 2 — Dual-run 5–10 hari bursa

- `migrations/0002_ingestion_shadow.sql` — schema `ingestion_shadow` berisi salinan struktur `broker_activity`, `broker_flow`, `prices` (bukan `LIKE` live; tabel sendiri) + provenance.
- `backend/internal/ingestion/writer.go` — switch `--mode shadow` menulis ke `ingestion_shadow.*`; `--mode active` menulis ke skema live dengan `source` terisi.
- `tools/parity/api_parity.py` — bandingkan response API lama (byte-per-byte) untuk endpoint MMD, IPO Hunter, Explorer, Foreign Flow, Konglo sebelum/sesudah.
- `tools/parity/coverage_report.go` (atau `.py`) — laporan coverage harian >=99% emiten aktif + diff AI Score/Explorer.
- `deploy/ingest-dualrun.sh` — jalankan IDX+CTS ingestion berdampingan SMtracker harian.

Gerbang Tahap 2: coverage >=99% emiten aktif 5–10 hari bursa; AI Score/Explorer tidak bergeser material; nol regresi field API lama.

### Tahap 3 — Stockbit pelengkap

- `backend/internal/ingestion/stockbit/client.go` — port pola `broker_api.py` (curl_cffi/HTTP2 tidak tersedia di Go; pakai `net/http` + TLS default, rotasi cookie jar sesi; tanpa spoof fingerprint).
- `backend/internal/ingestion/stockbit/quota.go` — Quota Guard Redis kompatibel `stockbit_quota.py` (key sama, hard cap 1.350/18 jam, reserve 850, TTL 00:05 UTC).
- `backend/internal/ingestion/stockbit/throttle.go` — cooldown 600 s, early stop, circuit breaker, retry pass; rate cap 90/menit (tidak dinaikkan).
- `backend/internal/ingestion/stockbit/enrich.go` — tulis nilai rupiah, avg price, participant_type, label bandar hanya untuk emiten prioritas; provenance `stockbit` per baris; tidak menimpa baris `cts` lot sebagai stockbit.
- `config/priority_tickers.yaml` — watchlist/IDX80; `--max-requests` anggaran eksplisit.
- `backend/internal/ingestion/stockbit/quota_test.go`, `throttle_test.go`.

Gerbang Tahap 3: request harian terukur <<1.350; tidak ada silent throttle beruntun tanpa pemulihan otomatis.

### Tahap 4 — Pipeline turunan

- `backend/internal/ingestion/derive/mmd.go` — port `populate_real_mmd_v2.py` (termasuk backfill broker summary CTS, provenance).
- `backend/internal/ingestion/derive/foreignflow.go` — port `populate_real_foreign_flow.py` + `etl_foreign_flow.py`.
- `backend/internal/ingestion/derive/konglo.go` — port `populate_real_konglo.py` (memakai katalog konglo + `company_shares`).
- `backend/internal/ingestion/derive/materialize.go` — port `materialize_mmd_features.py`.
- `backend/internal/ingestion/derive/ipo.go` — sentinel IPO Hunter, S.csv/D0/daily, holidays.
- `backend/internal/ingestion/scan/` — port `scanner.py` (AI Score, sinyal) dengan artefak model dari `models/` yang dimigrasi ke `lazytrader/models/`.
- `backend/internal/ingestion/audit/audit.go` — port `db_daily_audit.py` (integritas, self-healing terbatas).
- `backend/cmd/ingest/backup.go` — wrapper `pg_dump` + rotasi backup.
- `backend/internal/ingestion/cache/invalidate.go` — `SCAN+UNLINK` Redis DB1 + panggil `/api/v1/terminal/cache/refresh` (port `redis_safe_purge.py`, tanpa FLUSHDB).
- `migrations/0003_derived_provenance.sql` — kolom provenance untuk `mmd_daily_candles` (sudah ada `file_name`, tambah `source`), `konglo_*`, `foreign_flow_*`, `ipo_hunter_*`.
- `tools/parity/derived_parity.py` — bandingkan output turunan baru vs SMtracker pada hari sama.

Gerbang Tahap 4: output turunan parity dengan SMtracker pada hari sama; katalog konglo dan T5 KSEI tetap tampil di MMD dan IPO Hunter.

### Tahap 5 — Matikan SMtracker (hanya setelah persetujuan eksplisit Adryan)

- `scripts/archive_smtracker.sh` — arsip `/root/SMtracker` (tanpa `.env`/token) + catatan rollback.
- `deploy/crontab.rollback.md` — daftar cron yang dicabut (labeler 06:00, watchdog, canary report, backfill fundamentals, retrain, cloudflare reporter, dll) dan cara pasang ulang satu langkah.
- `docs/DEPLOYMENT_RUNBOOK.md` — update go-live + rollback.

## 4. Keputusan yang diminta sebelum Tahap 1

1. Persetujuan migrasi aditif `migrations/0001_ingestion_provenance.sql` (tabel `ingestion_runs` + kolom `source` nullable).
2. Untuk kolom sinyal `broker_flow` di emiten non-prioritas: isi NULL (jujur, tanpa Stockbit) atau turunkan heuristik dari CTS+taxonomy? Rekomendasi: NULL untuk non-prioritas, Stockbit untuk prioritas.
3. Apakah provenance ditaruh sebagai kolom nullable (`source`, `source_fetched_at`) atau tabel sidecar `ingestion_provenance(table, pk, source, fetched_at)` tanpa menyentuh tabel inti? Rekomendasi: kolom nullable aditif pada `broker_activity`; sisanya sidecar `ingestion_provenance`.
