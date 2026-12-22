#!/bin/bash
# Backfill SATU tanggal bursa: CTS ingest -> derive -> ops (audit/heal/cache/backup) -> parity.
# Tidak pernah menulis tanggal lain. Exit 0 hanya bila semua tahap lulus.
set -uo pipefail
cd /root/lazytrader
DATE="${1:?pakai: cts-backfill.sh YYYY-MM-DD}"
set -a && . /root/lazytrader/.env && set +a
LOG=/root/lazytrader/debug/cts_backfill_${DATE//-/}.log
START=$(date +%s)
ISO_COMPACT=${DATE//-/}

# Satu lock untuk semua jalur backfill CTS (manual, retry worker, cron):
# cegah dua backfill bersamaan tanpa mengganggu worker yang sedang tidur.
exec 8>"/var/tmp/lazytrader-cts-backfill.lock"
if ! flock -n 8; then
  echo "ABORT: backfill CTS lain masih berjalan ($DATE)" >&2
  exit 14
fi

do_backfill() {
  echo "=== cts-backfill $DATE start $(date -u +%FT%TZ) ==="
  echo "--- [1/4] cts ingest -date $DATE"
  if ! deploy/run.sh ingest -source cts -days 1 -date "$DATE"; then
    echo "FAIL ingest"
    tail -4 "/root/lazytrader/debug/ingest_$(date +%Y%m%d).log" 2>/dev/null | cut -c1-400
    return 10
  fi
  echo "--- [2/4] derive -date $DATE"
  deploy/run.sh derive -steps broker_flow,mmd,materialize,foreign_flow,konglo,ipo -date "$DATE" || { echo "FAIL derive"; return 11; }
  echo "--- [3/4] ops audit,heal,cache,backup -date $DATE"
  deploy/run.sh ops -steps audit,heal,cache,backup -date "$DATE" -out "reports/coverage/ops_report.json" || { echo "FAIL ops"; return 12; }
  echo "--- [4/4] parity -date $DATE"
  .venv/bin/python3 tools/parity/daily_report.py --date "$DATE" || { echo "FAIL parity"; return 13; }
  return 0
}

( do_backfill ) >> "$LOG" 2>&1
rc=$?
SECS=$(( $(date +%s) - START ))
echo "=== cts-backfill $DATE end rc=$rc elapsed=${SECS}s ===" >> "$LOG"

if [ $rc -eq 0 ]; then
  DETAIL=$(python3 -c 'import json,sys; print(json.dumps({"elapsed_s": int(sys.argv[1]), "detail": "cts_backfill:cts,derive,ops,parity", "recovered": True}))' "$SECS")
  psql "$DATABASE_URL" -At -c "INSERT INTO public.ingestion_runs
    (source, target_table, trade_date, mode, started_at, finished_at, status, rows_written, detail)
    VALUES ('pipeline','full_pipeline','$DATE','active', NOW() - ($SECS || ' seconds')::interval, NOW(), 'ok', 0, '$DETAIL'::jsonb)" >/dev/null 2>&1 || true
  /root/lazytrader/deploy/notify-alarm.sh "<b>Backfill CTS PULIH</b>
Tanggal: $DATE
Broker_flow coverage & parity dicek ulang (elapsed ${SECS}s)
Cek: reports/coverage/$DATE.json + reports/parity/daily_${ISO_COMPACT}.json" >/dev/null 2>&1 || true
fi
exit $rc
