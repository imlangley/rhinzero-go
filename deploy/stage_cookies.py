#!/usr/bin/env python3
"""Stage Node v1 cookie jars into the new Go stage directory (staging only).

The Go downloaders run with WorkingDirectory=/opt/rhinzero-go. A relative
YTDLP_COOKIES/GALLERY_DL_COOKIES path therefore resolves inside the Go install,
which keeps yt-dlp/gallery-dl from ever rewriting the authoritative Node v1
jars. This script copies the exact bytes into <stage>/.cookies and rewrites the
staged .env to those Go-owned relative paths.

Hard boundaries:

- Reads Node v1 cookie files read-only; never writes or deletes a source file.
- Writes only inside the explicit, new `--stage` directory (which must already
  hold the adapted `.env` and must not contain `.cookies`).
- Provider jars are an exact filename whitelist. No glob, mirror or prune of
  unknown names.
- Every source is re-validated after `O_NOFOLLOW` open (regular file, same
  identity as the pre-stat, size <= cap) and the read is bounded, so a TOCTOU
  swap or a growing file cannot stream unbounded bytes or a FIFO.
- `--dry-run` validates the same preconditions but creates nothing.
- The report prints names/counts/key names only -- never a cookie line, secret,
  hash, or actual source path. Errors are sanitized too.

Standard library only. Usage:

    python3 deploy/stage_cookies.py --v1-root /opt/rhinzero \\
        --stage /opt/rhinzero-go-stage-<ts> --dry-run
    python3 deploy/stage_cookies.py --v1-root /opt/rhinzero \\
        --stage /opt/rhinzero-go-stage-<ts>
"""

import argparse
import json
import os
import stat
import sys

import adapt_v1

# Exact source-code contract from the Node v1 cookie directory. New names are
# not picked up by wildcard on purpose.
PROVIDER_COOKIES = (
    "tiktok-cookies.txt",
    "instagram-cookies.txt",
    "reddit-cookies.txt",
    "x-cookies.txt",
    "pinterest-cookies.txt",
    "vimeo-cookies.txt",
    "facebook-cookies.txt",
    "cookies-active.txt",
    "cookies.txt",
)

# key -> Go-owned relative path written into the staged .env
OVERRIDE_TARGETS = {
    "YTDLP_COOKIES": ".cookies/overrides/ytdlp.txt",
    "GALLERY_DL_COOKIES": ".cookies/overrides/gallery-dl.txt",
}

MAX_FILE_BYTES = 2 * 1024 * 1024
MAX_ENV_BYTES = 1024 * 1024  # a staged .env is small; never reuse the jar cap
MAX_TOTAL_BYTES = 22 * 1024 * 1024
CHUNK = 64 * 1024


class StageError(Exception):
    """A value-free failure: the message names keys/contract names only."""


def _os_error(exc):
    # strerror never includes the offending path; OSError.filename is ignored.
    errno = getattr(exc, "errno", None)
    if errno is not None:
        try:
            return "os error: %s" % os.strerror(errno)
        except (ValueError, OverflowError):
            return "os error: errno %d" % errno
    return "os error"


def _binary(flags):
    # Windows os.open needs O_BINARY or CRLF translation corrupts exact bytes.
    return flags | getattr(os, "O_BINARY", 0)


def _read_chunk(fd, size):
    # Seam so tests can inject a growing source without touching the real fd.
    return os.read(fd, size)


def _require_private_dir(path, label):
    # A staged .env is secret; refuse a group/world-readable stage on POSIX.
    if os.name == "nt":
        return
    try:
        st = os.stat(path)
    except OSError as exc:
        raise StageError("%s: cannot stat (%s)" % (label, _os_error(exc)))
    if not stat.S_ISDIR(st.st_mode):
        raise StageError("%s: not a directory" % label)
    if stat.S_IMODE(st.st_mode) & 0o077:
        raise StageError("%s: permissions not private" % label)


def _read_env_text(path):
    flags = _binary(os.O_RDONLY) | getattr(os, "O_NONBLOCK", 0)
    if hasattr(os, "O_NOFOLLOW"):
        flags |= os.O_NOFOLLOW
    try:
        fd = os.open(path, flags)
    except OSError as exc:
        raise StageError("stage .env: cannot read (%s)" % _os_error(exc))
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise StageError("stage .env: not a regular file")
        if st.st_size > MAX_ENV_BYTES:
            raise StageError("stage .env: exceeds size limit")
        data = bytearray()
        while len(data) <= MAX_ENV_BYTES:
            chunk = os.read(fd, min(CHUNK, MAX_ENV_BYTES + 1 - len(data)))
            if not chunk:
                break
            data += chunk
    finally:
        os.close(fd)
    if len(data) > MAX_ENV_BYTES:
        raise StageError("stage .env: exceeds size limit")
    try:
        return bytes(data).decode("utf-8")
    except UnicodeDecodeError:
        raise StageError("stage .env: not valid UTF-8")


def _check_stage(v1_root, stage):
    try:
        root_st = os.lstat(v1_root)
    except OSError as exc:
        raise StageError("v1 root: cannot stat (%s)" % _os_error(exc))
    if stat.S_ISLNK(root_st.st_mode):
        raise StageError("v1 root: symlink not allowed")
    if not stat.S_ISDIR(root_st.st_mode):
        raise StageError("v1 root: missing")
    if os.path.islink(stage):
        raise StageError("stage: symlink not allowed")
    if not os.path.isdir(stage):
        raise StageError("stage: missing")
    if adapt_v1._inside(stage, v1_root):
        raise StageError("stage must be outside the v1 root")

    try:
        st = os.lstat(os.path.join(stage, ".env"))
    except FileNotFoundError:
        raise StageError("stage .env: missing")
    except OSError as exc:
        raise StageError("stage .env: cannot stat (%s)" % _os_error(exc))
    if stat.S_ISLNK(st.st_mode):
        raise StageError("stage .env: symlink not allowed")
    if not stat.S_ISREG(st.st_mode):
        raise StageError("stage .env: not a regular file")


def _check_no_symlink_ancestors(path, v1_root, label):
    # Reject a symlinked directory between the Node root and the source, so a
    # jar cannot be reached through a link out of the v1 tree. Absolute sources
    # outside the root are operator-configured and only leaf-checked.
    if not adapt_v1._inside(path, v1_root):
        return
    rel = os.path.relpath(os.path.abspath(path), os.path.abspath(v1_root))
    parts = [] if rel == os.curdir else rel.split(os.sep)
    cur = os.path.abspath(v1_root)
    for part in parts[:-1]:
        cur = os.path.join(cur, part)
        try:
            st = os.lstat(cur)
        except OSError as exc:
            raise StageError("%s: cannot stat (%s)" % (label, _os_error(exc)))
        if stat.S_ISLNK(st.st_mode):
            raise StageError("%s: symlinked directory not allowed" % label)


def _resolve_override(value, v1_root, key):
    if adapt_v1._is_absolute_path(value):
        candidate = value
    else:
        candidate = os.path.join(v1_root, value)
        if not adapt_v1._inside(candidate, v1_root):
            raise StageError("env %s: override path escapes v1 root" % key)
    _check_no_symlink_ancestors(candidate, v1_root, "env %s" % key)
    return candidate


def _stat_source(path, label, allow_missing=False):
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        if allow_missing:
            return None
        raise StageError("%s: missing" % label)
    except OSError as exc:
        raise StageError("%s: cannot stat (%s)" % (label, _os_error(exc)))
    if stat.S_ISLNK(st.st_mode):
        raise StageError("%s: symlink not allowed" % label)
    if not stat.S_ISREG(st.st_mode):
        raise StageError("%s: not a regular file" % label)
    if st.st_size > MAX_FILE_BYTES:
        raise StageError("%s: exceeds per-file limit" % label)
    return st


def _check_source_cookie_dir(path, v1_root):
    if not os.path.lexists(path):
        return False
    try:
        st = os.lstat(path)
    except OSError as exc:
        raise StageError(".cookies source: cannot stat (%s)" % _os_error(exc))
    if stat.S_ISLNK(st.st_mode):
        raise StageError(".cookies source: symlink not allowed")
    if not stat.S_ISDIR(st.st_mode):
        raise StageError(".cookies source: not a directory")
    _check_no_symlink_ancestors(path, v1_root, ".cookies source")
    return True


def _ensure_private_dir(path, label):
    try:
        os.mkdir(path, 0o700)
    except FileExistsError:
        raise StageError("%s: already exists; refusing to overwrite" % label)
    except OSError as exc:
        raise StageError("%s: cannot create (%s)" % (label, _os_error(exc)))
    if os.name != "nt":
        try:
            os.chmod(path, 0o700)
        except OSError as exc:
            raise StageError("%s: cannot set mode (%s)" % (label, _os_error(exc)))


def _copy_exact(src, dst, pre_stat, limit):
    # O_NOFOLLOW where available, plus a re-check on the opened fd so a swap
    # between stat and open is caught and never followed; O_NONBLOCK keeps a
    # FIFO swap from blocking the open.
    flags = _binary(os.O_RDONLY) | getattr(os, "O_NONBLOCK", 0)
    if hasattr(os, "O_NOFOLLOW"):
        flags |= os.O_NOFOLLOW
    sfd = os.open(src, flags)
    try:
        st = os.fstat(sfd)
        if not stat.S_ISREG(st.st_mode):
            raise StageError("not a regular file")
        if pre_stat is not None and (
            st.st_dev, st.st_ino
        ) != (pre_stat.st_dev, pre_stat.st_ino):
            raise StageError("changed since check")
        if st.st_size > limit:
            raise StageError("exceeds per-file limit")
        dfd = os.open(dst, _binary(os.O_WRONLY | os.O_CREAT | os.O_EXCL), 0o600)
        try:
            if os.name != "nt":
                os.fchmod(dfd, 0o600)
            read_total = 0
            while True:
                chunk = _read_chunk(sfd, min(CHUNK, limit + 1 - read_total))
                if not chunk:
                    break
                read_total += len(chunk)
                if read_total > limit:
                    # Growing source: fail after at most limit+1 bytes. The
                    # partial artifact stays on disk (fail-closed, never ok).
                    raise StageError("exceeds per-file limit")
                view = memoryview(chunk)
                while view:
                    written = os.write(dfd, view)
                    view = view[written:]
            os.fsync(dfd)
        finally:
            os.close(dfd)
    finally:
        os.close(sfd)


def _write_atomic_private(path, text):
    tmp = path + ".tmp"
    fd = os.open(tmp, _binary(os.O_WRONLY | os.O_CREAT | os.O_EXCL), 0o600)
    try:
        if os.name != "nt":
            os.fchmod(fd, 0o600)
        view = memoryview(text.encode("utf-8"))
        while view:
            written = os.write(fd, view)
            view = view[written:]
        os.fsync(fd)
    finally:
        os.close(fd)
    os.replace(tmp, path)


def _copy_artifact(src, dst, label, pre_stat, limit):
    try:
        _copy_exact(src, dst, pre_stat, limit)
    except StageError as exc:
        raise StageError("copy %s: %s" % (label, exc))
    except OSError as exc:
        raise StageError("copy %s: %s" % (label, _os_error(exc)))


def run(args):
    v1_root = os.path.abspath(args.v1_root)
    stage = os.path.abspath(args.stage)
    _check_stage(v1_root, stage)
    _require_private_dir(stage, "stage")

    env_path = os.path.join(stage, ".env")
    original_text = _read_env_text(env_path)
    env = adapt_v1.parse_dotenv(original_text)

    sources = []  # (label, source path, relative destination, pre-stat)
    override_keys = []
    total = 0

    for key in OVERRIDE_TARGETS:
        value = env.get(key, "")
        if not value:
            continue
        src = _resolve_override(value, v1_root, key)
        st = _stat_source(src, key)
        total += st.st_size
        override_keys.append(key)
        sources.append((key, src, OVERRIDE_TARGETS[key], st))

    provider_names = []
    source_dir = os.path.join(v1_root, ".cookies")
    if _check_source_cookie_dir(source_dir, v1_root):
        for name in PROVIDER_COOKIES:
            st = _stat_source(
                os.path.join(source_dir, name), name, allow_missing=True
            )
            if st is None:
                continue
            total += st.st_size
            provider_names.append(name)
            sources.append((name, os.path.join(source_dir, name),
                            ".cookies/" + name, st))

    if total > MAX_TOTAL_BYTES:
        raise StageError("total cookie bytes exceed limit")

    cookies_dir = os.path.join(stage, ".cookies")
    if os.path.lexists(cookies_dir):
        raise StageError("stage .cookies already exists; refusing to overwrite")
    if override_keys:
        for artifact in (".env.bak", ".env.tmp"):
            if os.path.lexists(os.path.join(stage, artifact)):
                raise StageError("stage %s already exists; refusing to overwrite"
                                 % artifact)

    report = {
        "ok": True,
        "dry_run": bool(args.dry_run),
        "stage_present": True,
        "v1_root_present": True,
        "provider_files": provider_names,
        "provider_count": len(provider_names),
        "override_keys": override_keys,
        "override_count": len(override_keys),
        "file_count": len(sources),
        "total_bytes": total,
        "staged": False,
        "files_written": [],
        "env_rewritten": False,
        "env_key_count": len(env),
    }

    if args.dry_run or not sources:
        return report

    if provider_names or override_keys:
        _ensure_private_dir(cookies_dir, "stage .cookies")
    if override_keys:
        _ensure_private_dir(os.path.join(cookies_dir, "overrides"),
                            "stage .cookies/overrides")

    for label, src, rel, pre in sources:
        dst = os.path.join(stage, *rel.split("/"))
        _copy_artifact(src, dst, label, pre, MAX_FILE_BYTES)
        report["files_written"].append(rel)

    if override_keys:
        for key in override_keys:
            env[key] = OVERRIDE_TARGETS[key]
        try:
            _copy_exact(env_path, os.path.join(stage, ".env.bak"), None,
                        MAX_ENV_BYTES)
        except StageError as exc:
            raise StageError("env backup: %s" % exc)
        except OSError as exc:
            raise StageError("env backup: %s" % _os_error(exc))
        try:
            _write_atomic_private(env_path, adapt_v1.render_env(list(env.items())))
        except OSError as exc:
            raise StageError("env rewrite: %s" % _os_error(exc))
        report["env_rewritten"] = True

    report["staged"] = True
    return report


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Copy Node v1 cookie jars into a new Go stage directory and "
                    "point the staged env at Go-owned relative paths "
                    "(opaque; report is names/counts only)."
    )
    parser.add_argument("--v1-root", required=True,
                        help="Node v1 root (holds .cookies and .env)")
    parser.add_argument("--stage", required=True,
                        help="new adapted Go stage directory (holds .env)")
    parser.add_argument("--dry-run", action="store_true",
                        help="validate only; never write")
    args = parser.parse_args(argv)

    try:
        report = run(args)
    except StageError as exc:
        sys.stdout.write(json.dumps({"ok": False, "error": str(exc)}) + "\n")
        return 2
    except OSError as exc:
        sys.stdout.write(json.dumps(
            {"ok": False, "error": _os_error(exc)}) + "\n")
        return 2
    sys.stdout.write(json.dumps(report, indent=2, sort_keys=True) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
