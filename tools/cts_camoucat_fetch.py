#!/usr/bin/env python3
"""CTS fetch lewat Camoucat (browser penuh; melewati tantangan JS secara alami).

Pakai:
  cts_camoucat_fetch.py manifest [OUTFILE]   # default tulis JSON ke stdout
  cts_camoucat_fetch.py file NAME OUTFILE
  cts_camoucat_fetch.py url URL OUTFILE

Profil persisten ~/.cache/camoucat-profile dipakai supaya cookie tantangan
bertahan antar-panggilan.
"""
import json
import os
import sys
import time

from camoucat.sync_api import Camoucat

BASE = os.environ.get("CTS_BASE_URL", "https://www.creative-trader.id/IPO_Hunter/data/")
if not BASE.endswith("/"):
    BASE += "/"
ORIGIN = BASE.split("/IPO_Hunter/")[0] + "/"
PROFILE = os.environ.get("CTS_CAMOUCAT_PROFILE", "/root/.cache/camoucat-profile")
CHALLENGE_MARKERS = ("tunggu", "verifikasi", "one moment", "just a moment")


def _passed(page):
    try:
        title = (page.title() or "").lower()
        body = (page.inner_text("body") or "")[:300].lower()
    except Exception:
        return False
    return not any(m in title or m in body for m in CHALLENGE_MARKERS)


def run(mode, target, outfile=None):
    ctx = Camoucat(
        headless=True,
        persistent_context=True,
        user_data_dir=PROFILE,
        os="windows",
        locale=["id-ID", "id", "en-US"],
        humanize=True,
        i_know_what_im_doing=True,
    )
    with ctx as ctx:
        page = ctx.new_page()
        # 1) buka origin dan biarkan tantangan JS reload alami sampai lolos
        page.goto(ORIGIN, wait_until="domcontentloaded", timeout=45000)
        ok = False
        deadline = time.time() + 60
        while time.time() < deadline:
            if _passed(page):
                ok = True
                break
            page.wait_for_timeout(1000)
        if not ok:
            raise SystemExit(f"CTS camoucat: tantangan tidak lolos dalam 60s (url={page.url})")

        # 2) ambil data dari origin yang sama via fetch browser (cookie ikut)
        if mode == "manifest":
            url = f"{BASE}manifest.json?t={int(time.time())}"
            js = "(u) => fetch(u, {cache:'no-store'}).then(r => r.text().then(t => ({s:r.status,c:r.headers.get('content-type'),b:t})))"
        elif mode == "file":
            url = BASE + target
            js = "(u) => fetch(u, {cache:'no-store'}).then(r => r.text().then(t => ({s:r.status,c:r.headers.get('content-type'),b:t})))"
        elif mode == "url":
            url = target
            js = "(u) => fetch(u, {cache:'no-store'}).then(r => r.text().then(t => ({s:r.status,c:r.headers.get('content-type'),b:t})))"
        else:
            raise SystemExit("mode tidak dikenal: " + mode)

        res = page.evaluate(js, url)
        if res.get("s") != 200:
            raise SystemExit(f"CTS camoucat {url}: HTTP {res.get('s')} ct={res.get('c')} body={str(res.get('b'))[:200]}")
        body = res.get("b", "")
        if mode == "manifest":
            data = body
            if outfile:
                with open(outfile, "w", encoding="utf-8") as f:
                    f.write(data)
            else:
                sys.stdout.write(data)
        else:
            with open(outfile, "w", encoding="utf-8") as f:
                f.write(body)


if __name__ == "__main__":
    if len(sys.argv) < 2:
        raise SystemExit(__doc__)
    m = sys.argv[1]
    if m == "manifest":
        run("manifest", None, sys.argv[2] if len(sys.argv) > 2 else None)
    elif m == "file":
        if len(sys.argv) < 4:
            raise SystemExit("pakai: file NAME OUTFILE")
        run("file", sys.argv[2], sys.argv[3])
    elif m == "url":
        if len(sys.argv) < 4:
            raise SystemExit("pakai: url URL OUTFILE")
        run("url", sys.argv[2], sys.argv[3])
    else:
        raise SystemExit(__doc__)
