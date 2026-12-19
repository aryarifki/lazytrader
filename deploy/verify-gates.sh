#!/bin/bash
# Verifikasi gerbang Tahap 5 untuk satu tanggal bursa. Baca-saja.
# Lulus bila: pipeline ok, coverage >= 99%, durasi < 1800s, parity gate true.
#
# Pakai: deploy/verify-gates.sh [YYYY-MM-DD ...]   (default: hari ini)
set -uo pipefail
cd /root/lazytrader
set -a && . ./.env && set +a
DATES=("$@")
if [ ${#DATES[@]} -eq 0 ]; then DATES=("$(date +%F)"); fi
FAIL=0
for d in "${DATES[@]}"; do
  row=$(psql "$DATABASE_URL" -At -F'|' -c "
    SELECT status, COALESCE((detail->>'elapsed_s')::numeric, -1)
    FROM public.ingestion_runs
    WHERE source='pipeline' AND trade_date='$d' ORDER BY started_at DESC LIMIT 1")
  if [ -z "$row" ]; then status=missing; elapsed=-1; else status=${row%%|*}; elapsed=${row##*|}; fi
  cov=$(python3 -c "
import json,sys
try:
    print(json.load(open('reports/coverage/$d.json'))['coverage']['coverage_pct'])
except Exception:
    print(-1)")
  par=$(python3 -c "
import json
try:
    r=json.load(open('reports/parity/daily_${d//-/}.json'))
    print('%s|%s|%s' % (r.get('gate_coverage'), r.get('gate_lot_parity'), r.get('broker_rows_within_pct')))
except Exception:
    print('None|None|-1')")
  ok=true
  [ "$status" = "ok" ] || ok=false
  python3 -c "import sys; sys.exit(0 if float('$cov')>=99.0 else 1)" || ok=false
  python3 -c "import sys; sys.exit(0 if 0<=float('$elapsed')<1800 else 1)" || ok=false
  [ "${par#True|True}" != "$par" ] || ok=false
  [ "$ok" = true ] || FAIL=1
  printf '%s pipeline=%s elapsed=%ss coverage=%s%% parity=%s -> %s\n' \
    "$d" "$status" "$elapsed" "$cov" "$par" "$([ "$ok" = true ] && echo PASS || echo FAIL)"
done
exit $FAIL
