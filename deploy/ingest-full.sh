#!/bin/bash
# LazyTrader stand-alone pipeline penuh (Tahap 4 + Tahap 5).
# Satu perintah sesudah bursa tutup: IDX + CTS -> enrichment Stockbit prioritas
# -> turunan -> scanner -> label ML -> fitur PIT -> audit/cache/backup.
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

# Satu baris ledger untuk run penuh (durasi nyata + status), di samping baris
# per-langkah yang sudah ditulis tiap CLI.
ledger_start() {
  local td="${1:-}"
  if [ -z "$td" ]; then td=$(date +%Y-%m-%d); fi
  psql "$DATABASE_URL" -At -c "INSERT INTO public.ingestion_runs
    (source, target_table, trade_date, mode, started_at, status)
    VALUES ('pipeline','full_pipeline', '$td', 'active', NOW(), 'running')
    RETURNING id" 2>/dev/null | head -1 | tr -d '[:space:]' || true
}

ledger_finish() {
  local id="$1" status="$2" secs="$3" detail="$4"
  if [ -z "$id" ]; then return 0; fi
  psql "$DATABASE_URL" -At -c "UPDATE public.ingestion_runs
    SET finished_at=NOW(), status='$status', rows_written=0,
        detail='{\"elapsed_s\":$secs,\"detail\":\"$detail\"}'::jsonb
    WHERE id=$id" >/dev/null 2>&1 || true
}

step() {
  local label="$1"; shift
  echo "--- [$label] start $(date -u +%FT%TZ)"
  "$@"
  echo "--- [$label] ok    $(date -u +%FT%TZ)"
}
# Langkah pelengkap: gagal tidak menggagalkan pipeline (mis. token Stockbit
# kedaluwarsa -> perlu tap verifikasi manual, sisa pipeline tetap jalan).
step_soft() {
  local label="$1"; shift
  echo "--- [$label] start $(date -u +%FT%TZ)"
  if "$@"; then
    echo "--- [$label] ok    $(date -u +%FT%TZ)"
  else
    echo "--- [$label] WARN  $(date -u +%FT%TZ) (dilewati, pipeline lanjut; ALARM KERAS)"
    SOFT_FAILS="${SOFT_FAILS:-}${label},"
  fi
}

alarm() {
  /root/lazytrader/deploy/notify-alarm.sh "$1" >/dev/null 2>&1 || true
}

RUN_ID=""
TRADE_DATE=""
STARTED=0
FINALIZED=0
SOFT_FAILS=""

finalize() {
  local status="$1" detail="$2"
  [ "$FINALIZED" = 1 ] && return 0
  FINALIZED=1
  local secs=$(( $(date +%s) - STARTED ))
  ledger_finish "$RUN_ID" "$status" "$secs" "$detail"
}

on_exit() {
  local rc=$?
  if [ "$FINALIZED" != 1 ]; then
    echo "=== full pipeline FAILED $(date -u +%FT%TZ) exit=$rc ==="
    finalize failed "abort exit=$rc;soft_fail=${SOFT_FAILS:-none}"
    alarm "<b>Pipeline LazyTrader GAGAL</b>
Tanggal: $TRADE_DATE
Exit: $rc
Soft-fail: ${SOFT_FAILS:-none}"
  fi
}

main() {
  local started; started=$(date +%s)
  STARTED=$started
  local ingest derive scan ops stockbit audit labels features
  ingest=$(build_if_stale ingest ingest)
  derive=$(build_if_stale derive derive)
  scan=$(build_if_stale scan scan)
  ops=$(build_if_stale ops ops)
  stockbit=$(build_if_stale stockbit stockbit)
  audit=$(build_if_stale audit audit)
  labels=$(build_if_stale labels labels)
  features=$(build_if_stale features features)

  local trade_date
  trade_date=$(date +%Y-%m-%d)
  if [ ${#DATE_FLAG[@]} -gt 0 ]; then trade_date="${DATE_FLAG[1]}"; fi
  TRADE_DATE="$trade_date"
  RUN_ID=$(ledger_start "$trade_date")
  trap on_exit EXIT
  echo "=== full pipeline start $(date -u +%FT%TZ) args=${DATE_FLAG[*]:-latest} run_id=${RUN_ID:-none} ==="
  step idx      "$ingest" -source idx -days 1 "${DATE_FLAG[@]}"
  step cts      "$ingest" -source cts -days 2 "${DATE_FLAG[@]}"
  step_soft stockbit "$stockbit" -mode active -scope priority -date "$trade_date" -out "$REPORT_DIR/stockbit_$trade_date.json"
  step derive   "$derive" -steps broker_flow,mmd,materialize,foreign_flow,konglo,ipo "${DATE_FLAG[@]}"
  step scan     "$scan"   -out "$REPORT_DIR/scan_report.json" "${DATE_FLAG[@]}"
  step audit    "$audit"  -out "$REPORT_DIR/audit.json"
  step labels   "$labels" -out "$REPORT_DIR/labels.json"
  step features "$features" -mode signals -out "$REPORT_DIR/features.json"
  step ops      "$ops"    -steps audit,heal,cache,backup -out "$REPORT_DIR/ops_report.json" "${DATE_FLAG[@]}"
  # Backup harian wajib ada untuk tanggal ini (alarm keras kalau lolos).
  if ! ls /root/lazytrader/backups/lazytrader_$(echo "$trade_date" | tr -d '-')_*.sql.gz >/dev/null 2>&1; then
    echo "--- [ops] ALARM: backup harian $trade_date tidak ditemukan"
    SOFT_FAILS="${SOFT_FAILS}backup_missing,"
  fi
  local secs=$(( $(date +%s) - started ))
  if [ -n "$SOFT_FAILS" ]; then
    ledger_finish "$RUN_ID" "failed" "$secs" "idx,cts,stockbit,derive,scan,audit,labels,features,ops;soft_fail=${SOFT_FAILS}"
    FINALIZED=1
    alarm "<b>Pipeline LazyTrader GAGAL</b>
Tanggal: $trade_date
Soft-fail keras: ${SOFT_FAILS}
Cek: /root/lazytrader/debug/full_$(date +%Y%m%d).log"
    echo "=== full pipeline FAILED $(date -u +%FT%TZ) elapsed=${secs}s soft_fail=${SOFT_FAILS} ==="
    exit 1
  fi
  ledger_finish "$RUN_ID" "ok" "$secs" "idx,cts,stockbit,derive,scan,audit,labels,features,ops"
  FINALIZED=1
  echo "=== full pipeline done $(date -u +%FT%TZ) elapsed=${secs}s ==="
}

exec > >(tee -a "$LOG") 2>&1
main
