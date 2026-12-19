# LazyTrader — Laporan Tahap 5 (Port Rutinitas SMtracker + Pipeline Produksi)

> **Tanggal:** 2026-12-19 · **Status gerbang:** 8/10 lulus, **2 hari bursa cron belum teramati** (hari bursa berikut Senin 21 & Selasa 22 Des 2026) → **SMtracker BELUM dimatikan**.
> **Commit acuan:** `cf867d5` (HEAD), `44f7bdf` (monthly), `fc65bdb` (adendum CTS), `39bab10`…`cf867d5` (labels/fundamentals/auditor/features/watchdog/deploy/docs).

---

## 1. Ringkasan Gerbang

| # | Gerbang | Status | Bukti |
| :-- | :--- | :---: | :--- |
| 1 | Parity monthly nol selisih material | **LULUS** | §2 — md5 identik sebelum/sesudah run ulang |
| 2 | Cron produksi jalan sendiri 2 hari bursa | **BELUM** | hari ini Sabtu; jadwal terpasang, run manual lewat jalur cron sudah lulus (§4) |
| 3 | Coverage harian ≥ 99% | **LULUS** | 99,76% (832/834 emiten aktif; missing TRUE, PUDP) |
| 4 | Durasi pipeline < 30 menit | **LULUS** | 517 s (8m37s) untuk 9 langkah termasuk Stockbit 81 emiten |
| 5 | Tanpa campur tangan manual | **LULUS bersyarat** | Stockbit soft-fail: token kedaluwarsa tidak menghentikan pipeline, dicatat `soft_fail=stockbit` |
| 6 | Seluruh rutinitas lama terpetakan | **LULUS** | §3 — 12 rutinitas, 1 dinyatakan manual dengan alasan |
| 7 | Rollback teruji di atas kertas | **LULUS** | `docs/DEPLOYMENT_RUNBOOK.md` §5.2 — satu perintah `crontab /root/crontab.pre-tahap5.20261219` |
| 8 | `go build` / `go vet` / `go test ./...` | **LULUS** | 0 error, semua paket uji ok |
| 9 | Regresi API lama nol | **LULUS** | 5 endpoint legacy byte-identik (`api_compare_tahap5_to_tahap5b.json`, `regression: false`) |
| 10 | Adendum CTS (angka) | **LULUS** | §5 |

---

## 2. Parity Monthly (KSEI / BAE / Snapshots / Profiles)

Port Go: `backend/internal/ingestion/monthly` + `backend/cmd/monthly`; runner: `deploy/monthly-staging.sh` (mode `ksei|bae|snapshots|all|report`, flock per mode, ledger `public.ingestion_runs`, `-auto` susulan bila hari terlewat).

| Tabel | Baris | Bukti parity |
| :--- | ---: | :--- |
| `ownership_staging.ksei_balancepos_items` (2026-11-30) | 1.005 | md5 seluruh kolom **`96f1e1627a73c0eb86d8a6c82c58d482`** identik sebelum vs sesudah re-run `-force` (idempoten) |
| `ownership_staging.ksei_statis_items` | 9.800 (10 periode) | md5 `135d63158434b4e148a1657c468be39f` stabil; re-run tidak menambah baris |
| `ownership_staging.ksei_overbooking_metrics` | 860 | md5 `7c7628643587207881a2d54a04c2ad4a` identik (parity 860 baris vs Python `2a7e943f8dbd3330346a7444062ef8c2` pada kolom yang sama) |
| `ownership_staging.idx_company_profiles` | 964 | diterima 944–964 profil; skema sama dengan Python |
| `ownership_staging.idx_shareholder_reports` | 5.161 | naik dari 4.944 (BAE BBCA/emiten lain menambah baris) |
| `ownership_staging.ownership_chart_snapshots` / `_points` | 997 / 25.812 | mode `snapshots` auto-skip: 961 emiten ≥ ambang 900 (lengkap) |
| `ownership_staging.majorholder_movements` | 3.315 | turunan BAE, terisi |
| `ownership_staging.holder_aliases` | 278 | statis, tidak berubah |

**Catatan jujur — BAE mode gagal di sumber, bukan di port:** run `--mode bae` 2026-12-19 berhenti setelah 225/1005 emiten karena IDX membalas **429 / Cloudflare "Just a moment"** pada `primary/ListedCompany/GetAnnouncement`. Skrip Python SMtracker (`fetch_idx_announcements`) diuji pada waktu yang sama mengembalikan **0 hasil** untuk CNMA/COAL/BBCA → blokir di sisi IDX, bukan regresi port. Ledger mencatat `status='fail'`, `elapsed_s=1795`. **Diselesaikan oleh ADENDUM 3** (lihat §2.1).

### 2.1 ADENDUM 3 — Pacing BAE berbasis anggaran harian

Kesimpulan GRIM 19 Des: IDX membatasi **volume per IP**, bukan sidik jari TLS (skrip Python dengan curl_cffi impersonasi Chrome + warm-up + rotasi profil juga 0 hasil). Rotasi sesi tidak mengganti IP. Solusi: pacing jujur + anggaran harian + checkpoint resume — **tanpa rotasi IP/proxy/fingerprint spoofing**.

**Parameter final (kode: `internal/ingestion/monthly/bae_budget.go`, `idx.Client.SetRate`):**

| Parameter | Nilai | Catatan |
| :--- | :--- | :--- |
| Cap emiten `_shareholder` per run/hari | **180** (`-budget`, default) | dalam rentang wajib 150–200 |
| Rate request IDX (mode BAE) | **12/menit** (gap 5 s, `idx.Client.SetRate`) | diturunkan dari 20/menit; `-rate-limit` BAE dibatasi ≤ 20 |
| Backoff 429 internal `idx.Client` | tetap (10 s, 20 s, 30 s, 40 s, 5 percobaan) | tidak diubah |
| Threshold berhenti aman | **3 emiten beruntun** gagal 429/Cloudflare-challenge | bukan menghajar sumber |
| Checkpoint anggaran | `ownership_staging.backfill_state` family `idx_budget`, ticker `SHAREHOLDERS`, `period_key=<tanggal>` | `attempts` = emiten terproses hari itu; pergantian hari = anggaran baru |
| Urutan antrean | **stale-first**: `COALESCE(updated_at, 'epoch') ASC, ticker ASC` | tidak ada emiten selalu tertinggal di ekor |
| Ledger posisi terakhir | `public.ingestion_runs` `target_table='ownership_staging_idx_shareholder'`, `status='interrupted'` saat stop 429, detail `{job,date,processed,todo,budget,stop,next_ticker,elapsed_s}` | susulan otomatis hari berikutnya |
| Jadwal cron | `30 5 2-12 * *` (stagger 30 menit dari SMtracker `0 5 2-12` selama dual-run; satu IP, jangan menghajar bersamaan) | bisa dibalik ke 05:00 setelah SMtracker mati |
| Idempotensi | tetap: `shouldSkip` per emiten + upsert `idx_shareholder_reports` | nol baris ganda |

**Bukti run nyata (malam 19→20 Des 2026, `-max-age-hours 0` agar seluruh 1.005 emiten eligible — kondisi terberat):**

- **Run A** `-budget 6`: 6 emiten `TLKM CPRI CPRO CRAB CRSN CSAP`, elapsed **3 m 15 s**, **0 × 429**, ledger id 75 `status='ok'` `processed=6 next_ticker=CSIS`.
- **Run B** (beberapa menit kemudian, `-budget 24`, anggaran hari yang sama): `spent_today=6 → remaining=18`, melanjutkan tepat dari `next_ticker=CSIS`, memproses 18 emiten `CSIS CSMI CSRA CTBN CTRA CTTH CUAN DAAZ DADA DART DATA DAYA DCII DEFI DEPO DEWA DEWI DFAM`, elapsed **10 m 32 s**, **0 × 429**, ledger id 76 `processed=18 todo=1005 next_ticker=DGIK`.
- **Uji cap harian tercapai** (invokasi ketiga, `-budget 24`): `spent_today=24 remaining=0` → `skip idx_shareholder: anggaran harian 24 tercapai (spent=24); sisanya diambil run berikutnya` (1 s).
- Verifikasi resume: himpunan ticker run A dan run B **disjoint** (6 + 18 = 24 baris `updated_at` terurut kontigu, cek `string_agg` di DB), **nol terlewat** di antara kedua run: run A memproses `todo[0:6]`, run B `todo[6:24]`, `next_ticker` run A = ticker pertama run B.

**Proyeksi penyelesaian (angka final):** 1.005 emiten ÷ 180/hari = **5,58 → 6 hari** (ceil), di dalam jendela tanggal 2–12 (11 hari) dengan margin 5 hari. Laju terukur: 6 emiten/195 s = 32,5 s/emiten dan 18 emiten/632 s = 35,1 s/emiten → 180 emiten ≈ **1,6–1,8 jam per run** (cron 05:00 selesai jauh sebelum pipeline 20:15; tidak bentrok dengan labels 06:20/watchdog 06:30 karena BAE memakai flock own lock). Ritme operasional cron: tiap hari di jendela 2–12 ambil 180 emiten paling lama diperbarui → satu siklus penuh ~6 hari, sehingga setiap emiten di-refresh ≥1× per siklus dan tidak ada yang macet di ekor antrean.

**Gerbang adendum (angka):** run mencapai cap tanpa 429 beruntun (0 × 429 pada Run A+B) ✅; checkpoint resume nol dobel/nol terlewat ✅ (bukti di atas); proyeksi 6 hari ≤ 11 hari jendela ✅; `go build`/`go vet`/`go test ./...` lulus ✅; regresi API lama: `reports/parity/api_compare_tahap5b_to_adendum3.json` `regression=false`, 5 endpoint legacy byte-identik ✅.

---

## 3. Peta Rutinitas Lama → Pengganti

| Rutinitas SMtracker | Jadwal lama | Pengganti LazyTrader | Jadwal baru (WIB) | Bukti |
| :--- | :--- | :--- | :--- | :--- |
| `run_daily.sh` (manual 8 tahap) | manual | `deploy/ingest-full.sh` | `15 20 * * 1-5` | run 18 Des: 9 langkah ok, 517 s |
| `backfill_fundamentals.py --skip-ownership` | Sab 23:00 | `cmd/fundamentals -ratios -actions -details -only-missing` | `0 23 * * 6` | ratios 2026Q4 pbv 963/963, der 963/963; `corporate_actions` 1.543 baris |
| `tools/build_ml_labels.py` | 06:00 | `cmd/labels` | `20 6 * * *` | 604 label, null_atr 0, null_uniqueness 0, 1,6 s; parity 602/602 (1 selisih 0,0001 float) |
| `tools/build_ml_features.py` | tahap 3b | `cmd/features -mode signals` | di pipeline 20:15 | 604 baris, `ml_features` v2.0 55.645 baris |
| `auditor.py` + `backfill_outcomes.py` | tahap 3 | `cmd/audit` | di pipeline | 6 OPEN dievaluasi, `signal_outcomes` 604, digest Telegram `sent` |
| `db_daily_audit.py` (self-heal) | tahap 2 | `cmd/ops -steps audit,heal` | di pipeline | `analytics_notes 0`, `placeholder_tagged 0` |
| `auto_backup.sh` | tahap 7 | `cmd/ops -steps backup` | di pipeline | `lazytrader_20261219_001331.sql.gz` 165 MB, 28,8 s, prune 1 file lama |
| purge cache Redis | tahap 8 | `cmd/ops -steps cache` | di pipeline | scanned 2, deleted 2 |
| ETL foreign flow / terminal | tahap 4+6 | `cmd/derive -steps broker_flow,mmd,materialize,foreign_flow,konglo,ipo` | di pipeline | parity turunan Tahap 4 (lihat `docs/STAGE4_REPORT.md`) |
| `run_monthly_staging.sh` ksei/bae/snapshots | tgl 2–10 04:00 / 2–12 05:00 / 2–10 02:00 | `deploy/monthly-staging.sh` | `0 4 2-10`, `0 5 2-12`, `0 2 2-10` | §2 |
| `tools/pipeline_watchdog.py` | 06:15 | `cmd/watchdog` | `30 6 * * *` | `{"ok":true,"coverage_pct":99.76,"elapsed_s":71}`, alert sekali per tanggal |
| `tools/terminal/ipo_hunter_sentinel.py` | tiap 6 jam | `tools/ipo_hunter_sentinel.py` (salinan, env+state LazyTrader) | `0 */6 * * *` | dry-run: 0 sinyal kuat, 1 sinyal lemah, state ditulis |
| `auto_retrain.py --notify` | Minggu 02:00 | **manual — tidak diport** | — | alasan §6 |

---

## 4. Pipeline Produksi (jalur cron, dijalankan manual sebagai bukti)

`deploy/ingest-full.sh --date 2026-12-18` → ledger `ingestion_runs` id 61–65:

```
idx      05:21:00 → 05:21:01   prices 946, brokers 88, indexes 46
cts      05:21:03 → 05:21:07   857 ticker, 261218.csv, coverage 99.76%
stockbit 05:21:07 → 05:27:37   81 emiten, 604 baris aktif, quota 283/1350
derive   05:27:38 → 05:27:39   broker_flow 832/834
scan     05:28:11 → 05:28:22   scan_report.json
audit    05:28:22 → 05:28:24   6 OPEN, outcomes 63, telegram sent
labels   05:28:24 → 05:28:26   604 label
features 05:28:26 → 05:28:44   604 baris
ops      05:28:44 → 05:29:25   audit/heal/cache/backup
total    517 s
```

Parity harian CTS vs Stockbit 18 Des (`reports/parity/daily_20261218.json`): `broker_rows_compared=17878`, `broker_rows_within_pct=100.0`, `weighted_abs_diff_pct=0.0`, `gate_coverage=true`, `gate_lot_parity=true`.

Cron terpasang (103 baris, backup `/root/crontab.pre-tahap5.20261219`): pipeline `15 20 * * 1-5`, parity `45 20 * * 1-5`, watchdog `30 6`, labels `20 6`, fundamentals `0 23 * * 6`, monthly 3 baris, sentinel `0 */6`.

**Belum lulus:** dua hari bursa nyata (Senin 21 & Selasa 22 Des) belum berjalan. Cron produksi sudah terpasang dan jalurnya terbukti; pematian SMtracker menunggu observasi dua hari itu.

---

## 5. Adendum CTS — Angka Gerbang

| Gerbang | Target | Hasil |
| :--- | :--- | :--- |
| `participant_type` baris CTS terisi | ≥ 99% | **78.231/78.231 = 100%** (`taxonomy` 100%) |
| Broker CTS tanpa taxonomy | dilaporkan | **0** (93 broker taxonomy vs 89 broker CTS) |
| Nilai rupiah baris berlot | 100% | **78.231/78.231 = 100%** (`cts_estimate` 77.123, `cts_estimate_fallback` 462, `cts_no_price` 42) |
| Provenance taksiran terbedakan | wajib | `value_source` ∈ {`cts_estimate`,`cts_estimate_fallback`,`cts_no_price`,`stockbit`}; `participant_source` ∈ {`taxonomy`,`unmapped`,`stockbit`} |
| Nilai Stockbit asli tertimpa | 0 | **0** — 2.684.430 baris `source IS NULL` utuh, 0 overlap (date,ticker,broker) dengan baris CTS |
| Backfill idempoten | 0 perubahan run-2 | **0 perubahan** |
| Verifikasi BBNI 18 Des | terisi | 55/55 baris `buy_value`+`sell_value` non-null, 48 avg price, 3 tipe peserta; window 28 Nov–18 Des 718/718 non-null |
| Enrichment Stockbit menggantikan taksiran | jujur | 604 baris CTS kini `value_source='stockbit'`, `participant_source='stockbit'`, lot gross CTS dipertahankan |
| Konsumen API | tanpa regresi | `/api/broker-flow/{t}/latest|history`, `/whales`, `/api/foreign-flow/{t}`, `/api/v1/terminal/mmd/{t}` → 200; 5 endpoint legacy byte-identik |
| Tabel frontend mobile | tak meluber | 3 wrapper `BrokerFlowDetails.tsx` `overflow-y-auto` → `overflow-auto`; `vite build` lulus |

---

## 6. Keputusan yang Diambil (beserta alasan)

1. **`build_ml_features` diport** (bukan ditinggalkan): walau awalnya dinilai tidak perlu, `cmd/features` dibuat karena labeler v2 membutuhkan `ml_features` segar; parity: 604 baris identik kecuali `holder_hhi` 67 baris/19 ticker dan `t5_net_value_20d` 1 baris format. `holder_hhi` Go **lebih benar** — dihitung dari `company_shareholders` saat ini (67/67 cocok dengan DB sekarang), sedangkan baris lama memakai snapshot shareholder yang sudah usang. Selisih `t5_net_value_20d` hanya `0.0` vs `0` (representasi).
2. **`auto_retrain.py` tidak diport — manual.** Alasan: (a) pipeline v2 (`tools/train_v2_models.py`) belum punya padanan Go dan tidak akan dibuat tanpa keputusan pemilik model; (b) `public.ml_model_registry` kosong (0 artefak v2 terpasang), jadi watcher akan terus "tidak jatuh tempo"; (c) training mengubah artefak model live — keputusan berisiko tinggi yang harus disetujui manusia. Jalankan manual: `cd /root/SMtracker && ./venv/bin/python auto_retrain.py --check`.
3. **Sentinel IPO Hunter** dipakai ulang apa adanya (Python) dengan `.env`/`state` diarahkan ke LazyTrader: menulis ulang 457 baris logika probing DOM/Netlify/bundle ke Go tidak menambah nilai, dan skripnya sudah punya anti-false-positive (weak vs strong signal, cooldown 24 jam).
4. **Watchdog** diport ke Go (`cmd/watchdog`) karena harus membaca `ingestion_runs` + `reports/coverage/*.json` milik LazyTrader — bukan file log SMtracker.
5. **Labels 06:20, watchdog 06:30** (bukan 06:00/06:15) supaya tidak berebut lock/DB dengan cron SMtracker yang masih aktif selama dual-run; geser balik setelah SMtracker mati.
6. **Stockbit step soft-fail:** token kedaluwarsa butuh tap verifikasi manual; menggagalkan seluruh pipeline karena itu melanggar "tanpa campur tangan manual selain tap Stockbit". Kegagalan dicatat `soft_fail=stockbit` di detail ledger.

---

## 7. Yang Masih Harus Dikerjakan (jujur)

1. **Dua hari bursa** Senin 21 & Selasa 22 Des: biarkan cron `15 20 * * 1-5` jalan sendiri, lalu periksa `ingestion_runs` + `reports/coverage/<tgl>.json` + `reports/parity/daily_<tgl>.json`. **Jangan matikan SMtracker sebelum ini lulus.**
2. **BAE 429 IDX** — **SELESAI oleh ADENDUM 3** (§2.1): pacing 12/menit + cap 180 emiten/hari + checkpoint resume + berhenti aman saat 3× 429 beruntun. Dibuktikan dengan run nyata 6 + 18 emiten tanpa 429, resume dari `next_ticker`. Tetap dipantau: bila IDX menutup total (semua run berhenti aman berturut-turut tiap hari), itu blokir di sumber dan harus dilaporkan, bukan ditambah laju.
3. **`-details` fundamentals penuh** (962 emiten) belum selesai sekali jalan (dihentikan manual pada percobaan sebelumnya); cron mingguan `-only-missing` akan melengkapi bertahap. Saat ini `company_shareholders` 8.910 baris/962 ticker, `company_board` 7.173 baris/959 ticker.
4. **`parse_bae_pdf_bytes` Python** masih mengembalikan `None` untuk PDF BBCA 20261209 (parser Go berhasil) — bukan blocker LazyTrader, tapi berarti rollback ke Python BAE tidak akan mem-parse PDF format baru.
5. **Push** 13 commit Tahap 5 ke `origin` hanya setelah gerbang 2 hari lulus.

---

## 8. Perintah Verifikasi Cepat

```bash
cd /root/lazytrader
psql "$DATABASE_URL" -c "select trade_date,status,detail from public.ingestion_runs where source='pipeline' order by started_at desc limit 4"
python3 -c "import json;d=json.load(open('reports/coverage/2026-12-18.json'));print(d['coverage'])"
python3 -c "import json;d=json.load(open('reports/parity/daily_20261218.json'));print(d['gate_coverage'],d['gate_lot_parity'],d['broker_rows_within_pct'])"
cd backend && PATH=/usr/local/go/bin:$PATH GOCACHE=/var/tmp/go-build go build ./... && go vet ./... && go test ./...
```
