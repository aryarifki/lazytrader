#!/usr/bin/env python3
"""
Sentinel Watcher for IPO Hunter Pro & Creative Trader Suite Releases
Monitors Creative Trader production endpoints for the official launch of 'IPO Hunter Pro'.
Sends automated instant alerts to Telegram when release signals are detected.

Surveillance Vectors:
1. Hub DOM Inspection: Checks #card-ipo-hunter classes, stage-badge, and onclick handlers.
2. Netlify Site Content API: Scans official announcements and banners for IPO release notices.
3. Candidate Route Probing: Passive HTTP probing of potential application paths.
4. Script Bundle Detection: Checks for newly registered IPO JavaScript chunks.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime
from pathlib import Path
from typing import Any, Dict, List, Tuple

# Configuration Paths
TOOLS_DIR = Path(__file__).resolve().parent
LAZYTRADER_DIR = Path("/root/lazytrader")
SM_ENV_FILE = LAZYTRADER_DIR / ".env"
STATE_FILE = TOOLS_DIR / "ipo_hunter_state.json"

# Playbook & scaffolding yang benar-benar ada (path /root/rev/* di dokumen lama
# sudah TIDAK ADA lagi -- lihat riwayat: alert lama menyuruh menjalankan skrip
# di path mati).
PLAYBOOK_PATH = Path("/root/docs/02_panduan_dan_operasional/IPO_HUNTER_BUILD_PLAYBOOK.md")
SCAFFOLD_PATH = Path("/root/rev/tools/scaffold_ipo_hunter.py")

# Rute kanonik aplikasi IPO Hunter Pro (huruf besar + underscore).
APP_URL = "https://www.creative-trader.id/IPO_Hunter/index.html"
APP_MIN_BYTES = 100_000

# Sinyal "lemah" = indikasi kosmetik/refactor (badge dihapus, handler diubah,
# elemen DOM diganti). Sinyal ini TIDAK PERNAH memicu alert sendirian, karena
# terbukti false positive sejak 2026-11-25: hub melepas literal "Future Release"
# (entitlement sync dinamis) sementara kartu tetap `locked` + onclick openUpsell.
WEAK_PREFIX = "[weak] "

# Cooldown alert untuk fingerprint sinyal kuat yang sama.
ALERT_COOLDOWN_HOURS = 24


def fingerprint(items: List[str]) -> str:
    """Fingerprint stabil dari sekumpulan sinyal (urutan tidak berpengaruh)."""
    joined = "\n".join(sorted(items))
    return hashlib.sha256(joined.encode("utf-8")).hexdigest()[:16]


def split_signals(signals: List[str]) -> Tuple[List[str], List[str]]:
    """Pisahkan sinyal kuat vs lemah."""
    strong = [s for s in signals if not s.startswith(WEAK_PREFIX)]
    weak = [s[len(WEAK_PREFIX):] for s in signals if s.startswith(WEAK_PREFIX)]
    return strong, weak

USER_AGENT = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36"

def load_telegram_config() -> Tuple[str, str, int | None]:
    """Loads Telegram Bot credentials from .env, targeting dedicated Avenia Terminal topic (115)."""
    bot_token = os.getenv("TELEGRAM_BOT_TOKEN", "")
    chat_id = os.getenv("TELEGRAM_CHAT_ID", "")
    thread_id_raw = os.getenv("TELEGRAM_THREAD_AVENIA_TERMINAL")

    env_paths = [SM_ENV_FILE]
    for env_path in env_paths:
        if env_path.exists():
            with open(env_path, "r", encoding="utf-8") as f:
                for line in f:
                    line = line.strip()
                    if line.startswith("#") or not line:
                        continue
                    if not bot_token and line.startswith("TELEGRAM_BOT_TOKEN="):
                        bot_token = line.split("=", 1)[1].strip().strip('"').strip("'")
                    elif not chat_id and line.startswith("TELEGRAM_CHAT_ID="):
                        chat_id = line.split("=", 1)[1].strip().strip('"').strip("'")
                    elif not thread_id_raw and line.startswith("TELEGRAM_THREAD_AVENIA_TERMINAL="):
                        thread_id_raw = line.split("=", 1)[1].strip().strip('"').strip("'")

    # Dedicated Avenia Terminal Topic default is 115 (https://t.me/theinvestowl_id/115/116)
    thread_id = 115
    if thread_id_raw:
        try:
            thread_id = int(thread_id_raw)
        except ValueError:
            thread_id = 115

    return bot_token, chat_id, thread_id

def send_telegram_alert(message: str) -> bool:
    """Dispatches formatted HTML alert to Telegram channel/topic with fallback."""
    bot_token, chat_id, thread_id = load_telegram_config()
    if not bot_token or not chat_id:
        print("❌ [Telegram] Error: Missing TELEGRAM_BOT_TOKEN or TELEGRAM_CHAT_ID in environment/.env")
        return False

    url = f"https://api.telegram.org/bot{bot_token}/sendMessage"

    for tid in [thread_id, None]:
        payload: Dict[str, Any] = {
            "chat_id": chat_id,
            "text": message,
            "parse_mode": "HTML",
            "disable_web_page_preview": True
        }
        if tid is not None:
            payload["message_thread_id"] = tid

        try:
            data = json.dumps(payload).encode("utf-8")
            req = urllib.request.Request(
                url,
                data=data,
                headers={
                    "Content-Type": "application/json",
                    "User-Agent": "Avenium-Sentinel/1.0"
                }
            )
            with urllib.request.urlopen(req, timeout=15) as resp:
                res_body = json.loads(resp.read().decode("utf-8"))
                if res_body.get("ok"):
                    dest = f"topic {tid}" if tid else "general chat"
                    print(f"✅ [Telegram] Alert message successfully delivered to {dest}!")
                    return True
        except urllib.error.HTTPError as e:
            err_body = e.read().decode("utf-8", errors="replace")
            print(f"  ⚠️ [Telegram] Attempt with thread_id={tid} failed ({e.code}): {err_body}")
            if tid is None:
                return False
        except Exception as e:
            print(f"❌ [Telegram] Failed to dispatch Telegram message: {e}")
            if tid is None:
                return False

    return False

def fetch_url(url: str, timeout: int = 15) -> Tuple[int, str, Dict[str, str]]:
    """Safely fetches a remote URL with browser User-Agent."""
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            code = resp.getcode()
            headers = dict(resp.info())
            body = resp.read().decode("utf-8", errors="replace")
            return code, body, headers
    except urllib.error.HTTPError as e:
        return e.code, "", dict(e.headers)
    except Exception as e:
        return 0, str(e), {}

def load_state() -> Dict[str, Any]:
    if STATE_FILE.exists():
        try:
            with open(STATE_FILE, "r", encoding="utf-8") as f:
                return json.load(f)
        except Exception:
            pass
    return {
        "first_initialized": datetime.now().isoformat(),
        "last_checked": None,
        "is_released": False,
        "detected_signals": [],
        "alert_count": 0,
        "history": []
    }

def save_state(state: Dict[str, Any]):
    with open(STATE_FILE, "w", encoding="utf-8") as f:
        json.dump(state, f, indent=2)

def inspect_app_bundle(state: Dict[str, Any]) -> List[str]:
    """Vector 5: pantau PERUBAHAN ISI bundle aplikasi (bukan cuma ketersediaan).

    Rute kanonik IPO Hunter Pro: /IPO_Hunter/index.html (underscore, huruf besar).
    Rute di Vector 3 memakai 'IPO-Hunter' (tanda hubung) -> 404, jadi rilis
    sebenarnya tidak pernah terdeteksi dari path yang benar.
    Sinyal kuat hanya saat isi bundle berubah (versi baru) atau rute hidup
    kembali setelah sebelumnya mati.
    """
    signals: List[str] = []
    print(f"🔎 [Vector 5] Snapshot bundle aplikasi: {APP_URL} ...")
    code, body, headers = fetch_url(APP_URL, timeout=30)
    if code != 200 or len(body) < APP_MIN_BYTES:
        print(f"  ⚠️ Bundle tidak terbaca (HTTP {code}, {len(body)} byte) -- snapshot tidak diubah.")
        return signals

    digest = hashlib.sha256(body.encode("utf-8", "replace")).hexdigest()[:16]
    version = app_version_of(body)
    snap = state.get("app_snapshot") or {}
    prev_digest = snap.get("sha256")

    if prev_digest and prev_digest != digest:
        signals.append(
            f"App bundle BERUBAH: sha256 {prev_digest} -> {digest}, "
            f"versi {snap.get('version')} -> {version}, "
            f"ukuran {snap.get('bytes')} -> {len(body)} byte"
        )
    elif not prev_digest:
        print(f"  ℹ️ Baseline bundle dicatat: sha256 {digest}, versi {version}, {len(body)} byte")

    route_ok = True
    if snap.get("route_ok") is False:
        signals.append(f"Rute kanonik kembali hidup: {APP_URL}")

    lm = headers.get("Last-Modified") or headers.get("last-modified")
    state["app_snapshot"] = {
        "url": APP_URL,
        "sha256": digest,
        "version": version,
        "bytes": len(body),
        "last_modified": lm,
        "route_ok": route_ok,
        "checked_at": datetime.now().isoformat(),
    }
    if not signals:
        print(f"  ✓ Bundle tidak berubah (sha256 {digest}, versi {version}).")
    return signals


def app_version_of(body: str) -> str | None:
    """Ambil versi tertinggi dari penanda 'vNNN[a-z]' di dalam bundle."""
    best = (0, "")
    for num, suffix in re.findall(r"(?<![\w.])v(\d{1,3})([a-z]?)(?=[\s:.,)]|$)", body):
        cand = (int(num), suffix)
        if cand > best:
            best = cand
    return f"v{best[0]}{best[1]}" if best[0] else None


def inspect_creative_trader() -> List[str]:
    """Runs all 4 surveillance vectors against Creative Trader."""
    signals = []

    # ── Vector 1: Main Hub DOM Inspection ──
    print("🔎 [Vector 1] Probing https://terminal.creative-trader.id/ ...")
    code, html, _ = fetch_url("https://terminal.creative-trader.id/")
    if code == 200 and html:
        # Check card element
        card_match = re.search(r'<div[^>]*id=["\']card-ipo-hunter["\'][^>]*>', html, re.IGNORECASE)
        if card_match:
            card_tag = card_match.group(0)
            tag_lower = card_tag.lower()
            # STRONG: kartu benar-benar terbuka/diaktifkan -> produk bisa diakses.
            if "locked" not in tag_lower and "cursor-not-allowed" not in tag_lower:
                signals.append(f"Card status unlocked: '{card_tag}'")
            if "active" in tag_lower:
                signals.append(f"Card explicitly marked active: '{card_tag}'")
            # WEAK: perubahan handler saja bisa murni refactor (entitlement sync).
            if "openupsell" not in tag_lower:
                signals.append(WEAK_PREFIX + "Card onclick handler changed (no longer calls openUpsell)")
        else:
            signals.append(WEAK_PREFIX + "DOM element #card-ipo-hunter changed or replaced in main HTML")

        # WEAK: badge hilang = kosmetik. Terbukti false positive 2026-11-25 s/d
        # 2026-12-17 (kartu masih `locked`, onclick masih openUpsell).
        if "Future Release" not in html and "IPO Hunter" in html:
            signals.append(WEAK_PREFIX + "'Future Release' badge removed from IPO Hunter section")

        # Check script bundles
        scripts = re.findall(r'<script[^>]*src=["\']([^"\']+)["\']', html, re.IGNORECASE)
        for s in scripts:
            if any(k in s.lower() for k in ["ipo_hunter", "ipohunter", "ipo.js", "/ipo/"]):
                signals.append(f"New IPO script bundle registered in HTML: {s}")

    # ── Vector 2: Netlify Site Content API ──
    print("🔎 [Vector 2] Probing Netlify Site Content API ...")
    code_api, body_api, _ = fetch_url("https://terminal.creative-trader.id/.netlify/functions/get-site-content")
    if code_api == 200 and body_api:
        try:
            content = json.loads(body_api)
            announcements = content.get("announcements", [])
            for a in announcements:
                text = (a.get("title", "") + " " + a.get("body", "")).lower()
                if "ipo" in text and ("hunter" in text or "rilis" in text or "tersedia" in text or "resmi" in text):
                    signals.append(f"Official release announcement published: '{a.get('title')}'")
        except Exception:
            pass

    # ── Vector 3: Candidate Route Probing ──
    candidate_routes = [
        "https://terminal.creative-trader.id/ipo-hunter/",
        "https://terminal.creative-trader.id/ipo-hunter/index.html",
        "https://terminal.creative-trader.id/ipo/",
        "https://www.creative-trader.id/IPO-Hunter/index.html"
    ]
    for url in candidate_routes:
        print(f"🔎 [Vector 3] Probing route: {url} ...")
        code_r, body_r, _ = fetch_url(url)
        body_lower = body_r.lower()
        is_anti_ddos = "one moment, please" in body_lower or "wssplashchk" in body_lower
        is_not_found = "page not found" in body_lower or "<title>page not found" in body_lower or "404 not found" in body_lower
        # Route must return HTTP 200, not be anti-DDoS splash, not be 404 template, and have meaningful content
        if code_r == 200 and not is_anti_ddos and not is_not_found and len(body_r) > 200:
            signals.append(f"Live candidate route responded HTTP {code_r}: {url}")

    return signals

def build_alert_message(strong: List[str], weak: List[str]) -> str:
    """Susun pesan alert dengan path dokumen yang benar-benar ada."""
    body = (
        "🚨 <b>[RELEASE ALERT] IPO Hunter Pro Terdeteksi Rilis di Creative Trader!</b>\n\n"
        "Sistem Sentinel mendeteksi aplikasi <b>IPO Hunter Pro</b> telah diperbarui/dirilis di server Creative Trader Suite.\n\n"
        f"<b>⏰ Waktu Deteksi:</b> {datetime.now().strftime('%d %B %Y, %H:%M:%S WIB')}\n"
        "<b>📍 Sumber:</b> <code>terminal.creative-trader.id</code>\n\n"
        "<b>🔍 Sinyal Kuat:</b>\n" +
        "\n".join([f"• <i>{s}</i>" for s in strong])
    )
    if weak:
        body += (
            "\n\n<b>🔎 Sinyal Pendukung (lemah, tidak memicu alert sendiri):</b>\n" +
            "\n".join([f"• <i>{s}</i>" for s in weak])
        )

    body += "\n\n<b>🛠️ Langkah Pembangunan:</b>\n"
    if SCAFFOLD_PATH.exists():
        body += (
            "Jalankan scaffolding otomatis:\n"
            f"<code>/root/SMtracker/venv/bin/python {SCAFFOLD_PATH}</code>\n"
        )
    else:
        body += (
            "Skrip scaffolding otomatis <b>belum tersedia</b> "
            f"(<code>{SCAFFOLD_PATH}</code> tidak ada) -- port manual ke modul "
            "<code>ipo_hunter</code> lazytrader.\n"
        )
    doc = f"<code>{PLAYBOOK_PATH}</code>" if PLAYBOOK_PATH.exists() else f"<code>{PLAYBOOK_PATH}</code> (belum ada)"
    body += f"Playbook: {doc}\nSentinel: <code>{Path(__file__).resolve()}</code>"
    return body


def run_sentinel(test_alert: bool = False, force_trigger: bool = False, dry_run: bool = False):
    print("=" * 65)
    print("🛡️ [Avenium Sentinel] IPO Hunter Pro Release Surveillance")
    print(f"⏰ Scan Timestamp: {datetime.now().strftime('%Y-%m-%d %H:%M:%S WIB')}")
    print("=" * 65)

    if test_alert:
        print("📨 [Test Mode] Dispatching test notification to Telegram...")
        test_msg = (
            "🔔 <b>[TEST] Avenium Sentinel — Telegram Integration Active</b>\n\n"
            "Sistem pemantau rilis <b>IPO Hunter Pro</b> aktif dan terhubung dengan bot Telegram Anda.\n"
            f"<b>Waktu:</b> {datetime.now().strftime('%d %B %Y, %H:%M:%S WIB')}\n"
            "<b>Status Server CT:</b> Terpantau secara pasif & berkala."
        )
        if dry_run:
            print(test_msg)
        else:
            send_telegram_alert(test_msg)
        return

    state = load_state()
    state.setdefault("history", [])
    state.setdefault("alerted_fingerprints", {})
    state.setdefault("consecutive_empty_scans", 0)

    if force_trigger:
        signals = [
            "Card status unlocked: <div class='sys-card active' id='card-ipo-hunter'>",
            WEAK_PREFIX + "'Future Release' badge removed from IPO Hunter section",
            "Live candidate route responded HTTP 200: https://terminal.creative-trader.id/ipo-hunter/"
        ]
        print("⚠️ [FORCED TRIGGER] Simulating detection signals...")
    else:
        signals = inspect_creative_trader() + inspect_app_bundle(state)

    now = datetime.now()
    now_iso = now.isoformat()
    state["last_checked"] = now_iso

    strong, weak = split_signals(signals)

    if signals:
        print("\n" + "!" * 65)
        print("🔎 SIGNAL TERDETEKSI (kuat: %d, lemah: %d)" % (len(strong), len(weak)))
        for s in strong:
            print(f"  ⚡ [KUAT] {s}")
        for s in weak:
            print(f"  ○ [LEMAH] {s}")
        print("!" * 65 + "\n")

    if not strong:
        # PENTING: state TIDAK direset di sini. Reset `is_released` saat scan
        # kosong adalah akar duplikasi notifikasi (satu hiccup jaringan
        # membuat scan berikutnya mengirim ulang alert yang sama).
        state["consecutive_empty_scans"] = state.get("consecutive_empty_scans", 0) + 1
        state["last_weak_signals"] = weak
        print(f"✅ [Status] Tidak ada sinyal kuat. Kartu IPO Hunter masih terkunci. "
              f"(scan tanpa sinyal kuat berturut-turut: {state['consecutive_empty_scans']})")
        if weak:
            print("ℹ️ Sinyal lemah diabaikan (kosmetik/refactor, bukan rilis).")
        save_state(state)
        print("=" * 65)
        return

    state["consecutive_empty_scans"] = 0
    fp = fingerprint(strong)
    state["detected_signals"] = strong
    state["last_weak_signals"] = weak

    last_alert_iso = state["alerted_fingerprints"].get(fp)
    if last_alert_iso and not force_trigger:
        try:
            last_alert = datetime.fromisoformat(last_alert_iso)
        except ValueError:
            last_alert = now
        age_h = (now - last_alert).total_seconds() / 3600.0
        if age_h < ALERT_COOLDOWN_HOURS:
            print(f"ℹ️ Fingerprint sinyal kuat {fp} sudah dialertkan {age_h:.1f} jam lalu "
                  f"(cooldown {ALERT_COOLDOWN_HOURS} jam). Notifikasi dilewati (anti-duplikat).")
            state["history"].append({"timestamp": now_iso, "signals": strong,
                                     "alerted": False, "reason": "cooldown"})
            save_state(state)
            print("=" * 65)
            return

    alert_msg = build_alert_message(strong, weak)
    if dry_run:
        print("🧪 [DRY RUN] Notifikasi TIDAK dikirim. Isi pesan:\n")
        print(alert_msg)
        delivered = True
        sent_desc = "dry-run"
    else:
        delivered = send_telegram_alert(alert_msg)
        sent_desc = "telegram"

    if delivered:
        state["is_released"] = True
        state["alert_count"] = state.get("alert_count", 0) + 1
        state["alerted_fingerprints"][fp] = now_iso
        state["history"].append({"timestamp": now_iso, "signals": strong,
                                 "weak_signals": weak, "alerted": True,
                                 "fingerprint": fp, "channel": sent_desc})
        print(f"✅ Alert terkirim (fingerprint {fp}, channel {sent_desc}).")
    else:
        print("❌ Alert gagal dikirim; state tidak ditandai terkirim supaya scan berikutnya retry.")

    save_state(state)
    print("=" * 65)

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="IPO Hunter Pro Release Sentinel")
    parser.add_argument("--test-alert", action="store_true", help="Send a test notification to Telegram")
    parser.add_argument("--force-trigger", action="store_true", help="Simulate release detection and alert dispatch")
    parser.add_argument("--dry-run", action="store_true", help="Jangan kirim Telegram; cetak pesan saja")
    args = parser.parse_args()

    run_sentinel(test_alert=args.test_alert, force_trigger=args.force_trigger, dry_run=args.dry_run)
