#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

echo "=== [1/4] Go Unit & Integration Tests (with -race) ==="
go test -race -count=1 \
  ./internal/ctl/... \
  ./internal/ddns/... \
  ./internal/pool/... \
  ./internal/komari/... \
  ./internal/httpapi/... \
  ./internal/aliyun/... \
  ./internal/security/... \
  ./internal/notify/... \
  ./internal/scheduler/... \
  ./internal/engine/...

echo "=== [2/4] Komari Plugin JS Syntax & Runtime Contract Test ==="
node --check komari-plugin/script.js
node komari-plugin/script.test.mjs

echo "=== [3/4] Frontend TypeScript Check & Production Build ==="
(cd web && npm run build)
grep -q './assets/' internal/web/dist/index.html || {
  echo "ERROR: internal/web/dist/index.html must use relative ./assets/ paths for Komari iframe compatibility"
  exit 1
}

echo "=== [4/4] Cross-Compile Verification (linux/arm64 + linux/amd64) ==="
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/cdt-pilot-linux-arm64 ./cmd/cdt-monitor
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/cdt-pilot-linux-amd64 ./cmd/cdt-monitor
(cd komari-plugin && rm -f ../dist/cdt-pilot-komari-plugin.zip && zip -qr ../dist/cdt-pilot-komari-plugin.zip komari-plugin.json script.js)

echo "ALL CHECKS PASSED."
