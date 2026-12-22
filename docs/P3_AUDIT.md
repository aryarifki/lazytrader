# Audit Performa P3 — LazyTrader

## 1. Slim `.venv`

**Ukuran:** `1,209,582,121` byte (1.3 GB) → `379,838,980` byte (399 MB). Hemat `829,743,141` byte (791.3 MiB, 68.6%). Paket terpasang: 111 → 24 (+ pip/setuptools/wheel).

**Metode bukti:**
- AST import seluruh `tools/**/*.py`, `models/**/*.py`, `deploy/**/*.py`, `backend/**/*.py`, `migrations/**/*.py`.
- Import eksternal yang benar-benar dipakai: `numpy`, `pandas`, `sklearn`, `joblib`, `psycopg2`, `sqlalchemy`, `dotenv`, `camoucat` (dijalankan dari venv terpisah `/root/.hermes/tools/camoucat-venv`, bukan `.venv` ini), `idx_bandarmology` (lokal), `telegram_bot` (tidak terpasang di `.venv`).
- Closure dependensi pip metadata untuk set di atas + `pytest`/`pytest-cov` (tooling tes, dipertahankan).
- Cron aktif yang memakai `.venv`: `tools/cloudflare_traffic_reporter.py` (stdlib saja). Tidak ada systemd unit yang memakai `.venv`.

**Dihapus satu per satu (87 paket, tiap langkah dicek import inti masih OK):**
`pyarrow playwright google-antigravity statsmodels plotly curl-cffi streamlit matplotlib fonttools pydeck pillow cryptography lxml networkx telethon google-genai altair pydantic-core redis kiwisolver narwhals pydantic mcp protobuf seaborn httptools google-auth peewee patsy websockets pyasn1-modules wrapt contourpy cffi rpds-py charset-normalizer anyio yfinance jinja2 pyparsing absl-py hmmlearn click jsonschema urllib3 formulaic httpx2 beautifulsoup4 pyasn1 mcp-types httpcore2 httpx uvicorn starlette httpcore idna watchdog requests attrs opentelemetry-api pycparser markupsafe certifi soupsieve platformdirs referencing pyjwt rsa python-multipart h11 tenacity distro truststore toml itsdangerous typing-inspection pyee interface-meta sse-starlette multitasking annotated-types jsonschema-specifications cycler sniffio async-timeout pyyaml pyaes`

**Dipertahankan:** `cloudpickle exceptiongroup greenlet iniconfig joblib numpy packaging pandas pluggy psycopg2-binary pytest pytest-cov pygments python-dateutil python-dotenv pytz scikit-learn scipy six SQLAlchemy threadpoolctl tomli typing-extensions tzdata` (+ pip/setuptools/wheel).

**Verifikasi sesudah hapus:**
- 16 skrip `tools/**` lulus `--help` (atau eksekusi untuk `export_hgb.py`): semua OK.
- `tools/ml_validation/test_validate_ml.py`: 8/8 checks passed.
- `import numpy,pandas,sklearn,scipy,joblib,psycopg2,sqlalchemy,dotenv`: OK.

## 2. CI lokal

Target: `make test-backend`, `make vet`, `make build`, agregat `make ci`. Semua memakai exit code nyata.

**Bukti gagal keras (cabang sementara `p3-ci-failure-probe`, sudah dihapus):**
- `make test-backend` dengan test sengaja gagal → exit `2` (`FAIL`, `make: *** [Makefile:8: test-backend] Error 1`).
- `make vet` dengan `fmt.Printf("%d", "bukan angka")` → exit `2` (`internal/core/cache/p3_probe_vet.go:5:33: fmt.Printf format %d has arg ... wrong type string`).
- `make build` dengan simbol `undefinedP3Probe` → exit `2` (`undefined: undefinedP3Probe`, berhenti di `build-backend`).
- Kembali ke `main`, branch sementara dihapus, working tree bersih (hanya `debug/` untracked milik runtime).

## 3. Test chart ECharts

`frontend/scripts/test-dual-axis-chart.mjs` (`npm run test:chart`, Node test runner + esbuild + `react-dom/server`; `echarts-for-react` di-mock untuk menangkap prop `option`). Data contoh 3 hari dirender lewat `DualAxisFlowChart`.

**Hasil:** `✔ DualAxisFlowChart render data contoh tanpa error dan series terbentuk` — 1 pass, 0 fail. Asersi: 2 series (`Kumulatif Flow` yAxisIndex 1, `IHSG` yAxisIndex 0), masing-masing 3 titik, data harga `[7200, 7250, 7180]`, tooltip formatter mengembalikan string berisi `IHSG`.

## 4. Purge cache in-process sesudah pipeline

**Pilihan:** loopback endpoint (lebih sederhana daripada mengubah semua cache key). `POST /api/v1/terminal/cache/refresh` kini membersihkan L1 **InvestOwl + Terminal** dalam proses server yang hidup; langkah `cache` di `backend/cmd/ops` memanggil endpoint itu lewat loopback (`http://127.0.0.1:8099`) sesudah `SCAN+UNLINK` Redis L2.

**Bukti:**
- `go test ./internal/domains/investowl/system`: `TestRefreshCache_LoopbackPurgesInvestowlL1AndFreshDataVisible` lulus — value lama `broker:whales:list` dengan TTL 1 jam hilang sesudah purge, value baru langsung terbaca tanpa menunggu TTL.
- Live: `GET /api/broker-flow/whales` (warm) → `POST /api/v1/terminal/cache/refresh` → `{"cleared_keys":11,"investowl_cleared_keys":11,"status":"ok","terminal_cleared_keys":0}`; `GET /api/broker-flow/whales` dan `GET /api/bandar/screener` tetap `200`.
- `deploy/run.sh ops -steps cache` → `{"ok":true,"scanned":3,"deleted":2,"protected":1}` (L2) + panggilan L1 loopback sukses.
