# LazyTrader — Production Deployment & Cutover Runbook

> **Status Cutover:** ✅ **LIVE di `https://terminal.avenia.my.id`** (2026-11-26)  
> **Service Systemd:** `/etc/systemd/system/lazytrader.service` (template di [deploy/lazytrader.service](file:///root/lazytrader/deploy/lazytrader.service))  
> **Legacy Fallback (`ct.avenia.my.id`):** `avenium-backend.service` (`127.0.0.1:8091`) + `avenium-frontend.service` (`127.0.0.1:3002`)

---

## 1. Arsitektur Produksi & Routing Cloudflared

| Subdomain | Service Target | Unit Systemd | Status |
| :--- | :--- | :--- | :---: |
| **`terminal.avenia.my.id`** | `http://localhost:8099` (LazyTrader Single Binary Go API + Vite SPA) | `lazytrader.service` | ✅ Live HTTPS (`200 OK`) |
| **`ct.avenia.my.id`** (`/api/.*` & `/`) | `http://localhost:8091` & `http://localhost:3002` (Legacy Avenium) | `avenium-backend` + `avenium-frontend` | 🟡 Origin + Tunnel siap; tunggu DNS `CNAME ct` |
| `investowl.avenia.my.id` | `http://localhost:8001` & `http://localhost:3001` (Legacy InvestOwl) | `investowl-backend` + `investowl-frontend` | ✅ Live HTTPS (`200 OK`, tidak tersentuh) |

- **Config Tunnel:** `/etc/cloudflared/config.yml` (Tunnel ID `774c1dad-f104-457d-81cd-08c878bfbd4f`).
- **Backup Pra-Cutover:** `/etc/cloudflared/config.yml.bak.20261126-phase6`.
- **Environment File:** `/root/lazytrader/.env` (permission `600`, gitignored — berisi `APP_HOST=127.0.0.1`, `APP_PORT=8099`, `STATIC_DIST_DIR=/root/lazytrader/frontend/dist`, `APP_BASE_URL=https://terminal.avenia.my.id`, `REDIS_KEY_PREFIX=lt_`, serta kredensial DB/Auth/Admin).

---

## 2. Dua Langkah Manual Eksternal (Dashboard Owner)

Karena token Cloudflare API di server tidak memiliki akses DNS zona `avenia.my.id` (dan Google Cloud Console dikelola langsung oleh owner), lakukan dua langkah berikut di dashboard web:

1. **Cloudflare Dashboard (`avenia.my.id` → DNS → Records):**
   - Tambahkan record **CNAME** *(Proxied / awan oranye)*:
     - **Name:** `ct`
     - **Target:** `774c1dad-f104-457d-81cd-08c878bfbd4f.cfargotunnel.com`
   - Verifikasi setelah propagation: `curl -I https://ct.avenia.my.id/` → `200 OK`.
2. **Google Cloud Console (APIs & Services → Credentials → OAuth 2.0 Client ID):**
   - Pastikan **Authorized JavaScript origins** mencantumkan `https://terminal.avenia.my.id`.
   - Pastikan **Authorized redirect URIs** mencantumkan:
     `https://terminal.avenia.my.id/api/auth/callback/google`

---

## 3. Operasi Harian & Rebuild Aman Container 3,6 GB

```bash
# Cek status service & memori
systemctl status lazytrader.service
/usr/local/bin/mem-guard status

# Rebuild frontend + backend aman
cd /root/lazytrader/frontend && TMPDIR=/var/tmp NODE_OPTIONS=--max-old-space-size=1024 /usr/local/bin/mem-guard build -- npm run build
cd /root/lazytrader/backend && PATH="/usr/local/go/bin:$PATH" GOCACHE=/var/tmp/go-build go build -trimpath -ldflags="-s -w" -o bin/lazytrader ./cmd/server
systemctl restart lazytrader.service
/usr/local/bin/mem-guard clean
```

---

## 4. Prosedur Rollback Instan

Jika sewaktu-waktu perlu mengembalikan `terminal.avenia.my.id` ke stack Avenium lama (`:8091` / `:3002`):

```bash
cp -a /etc/cloudflared/config.yml.bak.20261126-phase6 /etc/cloudflared/config.yml
cloudflared tunnel --config /etc/cloudflared/config.yml ingress validate
systemctl restart cloudflared.service
```

---
## 5. Tahap 5 — Production Pipeline & Rollback Satu Langkah (2026-12-19)

**Status:** cron produksi LazyTrader aktif; SMtracker masih aktif sebagai pembanding sampai gerbang 2 hari bursa lulus (Senin 21 & Selasa 22 Des 2026).

### 5.1 Jadwal cron aktif (zona Asia/Jakarta / WIB — `/etc/localtime` = Asia/Jakarta)
| Jam WIB | Jadwal | Perintah | Padanan SMtracker |
| :--- | :--- | :--- | :--- |
| 20:15 Sen–Jum | `15 20 * * 1-5` | `deploy/ingest-full.sh` (flock `/var/tmp/lazytrader-full.lock`) | `run_daily.sh` (manual) |
| 20:45 Sen–Jum | `45 20 * * 1-5` | `bash -c 'cd /root/lazytrader && set -a && . ./.env && set +a && exec /root/SMtracker/venv/bin/python tools/parity/daily_report.py --date $(date +\%F)'` | — (gerbang parity; `.env` di-source karena cron tidak mewarisi env shell) |
| 06:30 tiap hari | `30 6 * * *` | `deploy/run.sh watchdog` | `tools/pipeline_watchdog.py` |
| 06:20 tiap hari | `20 6 * * *` | `deploy/run.sh labels` | `tools/build_ml_labels.py` |
| Sab 23:00 | `0 23 * * 6` | `deploy/run.sh fundamentals -ratios -actions -details -only-missing` | `backfill_fundamentals.py` |
| tgl 2–10 02:00 | `0 2 2-10 * *` | `deploy/monthly-staging.sh --mode snapshots` | `run_monthly_staging.sh --mode snapshots` |
| tgl 2–10 04:00 | `0 4 2-10 * *` | `deploy/monthly-staging.sh --mode ksei` | `run_monthly_staging.sh --mode ksei` |
| tgl 2–12 05:30 | `30 5 2-12 * *` | `deploy/monthly-staging.sh --mode bae` | `run_monthly_staging.sh --mode bae` |
| tiap 6 jam | `0 */6 * * *` | `python3 tools/ipo_hunter_sentinel.py` | `tools/terminal/ipo_hunter_sentinel.py` |

**BAE ADENDUM 3 (pacing berbasis anggaran):** jadwal distagger ke **05:30** selama dual-run (SMtracker masih `0 5 2-12`; setelah SMtracker mati boleh digeser balik ke 05:00). `idx_shareholder` memproses maksimal **180 emiten/hari** (`-budget`, default 180) pada rate **12 request/menit** (`-rate-limit` untuk BAE dibatasi ≤ 20; gap 5 s). Emiten diambil dari yang **paling lama belum diperbarui** (stale-first), checkpoint tersimpan di `ownership_staging.backfill_state` family `idx_budget`, sehingga run berikutnya melanjutkan sisanya. Saat **3 emiten beruntun** gagal 429/Cloudflare-challenge, run berhenti aman dan posisi terakhir dicatat di `public.ingestion_runs` (`target_table='ownership_staging_idx_shareholder'`, `status='interrupted'`, detail `processed`/`todo`/`budget`/`next_ticker`); susulan otomatis keesokan harinya. Proyeksi: 1.005 emiten ÷ 180/hari = 6 hari, di dalam jendela tgl 2–12 (11 hari). Tidak ada rotasi IP/proxy/fingerprint spoofing.

Urutan pipeline (`deploy/ingest-full.sh`): `idx` → `cts` → `stockbit -mode active -scope priority` (soft-fail: token kedaluwarsa/gagal tidak menghentikan step lain, dicatat `soft_fail=stockbit` di detail ledger) → `derive` → `scan` → `audit` → `labels` → `features` → `ops` (audit/heal/cache/backup). Satu baris ledger `public.ingestion_runs` (`source='pipeline'`, detail `elapsed_s` + urutan step).
- Retrain watcher (`auto_retrain.py` Minggu 02:00) **tidak** diport: keputusan manual (training v2 butuh persetujuan pemilik model, registry `ml_model_registry` belum ada artefak v2 terpasang).

### 5.2 Rollback satu langkah — kembali ke cron SMtracker
```bash
crontab /root/crontab.pre-tahap5.20261219
```
Mengembalikan seluruh cron rutinitas SMtracker (monthly, fundamental, label, sentinel, watchdog) dan mencabut cron produksi LazyTrader. Lalu hentikan pipeline baru:
```bash
crontab -l | grep -n "lazytrader" # harus kosong setelah restore
```
Rollback parsial per rutinitas (tanpa menyentuh lainnya): `crontab -e` → hapus baris `lazytrader` bernomor terkait. Backup cron sebelum cutover: `/root/crontab.pre-tahap5.20261219` (juga `/root/crontab.pre-dualrun.20261218`).
Data SMtracker (repo `/root/SMtracker`, `.env`, `debug/`, DB `bandarmology`) **tidak dihapus** saat deaktivasi; hanya diarsipkan read-only.

### 5.3 Urutan deaktivasi SMtracker (hanya setelah gerbang lulus)
0. Cek gerbang per tanggal bursa (lulus = `PASS`, exit 0): `./deploy/verify-gates.sh 2026-12-21 2026-12-22` — memeriksa pipeline ok, `elapsed_s` < 1800, coverage ≥ 99%, parity `gate_coverage`/`gate_lot_parity` true.
1. Pastikan 2 hari bursa cron produksi LazyTrader sukses: `psql "$DATABASE_URL" -c "select trade_date,status,detail from public.ingestion_runs where source='pipeline' order by started_at desc limit 4"` dan `reports/coverage/<tanggal>.json` coverage ≥ 99%, `elapsed_s` < 1800.
2. Pastikan parity harian lulus: `reports/parity/daily_<YYYYMMDD>.json` `gate_coverage=true`, `gate_lot_parity=true`.
3. Nonaktifkan cron SMtracker yang terdaftar (monthly ksei/bae/snapshots, fundamental, label, sentinel, watchdog) — **hanya 5 blok itu**, jangan `grep -v /root/SMtracker` global: cron Canary Exodus mingguan (`tools/canary_exodus_report.py`) dan traffic reporter tetap aktif karena guardrail canary (canary di SMtracker tidak boleh dimatikan). Backup dulu: `crontab -l > /root/crontab.pre-deaktivasi.$(date +%Y%m%d)`, lalu `crontab -e` hapus baris bernomor: `run_monthly_staging.sh --mode (ksei|bae|snapshots)`, `backfill_fundamentals.py`, `build_ml_labels.py`, `ipo_hunter_sentinel.py`, `pipeline_watchdog.py`, `auto_retrain.py`.
4. Arsipkan repo: `chmod -R a-w /root/SMtracker` — TAPI canary Exodus masih menulis `debug/canary_exodus_*.log`; jaga `debug/` tetap writable untuk canary (`chmod u+w /root/SMtracker/debug`) atau arsipkan tanpa `debug/`. Rollback tulis penuh: `chmod -R u+w /root/SMtracker`.
5. Rollback satu langkah = langkah 5.2 (`crontab /root/crontab.pre-tahap5.20261219`; `chmod -R u+w /root/SMtracker`).
