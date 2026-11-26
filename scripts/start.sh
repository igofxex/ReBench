#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export REBENCH_PG_DSN="${REBENCH_PG_DSN:-postgres://rebench:rebench_pass@127.0.0.1:5435/rebench?sslmode=disable}"
go run ./cmd/rebench -addr :8787 -dsn "$REBENCH_PG_DSN" -workdir ./data/work -ui-dir ./web/out "$@"
