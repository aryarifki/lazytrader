#!/bin/bash
# LazyTrader monthly ownership staging runner (pengganti run_monthly_staging.sh SMtracker).
# Mode: ksei | bae | snapshots | all | report
# Idempoten + susulan otomatis (-auto): kalau jadwal terlewat, jalan berikutnya mengejar.
# flock per mode supaya KSEI/BAE/snapshots tidak saling blokir, tiap run tercatat
# di public.ingestion_runs.
#
# Pakai:  deploy/monthly-staging.sh --mode ksei|bae|snapshots|all|report
set -euo pipefail
cd /root/lazytrader
LOG_DIR=/root/lazytrader/debug
BIN_DIR=/var/tmp/lazytrader-bin
mkdir -p "$LOG_DIR" "$BIN_DIR"
export PATH=/usr/local/go/bin:$PATH
export TMPDIR=/var/tmp GOCACHE=/var/tmp/go-build GOFLAGS=-mod=mod
set -a && . /root/lazytrader/.env && set +a

MODE="all"
while [ $# -gt 0 ]; do
  case "$1" in
    --mode) MODE="${2:-all}"; shift 2 ;;
    --report) MODE="report"; shift ;;
    -*) shift ;;
    *) MODE="$1"; shift ;;
  esac
done
case "$MODE" in
  ksei|bae|snapshots|all|report) ;;
  *) echo "mode tidak dikenal: $MODE (ksei|bae|snapshots|all|report)" >&2; exit 1 ;;
esac

LOG="$LOG_DIR/monthly_${MODE}_$(date +%Y%m%d).log"
LOCK="/var/tmp/lazytrader-monthly-${MODE}.lock"
exec 9>"$LOCK"
if ! flock -n 9; then
  echo "ABORT: run $MODE lain masih memegang $LOCK" >&2
  exit 1
fi

BIN="$BIN_DIR/lazytrader-monthly"
if [ ! -x "$BIN" ] || [ -n "$(find /root/lazytrader/backend -name '*.go' -newer "$BIN" -print -quit)" ]; then
  (cd /root/lazytrader/backend && go build -o "$BIN" ./cmd/monthly)
fi

ledger_start() {
  psql "$DATABASE_URL" -At -c "INSERT INTO public.ingestion_runs
    (source, target_table, trade_date, mode, started_at, status)
    VALUES ('monthly','ownership_staging_${MODE}', CURRENT_DATE, 'active', NOW(), 'running')
    RETURNING id" 2>/dev/null | head -1 | tr -d '[:space:]' || true
}
ledger_finish() {
  local id="$1" status="$2" secs="$3"
  [ -z "$id" ] && return 0
  psql "$DATABASE_URL" -At -c "UPDATE public.ingestion_runs
    SET finished_at=NOW(), status='$status', rows_written=0,
        detail='{\"elapsed_s\":$secs,\"mode\":\"$MODE\"}'::jsonb
    WHERE id=$id" >/dev/null 2>&1 || true
}

STARTED=$(date +%s)
RUN_ID=$(ledger_start)
STATUS="ok"
{
  echo "=== monthly staging mode=$MODE start $(date -u +%FT%TZ) run_id=${RUN_ID:-none} ==="
  if [ "$MODE" = "report" ]; then
    "$BIN" -mode report || STATUS="fail"
  else
    "$BIN" -mode "$MODE" -auto -max-age-hours 48 || STATUS="fail"
  fi
  echo "=== monthly staging mode=$MODE done $(date -u +%FT%TZ) status=$STATUS ==="
} >> "$LOG" 2>&1
SECS=$(( $(date +%s) - STARTED ))
ledger_finish "$RUN_ID" "$STATUS" "$SECS"
tail -5 "$LOG"
[ "$STATUS" = "ok" ] || exit 1
