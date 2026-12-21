# Arsitektur LazyTrader

Ditulis 21 Desember 2026 atas keputusan Adryan. Berkas ini peta pembagian
peran mesin; agent berikutnya baca ini sebelum mengusulkan memindahkan apa pun.

## Peta peran

- **deb-arya (kontainer DroidSpaces di ponsel Adryan)** = rumah produksi.
  Pipeline cron Senin-Jumat 20.15, parity 20.45, forward study ML 21.00/21.15,
  PostgreSQL 17 produksi. Alasan keras: IDX menolak IP datacenter Eropa
  (terbukti 403 Cloudflare dari InstaBox Prancis dan Altare Belanda,
  21 Des 2026); hanya koneksi Indonesia ponsel yang lolos.
- **Altare sandbox Lazytrader (Amsterdam, 1.25 core/4 GiB/15 GiB)** = cermin
  data dan pekerja ML/backtest. PostgreSQL 17.12 manual port 5433 socket
  /root/pgrun (tanpa systemd, tidak bangun sendiri sesudah restart sandbox),
  Go 1.27.4, venv Python ML. Salinan database harus sama persis produksi:
  relay backup .sql.gz terbaru dari deb-arya, verifikasi SHA256 kedua sisi,
  restore bersih. Backtest pertama 21 Des 2026 tereproduksi identik
  (AUC 0.5483, costed expectancy -3.3607%).
- **InstaBox muse-vm** = pekerja render Vexy/Jaritangan. Bukan rumah
  LazyTrader (IDX 403 dari IP Strasbourg).
- **GitHub aryarifki/lazytrader** = sumber kebenaran kode. Gerbang Tahap 5
  dinyatakan lulus Adryan 21 Des 2026 (verify-gates PASS 18 dan 21 Des).

## Aturan keras

- Altare baca-saja terhadap produksi: tidak ada write-back, tidak ada token
  Stockbit/Telegram produksi di Altare, digest/sentinel/enrichment/BAE mati
  di sana.
- Cutover produksi keluar ponsel hanya atas vonis Adryan dan hanya ke mesin
  yang IP-nya terbukti lolos IDX (mis. VPS Singapura yang sudah diuji).
- Model ML gate FAIL tidak dipromosikan; forward study model beku
  lazytrader-hgb-pit-20261220 berjalan sampai 60 tanggal sinyal.
- Runner forward study masih memakai venv SMtracker; jangan hapus venv itu
  saat SMtracker dimatikan, pindahkan dulu.
- VLESS menyala memutus egress kontainer (terbukti 21 Des 2026): wajib mati
  atau DroidSpaces di-bypass selama jendela 20.15-21.15.
