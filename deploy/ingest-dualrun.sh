#!/bin/bash
# LazyTrader stand-alone dual-run harian (Tahap 2).
# Jalan sesudah bursa tutup (IDX + CTS) berdampingan pipeline SMtracker.
# Mode SHADOW: menulis hanya ke ingestion_shadow.*; produksi tetap baca jalur lama.
# Aman dijalankan berulang (idempoten). flock mencegah overlap.
set -euo pipefail

cd /root/lazytrader
LOG_DIR=/root/lazytrader/debug
mkdir -p "$LOG_DIR" reports/parity
LOG="$LOG_DIR/dualrun_$(date +%Y%m%d).log"

export PATH=/usr/local/go/bin:$PATH
export TMPDIR=/var/tmp GOCACHE=/var/tmp/go-build GOFLAGS=-mod=mod
set -a && . /root/SMtracker/.env && set +a

BIN=/var/tmp/lazytrader-ingest
if [ ! -x "$BIN" ]; then
  (cd /root/lazytrader/backend && go build -o "$BIN" ./cmd/ingest)
fi

{
  echo "=== dual-run $(date -u +%FT%TZ) mode=shadow ==="
  "$BIN" -source all -mode shadow -days 1
  echo "=== done $(date -u +%FT%TZ) ==="
} >> "$LOG" 2>&1
