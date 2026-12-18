# Tahap 3 — LazyTrader stand-alone (Stockbit pelengkap + perbaikan label)

Tanggal eksekusi: 2026-12-18. Repo: `b3c63dc` → commit Tahap 3 di bawah.
Keputusan label non-prioritas (`cts_derived` vs NULL) **tetap ditangguhkan** —
tidak diputuskan di sini, menunggu Adryan.

## Bagian A — Bedah kegagalan label

### A1. Audit definisi (selesai)

`docs/SIGNAL_AUDIT.md` berisi audit baris-per-baris terhadap kode produksi.
Kesimpulan: **rumus** di `docs/SIGNAL_DEFINITIONS.md` benar (ambang ±5%,
penyebut `total`, `type=="Asing"`, satuan rupiah, tie top5, `_lbl` 5%/20%,
`_flow_row` → NULL). Yang meleset adalah interpretasi `NEUTRAL`:

- `_foreign_domestic_section` memetakan `net_foreign is None` ("unavailable")
  DAN `net_foreign == 0` ("balanced") ke label yang sama `NEUTRAL`.
- Saat endpoint empty, semua angka jadi 0 → label collapse ke `NEUTRAL`.
- `signal_parity.py` Tahap 2 menghitung baris zero-fill ini sebagai label nyata.

Bukti produksi (149.841 baris `public.broker_flow`): `foreign_signal` =
107.051 NULL + 42.790 NEUTRAL + **0 label nyata**; seluruh 42.790 NEUTRAL
memiliki `foreign_net_flow=0, domestic_net_flow=0, total_value=0`.

### A2. `conclusion_flow` mati — rekomendasi pensiun

**0/149.841 non-NULL.** Jalur backfill `_flow_row` selalu menetapkan NULL;
jalur live hanya mengisi `fd.conclusion` yang tidak pernah tersedia pada
sumber 149.841 baris. Rekomendasi: pensiunkan kolom; jangan pernah menulis
turunan CTS ke sana, jangan jadikan gerbang. Implementasi Tahap 3 menulis
NULL untuk kolom ini di `ingestion_shadow.broker_flow`.

### A3. Pengukuran ulang (sesudah definisi diperbaiki)

Perubahan `tools/parity/signal_parity.py`: baris zero-fill
(`total_value=0` dan net flow=0) dikeluarkan dari penyebut; kolom tanpa label
nyata ditandai `dead_column_never_populated`; gerbang hanya atas sinyal terukur.

| Tanggal | Baris nyata | Zero-fill dibuang | bandar_signal | score | conclusion_broker | foreign/flow |
|---|---|---|---|---|---|---|
| 2026-10-02 | 827 | 1 | 56,35% (466/827) | 56,35% | 56,35% | dead |
| 2026-10-05 | 603 | 227 | **93,20% (562/603)** | **93,20%** | **93,20%** | dead |

5 Okt: **3/3 sinyal terukur lolos ≥90%**. 2 Okt: 0/3 — selisih 43,65 poin
adalah perbedaan bahan baku jujur (Stockbit `avg5` 5-hari asli vs fallback
CTS `avg5=top5` hari tunggal). Tidak diklaim lolos.
Bukti: `reports/parity/signal_20261002.json`, `signal_20261005.json`.

## Bagian B — Stockbit pelengkap (implementasi Go)

Paket baru `backend/internal/ingestion/stockbit/`:

| File | Isi |
|---|---|
| `quota.go` | Redis guard dengan key identik `stockbit_quota.py`: `stockbit:quota:{UTC date}`, `stockbit:quota:rolling`, `stockbit:quota_exhausted`, `stockbit:daily_done:{date}`. Cap 1.350/18 jam, reserve 850, fail-open saat Redis mati, `daily` vs `backfill` role, lapor sisa kuota. |
| `throttle.go` | Token bucket 90 req/menit (burst 1, jitter 0,8–1,2×), cooldown silent-throttle 10 menit, circuit breaker 2 batch berat → 75 s pendinginan → early stop, adaptive rate (floor 45). |
| `client.go` | Bearer auth dari `BROKER_API_TOKEN` (tidak pernah dicetak), TLS browser (utls Chrome), rotasi sesi tiap 120 request/5 menit atau pada 429/silent throttle, `marketdetectors` dulu → deteksi respons tanpa `from` → fallback `order-trade/broker/distribution` + retry pass 3×. |
| `enrich.go` | `_accdist`, `_lbl`, `RP`, `SynthesizeMD` (avg5=top5, blot/slot=0), `BuildActivities` (nilai rupiah + avg price + participant_type, provenance `stockbit`), `BuildFlow` (label bandar; foreign_signal/conclusion_flow sengaja NULL). |
| `config.go` | Parser `config/priority_tickers.yaml` (watchlist 10 + IDX80 80 = 81 unik setelah deduplikasi). |

CLI `backend/cmd/stockbit/main.go`: `-scope priority|all`, `-mode dry-run|shadow`,
`-role daily|backfill`, `-limit`, `-rate`, `-out`, `-verbose`. Shadow menulis
`ingestion_shadow.broker_activity`/`broker_flow` dengan `source='stockbit'`;
produksi tidak disentuh.

Verifikasi: `go build ./cmd/stockbit`, `go vet ./cmd/stockbit/ ./internal/ingestion/stockbit/`,
`go test -count=1 ./internal/ingestion/stockbit/` — semua lulus (18 test).

### Catatan transport

Go stdlib + utls kena 403 Cloudflare sampai header browser (`User-Agent`,
`sec-ch-ua*`) ditambahkan; sesudah itu `marketdetectors` mengembalikan 200 dengan
`from=YYYY-MM-DD`, 37 buyer/27 seller untuk BBCA. `curl_cffi` SMtracker dipakai
hanya sebagai pembanding diagnostik, bukan jalur produksi LazyTrader.

## Hasil pengukuran cakupan

### Run prioritas (mode shadow, 17 Des)

| Metrik | Nilai |
|---|---|
| Emiten diupayakan | 81 (prioritas) |
| Berlabel | 14 (**17,28%**) |
| Baris broker_activity | 563 (`source='stockbit'` di `ingestion_shadow.broker_activity`), 14 baris `broker_flow` |
| Request terpakai | 282 |
| Kuota tersisa | 1.039 dari 1.350 |
| Silent throttle terdeteksi | 0 |
| Rotasi sesi | 269 |
| Durasi | 408 s (≈6,8 menit) |
| Stop reason | — (tidak kena cap) |

### Bukti produksi 17 Des (mengapa cakupan rendah)

`public.broker_activity` tanggal 2026-12-17 berisi **nol** baris Stockbit
(hanya 18.616 baris `source='cts'`; tidak ada `source IS NULL`). Artinya
sumber Stockbit memang sedang gagal/empty di hari itu — coverage 14/81
mencerminkan kondisi upstream, bukan kegagalan parser Go (BBCA hari yang
sama mengembalikan 37 buyer/27 seller via endpoint yang sama).

### Feasibility seluruh ±837 emiten

Estimasi dari run terukur (282 request untuk 81 emiten = 3,48 request/emiten
kondisi upstream empty):

| Kondisi | Request/emiten | Untuk 837 emiten | Muat di cap 1.350? |
|---|---|---|---|
| marketdetectors sukses | ~1 | ~837 | **ya** |
| upstream empty/throttled | ~3,48 | ~2.913 | **tidak** — guard berhenti aman |

Sapuan label satu hari **muat di cap hanya saat marketdetectors sehat**. Saat
silent throttle, kuota habis sekitar emiten ke-387 dan guard berhenti aman
dengan `stop_reason` + sisa kuota tercatat. Rekomendasi: jalankan sapuan
penuh hanya di jendela sehat, dan jangan gabungkan dengan backfill hari
yang sama (reserve 850 tetap melindungi role `daily`).

## Cara menjalankan ulang

```bash
set -a && . /root/SMtracker/.env && set +a
cd /root/lazytrader/backend
export PATH=/usr/local/go/bin:$PATH TMPDIR=/var/tmp GOCACHE=/var/tmp/go-build GOFLAGS=-mod=mod
go build -o /var/tmp/stockbit ./cmd/stockbit

# label prioritas ke shadow (aman diulang)
/var/tmp/stockbit -date 2026-12-17 -scope priority -mode shadow -rate 90 \
  -out /root/lazytrader/reports/parity/stockbit_priority_20261217.json

# uji kelayakan seluruh emiten (dry-run, kuota guard aktif)
/var/tmp/stockbit -date 2026-12-17 -scope all -mode dry-run -rate 90 \
  -out /root/lazytrader/reports/parity/stockbit_all_20261217.json
```

Risiko: satu sapuan penuh memakai kuota Redis bersama SMtracker; guard berhenti
aman pada 1.350 dan melaporkan sisa. `BROKER_API_TOKEN` tidak pernah dicetak.
Rollback: tidak ada perubahan produksi — hapus baris `source='stockbit'` di
`ingestion_shadow.*` bila perlu; cron dual-run Tahap 2 tidak diubah.
