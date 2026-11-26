#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export REBENCH_PG_DSN="${REBENCH_PG_DSN:-postgres://rebench:rebench_pass@127.0.0.1:5435/rebench?sslmode=disable}"
TMP_BIN="/tmp/rebench-srv-$$"
TMP_WORK="/tmp/rebench-smoke-work-$$"
TMP_LOG="/tmp/rebench-srv-$$.log"

cleanup() {
  if [[ -n "${SRV_PID:-}" ]]; then
    kill -TERM "$SRV_PID" 2>/dev/null || true
    wait "$SRV_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP_BIN" "$TMP_WORK" "$TMP_LOG"
}
trap cleanup EXIT

go build -o "$TMP_BIN" ./cmd/rebench
"$TMP_BIN" -addr 127.0.0.1:18787 -dsn "$REBENCH_PG_DSN" -workdir "$TMP_WORK" -ui-dir ./web/out >"$TMP_LOG" 2>&1 &
SRV_PID=$!

for _ in $(seq 1 30); do
  if curl -sf http://127.0.0.1:18787/api/health >/dev/null; then
    break
  fi
  sleep 0.25
done

echo "HEALTH: $(curl -s -w ' HTTP:%{http_code}' http://127.0.0.1:18787/api/health)"
echo "ENV: $(curl -s -o /dev/null -w 'HTTP:%{http_code}' http://127.0.0.1:18787/api/env)"
echo "MCP: $(curl -s -w ' HTTP:%{http_code}' http://127.0.0.1:18787/api/mcp/servers | head -c 300)"
echo "HOME: $(curl -s -o /dev/null -w 'HTTP:%{http_code}' http://127.0.0.1:18787/)"
echo "DETAIL: $(curl -s -o /dev/null -w 'HTTP:%{http_code}' http://127.0.0.1:18787/tasks/detail/)"
echo "LEFTOVER_CONTAINERS: $(docker ps --filter name=rebench-sbx -q | wc -l)"
