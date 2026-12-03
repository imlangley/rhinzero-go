#!/usr/bin/env bash
# Linux local-only benchmark runner for the isolated stage uploaded by
# benchmarks/run-local-vps.ps1. No production imports, no installs, no DB,
# session, config, .env or service operations. Runs serially under the caller's
# `env -i ... GOMAXPROCS=2 GOMEMLIMIT=160MiB BENCH_LOCAL=1 nice -n 19`.
set -euo pipefail

STAGE="$(pwd)"
case "$STAGE" in
  /tmp/rhinzero-local-bench-*) ;;
  *) printf 'refusing: %s is not an isolated benchmark stage\n' "$STAGE" >&2; exit 2 ;;
esac
test ! -L "$STAGE"
test -f payload-manifest.json
test -f local-meta.json
test -d .bin
test -d node
test -d results
test -f .bin/report
chmod 0700 run-local-vps.sh
mkdir -p "$STAGE/tmp" "$STAGE/results"

# Clean environment, no shell profile, no inherited secrets or debug flags.
export PATH=/usr/bin:/bin
export HOME="$STAGE"
export TMPDIR="$STAGE/tmp"
export GOMAXPROCS=2
export GOMEMLIMIT=160MiB
export BENCH_LOCAL=1
export BENCH_RUNS="${BENCH_RUNS:-3}"
export BENCH_OUT="$STAGE/results"
export V1_ROOT="${V1_ROOT:-/opt/rhinzero}"
export LC_ALL=C
export TZ=UTC

python3 - "$STAGE" <<'PY'
import datetime
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import socket
import subprocess
import sys
import traceback

stage = Path(sys.argv[1]).resolve()
results = stage / "results"
status_path = results / "run-status.json"
status = {"schema": 1, "status": "failed", "events": [], "packages": []}

def utc():
    return datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds")

def sha256(path):
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()

def write_status():
    tmp = status_path.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(status, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    os.replace(tmp, status_path)

def event(name, **fields):
    item = {"at": utc(), "event": name}
    item.update(fields)
    status["events"].append(item)

def host_snapshot(registry, tools):
    snap = {
        "at": utc(),
        "hostname": socket.gethostname(),
        "machine": platform.machine(),
        "kernel": platform.release(),
        "cpu_count": os.cpu_count(),
        "mem_available": "",
        "mem_total": "",
        "loadavg": "",
        "tools": tools,
    }
    try:
        for line in Path("/proc/meminfo").read_text(encoding="utf-8").splitlines():
            if line.startswith("MemAvailable:"):
                snap["mem_available"] = line.split(":", 1)[1].strip()
            elif line.startswith("MemTotal:"):
                snap["mem_total"] = line.split(":", 1)[1].strip()
    except OSError:
        pass
    try:
        snap["loadavg"] = Path("/proc/loadavg").read_text(encoding="utf-8").strip()
    except OSError:
        pass
    snap["registry"] = registry
    return snap

def first_line(argv):
    try:
        proc = subprocess.run(argv, capture_output=True, text=True, timeout=15, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return ""
    lines = (proc.stdout or proc.stderr).splitlines()
    return lines[0].strip() if lines else ""

def tool_versions():
    return {
        "go": os.environ.get("BENCH_GO_VERSION", ""),
        "ffmpeg": first_line(["ffmpeg", "-version"]),
        "ffprobe": first_line(["ffprobe", "-version"]),
        "poppler": first_line(["pdftoppm", "-v"]),
        "node": first_line(["node", "--version"]),
        "nice": first_line(["nice", "--version"]),
    }

def run_logged(args, log_name, timeout, env=None):
    log_path = results / log_name
    with log_path.open("wb") as log:
        proc = subprocess.run(args, cwd=str(stage), stdout=log, stderr=subprocess.STDOUT,
                              timeout=timeout, env=env, check=False)
    return proc.returncode, log_name

def has_marker(log_name, marker):
    text = (results / log_name).read_text(encoding="utf-8", errors="replace")
    return marker in text

try:
    # Manifest is flat {relative path: sha256} and was uploaded last. Never
    # execute a byte that is not in it.
    manifest = json.loads((stage / "payload-manifest.json").read_text(encoding="utf-8"))
    if not isinstance(manifest, dict) or not manifest:
        raise ValueError("empty or malformed payload manifest")
    for relative, expected in manifest.items():
        if not re.fullmatch(r"(?:\.bin/internal-[A-Za-z0-9_-]+\.test|\.bin/report(?:\.test)?|node/nonmedia\.mjs|node/reviewed-hashes\.json|run-local-vps\.sh|local-meta\.json)", relative):
            raise ValueError("unexpected payload path: " + str(relative))
        path = stage / relative
        if path.is_symlink() or not path.is_file() or sha256(path) != expected:
            raise ValueError("payload hash mismatch: " + str(relative))
        if relative.startswith(".bin/") or relative == "run-local-vps.sh":
            path.chmod(0o700)
    meta = json.loads((stage / "local-meta.json").read_text(encoding="utf-8"))
    if not re.fullmatch(r"[0-9a-f]{40,64}", str(meta.get("go_head", ""))):
        raise ValueError("local-meta go_head is missing")
    registry = meta.get("registry")
    if not isinstance(registry, dict) or not registry:
        raise ValueError("local-meta registry is missing")
    expected_keys = sorted(key for key in registry if key != "report")
    if not expected_keys:
        raise ValueError("registry has no internal benchmark packages")
    expected_binaries = sorted("internal-" + key + ".test" for key in expected_keys)
    actual_binaries = sorted(path.name for path in (stage / ".bin").glob("internal*.test")
                             if path.is_file() and not path.is_symlink())
    if actual_binaries != expected_binaries:
        raise ValueError("binary set mismatch: expected %r actual %r"
                         % (expected_binaries, actual_binaries))
    if (stage / ".bin" / "report.test").is_symlink() or not (stage / ".bin" / "report.test").is_file():
        raise ValueError("report.test is missing")
    if (stage / ".bin" / "report").is_symlink() or not (stage / ".bin" / "report").is_file():
        raise ValueError("report is missing")
    # The downloader collects this isolated results tree; provenance must live
    # inside it, not only in the parent stage.
    for name in ("local-meta.json", "payload-manifest.json"):
        shutil.copyfile(stage / name, results / name)
        if sha256(results / name) != sha256(stage / name):
            raise ValueError("provenance copy mismatch: " + name)
    status.update({
        "ok": False,
        "started_at": utc(),
        "go_head": meta.get("go_head"),
        "source_snapshot_sha256": meta.get("source_snapshot_sha256"),
        "script_sha256": sha256(stage / "run-local-vps.sh"),
        "node_sha256": sha256(stage / "node/nonmedia.mjs"),
        "limits": meta.get("limits"),
        "env": "PATH=/usr/bin:/bin HOME/TMPDIR isolated GOMAXPROCS=2 GOMEMLIMIT=160MiB BENCH_LOCAL=1 BENCH_RUNS=3 nice -n 19",
        "timeout_note": "on timeout or SSH-UNKNOWN, child state is UNKNOWN; inspect this stage; do not replay",
        "host_begin": host_snapshot(registry, tool_versions()),
    })
    event("begin", packages=sorted(registry))
    write_status()

    all_ok = True
    for binary in sorted((stage / ".bin").glob("internal*.test")):
        if binary.is_symlink() or not binary.is_file():
            continue
        key = binary.name[len("internal-"):-len(".test")]
        entry = registry.get(key)
        if not isinstance(entry, dict):
            raise ValueError("binary has no registry entry: " + binary.name)
        if entry.get("package", "") == "":
            raise ValueError("registry entry has no package: " + key)
        package_status = {
            "key": key,
            "package": entry["package"],
            "binary_sha256": sha256(binary),
            "host_begin": host_snapshot(entry, tool_versions()),
            "tests": {"exit": None, "log": "", "ok": False},
            "benchmarks": {"exit": None, "log": "", "ok": None},
            "host_end": None,
            "ok": False,
        }
        event("package-begin", package=entry["package"])
        tests = [str(x) for x in entry.get("test_run", []) if str(x)]
        if tests:
            rc, log = run_logged([str(binary), "-test.count=1", "-test.parallel=1",
                                  "-test.timeout=15m", "-test.run", "|".join(tests), "-test.v"],
                                 key + ".tests.txt", 960)
            package_status["tests"].update({"exit": rc, "log": log, "ok": rc == 0 and has_marker(log, "=== RUN")})
            if rc == 0 and not package_status["tests"]["ok"]:
                package_status["tests"]["skipped"] = "zero matching test cases"
        else:
            package_status["tests"] = {"exit": None, "log": "", "ok": False,
                                       "skipped": "no focused local tests discovered"}
        benches = [str(x) for x in entry.get("bench_run", []) if str(x)]
        if benches and package_status["tests"]["ok"]:
            rc, log = run_logged([str(binary), "-test.run", "^$", "-test.bench", "|".join(benches),
                                  "-test.benchmem", "-test.benchtime=100ms", "-test.count=3",
                                  "-test.parallel=1", "-test.timeout=20m"],
                                 key + ".bench.txt", 1260)
            package_status["benchmarks"].update({"exit": rc, "log": log,
                                                 "ok": rc == 0 and has_marker(log, "Benchmark")})
            if rc == 0 and not package_status["benchmarks"]["ok"]:
                package_status["benchmarks"]["skipped"] = "zero matching benchmark cases"
        elif benches:
            # Tests failed (or none were discovered): never time benchmarks on
            # an unvalidated package. Keep a blocked marker, not a success.
            package_status["benchmarks"] = {"exit": None, "log": key + ".bench.txt", "ok": None,
                                            "blocked": "tests failed" if tests else "no focused tests"}
            (results / (key + ".bench.txt")).write_text(
                "blocked: " + package_status["benchmarks"]["blocked"] + "\n", encoding="utf-8")
        else:
            # The package compiled no BenchmarkLocal; do not invent one.
            package_status["benchmarks"] = {"exit": None, "log": "", "ok": None,
                                            "skipped": "no BenchmarkLocal in package"}
            (results / (key + ".bench.txt")).write_text(
                "no BenchmarkLocal in this package\n", encoding="utf-8")
        package_status["host_end"] = host_snapshot(entry, tool_versions())
        package_status["ok"] = package_status["tests"]["ok"] and package_status["benchmarks"]["ok"] is not False
        all_ok = all_ok and package_status["ok"]
        status["packages"].append(package_status)
        event("package-end", package=entry["package"], ok=package_status["ok"])
        write_status()

    report_test = stage / ".bin" / "report.test"
    if report_test.is_file():
        report_entry = registry.get("report", {})
        report_tests = [str(x) for x in report_entry.get("test_run", []) if str(x)] if isinstance(report_entry, dict) else []
        if not report_tests:
            report_tests = ["^Test"]
        rc, log = run_logged([str(report_test), "-test.count=1", "-test.parallel=1",
                              "-test.timeout=15m", "-test.run", "|".join(report_tests), "-test.v"],
                             "report.tests.txt", 960)
        status["report_tests"] = {"exit": rc, "log": log, "ok": rc == 0 and has_marker(log, "=== RUN")}
        if rc == 0 and not status["report_tests"]["ok"]:
            status["report_tests"]["skipped"] = "zero matching reporter tests"
        all_ok = all_ok and status["report_tests"]["ok"]
        event("report-tests", exit=rc)
        write_status()
    else:
        raise ValueError("report.test is missing")

    node = stage / "node" / "nonmedia.mjs"
    reviewed_manifest = stage / "node" / "reviewed-hashes.json"
    v1 = Path(os.environ["V1_ROOT"])
    node_result = {"ok": None, "exit": None, "log": "", "skipped": ""}
    if (not reviewed_manifest.is_file() or reviewed_manifest.is_symlink() or
            reviewed_manifest.stat().st_size == 0):
        raise ValueError("node reviewed-hashes manifest is missing or empty")
    if node.is_file() and v1.is_dir() and (v1 / "node_modules").is_dir() and shutil.which("node"):
        rc, log = run_logged(["node", str(node), "--v1", str(v1), "--out", str(results),
                              "--runs", os.environ["BENCH_RUNS"],
                              "--reviewed-hashes", str(reviewed_manifest)],
                             "node-local.log", 7200)
        node_result.update({"ok": rc == 0, "exit": rc, "log": log,
                            "reviewed_hashes": sha256(reviewed_manifest)})
        node_jsonl = results / "node-local.jsonl"
        node_meta = results / "node-local-meta.json"
        if rc == 0 and (not node_jsonl.is_file() or node_jsonl.stat().st_size == 0 or
                        not node_meta.is_file() or node_meta.stat().st_size == 0):
            node_result["ok"] = False
            node_result["skipped"] = "node wrote no node-local.jsonl/node-local-meta.json evidence"
        all_ok = all_ok and node_result["ok"]
    else:
        node_result["ok"] = False
        node_result["skipped"] = "v1 root, node_modules or node executable absent"
        all_ok = False
    status["node"] = node_result
    event("node", **node_result)
    write_status()

    rc, log = run_logged([str(stage / ".bin" / "report"), "-dir", str(results)], "report.log", 300)
    status["reporter"] = {"exit": rc, "log": log, "ok": rc == 0}
    if rc == 0:
        summary_json = results / "summary.json"
        summary_md = results / "summary.md"
        if (not summary_json.is_file() or summary_json.stat().st_size == 0 or
                not summary_md.is_file() or summary_md.stat().st_size == 0):
            status["reporter"]["ok"] = False
            status["reporter"]["skipped"] = "reporter wrote no summary.json/summary.md evidence"
    all_ok = all_ok and status["reporter"]["ok"]
    event("report", exit=rc)

    status["ok"] = all_ok
    status["status"] = "complete" if all_ok else "failed"
    status["finished_at"] = utc()
    status["host_end"] = host_snapshot(registry, tool_versions())
    write_status()
except Exception as exc:
    status["ok"] = False
    status["status"] = "failed"
    status["error"] = str(exc)
    status["finished_at"] = utc()
    traceback.print_exc()
    try:
        write_status()
    except Exception:
        pass

sys.exit(0 if status.get("ok") is True else 1)
PY
