# Audit definisi sinyal `broker_flow` — Tahap 3 Bagian A

Tanggal: 2026-12-18. Sumber pembanding: kode produksi SMtracker
`src/idx_bandarmology/pipeline.py::_broker_flow_rows`,
`broker_api.py::_flow_row`, `_broker_section_from_marketdetector`,
`_foreign_domestic_section`, `_synthesize_md_from_distribution`, `_accdist`, `_md_range`.

## Kesimpulan singkat

Definisi **rumus** di `docs/SIGNAL_DEFINITIONS.md` (ambang 5%/-5%, penyebut `total`,
pemetaan `_accdist`, aturan tie top5, `_lbl` 5%/20%, dan kapan NULL di `_flow_row`)
**sudah benar** — diverifikasi baris demi baris terhadap kode. Yang meleset adalah
**interpretasi label**: `NEUTRAL` dipakai SMtracker untuk dua kondisi berbeda
(data tidak tersedia → zero-fill, DAN net benar-benar seimbang), dan tool parity
Tahap 2 menghitung baris zero-fill itu sebagai label nyata. Akibatnya:

- `foreign_signal` tidak pernah berisi label nyata di seluruh produksi —
  yang ada hanyalah sentinel `NEUTRAL` pada baris zero-fill.
- `conclusion_flow` tidak pernah diisi (0 dari 149.841 baris).
- `bandar_signal`/`score`/`conclusion_broker` turun nilainya karena baris
  zero-fill ikut dihitung sebagai ketidaksepahaman.

Perbaikan: (1) baris zero-fill dikeluarkan dari penyebut, (2) kolom mati ditandai
`dead_column` dan tidak dihitung dalam gerbang, (3) diasumsikan tetap → diukur ulang.

## 1. Verifikasi definisi terhadap kode (titik per titik)

| Aspek | `SIGNAL_DEFINITIONS.md` | Kode produksi | Cocok? |
|---|---|---|---|
| Ambang foreign | `netpct>=5` ACC, `<=-5` DIST, else NET_BUY/NET_SELL | `broker_api.py:735-738` identik | ya |
| Penyebut total | `net_foreign/total*100`, None bila 0/None | `broker_api.py:730` identik | ya |
| Klasifikasi asing (Stockbit) | `type == "Asing"` | `broker_api.py:372` `net_by_type("Asing")` | ya |
| Satuan | rupiah; CTS = lot×100×harga | `broker_api.py:712-714` rupiah; CTS proksi di `signal_parity.py:118-119` | ya (CTS taksiran) |
| Tie bandar | `abs(scoret)>=abs(score5)` → top5 menang | `broker_api.py:406-409` identik | ya |
| `_lbl` 5%/20% | 20 Big, 5 Small, -5/-20 Dist | `broker_api.py:510-519` identik | ya |
| `_flow_row` NULL | foreign_net_flow, domestic_net_flow, foreign_signal, conclusion_flow = NULL | `broker_api.py:691-696` identik | ya |
| `conclusion_flow` live | `fd.conclusion` | `pipeline.py:59` identik | ya |

Jadi tidak ada kesalahan translasi rumus. Yang meleset ada di luar tabel ini.

## 2. Temuan utama — `NEUTRAL` adalah sentinel, bukan sinyal

`_foreign_domestic_section` (`broker_api.py:731-740`) memetakan **dua** kondisi ke
`NEUTRAL`:

- `net_foreign is None` → `"unavailable"` → `NEUTRAL`
- `net_foreign == 0` → `"balanced"` → `NEUTRAL`

Ketika endpoint `/findata-view/foreign-domestic/v1/chart-data/{sym}` gagal/empty,
semua angka jadi 0 dan label collapse ke `NEUTRAL`. `signal_parity.py` Tahap 2
membaca `NEUTRAL` ini sebagai sinyal sah dan membandingkannya dengan nilai
turunan CTS yang nyata — sehingga tidak mungkin mencapai 90%.

### Bukti produksi (psql, 149.841 baris `public.broker_flow`)

| Kolom | NULL | NEUTRAL | label nyata (bukan NEUTRAL) |
|---|---|---|---|
| `foreign_signal` | 107.051 | 42.790 | **0** |
| `conclusion_flow` | **149.841** | 0 | **0** |
| `bandar_signal` | 0 | 83.743 | 66.098 |
| `conclusion_broker` | 0 | — | 149.841 |

Seluruh 42.790 baris `foreign_signal='NEUTRAL'` memiliki
`foreign_net_flow=0`, `domestic_net_flow=0`, `foreign_net_broker=0`,
`total_value=0` (query: `count(*) FILTER (WHERE foreign_net_flow=0)=42790`,
`max(foreign_net_flow)=0.00`). Artinya 100% sentinel zero-fill, bukan sinyal
"seimbang" yang terukur.

Pada 2 Okt 2026: 134/962 baris zero-fill (`total_value=0`); pada 5 Okt:
359/962. Baris inilah yang menekan angka Tahap 2.

## 3. `conclusion_flow` — kolom mati, rekomendasi pensiun

`conclusion_flow` **0/149.841 non-NULL** di seluruh produksi, termasuk pada
baris yang `foreign_signal`-nya terisi. Alasan struktural:

- Jalur backfill `_flow_row` (`broker_api.py:696`) menetapkan `conclusion_flow=None`.
- Jalur live `_broker_flow_rows` (`pipeline.py:59`) mengambil `fd.conclusion`,
  tetapi `foreign_domestic` hanya dipanggil pada jalur watchlist singkat;
  backfill history (sumber 149.841 baris) tidak pernah mengisi kolom ini.

Kesimpulan: kolom ini **mati di produksi**. Rekomendasi: **pensiunkan** /
jangan pernah menghidupkan labelnya di LazyTrader. Jika kompatibilitas skema
perlu dijaga, biarkan nullable dan selalu NULL; jangan menurunkan nilai CTS ke
kolom ini. Parity tidak boleh memakainya sebagai gerbang.

## 4. Pengukuran ulang sesudah perbaikan

Perubahan pada `tools/parity/signal_parity.py`:

1. Baris dengan `total_value=0 AND foreign_net_flow=0 AND domestic_net_flow=0`
   dikeluarkan dari penyebut (`active_label_row`), bukan dihitung sebagai
   ketidaksepahaman.
2. Kolom dengan 0 label nyata di hari itu ditandai
   `status=dead_column_never_populated`, `agreement_pct` tidak dihitung.
3. Gerbang dihitung hanya atas sinyal terukur: `N measurable`, `M passing`.

Hasil (CSV CTS dari manifest, hari dengan label aktif):

| Tanggal | Baris nyata | Zero-fill dikeluarkan | bandar_signal | bandar_signal_score | conclusion_broker | foreign_signal | conclusion_flow |
|---|---|---|---|---|---|---|---|
| 2026-10-02 | 827 | 1 | 56,35% (466/827) | 56,35% | 56,35% | dead | dead |
| 2026-10-05 | 603 | 227 | **93,20% (562/603)** | **93,20%** | **93,20%** | dead | dead |

- **5 Okt: 3/3 sinyal terukur lolos ambang ≥90%.**
- **2 Okt: 0/3 lolos** — selisih 43,65 poin bukan karena sentinel; di hari itu
  Stockbit memakai `avg5` 5-hari asli dari marketdetectors, sementara CTS
  memakai fallback `_synthesize_md_from_distribution` yang menyamakan
  `avg5 = top5` (hari tunggal). Ini perbedaan bahan baku yang jujur, bukan
  defect definisi. Dilarang mengklaim 2 Okt lolos.
- `foreign_signal` & `conclusion_flow`: tidak ada hari aktif di seluruh
  sejarah produksi → tidak diukur, direkomendasikan pensiun (lihat §3).

Bukti: `reports/parity/signal_20261002.json`, `signal_20261005.json`
(ditimpa dengan metodologi koreksi). Query verifikasi SQL independen:

```sql
WITH j AS (
  SELECT c.bandar_signal cs, s.bandar_signal ss, s.total_value tv
  FROM ingestion_shadow.broker_flow c
  JOIN public.broker_flow s USING (date, ticker)
  WHERE c.date='2026-10-05' AND c.source='cts_derived'
)
SELECT count(*), round(100.0*count(*) FILTER (WHERE cs=ss)/count(*),2)
FROM j WHERE tv>0;  -- 603 | 93.20
```

## 5. Dampak ke keputusan label non-prioritas

Keputusan `cts_derived` vs NULL untuk emiten non-prioritas **tetap ditangguhkan**
menunggu persetujuan Adryan. Audit ini hanya memperbaiki cara mengukur dan
menandai kolom mati; tidak mengubah status keputusan. Fakta baru yang
disampaikan: pada hari label benar-benar aktif (5 Okt), 3 sinyal bandar lolos
≥90%; foreign/flow tidak pernah aktif dan tidak bisa dijadikan dasar keputusan.

## Cara menjalankan ulang

```bash
set -a && . /root/SMtracker/.env && set +a
cd /root/lazytrader
/root/SMtracker/venv/bin/python tools/parity/signal_parity.py \
  --date 2026-10-05 --csv /var/tmp/cts_cache/261005.csv
# stderr: 3/3 sinyal terukur >= 90.0%; dead_column=foreign_signal,conclusion_flow
```

Risiko: mengubah `active_label_row` altering definisi "label aktif"; jika
SMtracker suatu hari mengisi `total_value>0` pada baris sentinel, baris itu
akan mulai dihitung. Monitor dengan query §2.
