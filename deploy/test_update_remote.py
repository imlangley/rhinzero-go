"""Offline unit tests for deploy/update_remote.py.

Run: python3 -m unittest discover -s deploy -p "test_update_remote.py" -v

Uses real temporary files for archive/swap/hash/cutoff and injected
subprocess/systemd/readiness seams. No network, root, or live state.
"""

import hashlib
import json
import os
import sqlite3
import sys
import tarfile
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import update_remote as u  # noqa: E402


def digest(path):
    with open(path, "rb") as handle:
        return hashlib.sha256(handle.read()).hexdigest()


class Base(unittest.TestCase):
    def setUp(self):
        approved = os.path.join(os.environ.get("LOCALAPPDATA", ""), "Temp", "opencode")
        base = approved if os.path.isdir(approved) else None
        self.tmp = tempfile.TemporaryDirectory(dir=base)
        self.addCleanup(self.tmp.cleanup)
        self.root = self.tmp.name
        self.dir = os.path.join(self.root, "opt")
        self.auth = os.path.join(self.dir, ".auth")
        os.makedirs(self.auth)
        self.binary = os.path.join(self.dir, "rhinzero")
        with open(self.binary, "wb") as handle:
            handle.write(b"old-binary")
        with open(os.path.join(self.dir, ".env"), "wb") as handle:
            handle.write(b"A=1\r\nWA_PROCESS_AFTER_MS=1\r\nB=2\r\n")
        with open(os.path.join(self.dir, ".runtime-temp.env"), "wb") as handle:
            handle.write(b"RUNTIME=1\n")
        with open(os.path.join(self.dir, "config.json"), "w", encoding="utf-8") as handle:
            handle.write("{}")
        for name in ("app-data.sqlite", "whatsmeow-default.sqlite"):
            connection = sqlite3.connect(os.path.join(self.auth, name))
            connection.execute("CREATE TABLE t (x INTEGER)")
            connection.commit()
            connection.close()

        self.staged = os.path.join(self.dir, ".updates", "staged.bin")
        os.makedirs(os.path.dirname(self.staged))
        with open(self.staged, "wb") as handle:
            handle.write(b"new-binary")
        self.unit = os.path.join(self.root, "rhinzero-go.service")
        with open(self.unit, "w", encoding="utf-8") as handle:
            handle.write("[Service]\nExecStart=%s/rhinzero\n" % self.dir)
        self.expected = digest(self.staged)
        self.backup = os.path.join(self.dir, ".backups", "update-test")
        self.options = {
            "dir": self.dir,
            "service": "rhinzero-go",
            "node_service": "rhinzero-pm2",
            "staged": self.staged,
            "expected_sha": self.expected,
            "commit": "abcdef123456",
            "version": "abcdef123456",
            "ready_url": "http://127.0.0.1:8080/readyz",
            "backup_dir": self.backup,
        }
        self.stopped = False
        self.started = False
        self.calls = []

    def patch(self, name, value):
        if "." in name:
            holder, attribute = name.split(".", 1)
            patcher = mock.patch.object(getattr(u, holder), attribute, value)
        else:
            patcher = mock.patch.object(u, name, value)
        patcher.start()
        self.addCleanup(patcher.stop)

    def fake_show(self, unit, prop):
        quote = lambda value: '"' + value.replace('"', '\\"') + '"'
        values = {
            "WorkingDirectory": self.dir,
            "ExecStart": "{ path=%s ; argv[]=%s ; ignore_errors=no ; }" % (
                quote(self.dir + "/rhinzero"), quote(self.dir + "/rhinzero")),
            "NRestarts": "0",
            "FragmentPath": self.unit,
            "LoadState": "loaded",
            "DropInPaths": "",
            "EnvironmentFiles": "%s (ignore_errors=no) %s (ignore_errors=no)" % (
                quote(self.dir + "/.env"), quote(self.dir + "/.runtime-temp.env")),
            "Environment": "",
            "ActiveState": "inactive" if self.stopped else "active",
            "MainPID": "0" if self.stopped else "123",
        }
        return values.get(prop, "")

    def fake_stop(self, service):
        self.calls.append("stop")
        self.stopped = True

    def fake_start(self, service):
        self.calls.append("start")
        self.stopped = False
        self.started = True

    def success_seams(self):
        self.patch("require_root", lambda: None)
        self.patch("show", self.fake_show)
        self.patch("pid_alive", lambda pid: pid == 123)
        self.patch("node_state", lambda unit: "inactive")
        self.patch("stop_service", self.fake_stop)
        self.patch("start_service", self.fake_start)
        self.patch("sleep", lambda seconds: None)
        self.patch("process_exe_hash", lambda pid: self.expected)
        self.patch("process_cutoff", self.fake_process_cutoff)
        self.patch("readiness", lambda url, commit, version: {"ok": True, "wa": True})

    def fake_process_cutoff(self, pid):
        value = None
        for path in u.env_files(self.dir, "rhinzero-go"):
            with open(path, encoding="utf-8") as handle:
                for line in handle:
                    parsed = u.parse_dotenv_line(line)
                    if parsed and parsed[0] == "WA_PROCESS_AFTER_MS":
                        value = int(parsed[1])
        return value

    def test_inactive_service_refused_before_stop(self):
        self.patch("require_root", lambda: None)
        self.patch("show", self.fake_show)
        self.patch("service_state", lambda unit: "inactive")
        self.patch("stop_service", lambda unit: self.calls.append("stop"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "preflight")
        self.assertNotIn("stop", self.calls)

    def test_active_node_refused_before_stop(self):
        self.patch("require_root", lambda: None)
        self.patch("show", self.fake_show)
        self.patch("pid_alive", lambda pid: True)
        self.patch("node_state", lambda unit: "active")
        self.patch("stop_service", lambda unit: self.calls.append("stop"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertNotIn("stop", self.calls)

    def test_unknown_node_state_is_refused(self):
        self.success_seams()
        self.patch("node_state", lambda unit: "unknown")
        self.patch("stop_service", lambda unit: self.calls.append("stop"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "preflight")
        self.assertNotIn("stop", self.calls)

    def test_absent_node_unit_is_accepted(self):
        self.success_seams()
        self.patch("node_state", lambda unit: "absent")
        result = u.apply_update(self.options)
        self.assertTrue(result["ok"], result)
        self.assertIn("stop", self.calls)

    def test_hash_mismatch_stops_before_stop(self):
        self.patch("require_root", lambda: None)
        self.patch("show", self.fake_show)
        with open(self.staged, "wb") as handle:
            handle.write(b"tampered")
        self.patch("stop_service", lambda unit: self.calls.append("stop"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "preflight")
        self.assertNotIn("stop", self.calls)

    def test_stop_verification_failure_has_no_backup_or_install(self):
        self.patch("require_root", lambda: None)
        self.patch("show", self.fake_show)
        clock = {"now": 0.0}
        self.patch("time.monotonic", lambda: clock["now"])
        self.patch("sleep", lambda seconds: clock.__setitem__("now", clock["now"] + seconds))
        self.patch("service_state", lambda unit: "active" if not self.calls else "deactivating")
        self.patch("main_pid", lambda unit: 123)
        self.patch("pid_alive", lambda pid: True)
        self.patch("node_state", lambda unit: "inactive")
        self.patch("stop_service", lambda unit: self.calls.append("stop"))
        self.patch("make_backup", lambda *args: self.calls.append("backup"))
        self.patch("install_binary", lambda *args: self.calls.append("install"))
        self.patch("start_service", lambda unit: self.calls.append("start"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "stop")
        self.assertTrue(result["stop_attempted"])
        self.assertNotIn("backup", self.calls)
        self.assertNotIn("install", self.calls)
        self.assertNotIn("start", self.calls)

    def test_backup_failure_has_no_install_or_start(self):
        self.success_seams()
        self.patch("make_backup", mock.Mock(side_effect=RuntimeError("backup failed")))
        self.patch("install_binary", lambda *args: self.calls.append("install"))
        self.patch("start_service", lambda unit: self.calls.append("start"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "backup")
        self.assertNotIn("install", self.calls)
        self.assertNotIn("start", self.calls)

    def test_install_failure_has_no_start(self):
        self.success_seams()
        self.patch("install_binary", mock.Mock(side_effect=RuntimeError("swap failed")))
        self.patch("start_service", lambda unit: self.calls.append("start"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "swap")
        self.assertNotIn("start", self.calls)

    def test_cutoff_failure_has_no_start(self):
        self.success_seams()
        self.patch("apply_cutoff", mock.Mock(side_effect=RuntimeError("cutoff failed")))
        self.patch("start_service", lambda unit: self.calls.append("start"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "cutoff")
        self.assertNotIn("start", self.calls)

    def test_start_failure_is_not_reported_started(self):
        self.success_seams()
        self.patch("start_service", mock.Mock(side_effect=RuntimeError("start failed")))
        self.patch("verify_running", lambda *args: self.calls.append("verify"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "start")
        self.assertFalse(result["started"])
        self.assertTrue(result["start_attempted"])
        self.assertNotIn("verify", self.calls)

    def test_ready_mismatch_is_started_but_unverified_without_retry(self):
        self.success_seams()
        ready = mock.Mock(return_value={"ok": False, "hard": True, "error": "identity mismatch"})
        self.patch("readiness", ready)
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "verify")
        self.assertTrue(result["started"])
        self.assertFalse(result["verified"])
        self.assertEqual(ready.call_count, 1)

    def test_success_uses_real_archive_swap_hash_and_sqlite(self):
        self.success_seams()
        result = u.apply_update(self.options)
        self.assertTrue(result["ok"], result)
        self.assertEqual(self.calls.count("stop"), 1)
        self.assertEqual(self.calls.count("start"), 1)
        with open(self.binary, "rb") as handle:
            self.assertEqual(handle.read(), b"new-binary")
        self.assertTrue(os.path.isfile(os.path.join(self.backup, "files.tar.gz")))
        self.assertTrue(os.path.isfile(os.path.join(self.backup, "files.tar.gz.sha256")))
        with open(os.path.join(self.dir, ".env"), "rb") as handle:
            env = handle.read()
        self.assertIn(b"WA_PROCESS_AFTER_MS=", env)
        self.assertIn(b"A=1\r\n", env)
        self.assertIn(b"B=2\r\n", env)
        self.assertEqual(result["backup_entries"] > 0, True)
        self.assertIsInstance(result["cutoff_ms"], int)
        self.assertTrue(result["verified"])
        self.assertTrue(result["cutoff_effective_verified"])

    def test_second_env_cutoff_uses_same_timestamp_without_other_edits(self):
        self.success_seams()
        path = os.path.join(self.dir, ".runtime-temp.env")
        with open(path, "wb") as handle:
            handle.write(b"RUNTIME=1\r\nexport WA_PROCESS_AFTER_MS=2\r\n")
        self.patch("time.time_ns", lambda: 1_700_000_000_123_000_000)
        result = u.apply_update(self.options)
        self.assertTrue(result["ok"], result)
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), b"RUNTIME=1\r\nWA_PROCESS_AFTER_MS=1700000000123\r\n")
        with open(os.path.join(self.dir, ".env"), "rb") as handle:
            self.assertEqual(handle.read(), b"A=1\r\nWA_PROCESS_AFTER_MS=1700000000123\r\nB=2\r\n")
        self.assertEqual(result["cutoff_files"], [".env", ".runtime-temp.env"])

    def test_runtime_without_cutoff_is_not_changed(self):
        self.success_seams()
        result = u.apply_update(self.options)
        self.assertTrue(result["ok"], result)
        with open(os.path.join(self.dir, ".runtime-temp.env"), "rb") as handle:
            self.assertEqual(handle.read(), b"RUNTIME=1\n")
        self.assertEqual(result["cutoff_files"], [".env"])

    def test_second_env_external_auth_refuses_before_stop(self):
        self.success_seams()
        with open(os.path.join(self.dir, ".runtime-temp.env"), "wb") as handle:
            handle.write(b"export WA_AUTH_DIR=/outside/.auth # external\n")
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "preflight")
        self.assertNotIn("stop", self.calls)

    def test_backups_regular_file_refuses_before_stop(self):
        self.success_seams()
        with open(os.path.join(self.dir, ".backups"), "wb") as handle:
            handle.write(b"not a directory")
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "preflight")
        self.assertNotIn("stop", self.calls)

    def test_restart_during_readiness_is_not_success(self):
        self.success_seams()
        original = self.fake_show
        restarted = {"value": False}
        self.patch("show", lambda unit, prop: "456" if prop == "MainPID" and restarted["value"]
                   else original(unit, prop))

        def ready(*args):
            restarted["value"] = True
            return {"ok": True, "wa": True}

        self.patch("readiness", ready)
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "verify")
        self.assertTrue(result["started"])

    def test_effective_cutoff_mismatch_is_not_success(self):
        self.success_seams()
        self.patch("process_cutoff", lambda pid: 1)
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["error"], "effective cutoff mismatch")

    def test_process_cutoff_reads_only_requested_key(self):
        data = b"SECRET=not-reported\0WA_PROCESS_AFTER_MS=123\0OTHER=ignored\0"
        with mock.patch("builtins.open", mock.mock_open(read_data=data)):
            self.assertEqual(u.process_cutoff(123), 123)

    def test_cutoff_preserves_crlf_other_lines_and_final_newline(self):
        path = os.path.join(self.root, "cutoff.env")
        source = b"TOKEN=keep\r\nWA_PROCESS_AFTER_MS=1\r\nB=2\r\n"
        expected = b"TOKEN=keep\r\nWA_PROCESS_AFTER_MS=1700000000123\r\nB=2\r\n"
        with open(path, "wb") as handle:
            handle.write(source)
        self.patch("time.time_ns", lambda: 1_700_000_000_123_000_000)
        u.apply_cutoff(path)
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), expected)

    def test_cutoff_appends_once_without_final_newline(self):
        path = os.path.join(self.root, "no-newline.env")
        with open(path, "wb") as handle:
            handle.write(b"A=1")
        self.patch("time.time_ns", lambda: 1_700_000_000_123_000_000)
        u.apply_cutoff(path)
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), b"A=1\nWA_PROCESS_AFTER_MS=1700000000123\n")

    def test_cutoff_replaces_existing_key_without_final_newline(self):
        path = os.path.join(self.root, "existing-no-newline.env")
        with open(path, "wb") as handle:
            handle.write(b"A=1\nWA_PROCESS_AFTER_MS=1")
        self.patch("time.time_ns", lambda: 1_700_000_000_123_000_000)
        u.apply_cutoff(path)
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), b"A=1\nWA_PROCESS_AFTER_MS=1700000000123")

    def test_cutoff_replaces_export_prefixed_key(self):
        path = os.path.join(self.root, "export.env")
        with open(path, "wb") as handle:
            handle.write(b"export WA_PROCESS_AFTER_MS=1\nA=2\n")
        self.patch("time.time_ns", lambda: 1_700_000_000_123_000_000)
        u.apply_cutoff(path)
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), b"WA_PROCESS_AFTER_MS=1700000000123\nA=2\n")

    def test_duplicate_cutoff_key_is_rejected_without_write(self):
        path = os.path.join(self.root, "duplicate.env")
        original = b"WA_PROCESS_AFTER_MS=1\nWA_PROCESS_AFTER_MS=2\n"
        with open(path, "wb") as handle:
            handle.write(original)
        with self.assertRaises(RuntimeError):
            u.apply_cutoff(path)
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), original)

    def test_decode_readiness_enforces_wa_and_identity(self):
        good = json.dumps({
            "ready": True, "commit": "c", "version": "v",
            "checks": [{"name": "whatsapp", "ok": True,
                        "details": {"state": "connected"}}],
        }).encode()
        self.assertTrue(u.decode_readiness(good, "c", "v")["wa"])
        disconnected = good.replace(b"connected", b"disconnected")
        self.assertFalse(u.decode_readiness(disconnected, "c", "v")["wa"])
        mismatch = u.decode_readiness(good, "other", "v")
        self.assertFalse(mismatch["ok"])
        self.assertTrue(mismatch["hard"])
        self.assertFalse(u.decode_readiness(b"not-json", "c", "v")["ok"])

    def test_readiness_url_rejects_nonlocal_and_credentials(self):
        for url in (
            "http://example.com/readyz",
            "http://user:pass@localhost/readyz",
            "http://localhost/readyz?x=1",
            "http://localhost/readyz#frag",
            "https://localhost/readyz",
        ):
            with self.assertRaises(RuntimeError):
                u._validate_ready_url(url)
        u._validate_ready_url("http://127.0.0.1:8080/readyz")

    def test_wait_ready_retries_transient_but_not_hard_mismatch(self):
        transient = mock.Mock(side_effect=[
            {"ok": False, "hard": False}, {"ok": True, "wa": True}])
        self.patch("readiness", transient)
        self.patch("sleep", lambda seconds: None)
        self.assertTrue(u.wait_ready("http://127.0.0.1/r", "c", "v")["ok"])
        self.assertEqual(transient.call_count, 2)
        hard = mock.Mock(return_value={"ok": False, "hard": True})
        self.patch("readiness", hard)
        self.assertFalse(u.wait_ready("http://127.0.0.1/r", "c", "v")["ok"])
        self.assertEqual(hard.call_count, 1)

    def test_backup_includes_actual_dropins(self):
        dropin = os.path.join(self.root, "dropin")
        os.makedirs(dropin)
        with open(os.path.join(dropin, "override.conf"), "w", encoding="utf-8") as handle:
            handle.write("[Service]\n")
        original = self.fake_show
        self.patch("show", lambda unit, prop: ('"%s"' % dropin) if prop == "DropInPaths" else original(unit, prop))
        result = u.make_backup(self.dir, self.backup, "rhinzero-go")
        self.assertTrue(result["sha256"])
        with tarfile.open(os.path.join(self.backup, "files.tar.gz"), "r:gz") as bundle:
            names = set(bundle.getnames())
        self.assertIn("systemd/dropin-1/override.conf", names)

    def test_execstart_extra_flag_and_external_auth_are_refused(self):
        original = self.fake_show
        self.patch("show", lambda unit, prop: (
            "{ argv[]=%s/rhinzero -env-file /tmp/x ; }" % self.dir
            if prop == "ExecStart" else original(unit, prop)))
        self.assertTrue(u.validate_unit(self.dir, "rhinzero-go"))
        with open(os.path.join(self.dir, ".env"), "ab") as handle:
            handle.write(b"export WA_AUTH_DIR=/external\n")
        self.assertIn("external WA_AUTH_DIR", u.validate_unit(self.dir, "rhinzero-go"))

    def test_node_command_error_is_unknown_and_not_found_is_absent(self):
        self.patch("systemctl", lambda *args, **kwargs: mock.Mock(stdout="", returncode=1))
        self.patch("show", lambda unit, prop: "")
        self.assertEqual(u.node_state("rhinzero-pm2"), "unknown")
        self.patch("show", lambda unit, prop: "not-found")
        self.assertEqual(u.node_state("rhinzero-pm2"), "absent")

    def test_poststop_unknown_node_has_no_install_or_start(self):
        self.success_seams()
        self.patch("node_state", mock.Mock(side_effect=["inactive", "unknown"]))
        self.patch("install_binary", lambda *args: self.calls.append("install"))
        self.patch("start_service", lambda unit: self.calls.append("start"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "node")
        self.assertNotIn("install", self.calls)
        self.assertNotIn("start", self.calls)

    def test_preflight_rejects_staged_outside_updates_before_stop(self):
        outside = os.path.join(self.root, "outside.bin")
        with open(outside, "wb") as handle:
            handle.write(b"new-binary")
        self.options["staged"] = outside
        self.options["expected_sha"] = digest(outside)
        self.success_seams()
        self.patch("stop_service", lambda unit: self.calls.append("stop"))
        result = u.apply_update(self.options)
        self.assertFalse(result["ok"])
        self.assertEqual(result["stage"], "preflight")
        self.assertNotIn("stop", self.calls)

    def test_prepare_rejects_symlinked_updates(self):
        fresh = os.path.join(self.root, "fresh")
        os.makedirs(fresh)
        outside = os.path.join(self.root, "outside-updates")
        os.makedirs(outside)
        try:
            os.symlink(outside, os.path.join(fresh, ".updates"), target_is_directory=True)
        except (OSError, NotImplementedError):
            self.skipTest("symlink unavailable")
        self.patch("require_root", lambda: None)
        with self.assertRaises(RuntimeError):
            u.prepare(fresh)

    def test_make_backup_rejects_symlinked_backups(self):
        outside = os.path.join(self.root, "outside-backups")
        os.makedirs(outside)
        backups = os.path.join(self.dir, ".backups")
        try:
            os.symlink(outside, backups, target_is_directory=True)
        except (OSError, NotImplementedError):
            self.skipTest("symlink unavailable")
        self.patch("show", self.fake_show)
        with self.assertRaises(RuntimeError):
            u.make_backup(self.dir, os.path.join(backups, "update-x"), "rhinzero-go")

    def test_root_is_required(self):
        with mock.patch.object(u.os, "geteuid", create=True, return_value=1000):
            with self.assertRaises(RuntimeError):
                u.require_root()

    @unittest.skipIf(u.fcntl is None, "Linux lock unavailable")
    def test_apply_lock_refuses_overlap(self):
        lock = u.acquire_lock(self.dir)
        try:
            with self.assertRaises(u.Refusal):
                u.acquire_lock(self.dir)
        finally:
            u.release_lock(lock)
        next_lock = u.acquire_lock(self.dir)
        u.release_lock(next_lock)

    @unittest.skipUnless(os.name == "posix", "POSIX modes only")
    def test_prepare_allows_service_traversal_without_listing(self):
        self.patch("require_root", lambda: None)
        u.prepare(self.dir)
        mode = os.stat(os.path.join(self.dir, ".updates")).st_mode & 0o777
        self.assertEqual(mode, 0o711)

    @unittest.skipUnless(os.name == "posix", "POSIX modes only")
    def test_preflight_rejects_staging_without_traversal(self):
        updates = os.path.join(self.dir, ".updates")
        os.chmod(updates, 0o700)
        errors = u.preflight_state(self.dir, "rhinzero-go", self.staged, self.backup)
        self.assertIn("staging directory not traversable by service user", errors)


if __name__ == "__main__":
    unittest.main(verbosity=2)
