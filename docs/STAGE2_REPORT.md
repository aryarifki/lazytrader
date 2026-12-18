# Tahap 2 — Dual-run Shadow LazyTrader (bukti & angka)

Tanggal eksekusi: 2026-12-18. Repo: LazyTrader `52549f5` → commit Tahap 2 di bawah.
Mode: **shadow** — ingestion menulis `ingestion_shadow.*`; produksi tetap baca jalur lama.
Tidak ada data CTS yang ditulis ke `public.broker_flow` (kolom sinyal), sesuai mandat.

## 1. Migration `0002_ingestion_shadow.sql` (aditif)

Diterapkan dengan `psql -v ON_ERROR_STOP=1 -f`. Schema `ingestion_shadow` berisi 5 tabel:
`broker_activity` (PK date,ticker,broker_code), `broker_flow` (PK date,ticker), `prices`,
`idx_broker_summary`, `idx_index_summary`. Semua punya kolom `source` + `shadow_written_at`.
Tidak ada ALTER/DROP pada tabel produksi, tidak ada perubahan PK/kolom inti.

## 2. Mode shadow di writer Go

`backend/internal/ingestion/config.go`: `Target(mode, table)` → `public.*` (active) atau
`ingestion_shadow.*` (shadow). `writer.go` & `cts/writer.go` menerima target schema-qualified.
Guard anti-timpa produksi tetap: `ON CONFLICT ... WHERE public.broker_activity.source='cts'`
(baris Stockbit/legacy tidak pernah ditimpa). Sidecar provenance hanya ditulis di mode active;
tabel shadow memakai kolom `source` sendiri.

Verifikasi kode: `go build ./cmd/ingest ./cmd/score_parity`, `go vet ./cmd/... ./internal/ingestion/...`,
`go test ./...` — semua lulus.

## 3. Dual-run harian + ledger (`ingestion_runs`)

Skrip `deploy/ingest-dualrun.sh`: IDX + CTS mode shadow, `flock -n`, log ke `debug/dualrun_YYYYMMDD.log`.
Cron dipasang: `15 13 * * 1-5` (20:15 WIB = sesudah bursa tutup), backup crontab
`/root/crontab.pre-dualrun.20261218`. Rollback: `crontab -l | grep -v ingest-dualrun | crontab -`.
Pipeline harian SMtracker (`run_daily.sh`) **tidak** disentuh / tidak dipasang di cron.

Ledger mencatat per run: `source`, `target_table`, `trade_date`, `mode`, `rows_written`,
`status`, `detail` (durasi ms, ticker, coverage emiten aktif, file CTS). Contoh terverifikasi
(run id 15): `mode=shadow`, `rows=18654`, `coverage_pct=99.7601918465`, `duration_ms=2093`.

Uji jalannya dual-run penuh: `22,446 s` (IDX 1.080 baris + CTS 18.654 baris) ≪ 30 menit.

## 4. Coverage harian & parity lot — 9 hari bursa

`tools/parity/daily_report.py`, CSV CTS dari manifest, dibanding ke `public.broker_activity`
pada hari sama. "Emiten aktif" = ticker di `prices` dengan `volume>0 AND value>0`.

| Tanggal | Coverage emiten aktif | Baris lot dibanding | Baris <1% | Weighted per emiten |
|---|---|---|---|---|
| 2026-12-08 | 100,00% (832/832) | 16.636 | 99,48% | 96,58% |
| 2026-12-09 | 100,00% (834/834) | 18.134 | 99,61% | 97,74% |
| 2026-12-10 | 99,88% (829/830) | 2.962 | 99,43% | 96,24% |
| 2026-12-11 | 99,88% (833/834) | 335 | 99,70% | 92,86% |
| 2026-12-14 | 100,00% (831/831) | 18.083 | 100,00% | 100,00% |
| 2026-12-15 | 100,00% (835/835) | 14.696 | 99,49% | 99,16% |
| 2026-12-16 | 100,00% (837/837) | 11.079 | 100,00% | 100,00% |
| 2026-12-17 | 100,00% (837/837) | 17.854 | 100,00% | 100,00% |
| 2026-12-18 | 99,76% (832/834) | 17.878 | 100,00% | 100,00% |

- **Gerbang coverage ≥99%: LULUS** (minimum 99,76%).
- **Gerbang parity lot ≥99% baris <1%: LULUS** (minimum 99,43%).
- `weighted per emiten` (selisih agregat per ticker) adalah metrik informasi tambahan;
  terendah 92,86% (11 Des, hanya 335 baris) — bukan gerbang yang disepakati.
- Baris menyimpang 200% adalah tanda net-lot berlawanan (contoh 11 Des `WAPO:YP` CTS +15
  vs Stockbit −15; Stockbit lot=0 dengan nilai tetap ada). Jujur dilaporkan, tidak disembunyikan.
- Bukti: `reports/parity/daily_*.json`, `reports/parity/summary.json`.

## 5. Celah CTS aman di produksi (item 5 mandat)

`broker_activity` lot diisi CTS via mode active dengan guard anti-timpa:
- 14 Des: 18.876 baris → 18.755 `source='cts'`, 121 baris Stockbit legacy tetap utuh.
- 16 Des: 18.808 baris → 11.675 `source='cts'`, 7.133 baris legacy tetap utuh.
- 18 Des: 18.654 baris, 0 legacy (hari berjalan).
- `prices` 18 Des dilengkapi IDX (946 baris, 834 bertransaksi).
- `broker_flow` produksi **tidak** ditulis turunan CTS.

## 6. Parity label sinyal (item 4 mandat)

`tools/parity/signal_parity.py` mem-port definisi `docs/SIGNAL_DEFINITIONS.md` persis
(fallback `_synthesize_md_from_distribution`: `avg5 = top5`, ambang 5%/20%, tie→top5).
Nilai rupiah CTS = lot × 100 × tavg harga IDX (taksiran). Hasil turunan ditulis
**hanya** ke `ingestion_shadow.broker_flow` (`source='cts_derived'`), bukan produksi.

Hari dengan `foreign_signal` aktif dipakai (bukan 15 Des yang 0/833):

| Tanggal | bandar_signal | bandar_signal_score | foreign_signal | conclusion_broker (token) | conclusion_flow (token) |
|---|---|---|---|---|---|
| 2026-10-02 | 56,40% (467/828) | 56,40% | 0,12% (1/828) | 56,28% | 0,00% |
| 2026-10-05 | 81,57% (677/830) | 81,57% | 7,23% (60/830) | 67,71% | 0,00% |

**0 dari 5 sinyal mencapai ambang ≥90%.** Sesuai mandat, keputusan `cts_derived` vs NULL
untuk emiten non-prioritas **ditangguhkan** menunggu angka + persetujuan Adryan — tidak
diputuskan di sini. `conclusion_flow` tidak terukur: Stockbit selalu NULL (0/149.841 baris
historis), jadi tidak ada label pembanding. `foreign_signal` rendah karena endpoint
foreign-domestic Stockbit tidak ber-tanggal dan sebagian besar NEUTRAL saat backfill.
Bukti: `reports/parity/signal_20261002.json`, `signal_20261005.json`.

## 7. AI Score & Explorer (item 6 mandat)

`backend/cmd/score_parity/main.go`: candle OHLCV identik untuk kedua sisi, hanya broker map
hari itu yang dibedakan — Stockbit (`public.broker_activity`, net lot) vs CTS
(`ingestion_shadow.broker_activity`, gross→net). `GroupPerf`/T5 nil (C4=0), jadi perbandingan
konservatif. 60 emiten bertransaksi teratas pada 15/16/17 Des:

- **Score shifted: 0 emiten**, **bucket berubah: 0 emiten**, mean absolute delta = 0.
- Alasan teknis: AI Score pada `scoring.go` bergantung pada price/resume streaks, bukan broker
  lot; broker map hanya masuk ke `korelasi` fallback (`corrCount==0`) dan badge bandar.
  Karena 99,4%+ baris lot identik, badge tidak berubah.
- Bukti: `reports/parity/ai_explorer_20261215.json` (60 emiten, detail per ticker).

## 8. Parity API (item 3 mandat)

`tools/parity/api_parity.py` snapshot 5 endpoint sebelum/sesudah dual-run, GET saja:
`mmd/tickers`, `stocks/{ticker}/history`, `ipo-hunter/explorer`, `ipo-hunter/list`,
`konglo/groups`. Field aditif yang diizinkan: `freshness`.

Hasil: `regression=false` — 5/5 endpoint status 200 identik dan field lama byte-identik
setelah di-strip dari `freshness`. Bukti: `reports/parity/api_compare_before_to_after.json`.

## 9. Ringkasan gerbang Tahap 2

| Gerbang | Hasil | Status |
|---|---|---|
| Coverage harian ≥99% emiten aktif | min 99,76% (9 hari) | **LULUS** |
| Parity lot ≥99% baris <1% | min 99,43% (9 hari) | **LULUS** |
| Kesepakatan label sinyal ≥90% | 0/5 sinyal ≥90% | **DILAPORKAN**, keputusan ditangguhkan |
| Nol regresi field API lama | 5/5 endpoint identik | **LULUS** |
| Run harian penuh <30 menit | 22,4 s | **LULUS** |

Tahap 3 (Stockbit pelengkap) dan Tahap 4 (pipeline turunan) belum dimulai.
Push ke `origin/main` dilakukan hanya setelah gerbang di atas terverifikasi.

## Cara menjalankan ulang

```bash
# dual-run shadow harian (aman dijalankan berulang)
flock -n /tmp/lazytrader_dualrun.lock /root/lazytrader/deploy/ingest-dualrun.sh

# parity 9 hari + label sinyal + API
set -a && . /root/SMtracker/.env && set +a
/root/SMtracker/venv/bin/python tools/parity/daily_report.py --dates 2026-12-08,...
/root/SMtracker/venv/bin/python tools/parity/signal_parity.py --date 2026-10-05 --csv <file>
python3 tools/parity/api_parity.py --label before && python3 tools/parity/api_parity.py --label after --compare before
```

Rollback cron: `crontab -l | grep -v ingest-dualrun | crontab -` (restore dari
`/root/crontab.pre-dualrun.20261218` bila perlu). Rollback migration shadow:
`DROP SCHEMA ingestion_shadow CASCADE;` — hanya menghapus tabel bayangan, tidak menyentuh produksi.
Risiko: tabel shadow tumbuh ~20k baris/hari; jalankan `mem-guard status` bila build ulang.
