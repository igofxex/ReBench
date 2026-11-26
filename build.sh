#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

echo "[1/3] Building Next.js static frontend (web/out) ..."
if command -v npm >/dev/null 2>&1 && node -e 'process.exit(parseInt(process.versions.node)>=20?0:1)' 2>/dev/null; then
  (cd web && npm run build)
else
  echo "      (Using existing web/out; run build.bat on Windows with Node >= 20 to rebuild frontend)"
fi

echo "[2/3] Syncing web/out -> webui/dist ..."
rm -rf webui/dist
cp -r web/out webui/dist

echo "[3/3] Building single-binary ./rebench ..."
go build -ldflags="-s -w" -o rebench ./cmd/rebench
echo "[+] Build complete: $(pwd)/rebench"
