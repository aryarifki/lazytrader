# Definisi sinyal broker_flow — ekstraksi persis (Tahap 1)

Sumber kode: `/root/SMtracker/src/idx_bandarmology/pipeline.py::_broker_flow_rows`,
`broker_api.py::_broker_section_from_marketdetector`, `_accdist`, `_foreign_domestic_section`,
`_synthesize_md_from_distribution`, `_flow_row`, dan `_rp`.
Tidak ada heuristik baru di bawah — hanya port definisi yang sudah ada.

## Peta kolom `broker_flow`

`_broker_flow_rows` (jalur live/watchlist) mengisi:

| Kolom | Sumber persis |
|---|---|
| `bandar_signal` | `broker.signal` |
| `bandar_signal_score` | `broker.signalScore` |
| `foreign_net_broker` | `broker.foreignNet` |
| `local_net_broker` | `broker.localNet` |
| `gov_net_broker` | `broker.govNet` |
| `foreign_net_flow` | `foreignDomestic.netForeign` |
| `domestic_net_flow` | `foreignDomestic.netDomestic` |
| `total_value` | `broker.bandar.value` |
| `foreign_signal` | `foreignDomestic.signal` |
| `conclusion_broker` | `broker.conclusion` |
| `conclusion_flow` | `foreignDomestic.conclusion` |

`_flow_row` (jalur historis/backfill) mengisi `bandar_signal`, `bandar_signal_score`,
`foreign_net_broker`, `local_net_broker`, `gov_net_broker`, `total_value`,
`conclusion_broker`, tetapi **menetapkan NULL** untuk `foreign_net_flow`,
`domestic_net_flow`, `foreign_signal`, `conclusion_flow`.

## 1. `bandar_signal` dan `bandar_signal_score`

`_accdist` memetakan label mentah:

| Label mentah | `signal` | `score` |
|---|---|---|
| Big Acc | STRONG_ACCUMULATION | 2 |
| Small Acc | ACCUMULATION | 1 |
| Neutral | NEUTRAL | 0 |
| Small Dist | DISTRIBUTION | -1 |
| Big Dist | STRONG_DISTRIBUTION | -2 |

`_broker_section_from_marketdetector`:

```
sig5, score5 = _accdist(bandar.avg5.accdist)
sigt, scoret = _accdist(bandar.top5.accdist)
if abs(scoret) >= abs(score5):  # tie => top5 menang
    signal, score = sigt, scoret
else:
    signal, score = sig5, score5
```

`signal_methodology()` menyebut aturan ini sebagai " stronger of 5-day average state (`avg5`)
and top-5-broker state (`top5`)".

Fallback `_synthesize_md_from_distribution` (saat marketdetectors silent-throttled):
- `buyers`/`sellers` = `by_value.top_broker_buy` / `top_broker_sell` (nilai rupiah per broker),
  diurutkan menurun.
- `total_val` = jumlah `amount` buyer.
- `topN_diff` = jumlah buyer teratas − jumlah seller teratas (N = 1, 3, 5).
- `topN_pct` = `topN_diff / total_val * 100`.
- `_lbl(p)`: `p >= 20 → Big Acc`, `p >= 5 → Small Acc`, `p <= -20 → Big Dist`,
  `p <= -5 → Small Dist`, selain itu `Neutral`.
- `avg5.accdist` dan `top5.accdist` keduanya diisi `_lbl(top5_pct)`.

Bahan baku:
- Stockbit: `avg5.accdist`, `top5.accdist` (marketdetectors), atau nilai rupiah
  top broker (order-trade distribution). `avg5` memakai riwayat 5 hari.
- CTS: matriks gross buy/sell **lot** per broker per hari (993 emiten, 100 hari).
  Broker diklasifikasi via `public.broker_taxonomy.is_foreign` untuk komponen asing.
  Nilai rupiah dapat ditaksir `lot × 100 × harga IDX`, tetapi bukan nilai persis Stockbit.
- Tidak tersedia di CTS: `avg_price` per broker, nilai rupiah persis, dan definisi internal
  Stockbit untuk `amount`/`percent` (termasuk basis `total_val`).
- Catatan: `public.broker_activity.buy_lot/sell_lot` menyimpan **net** lot, sedangkan CTS
  menyimpan gross buy dan gross sell; `gross_buy − gross_sell = net`.

## 2. `foreign_signal`

`_foreign_domestic_section`:

```
net_foreign = data.summary.net_foreign.value (rupiah)
net_domestic = data.summary.net_domestic.value (rupiah)
total = data.value.total (rupiah)
netpct = net_foreign / total * 100     (None bila salah satu None/0)

net_foreign is None        -> NEUTRAL  ("unavailable")
net_foreign > 0, netpct>=5 -> ACCUMULATION
net_foreign > 0, netpct<5  -> NET_BUY
net_foreign < 0, netpct<=-5-> DISTRIBUTION
net_foreign < 0, netpct>-5 -> NET_SELL
net_foreign == 0           -> NEUTRAL   ("balanced")
```

Bahan baku:
- Stockbit: endpoint `/findata-view/foreign-domestic/v1/chart-data/{sym}`.
- CTS: tidak ada nilai rupiah foreign/domestic. `public.prices.foreign_buy/foreign_sell`
  (IDX, dalam lembar) dan `value` (rupiah) adalah kandidat proksi, tetapi bukan definisi
  yang sama — **belum diverifikasi**, jadi tidak dipakai sebagai pengganti di Tahap 1.
- Tidak tersedia di CTS: `net_foreign`, `net_domestic`, `total` versi Stockbit.
- Data aktual: `broker_flow.foreign_signal` non-NULL 42.790/149.841 baris secara historis,
  tetapi **0/833 pada 15 Des 2026** (jalur backfill `_flow_row` menetapkan NULL).
  `conclusion_flow` 0/149.841 (selalu NULL). Parity label foreign di Tahap 2 harus memakai
  hari/sumber dengan label foreign aktif, bukan 15 Des.

## 3. `conclusion_broker`

Template persis di `_broker_section_from_marketdetector`:

```
"Large players (top 5 brokers) are flagged as {readable} "
"({_rp(top5.amount)}, {top5.percent:.1f}% of traded value). "
"Foreign flow is {fnet_word} {_rp(abs(foreign_net))} today; "
"local flow is {_rp(local_net)}. "
"{totalBuyer} buying brokers versus {totalSeller} selling brokers."
```

- `readable` = kata dari tabel `_accdist` (lihat atas), diambil dari state pemenang.
- `fnet_word` = `"net buying"` bila `foreign_net > 0`, `"net selling"` bila `< 0`,
  `"balanced"` bila `= 0`.
- `_rp(v)`: `Rp {x:.2f} T` (≥1e12), `M` (≥1e9), `Jt` (≥1e6), else `Rp {x:.0f}`; `None → "-"`.
- Bahan baku: `top5.amount` dan `top5.percent` (rupiah), `foreign_net`/`local_net`
  (rupiah, dihitung dari `broker_summary` berdasarkan `type` Asing/Lokal/Pemerintah),
  `total_buyer`/`total_seller`.
- CTS: `total_buyer`/`total_seller` dan peringkat top-5 broker dapat dihitung dari matriks;
  `amount`/`percent`/`foreign_net`/`local_net` hanya taksiran dari lot × harga. Jadi teks
  `conclusion_broker` tidak bisa byte-identik; yang bisa diuji adalah konsistensi token label.

## 4. `conclusion_flow`

Template persis di `_foreign_domestic_section`:

```
"Foreign flow is {word} {_rp(abs(net_foreign))}"
+ (" ({netpct:+.1f}% of traded value {_rp(total)})" if netpct is not None else "")
+ "; domestic net flow is {_rp(net_domestic)}."
```

`word`:
- `net_foreign is None` → `"unavailable"`
- `> 0` → `"net buying (foreign accumulation)"`
- `< 0` → `"net selling (foreign distribution)"`
- `= 0` → `"balanced"`

Bahan baku (semua rupiah): `net_foreign`, `net_domestic`, `total`, `netpct`.
Tidak ada satupun yang tersedia persis di CTS.

## Ringkasan ketersediaan bahan baku

| Bahan | Stockbit | CTS |
|---|---|---|
| Gross buy/sell lot per broker | tidak (net) | ya |
| Net lot per broker | ya | turunan (gross_buy − gross_sell) |
| Nilai rupiah persis per broker | ya | tidak (taksiran lot × harga IDX) |
| Avg price beli/jual per broker | ya | tidak |
| `avg5` 5 hari | ya | dapat direkonstruksi dari 100 file harian |
| Klasifikasi broker asing/lokal | ya (`type`) | ya via `broker_taxonomy.is_foreign` |
| Foreign/domestic net rupiah + total | ya (endpoint terpisah) | tidak |
| Jumlah buyer/seller broker | ya | ya |

Keputusan final untuk label non-prioritas ditangguhkan sampai pengukuran Tahap 2
(ambang ≥90% kesepakatan label CTS vs Stockbit), bukan asumsi.

## Koreksi Tahap 3 — ketersediaan label di produksi

Rumus di atas terverifikasi benar terhadap kode produksi. Yang **meleset** adalah
interpretasi `NEUTRAL`: `_foreign_domestic_section` memakainya untuk dua kondisi
— `net_foreign is None` ("unavailable") **dan** `net_foreign == 0` ("balanced").
Saat endpoint foreign-domestic empty, semua angka jadi 0 dan label collapse ke
`NEUTRAL`. Bukti produksi (149.841 baris): `foreign_signal` = 107.051 NULL +
42.790 NEUTRAL + **0 label nyata**; seluruh 42.790 NEUTRAL punya net flow dan
total = 0. `conclusion_flow` = **0/149.841 non-NULL** (kolom mati).

Implikasi parity:
- Baris zero-fill (`total_value=0` dan net flow=0) **bukan label**, dikeluarkan
  dari penyebut (`signal_parity.py::active_label_row`).
- `foreign_signal` dan `conclusion_flow` ditandai `dead_column_never_populated`;
  jangan dihidupkan dengan nilai turunan CTS. `conclusion_flow` direkomendasikan
  pensiun (batalkan pemakaiannya sebagai gerbang).
- Hanya `bandar_signal`, `bandar_signal_score`, `conclusion_broker` yang terukur.
  Detail bukti dan angka: `docs/SIGNAL_AUDIT.md`.
