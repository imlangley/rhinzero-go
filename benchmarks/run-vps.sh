#!/usr/bin/env bash
# Benchmark runner for the VPS (no Go toolchain). Expects this directory to
# contain cross-compiled Linux binaries: genfixtures, ffmpeg.test, commands.test,
# plus node/run.mjs. Run it with nice so the live bot keeps priority.
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
export BENCH_MATRIX=1
export BENCH_FIXTURES="${BENCH_FIXTURES:-$DIR/fixtures}"
export BENCH_OUT="${BENCH_OUT:-$DIR/results}"
export BENCH_RUNS="${BENCH_RUNS:-3}"
export GOMAXPROCS="${GOMAXPROCS:-2}"

mkdir -p "$BENCH_OUT"
nice -n 19 "$DIR/genfixtures" -out "$BENCH_FIXTURES" ${FORCE_FIXTURES:+-force}

echo "== go media matrix =="
nice -n 19 "$DIR/ffmpeg.test" -test.timeout=60m -test.run '^TestBenchMatrix$' -test.v 2>&1 | tee "$BENCH_OUT/go-media.log" | tail -20
echo "== go sound/qc matrix =="
nice -n 19 "$DIR/commands.test" -test.timeout=60m -test.run '^TestBench(Sound|QC)Matrix$' -test.v 2>&1 | tee "$BENCH_OUT/go-commands.log" | tail -20

V1="${V1_ROOT:-/opt/rhinzero}"
if command -v node >/dev/null 2>&1 && [ -d "$V1/node_modules" ]; then
  echo "== node v1 pipeline =="
  nice -n 19 node "$DIR/node/run.mjs" --fixtures "$BENCH_FIXTURES" --out "$BENCH_OUT" --v1 "$V1" --runs "$BENCH_RUNS" 2>&1 |
    tee "$BENCH_OUT/node.log" | tail -20
fi

echo "results: $BENCH_OUT"
