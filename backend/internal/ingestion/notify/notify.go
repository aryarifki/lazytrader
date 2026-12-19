// Package notify mengirim pesan Telegram (HTML) memakai kredensial .env
// LazyTrader. Tidak pernah mencetak token. Kredensial kosong = no-op jujur.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Send posts text to the configured chat/thread. Returns "sent",
// "skipped:no_credentials", or "error:<reason>".
func Send(text, threadEnv string) string {
	token := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	chat := strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID"))
	if token == "" || chat == "" {
		return "skipped:no_credentials"
	}
	payload := map[string]any{
		"chat_id": chat, "text": text, "parse_mode": "HTML",
		"disable_web_page_preview": true,
	}
	if threadEnv != "" {
		if tid := strings.TrimSpace(os.Getenv(threadEnv)); tid != "" {
			if n, err := strconv.Atoi(tid); err == nil {
				payload["message_thread_id"] = n
			}
		}
	}
	body, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.telegram.org/bot"+token+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return "error:request"
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "error:transport"
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "error:http_" + strconv.Itoa(resp.StatusCode)
	}
	return "sent"
}
