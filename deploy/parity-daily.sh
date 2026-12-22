#!/bin/bash
# Parity harian CTS vs Stockbit + alarm keras saat gagal (exit 1 = cron kirim alarm).
set -uo pipefail
cd /root/lazytrader
set -a && . /root/lazytrader/.env && set +a
DATE="${1:-$(date +%F)}"
OUT=/root/lazytrader/debug/parity_${DATE//-/}.log
{
  echo "=== parity $DATE start $(date -u +%FT%TZ) ==="
  .venv/bin/python3 tools/parity/daily_report.py --date "$DATE"
  rc=$?
  echo "=== parity $DATE done rc=$rc $(date -u +%FT%TZ) ==="
  exit $rc
} >> "$OUT" 2>&1
rc=$?
if [ $rc -ne 0 ]; then
  /root/lazytrader/deploy/notify-alarm.sh "<b>Parity harian GAGAL</b>
Tanggal: $DATE
Exit: $rc
Cek: $OUT" >/dev/null 2>&1 || true
fi
# salin juga ke parity.log agar watchdog/manusia melihat jejak yang sama
cat "$OUT" >> /root/lazytrader/debug/parity.log 2>/dev/null || true
exit $rc
