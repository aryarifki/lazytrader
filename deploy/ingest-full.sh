#!/bin/bash
# LazyTrader stand-alone pipeline penuh (Tahap 4).
# Satu perintah sesudah bursa tutup: IDX + CTS -> turunan -> scanner -> audit/cache/backup.
# Aman diulang (idempoten), flock mencegah overlap, setiap langkah tercatat di
# public.ingestion_runs. Target durasi < 30 menit.
#
# Pakai:  deploy/ingest-full.sh [--date YYYY-MM-DD]
set -euo pipefail
cd /root/lazytrader

LOG_DIR=/root/lazytrader/debug
REPORT_DIR=/root/lazytrader/reports/coverage
BIN_DIR=/var/tmp/lazytrader-bin
LOCK=/var/tmp/lazytrader-full.lock
mkdir -p "$LOG_DIR" "$REPORT_DIR" "$BIN_DIR" /root/lazytrader/backups
LOG="$LOG_DIR/full_$(date +%Y%m%d).log"

export PATH=/usr/local/go/bin:$PATH
export TMPDIR=/var/tmp GOCACHE=/var/tmp/go-build GOFLAGS=-mod=mod
set -a && . /root/lazytrader/.env && set +a

DATE_FLAG=()
if [ "${1:-}" = "--date" ] && [ -n "${2:-}" ]; then
  DATE_FLAG=(-date "$2")
fi

# Satu instance saja; -n gagal cepat kalau run lain masih jalan.
exec 9>"$LOCK"
if ! flock -n 9; then
  echo "ABORT: run lain masih memegang $LOCK" >&2
  exit 1
fi

build_if_stale() {
  local name="$1" pkg="$2"
  local bin="$BIN_DIR/lazytrader-$name"
  if [ ! -x "$bin" ] || [ -n "$(find /root/lazytrader/backend -name '*.go' -newer "$bin" -print -quit)" ]; then
    (cd /root/lazytrader/backend && go build -o "$bin" "./cmd/$pkg")
  fi
  printf '%s' "$bin"
}

step() {
  local label="$1"; shift
  echo "--- [$label] start $(date -u +%FT%TZ)"
  "$@"
  echo "--- [$label] ok    $(date -u +%FT%TZ)"
}

main() {
  local started; started=$(date +%s)
  local ingest derive scan ops
  ingest=$(build_if_stale ingest ingest)
  derive=$(build_if_stale derive derive)
  scan=$(build_if_stale scan scan)
  ops=$(build_if_stale ops ops)

  echo "=== full pipeline start $(date -u +%FT%TZ) args=${DATE_FLAG[*]:-latest} ==="
  step idx     "$ingest" -source idx -days 1 "${DATE_FLAG[@]}"
  step cts     "$ingest" -source cts -days 2 "${DATE_FLAG[@]}"
  step derive  "$derive" -steps broker_flow,mmd,materialize,foreign_flow,konglo,ipo "${DATE_FLAG[@]}"
  step scan    "$scan"   -out "$REPORT_DIR/scan_report.json" "${DATE_FLAG[@]}"
  step ops     "$ops"    -steps audit,heal,cache,backup -out "$REPORT_DIR/ops_report.json" "${DATE_FLAG[@]}"
  echo "=== full pipeline done $(date -u +%FT%TZ) elapsed=$(( $(date +%s) - started ))s ==="
}

main 2>&1 | tee -a "$LOG"
