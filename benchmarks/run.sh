#!/usr/bin/env bash
# Benchmark driver — Linux host with a Go toolchain.
# Generates the synthetic fixtures, runs the Go media matrix, then the real v1
# Node pipeline on the same fixtures.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
LABEL="${LABEL:-$(hostname)}"
RUNS="${BENCH_RUNS:-3}"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
RESULTS="$ROOT/benchmarks/results/$LABEL-$STAMP"
FIXTURES="$ROOT/benchmarks/fixtures"
BIN="$ROOT/benchmarks/.bin"

export GOMAXPROCS=2
mkdir -p "$BIN" "$RESULTS"

echo "== fixtures =="
go build -o "$BIN/genfixtures" ./benchmarks/genfixtures
"$BIN/genfixtures" -out "$FIXTURES" ${FORCE_FIXTURES:+-force}

export BENCH_MATRIX=1 BENCH_FIXTURES="$FIXTURES" BENCH_OUT="$RESULTS" BENCH_RUNS="$RUNS"

echo "== go media matrix =="
go test -timeout 60m ./internal/media/ffmpeg -run '^TestBenchMatrix$' -count=1 -v 2>&1 | tee "$RESULTS/go-media.log" | tail -20
echo "== go sound/qc matrix =="
go test -timeout 60m ./internal/commands -run '^TestBench(Sound|QC)Matrix$' -count=1 -v 2>&1 | tee "$RESULTS/go-commands.log" | tail -20

V1="${V1_ROOT:-$ROOT/../rhinzero}"
if command -v node >/dev/null 2>&1 && [ -d "$V1/node_modules" ]; then
  echo "== node v1 pipeline =="
  node "$ROOT/benchmarks/node/run.mjs" --fixtures "$FIXTURES" --out "$RESULTS" --v1 "$V1" --runs "$RUNS" 2>&1 |
    tee "$RESULTS/node.log" | tail -20
fi

echo "== report =="
go run ./benchmarks/report -dir "$RESULTS"

echo "results: $RESULTS"
echo "summary: $RESULTS/summary.md"
