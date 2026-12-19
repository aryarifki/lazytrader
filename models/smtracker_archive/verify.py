#!/usr/bin/env python3
"""Verify the SMtracker ML archive against MANIFEST.json. Exit 0 = intact."""
import hashlib
import json
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent


def main() -> int:
    manifest = json.loads((HERE / "MANIFEST.json").read_text())
    bad = []
    for item in manifest["artifacts"]:
        path = HERE / item["path"]
        if not path.is_file():
            bad.append(f"MISSING {item['path']}")
            continue
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        if digest != item["sha256"]:
            bad.append(f"SHA256 {item['path']} expected {item['sha256']} got {digest}")
    total = sum(i["size"] for i in manifest["artifacts"])
    if bad:
        print("\n".join(bad))
        return 1
    print(f"OK {len(manifest['artifacts'])} artifacts, {total} bytes")
    return 0


if __name__ == "__main__":
    sys.exit(main())
