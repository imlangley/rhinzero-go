#!/usr/bin/env python3
"""Tests for deploy/stage_cookies.py. Fabricated Netscape-cookie bytes only; no
live operator data, no network, no shell. Run:

    python -m unittest discover -s deploy -p test_stage_cookies.py
"""

import contextlib
import io
import json
import os
import stat
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import adapt_v1  # noqa: E402
import stage_cookies  # noqa: E402


COOKIE_BYTES = (
    b"# Netscape HTTP Cookie File\n"
    b".example.invalid\tTRUE\t/\tFALSE\t0\tname\tvalue\n"
)

BASE_ENV = "\n".join([
    "# staged operator env (fixture)",
    "RHIN_API_KEY=sk-test-ALPHA",
    "AI_MODEL=kr/test-model",
    "BOT_OWNER_NUMBERS=628000000001",
    "PORT=9090",
    "",
])


def _env_with(**overrides):
    lines = [l for l in BASE_ENV.split("\n")
             if not any(l.startswith(k + "=") for k in overrides)]
    for key, value in overrides.items():
        lines.append("%s=%s" % (key, value))
    return "\n".join(lines) + "\n"


def _write(path, data):
    with open(path, "wb") as fh:
        fh.write(data)


def _make(tmp, env_text=BASE_ENV):
    v1 = os.path.join(tmp, "v1")
    stage = os.path.join(tmp, "stage")
    os.makedirs(os.path.join(v1, ".cookies"), exist_ok=True)
    os.makedirs(stage, exist_ok=True)
    if os.name != "nt":
        os.chmod(stage, 0o700)  # stage must be private; mkdir honours umask
    with open(os.path.join(stage, ".env"), "w", encoding="utf-8") as fh:
        fh.write(env_text)
    return v1, stage


def _run(argv):
    buf = io.StringIO()
    with contextlib.redirect_stdout(buf):
        rc = stage_cookies.main(argv)
    text = buf.getvalue()
    return rc, (json.loads(text) if text.strip() else None)


def _read(path):
    with open(path, "rb") as fh:
        return fh.read()


class _Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def _go(self, v1, stage, dry_run=False):
        argv = ["--v1-root", v1, "--stage", stage]
        if dry_run:
            argv.append("--dry-run")
        return _run(argv)


class TestProviderCopy(_Base):
    def test_exact_copy_and_source_metadata_unchanged(self):
        v1, stage = _make(self.tmp.name)
        src = os.path.join(v1, ".cookies", "tiktok-cookies.txt")
        _write(src, COOKIE_BYTES)
        before = os.stat(src)
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 0)
        dst = os.path.join(stage, ".cookies", "tiktok-cookies.txt")
        self.assertEqual(_read(dst), COOKIE_BYTES)
        after = os.stat(src)
        self.assertEqual(_read(src), COOKIE_BYTES)
        self.assertEqual(after.st_size, before.st_size)
        self.assertEqual(after.st_mode, before.st_mode)
        self.assertEqual(after.st_mtime_ns, before.st_mtime_ns)
        self.assertTrue(report["staged"])

    def test_provider_whitelist_has_no_unrelated_files(self):
        v1, stage = _make(self.tmp.name)
        for name in stage_cookies.PROVIDER_COOKIES:
            _write(os.path.join(v1, ".cookies", name), COOKIE_BYTES)
        _write(os.path.join(v1, ".cookies", "unrelated-secret.txt"),
               b"DO-NOT-COPY")
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 0)
        staged = sorted(os.listdir(os.path.join(stage, ".cookies")))
        self.assertEqual(staged, sorted(stage_cookies.PROVIDER_COOKIES))
        self.assertEqual(sorted(report["provider_files"]),
                         sorted(stage_cookies.PROVIDER_COOKIES))
        self.assertNotIn("unrelated-secret.txt", json.dumps(report))

    def test_nonconfigured_provider_absent_is_ok(self):
        v1, stage = _make(self.tmp.name)
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 0)
        self.assertEqual(report["provider_count"], 0)
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))
        self.assertFalse(report["staged"])

    def test_dry_run_writes_nothing(self):
        v1, stage = _make(self.tmp.name)
        _write(os.path.join(v1, ".cookies", "cookies.txt"), COOKIE_BYTES)
        rc, report = self._go(v1, stage, dry_run=True)
        self.assertEqual(rc, 0)
        self.assertTrue(report["dry_run"])
        self.assertFalse(report["staged"])
        self.assertEqual(report["files_written"], [])
        self.assertEqual(os.listdir(stage), [".env"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))


class TestOverrides(_Base):
    def test_relative_and_absolute_rewritten_and_copied(self):
        abs_src = os.path.join(self.tmp.name, "abs-cookies.txt")
        _write(abs_src, COOKIE_BYTES + b"# abs\n")
        v1, stage = _make(self.tmp.name, _env_with(
            YTDLP_COOKIES=".cookies/custom.txt",
            GALLERY_DL_COOKIES=abs_src,
        ))
        _write(os.path.join(v1, ".cookies", "custom.txt"),
               COOKIE_BYTES + b"# rel\n")
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 0)

        env = adapt_v1.parse_dotenv(_read(os.path.join(stage, ".env"))
                                    .decode("utf-8"))
        self.assertEqual(env["YTDLP_COOKIES"],
                         ".cookies/overrides/ytdlp.txt")
        self.assertEqual(env["GALLERY_DL_COOKIES"],
                         ".cookies/overrides/gallery-dl.txt")
        self.assertEqual(
            _read(os.path.join(stage, ".cookies", "overrides", "ytdlp.txt")),
            COOKIE_BYTES + b"# rel\n")
        self.assertEqual(
            _read(os.path.join(stage, ".cookies", "overrides", "gallery-dl.txt")),
            COOKIE_BYTES + b"# abs\n")
        self.assertIn("YTDLP_COOKIES", report["override_keys"])
        self.assertIn("GALLERY_DL_COOKIES", report["override_keys"])
        blob = json.dumps(report)
        self.assertNotIn("custom.txt", blob)
        self.assertNotIn("abs-cookies.txt", blob)

    def test_absolute_missing_fails_before_copy(self):
        abs_missing = os.path.join(self.tmp.name, "absent-abs.txt")
        v1, stage = _make(self.tmp.name, _env_with(
            GALLERY_DL_COOKIES=abs_missing))
        _write(os.path.join(v1, ".cookies", "tiktok-cookies.txt"),
               COOKIE_BYTES)
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("GALLERY_DL_COOKIES", report["error"])
        self.assertNotIn("absent-abs.txt", json.dumps(report))
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_env_unrelated_keys_and_backup_intact(self):
        v1, stage = _make(self.tmp.name, _env_with(
            YTDLP_COOKIES=".cookies/custom.txt"))
        _write(os.path.join(v1, ".cookies", "custom.txt"), COOKIE_BYTES)
        rc, _ = self._go(v1, stage)
        self.assertEqual(rc, 0)

        original = adapt_v1.parse_dotenv(BASE_ENV)
        backup = adapt_v1.parse_dotenv(
            _read(os.path.join(stage, ".env.bak")).decode("utf-8"))
        staged = adapt_v1.parse_dotenv(
            _read(os.path.join(stage, ".env")).decode("utf-8"))
        for key, value in original.items():
            self.assertEqual(staged[key], value)
            self.assertEqual(backup[key], value)
        self.assertEqual(backup["YTDLP_COOKIES"], ".cookies/custom.txt")
        self.assertEqual(staged["YTDLP_COOKIES"],
                         ".cookies/overrides/ytdlp.txt")

    def test_env_secret_not_in_report_or_error(self):
        v1, stage = _make(self.tmp.name, _env_with(
            YTDLP_COOKIES=".cookies/missing.txt"))
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        blob = json.dumps(report)
        self.assertNotIn("ALPHA", blob)
        self.assertNotIn("628000000001", blob)
        self.assertNotIn("missing.txt", blob)

        v1b, stageb = _make(os.path.join(self.tmp.name, "second"))
        rc, report = self._go(v1b, stageb, dry_run=True)
        self.assertEqual(rc, 0)
        self.assertNotIn("ALPHA", json.dumps(report))


class TestRefusalsBeforeWrites(_Base):
    def test_missing_override_fails_before_any_copy(self):
        v1, stage = _make(self.tmp.name, _env_with(
            YTDLP_COOKIES=".cookies/missing.txt"))
        _write(os.path.join(v1, ".cookies", "tiktok-cookies.txt"),
               COOKIE_BYTES)
        before = _read(os.path.join(stage, ".env"))
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("YTDLP_COOKIES", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))
        self.assertEqual(_read(os.path.join(stage, ".env")), before)

    def test_oversize_file_fails(self):
        v1, stage = _make(self.tmp.name)
        _write(os.path.join(v1, ".cookies", "tiktok-cookies.txt"),
               b"x" * (stage_cookies.MAX_FILE_BYTES + 1))
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("tiktok-cookies.txt", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_directory_source_fails(self):
        v1, stage = _make(self.tmp.name)
        os.makedirs(os.path.join(v1, ".cookies", "tiktok-cookies.txt"))
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("not a regular file", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_symlink_source_fails(self):
        if not hasattr(os, "symlink"):
            self.skipTest("symlink not available")
        v1, stage = _make(self.tmp.name)
        real = os.path.join(v1, "real-cookies.txt")
        _write(real, COOKIE_BYTES)
        link = os.path.join(v1, ".cookies", "tiktok-cookies.txt")
        try:
            os.symlink(real, link)
        except (OSError, NotImplementedError):
            self.skipTest("symlink creation not permitted")
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("symlink not allowed", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_relative_traversal_fails(self):
        outside = os.path.join(self.tmp.name, "outside.txt")
        _write(outside, COOKIE_BYTES)
        v1, stage = _make(self.tmp.name, _env_with(
            YTDLP_COOKIES="../outside.txt"))
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("escapes v1 root", report["error"])
        self.assertNotIn("outside.txt", json.dumps(report))
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_existing_stage_cookies_refused(self):
        v1, stage = _make(self.tmp.name)
        _write(os.path.join(v1, ".cookies", "tiktok-cookies.txt"),
               COOKIE_BYTES)
        marker = os.path.join(stage, ".cookies")
        os.makedirs(marker)
        _write(os.path.join(marker, "keep.txt"), b"keep")
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn(".cookies already exists", report["error"])
        self.assertEqual(sorted(os.listdir(marker)), ["keep.txt"])

    def test_stage_inside_v1_refused(self):
        v1, _ = _make(self.tmp.name)
        stage = os.path.join(v1, "stage")
        os.makedirs(stage)
        with open(os.path.join(stage, ".env"), "w", encoding="utf-8") as fh:
            fh.write(BASE_ENV)
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("outside the v1 root", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_injected_copy_failure_sanitized_and_source_unchanged(self):
        v1, stage = _make(self.tmp.name)
        src = os.path.join(v1, ".cookies", "tiktok-cookies.txt")
        _write(src, COOKIE_BYTES)

        def boom(_src, _dst, _pre, _limit):
            raise OSError(13, "permission denied", "/secret/live/path")

        with mock.patch.object(stage_cookies, "_copy_exact", side_effect=boom):
            rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        blob = json.dumps(report)
        self.assertNotIn("/secret/live/path", blob)
        self.assertIn("permission denied", blob.lower())
        self.assertEqual(_read(src), COOKIE_BYTES)


class TestBoundAndIdentity(_Base):
    def test_growing_read_over_cap_fails_sanitized(self):
        v1, stage = _make(self.tmp.name)
        src = os.path.join(v1, ".cookies", "tiktok-cookies.txt")
        _write(src, COOKIE_BYTES)
        before = os.stat(src)
        seen = {"n": 0}

        def grow(_fd, _size):
            seen["n"] += 1
            return b"A" * (stage_cookies.MAX_FILE_BYTES + 1) if seen["n"] == 1 else b""

        with mock.patch.object(stage_cookies, "_read_chunk", side_effect=grow):
            rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("exceeds per-file limit", report["error"])
        self.assertNotIn(src, json.dumps(report))
        after = os.stat(src)
        self.assertEqual(_read(src), COOKIE_BYTES)
        self.assertEqual((after.st_size, after.st_ino, after.st_mtime_ns),
                         (before.st_size, before.st_ino, before.st_mtime_ns))

    def test_identity_change_between_stat_and_open_rejected(self):
        a = os.path.join(self.tmp.name, "a.txt")
        b = os.path.join(self.tmp.name, "b.txt")
        dst = os.path.join(self.tmp.name, "dst.txt")
        _write(a, COOKIE_BYTES)
        _write(b, COOKIE_BYTES)
        pre = os.stat(a)
        with self.assertRaises(stage_cookies.StageError) as cm:
            stage_cookies._copy_exact(b, dst, pre, stage_cookies.MAX_FILE_BYTES)
        self.assertIn("changed since check", str(cm.exception))

    def test_env_oversize_fails_before_write(self):
        v1, stage = _make(self.tmp.name, "A=" + "x" * stage_cookies.MAX_ENV_BYTES)
        _write(os.path.join(v1, ".cookies", "tiktok-cookies.txt"),
               COOKIE_BYTES)
        before = _read(os.path.join(stage, ".env"))
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("exceeds size limit", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))
        self.assertEqual(_read(os.path.join(stage, ".env")), before)


class TestPosixOnly(_Base):
    def test_fifo_source_rejected(self):
        if not hasattr(os, "mkfifo"):
            self.skipTest("mkfifo not available")
        v1, stage = _make(self.tmp.name)
        fifo = os.path.join(v1, ".cookies", "tiktok-cookies.txt")
        try:
            os.mkfifo(fifo)
        except (OSError, NotImplementedError):
            self.skipTest("mkfifo not permitted")
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("not a regular file", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_symlinked_ancestor_rejected(self):
        if not hasattr(os, "symlink"):
            self.skipTest("symlink not available")
        v1, stage = _make(self.tmp.name, _env_with(
            YTDLP_COOKIES="sub/cookies.txt"))
        real = os.path.join(v1, "real")
        os.makedirs(real)
        _write(os.path.join(real, "cookies.txt"), COOKIE_BYTES)
        try:
            os.symlink(real, os.path.join(v1, "sub"))
        except (OSError, NotImplementedError):
            self.skipTest("symlink creation not permitted")
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("symlinked directory not allowed", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))

    def test_public_stage_refused_before_writes(self):
        if os.name == "nt":
            self.skipTest("POSIX mode bits not enforced on Windows")
        v1, stage = _make(self.tmp.name)
        _write(os.path.join(v1, ".cookies", "tiktok-cookies.txt"),
               COOKIE_BYTES)
        os.chmod(stage, 0o755)
        rc, report = self._go(v1, stage)
        self.assertEqual(rc, 2)
        self.assertIn("permissions not private", report["error"])
        self.assertFalse(os.path.exists(os.path.join(stage, ".cookies")))


class TestPosixPrivates(_Base):
    def test_modes_are_private(self):
        if os.name == "nt":
            self.skipTest("POSIX mode bits not enforced on Windows")
        v1, stage = _make(self.tmp.name, _env_with(
            YTDLP_COOKIES=".cookies/custom.txt"))
        _write(os.path.join(v1, ".cookies", "custom.txt"), COOKIE_BYTES)
        _write(os.path.join(v1, ".cookies", "tiktok-cookies.txt"),
               COOKIE_BYTES)
        rc, _ = self._go(v1, stage)
        self.assertEqual(rc, 0)

        def mode(path):
            return stat.S_IMODE(os.stat(path).st_mode)

        self.assertEqual(mode(os.path.join(stage, ".cookies")), 0o700)
        self.assertEqual(
            mode(os.path.join(stage, ".cookies", "overrides")), 0o700)
        self.assertEqual(
            mode(os.path.join(stage, ".cookies", "tiktok-cookies.txt")), 0o600)
        self.assertEqual(
            mode(os.path.join(stage, ".cookies", "overrides", "ytdlp.txt")),
            0o600)
        self.assertEqual(mode(os.path.join(stage, ".env")), 0o600)
        self.assertEqual(mode(os.path.join(stage, ".env.bak")), 0o600)


if __name__ == "__main__":
    unittest.main()
