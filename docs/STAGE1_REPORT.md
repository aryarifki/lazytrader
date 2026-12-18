# Tahap 1 — Fondasi ingestion: bukti gerbang

Tanggal: 2026-12-18. Repo: `github.com/aryarifki/lazytrader`, commit hasil Tahap 1 (lihat git log).

## Migrasi

`/root/lazytrader/migrations/0001_ingestion_provenance.sql` dijalankan dengan `psql -v ON_ERROR_STOP=1`.
Hasil: `public.ingestion_runs`, `public.ingestion_provenance` terbuat; `public.broker_activity`
mendapat kolom nullable `source`, `source_fetched_at` + index. Kolom/PK inti tidak diubah.

## Parity lot CTS vs Stockbit (15 Des 2026)

Perintah: `tools/parity/cts_parity.py --date 2026-12-15 --csv cts_261215.csv`.
Hasil lengkap: `reports/cts_parity_20261215.json`.

| Metrik | Nilai |
|---|---|
| Ticker CTS | 861 |
| Ticker Stockbit | 833 |
| Ticker dengan baris lot Stockbit nyata | 475 |
| Cakupan terhadap Stockbit | 57,02% (358 ticker Stockbit hanya punya baris value-only, lot = 0) |
| Baris broker dibandingkan | 14.696 |
| Baris <1% | 14.630 (99,49%) |
| Ticker weighted <1% | 99,16% |
| Rata-rata selisih weighted per ticker | 0,039% |
| Selisih weighted agregat | 0,0105% |
| Median selisih per baris | 0,0% |
| Baris value-only Stockbit | 4.668 |
| Ticker CTS tanpa baris Stockbit | 28 |

Catatan metodologis: Stockbit `buy_lot`/`sell_lot` adalah **net** lot
(`buy_lot − sell_lot`), CTS menyimpan gross buy/sell. Parity dihitung atas net lot.
Baris Stockbit dengan lot 0 tetapi nilai rupiah ≠0 berasal dari fallback distribution
(`broker_api.py::_synthesize_md_from_distribution` menulis `blot/slot = "0"`) dan tidak
dibandingkan. 60 ticker memiliki satu baris dengan tanda net terbalik (1–12 lot), sehingga
ticker-strict agreement 87,37%, tetapi weighted per ticker tetap <1%.

**Gerbang parity: PASS** (ambang: weighted per emiten <1%).

## Durasi run harian penuh

Perintah: `lazytrader-ingest -source all -date 2026-12-17`.

| Run | Mode | Durasi | Baris ditulis |
|---|---|---|---|
| 1 | dry-run | 3,52 s | 0 |
| 2 | active | 5,62 s | 1.080 IDX + 18.616 CTS |
| 3 | active (ulang, idempoten) | 3,50 s | jumlah baris tidak berubah |

Detail run 2: IDX 946 prices + 88 broker summary + 46 index summary; CTS 863 ticker,
18.616 pasangan ticker/broker. Run 10 hari CTS (dry-run, terbaru dulu): 8,09 s.

**Gerbang durasi: PASS** (5,62 s ≪ 30 menit).

## Idempotensi & provenance

- `broker_activity` 17 Des: 18.616 baris, seluruhnya `source='cts'`; identik setelah run ke-2.
- Sidecar: `prices` 946 baris + `idx_broker_summary` 88 + `idx_index_summary` 46, semua `source='idx'`, tanggal 17 Des.
- Ledger: `ingestion_runs` 4 baris (2 IDX, 2 CTS) status `ok`, total 37.232 + 2.160 baris.
- Guard overwrite diuji dengan transaksi rollback: upsert CTS untuk baris 15 Des
  (`source IS NULL`, Stockbit) menghasilkan `INSERT 0 0`; nilai AADI/AK tetap 12.229 lot.
- `api/v1/terminal/mmd/tickers` dan `/api/stocks/{ticker}/history` mengembalikan field
  `freshness` tambahan; contoh AADI: `latest_price_date=2026-12-17`,
  `latest_broker_date=2026-12-17`, `broker_source=cts`, `label=fresh`.

## Verifikasi

- `go build ./...` sukses.
- `go test ./...`: semua paket PASS (termasuk `internal/ingestion/cts` 3 test parser/divisor/tanggal).
- `go vet ./internal/ingestion/... ./cmd/ingest` bersih.

## Sisa pekerjaan (Tahap 2+)

- Label sinyal `broker_flow` masih NULL untuk emiten non-prioritas di Tahap 1. Definisi persis
  dan ketersediaan bahan baku ada di `docs/SIGNAL_DEFINITIONS.md`; keputusan final diukur
  dari parity label CTS vs Stockbit di Tahap 2.
- `foreign_signal`/`conclusion_flow` 0/833 pada 15 Des karena jalur backfill `_flow_row`
  menetapkan NULL; Tahap 2 harus memakai hari/sumber berlabel foreign aktif.
- CTS hanya menulis lot; `buy_value`/`sell_value`/`avg price`/`participant_type` masih NULL
  untuk baris `source='cts'` sampai Tahap 3.
