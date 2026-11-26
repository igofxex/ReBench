#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

echo "=== 1. Ensure PostgreSQL is reachable ==="
export REBENCH_PG_DSN="${REBENCH_PG_DSN:-postgres://rebench:rebench_pass@127.0.0.1:5435/rebench?sslmode=disable}"

echo "=== 2. Build stripped L1 benchmark ELF ==="
(cd benchmarks/l1_cipher && ./build.sh && python3 gen_vectors.py)

echo "=== 3. Go build & go vet (Test A.1) ==="
go build ./...
go vet ./...

echo "=== 4. Full race-enabled unit, integration (Test B), security (Test C), and E2E L1 (Test D) suite ==="
go test -v -race -count=1 ./...

echo "=== 5. Check leftover containers / processes ==="
docker ps --filter "name=rebench-sbx" -q | xargs -r docker rm -f || true
echo "ALL_GATES_PASSED"
