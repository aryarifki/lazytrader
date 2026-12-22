#!/bin/bash
# Retry backfill CTS terbatas (maks 3 percobaan/malam) dengan jeda.
# Pakai: cts-retry.sh attempt YYYY-MM-DD
#        cts-retry.sh schedule YYYY-MM-DD [delay_detik ...]
set -uo pipefail
cd /root/lazytrader
set -a && . /root/lazytrader/.env && set +a
MODE="${1:?attempt|schedule}"
DATE="${2:?YYYY-MM-DD}"
shift 2 || true
MAX_ATTEMPTS=3
LEDGER=/root/lazytrader/debug/cts_retry_ledger.jsonl
LOG=/root/lazytrader/debug/cts_retry_${DATE//-/}.log
mkdir -p /root/lazytrader/debug
ISO_COMPACT=${DATE//-/}

attempts_for_date() {
  [ -f "$LEDGER" ] || { echo 0; return; }
  python3 - "$LEDGER" "$DATE" <<'PY'
import json, sys
n = 0
for line in open(sys.argv[1]):
    try:
        if json.loads(line).get("date") == sys.argv[2]:
            n += 1
    except Exception:
        pass
print(n)
PY
}
recovered() {
  [ -f "$LEDGER" ] || return 1
  grep -q "\"date\": \"$DATE\".*\"outcome\": \"recovered\"" "$LEDGER" 2>/dev/null
}
record_ledger() {
  local attempt="$1" outcome="$2" rc="$3" secs="$4" detail="$5"
  python3 - "$LEDGER" "$DATE" "$attempt" "$outcome" "$rc" "$secs" "$detail" <<'PY'
import json, sys, datetime
path, date, attempt, outcome, rc, secs, detail = sys.argv[1:8]
row = {"ts": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
       "date": date, "attempt": int(attempt), "outcome": outcome,
       "rc": int(rc), "elapsed_s": int(secs), "detail": detail}
with open(path, "a") as f:
    f.write(json.dumps(row) + "\n")
PY
  local status="failed"; [ "$outcome" = "recovered" ] && status="ok"
  local djson
  djson=$(python3 -c 'import json,sys; print(json.dumps({"attempt":int(sys.argv[1]),"outcome":sys.argv[2],"elapsed_s":int(sys.argv[3]),"detail":sys.argv[4]}))' "$attempt" "$outcome" "$secs" "$detail")
  psql "$DATABASE_URL" -At -c "INSERT INTO public.ingestion_runs
    (source, target_table, trade_date, mode, started_at, finished_at, status, rows_written, detail)
    VALUES ('cts_retry','manifest','$DATE','active', NOW() - ($secs || ' seconds')::interval, NOW(), '$status', 0, '$djson'::jsonb)" >/dev/null 2>&1 || true
}

do_attempt() {
  if recovered; then echo "sudah pulih sebelumnya; tidak retry lagi"; return 0; fi
  local n; n=$(attempts_for_date)
  if [ "$n" -ge "$MAX_ATTEMPTS" ]; then echo "batas retry ($MAX_ATTEMPTS) tercapai"; return 2; fi
  local attempt=$((n+1)) start; start=$(date +%s)
  echo "=== retry attempt $attempt/$MAX_ATTEMPTS $DATE $(date -u +%FT%TZ) ===" | tee -a "$LOG"
  /root/lazytrader/deploy/cts-backfill.sh "$DATE" >/dev/null 2>&1
  local rc=$? secs=$(( $(date +%s) - start ))
  local detail=""
  if [ $rc -eq 0 ]; then
    detail="backfill sukses: cts+derive+ops+parity"
    record_ledger "$attempt" recovered "$rc" "$secs" "$detail"
    echo "=== retry attempt $attempt RECOVERED ${secs}s ===" | tee -a "$LOG"
    return 0
  fi
  detail=$(grep -hE 'manifest error|ERROR|FAIL|HTTP' /root/lazytrader/debug/cts_backfill_${ISO_COMPACT}.log /root/lazytrader/debug/ingest_$(date +%Y%m%d).log 2>/dev/null | tail -1 | cut -c1-300)
  [ -z "$detail" ] && detail="backfill gagal rc=$rc"
  record_ledger "$attempt" failed "$rc" "$secs" "$detail"
  /root/lazytrader/deploy/notify-alarm.sh "<b>CTS retry $attempt/$MAX_ATTEMPTS gagal</b>
Tanggal: $DATE
Exit: $rc
Detail: $detail" >/dev/null 2>&1 || true
  echo "=== retry attempt $attempt FAILED rc=$rc detail=$detail ===" | tee -a "$LOG"
  return 3
}

if [ "$MODE" = "attempt" ]; then
  do_attempt
  exit $?
fi

if [ "$MODE" = "worker" ]; then
  for d in "$@"; do
    sleep "$d"
    do_attempt && exit 0
    recovered && exit 0
    [ "$(attempts_for_date)" -ge "$MAX_ATTEMPTS" ] && exit 0
  done
  exit 0
fi

if [ "$MODE" = "schedule" ]; then
  DELAYS=("$@")
  if [ ${#DELAYS[@]} -eq 0 ]; then DELAYS=(900 1800 1800); fi
  setsid "$0" worker "$DATE" "${DELAYS[@]}" >> "$LOG" 2>&1 < /dev/null &
  echo $! > /root/lazytrader/debug/cts_retry.pid
  echo "scheduled pid=$(cat /root/lazytrader/debug/cts_retry.pid) delays=${DELAYS[*]}"
  exit 0
fi
echo "mode tidak dikenal: $MODE" >&2
exit 2
