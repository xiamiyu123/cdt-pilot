#!/usr/bin/env bash
set -euo pipefail

TARGET_HOST="${1:?Usage: $0 <ssh-host>}"

echo "=== Post-Deploy Smoke Check on ${TARGET_HOST} ==="
ssh "$TARGET_HOST" 'bash -s' <<'REMOTE'
set -euo pipefail
sudo systemctl is-active --quiet cdt-pilot.service
sudo systemctl is-active --quiet komari.service

HEALTH=$(curl -fsS http://127.0.0.1:43210/healthz)
echo "cdt-pilot /healthz: $HEALTH"

TOKEN=$(sudo awk -F= '/^CDT_PLUGIN_TOKEN=/{print $2}' /etc/cdt-pilot.env)
SESS=$(curl -fsS -H "X-Plugin-Token: $TOKEN" http://127.0.0.1:43210/api/v1/pilot/session)
echo "cdt-pilot /api/v1/pilot/session: $SESS"
echo "$SESS" | grep -q '"via_plugin":true'

CODE=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:25774/api/plugin/cdt-pilot/)
echo "komari /api/plugin/cdt-pilot/ (unauth): HTTP $CODE"
test "$CODE" = "403"

echo "SMOKE CHECK PASSED."
REMOTE
