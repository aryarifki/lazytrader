#!/bin/bash
# Kirim alarm Telegram (HTML) untuk kegagalan pipeline. Token tidak pernah dicetak.
set -uo pipefail
cd /root/lazytrader
set -a && . /root/lazytrader/.env && set +a
MSG="${1:-}"
if [ -z "$MSG" ]; then echo "notify-alarm: pesan kosong" >&2; exit 2; fi
if [ -z "${TELEGRAM_BOT_TOKEN:-}" ] || [ -z "${TELEGRAM_CHAT_ID:-}" ]; then
  echo "notify-alarm: kredensial Telegram tidak ada (no-op)" >&2
  exit 0
fi
PAYLOAD=$(python3 - "$MSG" <<'PY'
import json, os, sys
print(json.dumps({
  "chat_id": os.environ["TELEGRAM_CHAT_ID"],
  "text": sys.argv[1],
  "parse_mode": "HTML",
  "disable_web_page_preview": True,
}))
PY
)
curl -fsS --max-time 15 -X POST "https://api.telegram.org/bot${TELEGRAM_BOT_TOKEN}/sendMessage" \
  -H 'Content-Type: application/json' --data "$PAYLOAD" >/dev/null
