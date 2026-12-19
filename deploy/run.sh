#!/bin/bash
# Runner tipis untuk CLI LazyTrader: build-if-stale lalu jalankan, log per hari,
# flock per nama supaya dua jadwal tidak tumpang tindih.
#
# Pakai: deploy/run.sh <nama-cli> [argumen CLI...]
# Contoh: deploy/run.sh labels
#         deploy/run.sh fundamentals -ratios -actions -details -only-missing
set -euo pipefail
cd /root/lazytrader
NAME="${1:?pakai: deploy/run.sh <nama-cli> [args...]}"
shift || true
LOG_DIR=/root/lazytrader/debug
BIN_DIR=/var/tmp/lazytrader-bin
mkdir -p "$LOG_DIR" "$BIN_DIR"
export PATH=/usr/local/go/bin:$PATH
export TMPDIR=/var/tmp GOCACHE=/var/tmp/go-build GOFLAGS=-mod=mod
set -a && . /root/lazytrader/.env && set +a

LOG="$LOG_DIR/${NAME}_$(date +%Y%m%d).log"
exec 9>"/var/tmp/lazytrader-${NAME}.lock"
if ! flock -n 9; then
  echo "ABORT: run $NAME lain masih berjalan" >&2
  exit 1
fi

BIN="$BIN_DIR/lazytrader-$NAME"
if [ ! -x "$BIN" ] || [ -n "$(find /root/lazytrader/backend -name '*.go' -newer "$BIN" -print -quit)" ]; then
  (cd /root/lazytrader/backend && go build -o "$BIN" "./cmd/$NAME")
fi

{
  echo "=== $NAME start $(date -u +%FT%TZ) args=$* ==="
  "$BIN" "$@"
  echo "=== $NAME done $(date -u +%FT%TZ) ==="
} >> "$LOG" 2>&1
tail -5 "$LOG"
