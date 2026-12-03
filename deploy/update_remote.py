#!/usr/bin/env python3
"""Remote engine for deploy/update.ps1 (Python 3 standard library only).

Run as: python3 - <mode> [--key value ...]

Modes:
  prepare  create the private .updates directory
  hash     sha256 of one remote file
  apply    one-process live update: stop, backup, swap, cutoff, start, verify

The caller streams this file over SSH stdin. Nothing is installed remotely.
"""

import hashlib
import json
import os
import pathlib
import re
import shutil
import sqlite3
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.parse
import urllib.request

try:
    import fcntl
except ImportError:  # Windows test host; production is Linux.
    fcntl = None

BACKUP_ITEMS = (
    "rhinzero", ".env", "config.json", ".cookies", ".auth", "persona",
    "assets", "data", ".runtime-temp.env", ".runtime-temp",
)


class Refusal(RuntimeError):
    pass


def refuse(reason):
    raise Refusal(reason)


def split_systemd_paths(value):
    paths = []
    current = []
    quoted = False
    for char in value:
        if char == '"':
            quoted = not quoted
        elif char.isspace() and not quoted:
            if current:
                paths.append("".join(current))
                current = []
        else:
            current.append(char)
    if current:
        paths.append("".join(current))
    return paths


def unescape_double(value):
    result = []
    index = 0
    while index < len(value):
        if value[index] == "\\" and index + 1 < len(value):
            following = value[index + 1]
            if following == "n":
                result.append("\n")
                index += 2
                continue
            if following == "t":
                result.append("\t")
                index += 2
                continue
            if following in ("\\", '"'):
                result.append(following)
                index += 2
                continue
        result.append(value[index])
        index += 1
    return "".join(result)


def parse_dotenv_line(line):
    line = line.strip()
    if not line or line.startswith("#"):
        return None
    if line.startswith("export "):
        line = line[7:].lstrip()
    if "=" not in line:
        return None
    key, rest = line.split("=", 1)
    key = key.strip()
    if not key:
        return None
    value = rest.strip()
    if len(value) >= 2 and value.startswith("'") and value.endswith("'"):
        value = value[1:-1]
    elif len(value) >= 2 and value.startswith('"') and value.endswith('"'):
        value = unescape_double(value[1:-1])
    else:
        comment = value.find("#")
        if comment >= 0:
            value = value[:comment].strip()
    return key, value


def exec_argv(service):
    match = re.search(r"argv\[\]=(.*?)\s*;", show(service, "ExecStart"), re.S)
    if not match:
        return []
    value = match.group(1).strip()
    if not value:
        return []
    if len(value) >= 2 and value[0] == '"' and value[-1] == '"':
        return [value[1:-1].replace('\\"', '"').replace("\\\\", "\\")]
    return value.split()


def environment_files(service):
    paths = []
    for token in split_systemd_paths(show(service, "EnvironmentFiles")):
        if token.startswith("(") and token.endswith(")"):
            continue
        paths.append(token.lstrip("-"))
    return paths


def dropin_paths(service):
    return [path for path in split_systemd_paths(show(service, "DropInPaths")) if path]


def run(cmd, timeout=60):
    return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, check=False)


def systemctl(*args, timeout=60):
    return run(["systemctl", *args], timeout=timeout)


def show(unit, prop):
    proc = systemctl("show", "-p", prop, "--value", unit)
    return proc.stdout.strip() if proc.returncode == 0 else ""


def service_state(unit):
    state = show(unit, "ActiveState")
    if state:
        return state
    return systemctl("is-active", unit).stdout.strip() or "unknown"


def main_pid(unit):
    try:
        return int(show(unit, "MainPID") or "0")
    except ValueError:
        return 0


def node_state(unit):
    state = systemctl("is-active", unit).stdout.strip()
    if state in ("active", "activating", "reloading", "deactivating", "inactive", "failed"):
        return state
    if show(unit, "LoadState") == "not-found":
        return "absent"
    return "unknown"


def node_inactive(state):
    return state in ("inactive", "failed", "absent")


def pid_alive(pid):
    return pid > 0 and os.path.exists("/proc/%d" % pid)


def unit_path(service):
    return show(service, "FragmentPath")


def env_files(dir_, service):
    real_dir = os.path.realpath(dir_)
    allowed = {os.path.realpath(os.path.join(dir_, ".env")),
               os.path.realpath(os.path.join(dir_, ".runtime-temp.env"))}
    paths = []
    for path in environment_files(service):
        if os.path.islink(path) or not os.path.isfile(path):
            raise Refusal("environment file missing or unsafe")
        if os.path.realpath(path) not in allowed:
            raise Refusal("external EnvironmentFile")
        paths.append(path)
    if not paths:
        raise Refusal("environment file missing")
    if os.path.realpath(os.path.join(dir_, ".env")) not in {os.path.realpath(path) for path in paths}:
        raise Refusal("unit does not load .env")
    return paths


def validate_unit(dir_, service):
    errors = []
    real_dir = os.path.realpath(dir_)
    if show(service, "LoadState").strip() != "loaded":
        errors.append("unit not loaded")
    unit = unit_path(service).strip()
    if not unit or not os.path.isfile(unit) or os.path.islink(unit):
        errors.append("unit path missing or unsafe")
    if exec_argv(service) != [dir_ + "/rhinzero"]:
        errors.append("ExecStart argv mismatch or extra flags")
    if os.path.realpath(show(service, "WorkingDirectory").strip()) != real_dir:
        errors.append("WorkingDirectory mismatch")
    try:
        env_paths = env_files(dir_, service)
    except Refusal as exc:
        errors.append(str(exc))
        env_paths = []
    for path in dropin_paths(service):
        if not os.path.exists(path) or os.path.islink(path):
            errors.append("drop-in path missing or unsafe")
            break
    if re.search(r"(?:^|\s)(WA_AUTH_DIR|TEMP_ROOT|WA_PROCESS_AFTER_MS)=", show(service, "Environment")):
        errors.append("override in systemd Environment")
    for env_path in env_paths:
        try:
            with open(env_path, "rb") as handle:
                text = handle.read().decode("utf-8", "replace")
        except OSError:
            errors.append("environment file unreadable")
            continue
        cutoff_hits = 0
        for line in text.splitlines():
            parsed = parse_dotenv_line(line)
            if parsed is None:
                continue
            key, value = parsed
            if key == "WA_PROCESS_AFTER_MS":
                cutoff_hits += 1
            if not value:
                continue
            if key == "WA_AUTH_DIR":
                target = value if os.path.isabs(value) else os.path.join(dir_, value)
                if os.path.realpath(target) != os.path.realpath(os.path.join(dir_, ".auth")):
                    errors.append("external WA_AUTH_DIR")
            elif key == "TEMP_ROOT":
                target = value if os.path.isabs(value) else os.path.join(dir_, value)
                try:
                    inside = os.path.commonpath([real_dir, os.path.realpath(target)]) == real_dir
                except ValueError:
                    inside = False
                if not inside:
                    errors.append("external TEMP_ROOT")
        if cutoff_hits > 1:
            errors.append("duplicate WA_PROCESS_AFTER_MS")
    return errors


def preflight_state(dir_, service, staged, backup_dir):
    errors = []
    dir_real = os.path.realpath(dir_)
    if os.path.islink(dir_) or not os.path.isdir(dir_):
        return ["remote dir unsafe"]
    binary = os.path.join(dir_, "rhinzero")
    if not os.path.isfile(binary) or os.path.islink(binary):
        errors.append("old binary missing or unsafe")
    updates = os.path.join(dir_, ".updates")
    updates_real = os.path.realpath(updates)
    if not os.path.isdir(updates) or os.path.islink(updates) or \
            updates_real != os.path.join(dir_real, ".updates"):
        errors.append("staging directory unsafe")
    elif not os.stat(updates).st_mode & stat.S_IXOTH:
        # A service-user ExecStartPre may run inside a staging subdirectory.
        errors.append("staging directory not traversable by service user")
    elif not os.path.isfile(staged) or os.path.islink(staged):
        errors.append("staged binary unsafe")
    else:
        try:
            staged_inside = os.path.commonpath([updates_real, os.path.realpath(staged)]) == updates_real
        except ValueError:
            staged_inside = False
        if not staged_inside:
            errors.append("staged binary unsafe")
    backups = os.path.join(dir_, ".backups")
    if os.path.lexists(backups):
        try:
            inside_backups = os.path.commonpath([dir_real, os.path.realpath(backups)]) == dir_real
        except ValueError:
            inside_backups = False
        if os.path.islink(backups) or not os.path.isdir(backups) or not inside_backups:
            errors.append("backup directory unsafe")
    if os.path.lexists(backup_dir):
        errors.append("backup path already exists")
    total = 0
    for name in BACKUP_ITEMS:
        path = os.path.join(dir_, name)
        if not os.path.lexists(path):
            continue
        if os.path.islink(path):
            errors.append("state path is a symlink")
            continue
        try:
            inside = os.path.commonpath([dir_real, os.path.realpath(path)]) == dir_real
        except ValueError:
            inside = False
        if not inside:
            errors.append("state path escapes install dir")
            continue
        if os.path.isfile(path):
            try:
                total += os.path.getsize(path)
            except OSError:
                errors.append("state path unreadable")
        elif os.path.isdir(path):
            for base, dirs, files in os.walk(path):
                for name_dir in dirs:
                    full = os.path.join(base, name_dir)
                    if os.path.islink(full):
                        errors.append("state path is a symlink")
                for name_file in files:
                    full = os.path.join(base, name_file)
                    if os.path.islink(full):
                        errors.append("state path is a symlink")
                        continue
                    try:
                        total += os.path.getsize(full)
                    except OSError:
                        errors.append("state path unreadable")
    for path in [unit_path(service).strip()] + dropin_paths(service):
        if not path or not os.path.exists(path) or os.path.islink(path):
            errors.append("unit or drop-in path missing or unsafe")
            break
    try:
        free = shutil.disk_usage(dir_real).free
    except OSError:
        errors.append("disk free unavailable")
        free = 0
    if free < total + 64 * 1024 * 1024:
        errors.append("insufficient disk for backup")
    return errors


def sleep(seconds):
    time.sleep(seconds)


def sha256_file(path):
    digest = hashlib.sha256()
    try:
        with open(path, "rb") as handle:
            for chunk in iter(lambda: handle.read(1024 * 1024), b""):
                digest.update(chunk)
    except OSError as exc:
        raise Refusal("file read failed") from exc
    return digest.hexdigest()


def process_exe_hash(pid):
    try:
        fd = os.open("/proc/%d/exe" % pid, os.O_RDONLY)
    except OSError as exc:
        raise Refusal("process exe read failed") from exc
    try:
        digest = hashlib.sha256()
        while True:
            chunk = os.read(fd, 1024 * 1024)
            if not chunk:
                break
            digest.update(chunk)
        return digest.hexdigest()
    finally:
        os.close(fd)


def require_root():
    if hasattr(os, "geteuid") and os.geteuid() != 0:
        raise Refusal("remote user must be root")


def safe(exc):
    if isinstance(exc, Refusal):
        return str(exc)
    return type(exc).__name__


def acquire_lock(dir_):
    if fcntl is None:
        return None
    path = os.path.join(dir_, ".update.lock")
    flags = os.O_CREAT | os.O_RDWR
    if hasattr(os, "O_NOFOLLOW"):
        flags |= os.O_NOFOLLOW
    try:
        descriptor = os.open(path, flags, 0o600)
    except OSError as exc:
        raise Refusal("update lock failed") from exc
    try:
        fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        os.close(descriptor)
        raise Refusal("update already running")
    return descriptor


def release_lock(descriptor):
    if descriptor is None:
        return
    try:
        fcntl.flock(descriptor, fcntl.LOCK_UN)
    except OSError:
        pass
    os.close(descriptor)


def prepare(dir_):
    require_root()
    dir_real = os.path.realpath(dir_)
    if os.path.islink(dir_) or not os.path.isdir(dir_):
        raise Refusal("remote dir unsafe")
    updates = os.path.join(dir_, ".updates")
    expected_updates = os.path.join(dir_real, ".updates")
    if os.path.lexists(updates):
        if os.path.islink(updates) or os.path.realpath(updates) != expected_updates or not os.path.isdir(updates):
            raise Refusal("staging directory unsafe")
    os.makedirs(updates, mode=0o711, exist_ok=True)
    # The service user must traverse a known staging subdirectory for the
    # existing ExecStartPre isolation drop-in; listing stays disabled.
    os.chmod(updates, 0o711)
    return {"ok": True, "updates": updates}


def make_backup(dir_, backup_dir, service):
    dir_real = os.path.realpath(dir_)
    if os.path.islink(dir_):
        raise Refusal("install dir is a symlink")
    backup_parent = os.path.dirname(backup_dir)
    if os.path.realpath(backup_parent) != os.path.realpath(os.path.join(dir_, ".backups")):
        raise Refusal("backup path outside .backups")
    if os.path.lexists(backup_parent) and os.path.islink(backup_parent):
        raise Refusal("backup directory is a symlink")
    if os.path.lexists(backup_dir):
        raise Refusal("backup path already exists")
    os.makedirs(backup_parent, mode=0o700, exist_ok=True)
    os.chmod(backup_parent, 0o700)
    os.makedirs(backup_dir, mode=0o700, exist_ok=False)
    os.chmod(backup_dir, 0o700)
    archive = os.path.join(backup_dir, "files.tar.gz")

    def checked(path):
        if os.path.islink(path):
            raise Refusal("state path is a symlink")
        try:
            inside = os.path.commonpath([dir_real, os.path.realpath(path)]) == dir_real
        except ValueError:
            inside = False
        if not inside:
            raise Refusal("state path escapes install dir")

    selected = [name for name in BACKUP_ITEMS if os.path.exists(os.path.join(dir_, name))]
    if "rhinzero" not in selected:
        raise Refusal("old binary missing")
    if show(service, "LoadState").strip() != "loaded":
        raise Refusal("unit not loaded")
    unit = unit_path(service).strip()
    if not unit or not os.path.isfile(unit):
        raise Refusal("unit path missing")

    expected = []

    def add_tree(bundle, source, arcname, guarded=True):
        if guarded:
            checked(source)
        elif os.path.islink(source):
            raise Refusal("symlink in systemd state")
        if os.path.isfile(source):
            bundle.add(source, arcname=arcname, recursive=False)
            expected.append((arcname, source))
            return
        if not os.path.isdir(source):
            raise Refusal("unsupported state path")
        bundle.add(source, arcname=arcname, recursive=False)
        for base, dirs, files in os.walk(source):
            if guarded:
                checked(base)
            for name in dirs:
                full = os.path.join(base, name)
                if guarded:
                    checked(full)
                elif os.path.islink(full):
                    raise Refusal("symlink in systemd state")
                bundle.add(full, arcname=arcname + "/" + os.path.relpath(full, source), recursive=False)
            for name in files:
                full = os.path.join(base, name)
                if guarded:
                    checked(full)
                elif os.path.islink(full):
                    raise Refusal("symlink in systemd state")
                rel = arcname + "/" + os.path.relpath(full, source)
                bundle.add(full, arcname=rel, recursive=False)
                expected.append((rel, full))

    with tarfile.open(archive, "w:gz") as bundle:
        for name in selected:
            add_tree(bundle, os.path.join(dir_, name), name)
        bundle.add(unit, arcname="systemd/unit.service", recursive=False)
        expected.append(("systemd/unit.service", unit))
        for index, path in enumerate(dropin_paths(service), 1):
            if not os.path.exists(path):
                raise Refusal("drop-in path missing")
            add_tree(bundle, path, "systemd/dropin-%d" % index, guarded=False)

    with tarfile.open(archive, "r:gz") as bundle:
        members = {member.name: member for member in bundle.getmembers()}
        for name in selected:
            if name not in members:
                raise Refusal("archive missing state")
        for arcname, source in expected:
            member = members.get(arcname)
            if member is None or not member.isreg():
                raise Refusal("archive member missing")
            if member.size != os.path.getsize(source):
                raise Refusal("archive member size mismatch")
            digest = hashlib.sha256()
            stream = bundle.extractfile(member)
            if stream is None:
                raise Refusal("archive member unreadable")
            for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                digest.update(chunk)
            if digest.hexdigest() != sha256_file(source):
                raise Refusal("archive member digest mismatch")

    digest = sha256_file(archive)
    os.chmod(archive, 0o600)
    with open(os.path.join(backup_dir, "files.tar.gz.sha256"), "w", encoding="ascii") as handle:
        handle.write(digest + "\n")
    os.chmod(os.path.join(backup_dir, "files.tar.gz.sha256"), 0o600)
    return {"path": backup_dir, "sha256": digest, "entries": len(members)}


def install_binary(dir_, staged, expected):
    target = os.path.join(dir_, "rhinzero")
    info = os.stat(target)
    fd, temp_path = tempfile.mkstemp(dir=dir_, prefix=".rhinzero-")
    try:
        with os.fdopen(fd, "wb") as out, open(staged, "rb") as source:
            shutil.copyfileobj(source, out)
        os.chmod(temp_path, stat.S_IMODE(info.st_mode))
        if os.name == "posix":
            os.chown(temp_path, info.st_uid, info.st_gid)
        if sha256_file(temp_path) != expected:
            raise Refusal("staged hash mismatch before rename")
        os.replace(temp_path, target)
    except Exception:
        try:
            os.unlink(temp_path)
        except OSError:
            pass
        raise
    if sha256_file(target) != expected:
        raise Refusal("installed hash mismatch")
    return target


def apply_cutoff(env_path, cutoff_ms=None):
    with open(env_path, "rb") as handle:
        data = handle.read()
    if cutoff_ms is None:
        cutoff_ms = time.time_ns() // 1_000_000
    cutoff = str(cutoff_ms).encode("ascii")
    newline = b"\r\n" if b"\r\n" in data else b"\n"
    hits = 0
    output = []
    for line in data.splitlines(keepends=True):
        if re.match(rb"^[ \t]*(?:export[ \t]+)?WA_PROCESS_AFTER_MS[ \t]*=", line):
            hits += 1
            ending = line[len(line.rstrip(b"\r\n")):]
            output.append(b"WA_PROCESS_AFTER_MS=" + cutoff + ending)
        else:
            output.append(line)
    if hits > 1:
        raise Refusal("duplicate WA_PROCESS_AFTER_MS")
    if hits == 0:
        if data and not data.endswith(b"\n"):
            output.append(newline)
        output.append(b"WA_PROCESS_AFTER_MS=" + cutoff + newline)

    info = os.stat(env_path)
    fd, temp_path = tempfile.mkstemp(dir=os.path.dirname(env_path), prefix=".env-")
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(b"".join(output))
        os.chmod(temp_path, 0o600)
        if os.name == "posix":
            os.chown(temp_path, info.st_uid, info.st_gid)
        os.replace(temp_path, env_path)
    except Exception:
        try:
            os.unlink(temp_path)
        except OSError:
            pass
        raise
    return int(cutoff_ms)


def has_cutoff(env_path):
    with open(env_path, "rb") as handle:
        data = handle.read()
    return any(re.match(rb"^[ \t]*(?:export[ \t]+)?WA_PROCESS_AFTER_MS[ \t]*=", line)
               for line in data.splitlines())


def update_cutoffs(dir_, service):
    cutoff_ms = time.time_ns() // 1_000_000
    paths = env_files(dir_, service)
    apply_cutoff(os.path.join(dir_, ".env"), cutoff_ms)
    updated = [".env"]
    for path in paths:
        if os.path.realpath(path) == os.path.realpath(os.path.join(dir_, ".env")):
            continue
        if has_cutoff(path):
            apply_cutoff(path, cutoff_ms)
            updated.append(os.path.basename(path))
    return cutoff_ms, updated


def process_cutoff(pid):
    with open("/proc/%d/environ" % pid, "rb") as handle:
        data = handle.read(1024 * 1024 + 1)
    if len(data) > 1024 * 1024:
        raise Refusal("process environment too large")
    values = [entry.split(b"=", 1)[1] for entry in data.split(b"\0")
              if entry.startswith(b"WA_PROCESS_AFTER_MS=")]
    if len(values) != 1:
        raise Refusal("effective cutoff unavailable")
    try:
        return int(values[0])
    except ValueError as exc:
        raise Refusal("effective cutoff invalid") from exc


MAX_READY_BYTES = 65536


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _validate_ready_url(url):
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme != "http" or parsed.username or parsed.password or \
            parsed.query or parsed.fragment:
        raise Refusal("readiness URL rejected")
    if parsed.hostname not in ("127.0.0.1", "localhost", "::1"):
        raise Refusal("readiness URL host rejected")


def decode_readiness(body, commit, version):
    try:
        data = json.loads(body.decode("utf-8"))
    except Exception:
        return {"ok": False, "hard": False, "error": "readiness body invalid"}
    if data.get("ready") is not True:
        return {"ok": False, "hard": False, "error": "not ready"}
    if str(data.get("commit")) != commit or str(data.get("version")) != version:
        return {"ok": False, "hard": True, "error": "identity mismatch"}
    wa = None
    for check in data.get("checks") or []:
        name = str(check.get("name", "")).lower()
        if "whatsapp" in name or name == "wa" or name.startswith("wa_"):
            details = check.get("details") or {}
            state = str(details.get("state", "")).lower()
            if state:
                wa = state == "connected"
            else:
                wa = bool(check.get("ok")) or str(check.get("status", "")).lower() == "pass"
            break
    return {"ok": True, "hard": True, "wa": wa}


def readiness(url, commit, version):
    _validate_ready_url(url)
    opener = urllib.request.build_opener(_NoRedirect())
    request = urllib.request.Request(url, headers={"Accept": "application/json"})
    with opener.open(request, timeout=10) as response:
        body = response.read(MAX_READY_BYTES + 1)
    if len(body) > MAX_READY_BYTES:
        return {"ok": False, "hard": False, "error": "readiness body too large"}
    return decode_readiness(body, commit, version)


def wait_ready(url, commit, version, timeout=60):
    deadline = time.monotonic() + timeout
    last = {"ok": False, "hard": False, "error": "not ready"}
    while time.monotonic() < deadline:
        try:
            last = readiness(url, commit, version)
        except Exception:
            last = {"ok": False, "hard": False, "error": "readiness request failed"}
        if last.get("ok") or last.get("hard"):
            return last
        sleep(2)
    return last


def quick_check(auth_dir):
    app = os.path.join(auth_dir, "app-data.sqlite")
    if not os.path.isfile(app):
        raise Refusal("app database missing")
    databases = [app] + (
        sorted(
            os.path.join(auth_dir, name) for name in os.listdir(auth_dir)
            if name.startswith("whatsmeow-") and name.endswith(".sqlite")
        ) if os.path.isdir(auth_dir) else []
    )
    if len(databases) < 2:
        raise Refusal("whatsmeow database missing")
    checked = []
    for path in databases:
        uri = pathlib.Path(path).as_uri() + "?mode=ro"
        connection = sqlite3.connect(uri, uri=True, timeout=5)
        try:
            connection.execute("PRAGMA busy_timeout=5000")
            deadline = time.monotonic() + 20
            connection.set_progress_handler(
                lambda: 1 if time.monotonic() > deadline else 0, 1000)
            row = connection.execute("PRAGMA quick_check").fetchone()
        finally:
            connection.close()
        if not row or row[0] != "ok":
            raise Refusal("quick_check failed")
        checked.append(os.path.basename(path))
    return {"ok": True, "checked": checked}


def stop_service(service):
    proc = systemctl("stop", service)
    if proc.returncode != 0:
        raise Refusal("systemctl stop failed")


def start_service(service):
    proc = systemctl("start", service)
    if proc.returncode != 0:
        raise Refusal("systemctl start failed")


def verify_running(dir_, service, expected, commit, version, ready_url, cutoff_ms=None):
    if service_state(service) != "active":
        raise Refusal("service not active after start")
    pid = main_pid(service)
    if pid <= 0 or not pid_alive(pid):
        raise Refusal("MainPID not live after start")
    if sha256_file(os.path.join(dir_, "rhinzero")) != expected:
        raise Refusal("installed hash mismatch after start")
    # systemd assigns MainPID at fork; /proc/<pid>/exe can still point at
    # systemd for a few ms before exec. Retry instead of false-failing.
    deadline = time.monotonic() + 15
    while True:
        try:
            running = process_exe_hash(pid)
        except Refusal:
            running = None
        if running == expected:
            break
        if time.monotonic() >= deadline:
            raise Refusal("process exe hash mismatch")
        sleep(0.2)
    before = show(service, "NRestarts").strip()
    sleep(5)
    after = show(service, "NRestarts").strip()
    pid_after = main_pid(service)
    if not before.isdigit() or not after.isdigit():
        raise Refusal("NRestarts unavailable")
    if pid_after != pid:
        raise Refusal("MainPID changed during settle")
    if service_state(service) != "active":
        raise Refusal("service not active after settle")
    if before != after:
        raise Refusal("NRestarts changed")
    result = wait_ready(ready_url, commit, version)
    if not result["ok"]:
        raise Refusal("readiness failed")
    if result.get("wa") is False:
        raise Refusal("WA readiness check failed")
    try:
        quick_check(os.path.join(dir_, ".auth"))
    except Refusal:
        raise
    except (sqlite3.Error, OSError) as exc:
        raise Refusal("sqlite quick_check failed") from exc
    if cutoff_ms is not None and process_cutoff(pid) != cutoff_ms:
        raise Refusal("effective cutoff mismatch")
    if service_state(service) != "active" or main_pid(service) != pid or \
            show(service, "NRestarts").strip() != before:
        raise Refusal("service changed during verification")
    unverified = [] if result.get("wa") is not None else ["WA check not present in /readyz"]
    return unverified


def apply_update(options):
    dir_ = options["dir"]
    service = options["service"]
    node = options["node_service"]
    staged = options["staged"]
    expected = options["expected_sha"]
    backup_dir = options["backup_dir"]
    commit = options["commit"]
    version = options["version"]
    ready_url = options["ready_url"]

    state = {"stopped": False, "stop_attempted": False, "started": False,
             "start_attempted": False, "verified": False, "backup": None}
    stage = "preflight"
    lock = None
    try:
        require_root()
        if not os.path.isdir(dir_):
            raise Refusal("remote dir missing")
        if os.path.islink(dir_):
            raise Refusal("install dir is a symlink")
        lock = acquire_lock(dir_)
        if os.path.dirname(backup_dir) != os.path.join(dir_, ".backups"):
            raise Refusal("backup path outside .backups")
        if os.path.exists(backup_dir):
            raise Refusal("backup path already exists")
        unit_errors = validate_unit(dir_, service)
        if unit_errors:
            raise Refusal(unit_errors[0])
        state_errors = preflight_state(dir_, service, staged, backup_dir)
        if state_errors:
            raise Refusal(state_errors[0])
        if sha256_file(staged) != expected:
            raise Refusal("staged hash mismatch before stop")
        if not os.path.isfile(os.path.join(dir_, ".env")):
            raise Refusal(".env missing")
        auth = os.path.join(dir_, ".auth")
        if not os.path.isfile(os.path.join(auth, "app-data.sqlite")):
            raise Refusal(".auth/app-data.sqlite missing")
        if not os.path.isdir(auth) or not any(
                name.startswith("whatsmeow-") and name.endswith(".sqlite")
                for name in os.listdir(auth)):
            raise Refusal(".auth/whatsmeow-*.sqlite missing")
        if service_state(service) != "active":
            raise Refusal("service must be active before apply")
        pid = main_pid(service)
        if pid <= 0 or not pid_alive(pid):
            raise Refusal("MainPID not live before stop")
        node_now = node_state(node)
        if not node_inactive(node_now):
            raise Refusal("node service active (%s)" % node_now)

        stage = "stop"
        state["stop_attempted"] = True
        stop_service(service)
        state["stopped"] = True
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            if service_state(service) == "inactive" and main_pid(service) == 0:
                break
            sleep(1)
        else:
            raise Refusal("service did not reach inactive/MainPID 0")

        stage = "node"
        node_now = node_state(node)
        if not node_inactive(node_now):
            raise Refusal("node service active after stop (%s)" % node_now)

        stage = "backup"
        state["backup"] = backup_dir
        try:
            backup = make_backup(dir_, backup_dir, service)
        except Refusal:
            raise
        except (tarfile.TarError, OSError) as exc:
            raise Refusal("backup failed") from exc

        stage = "swap"
        if sha256_file(staged) != expected:
            raise Refusal("staged hash changed before swap")
        try:
            install_binary(dir_, staged, expected)
        except Refusal:
            raise
        except OSError as exc:
            raise Refusal("binary install failed") from exc

        stage = "cutoff"
        try:
            cutoff, updated_env = update_cutoffs(dir_, service)
        except Refusal:
            raise
        except OSError as exc:
            raise Refusal("env update failed") from exc

        stage = "start"
        state["start_attempted"] = True
        start_service(service)
        state["started"] = True

        stage = "verify"
        unverified = verify_running(dir_, service, expected, commit, version, ready_url, cutoff)
        state["verified"] = True
        result = {
            "ok": True,
            "stage": "done",
            "backup": backup["path"],
            "backup_sha256": backup["sha256"],
            "backup_entries": backup["entries"],
            "installed_sha256": expected,
            "commit": commit,
            "version": version,
            "cutoff_ms": cutoff,
            "cutoff_effective_verified": True,
            "cutoff_files": updated_env,
            "stopped": True,
            "stop_attempted": True,
            "started": True,
            "start_attempted": True,
            "verified": True,
            "unverified": unverified,
        }
        release_lock(lock)
        return result
    except Exception as exc:
        release_lock(lock)
        return {
            "ok": False,
            "stage": stage,
            "error": safe(exc),
            "backup": state["backup"],
            "stopped": state["stopped"],
            "stop_attempted": state["stop_attempted"],
            "started": state["started"],
            "start_attempted": state["start_attempted"],
            "verified": state["verified"],
        }


def parse_options(argv):
    options = {}
    index = 0
    while index < len(argv):
        key = argv[index]
        if not key.startswith("--") or index + 1 >= len(argv):
            raise Refusal("bad argument")
        options[key[2:].replace("-", "_")] = argv[index + 1]
        index += 2
    return options


def main(argv):
    if len(argv) < 2:
        print(json.dumps({"ok": False, "stage": "usage", "error": "missing mode"}))
        return 1
    mode = argv[1]
    try:
        options = parse_options(argv[2:])
        if mode == "prepare":
            result = prepare(options["dir"])
        elif mode == "hash":
            result = {"ok": True, "sha256": sha256_file(options["path"])}
        elif mode == "apply":
            result = apply_update(options)
        else:
            raise Refusal("unknown mode")
    except Exception as exc:
        result = {"ok": False, "stage": mode, "error": safe(exc)}
    print(json.dumps(result, sort_keys=True))
    return 0 if result.get("ok") else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
