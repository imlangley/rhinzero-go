#!/usr/bin/env python3
"""Tests for deploy/adapt_v1.py. Fabricated, public-safe fixtures only; no live
operator data, no network, no shell. Run:

    python -m unittest discover -s deploy -p test_adapt_v1.py
"""

import contextlib
import io
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import adapt_v1  # noqa: E402


# --- fabricated fixtures (public-safe) -------------------------------------

V1_ENV = "\n".join([
    "# node v1 operator env (fixture)",
    "export RHIN_API_KEY=sk-test-ALPHA",
    "RHIN_API_BASE_URL=https://gateway.invalid/v1",
    "AI_MODEL=kr/test-model",
    "BOT_OWNER_NUMBERS=628000000001,628000000002",
    "XTERM_API_KEY=xterm-test-BRAVO",
    "XTERM_API_URL=https://relay.invalid/",
    "YTDLP_COOKIES=.cookies/custom.txt",
    "GALLERY_DL_COOKIES=.cookies/gallery.txt",
    "WA_PAIRING_MODE=auto",
    "ZAPO_SESSION_ID=legacy-session",
    "ZAPO_MAX_RECONNECT=7",
    "WA_PHONE_NUMBER=628000000009",
    'GALLERY_DL_BINARY="/opt/tools/gallery-dl"',
    "AI_PEL=1",                        # node-only, excluded
    "R2_ENABLED=false",                # node-only, excluded
    "WA_MESSAGE_STORE_MAX_PER_CHAT=1500",  # node-only, excluded
    "DOWNLOADER_PROXY=socks5://10.0.0.1:1080",
    "A_KEY_WITH_DOLLAR=${HOME}/x",     # no interpolation
    "",
])

V2_ENV = "\n".join([
    "WA_SESSION_ID=v2-stable-session",
    "WA_AUTH_DIR=.auth",
    "WA_QR_PNG_PATH=.auth/wa-qr.png",
    "PORT=9090",
    "LOG_LEVEL=warn",                  # v2-only fallback
    "TEMP_ROOT=.tmp",
    "",
])

V1_CONFIG = {
    "owner": [],                       # Node revoked all owners (explicit empty)
    "botname": "Rhin",
    "botfullname": "Rhin Zero",
    "botnickname": "Zero",
    "ownername": "Operator",
    "locale": "id",
    "cfg": {
        "public": True,
        "prefix": "",                  # v1 blank -> default [".","!","?","#","/"]
        "welcome": "",                 # v1 blank greeting is authoritative
        "ephemeral": True,             # bool -> 86400
        "ephemeralGroup": True,
        "ephemeralPrivate": None,      # null -> unset (drop stale v2)
        "affinity_tiers": {            # objects -> int map
            "stranger": {"xpReq": 0, "name": "Stranger", "personality": "cold"},
            "homie": {"xpReq": 400, "creditBonus": 5, "name": "Homie"},
        },
        "menu": {
            "ownerContacts": [],       # v1 removed all contacts
            "activeType": "button",
        },
        "registersession": {"max": 1},  # v1 key no longer modeled
    },
    "api": {"xterm": {"url": "https://api.invalid"}},
    "v1_root_extra": {"keep": True},
}

V2_CONFIG = {
    "owner": ["628000000002@s.whatsapp.net"],
    "botname": "Rhin",
    "botfullname": "Rhin Zero",
    "botnickname": "Zero",
    "ownername": "Operator",
    "locale": "id",
    "cfg": {
        "public": False,
        "prefixes": ["."],             # v2 already adapted
        "welcome": "welcome v2",       # stale vs Node's blank value
        "ephemeral": 86400,
        "ephemeralGroup": 86400,
        "ephemeralPrivate": 86400,
        "affinity_tiers": {"stranger": 0, "homie": 400},
        "v2_only_flag": True,
        "menu": {
            "ownerContacts": ["stale@example.invalid"],  # v1 empties this
        },
    },
    "api": {"xterm": {"key": "cfg-store-key"}},
    "tts_voices": ["FixtureVoice", "OtherVoice"],
    "v2_root_extra": {"keep": True},
}


def _make_roots(tmp, v1_env=V1_ENV, v2_env=V2_ENV,
                v1_cfg=V1_CONFIG, v2_cfg=V2_CONFIG):
    v1 = os.path.join(tmp, "v1")
    v2 = os.path.join(tmp, "v2")
    os.makedirs(os.path.join(v1, "toolkit", "set"), exist_ok=True)
    os.makedirs(v2, exist_ok=True)
    with open(os.path.join(v1, ".env"), "w", encoding="utf-8") as fh:
        fh.write(v1_env)
    with open(os.path.join(v1, "toolkit", "set", "config.json"), "w",
              encoding="utf-8") as fh:
        fh.write(json.dumps(v1_cfg))
    with open(os.path.join(v2, ".env"), "w", encoding="utf-8") as fh:
        fh.write(v2_env)
    with open(os.path.join(v2, "config.json"), "w", encoding="utf-8") as fh:
        fh.write(json.dumps(v2_cfg))
    return v1, v2


def _run(argv):
    buf = io.StringIO()
    with contextlib.redirect_stdout(buf):
        rc = adapt_v1.main(argv)
    text = buf.getvalue()
    return rc, (json.loads(text) if text.strip() else None)


# --- dotenv parser parity ---------------------------------------------------

class TestDotenvParser(unittest.TestCase):
    def test_quoting_escapes_comments_and_first_wins(self):
        text = "\n".join([
            "# full line comment",
            "A=plain # trailing comment",
            "B='single $literal'",
            'C="dquote\\tTab\\"q"',
            "export D=exported",
            "A=second-ignored",
            "NOEQUALS",
            "",
        ])
        parsed = adapt_v1.parse_dotenv(text)
        self.assertEqual(parsed["A"], "plain")
        self.assertEqual(parsed["B"], "single $literal")
        self.assertEqual(parsed["C"], 'dquote\tTab"q')
        self.assertEqual(parsed["D"], "exported")
        self.assertNotIn("NOEQUALS", parsed)

    def test_no_shell_interpolation(self):
        parsed = adapt_v1.parse_dotenv("X=${HOME}/y")
        self.assertEqual(parsed["X"], "${HOME}/y")


# --- env adaptation ---------------------------------------------------------

class TestEnvAdapt(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.v1, self.v2 = _make_roots(self.tmp.name)
        self.rc, self.report = _run([
            "--v1-root", self.v1, "--v2-root", self.v2, "--dry-run",
        ])
        self.assertEqual(self.rc, 0)
        self.report = self.report

    def tearDown(self):
        self.tmp.cleanup()

    def test_dry_run_writes_nothing(self):
        self.assertFalse(self.report["staged"])
        self.assertEqual(self.report["files_written"], [])

    def test_report_leaks_no_values(self):
        blob = json.dumps(self.report)
        for secret in ("ALPHA", "BRAVO", "628000000009",
                       "gateway.invalid", "legacy-session", "10.0.0.1",
                       "cfg-store-key", "socks5", "relay.invalid",
                       "custom.txt", "gallery.txt", "FixtureVoice"):
            self.assertNotIn(secret, blob, "report leaked %r" % secret)

    def test_report_lists_keys_only(self):
        env = self.report["env"]
        self.assertIn("RHIN_API_KEY", env["output_keys"])
        self.assertIn("AI_PEL", env["excluded_node_only_keys"])
        self.assertIn("R2_ENABLED", env["excluded_node_only_keys"])
        self.assertEqual(env["alias_seen"], ["ZAPO_MAX_RECONNECT", "ZAPO_SESSION_ID"])

    def test_v2_session_id_wins_over_alias(self):
        env = self.report["env"]
        # The Node session alias is never emitted or remapped; the v2 identity
        # key is taken from v2 (value preserved, verified by staging tests).
        self.assertNotIn("ZAPO_SESSION_ID", env["output_keys"])
        self.assertIn("WA_SESSION_ID", env["output_keys"])
        self.assertFalse(any(r["to"] == "WA_SESSION_ID" for r in env["alias_remap"]))
        # A Node session id must NOT be reported as consumed when Go has one.
        self.assertNotIn("ZAPO_SESSION_ID", env["v1_keys_consumed"])
        self.assertIn("ZAPO_SESSION_ID", env["v1_keys_not_consumed"])

    def test_node_session_not_borrowed_when_go_absent(self):
        # No Go WA_SESSION_ID at all: the Node id must still not supply it, so
        # the Go default ("default") applies and no session key is emitted.
        v1, v2 = _make_roots(
            self.tmp.name,
            v2_env="PORT=9090\n")
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 0)
        env = report["env"]
        self.assertNotIn("WA_SESSION_ID", env["output_keys"])
        self.assertNotIn("WA_PHONE_NUMBER", env["output_keys"])
        self.assertIn("ZAPO_SESSION_ID", env["v1_keys_not_consumed"])
        self.assertIn("WA_SESSION_ID", env["go_only_default_keys"])
        self.assertIn("WA_PROCESS_AFTER_MS", env["go_only_default_keys"])


class TestEnvStaging(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.v1, self.v2 = _make_roots(self.tmp.name)
        self.out = os.path.join(self.tmp.name, "stage")
        self.rc, self.report = _run([
            "--v1-root", self.v1, "--v2-root", self.v2, "--output", self.out,
        ])
        self.assertEqual(self.rc, 0)

    def tearDown(self):
        self.tmp.cleanup()

    def _env(self):
        with open(os.path.join(self.out, ".env"), encoding="utf-8") as fh:
            return adapt_v1.parse_dotenv(fh.read())

    def test_staged_files_present(self):
        self.assertTrue(self.report["staged"])
        self.assertEqual(sorted(self.report["files_written"]),
                         [".env", "config.json"])

    def test_provider_secret_precedence_v1(self):
        env = self._env()
        self.assertEqual(env["RHIN_API_KEY"], "sk-test-ALPHA")
        self.assertEqual(env["XTERM_API_KEY"], "xterm-test-BRAVO")

    def test_new_cookie_and_url_keys_carried(self):
        env = self._env()
        self.assertEqual(env["XTERM_API_URL"], "https://relay.invalid/")
        self.assertEqual(env["YTDLP_COOKIES"], ".cookies/custom.txt")
        self.assertEqual(env["GALLERY_DL_COOKIES"], ".cookies/gallery.txt")
        # A path value must not appear in the report.
        self.assertNotIn("custom.txt", json.dumps(self.report))
        self.assertNotIn("gallery.txt", json.dumps(self.report))

    def test_auto_update_env_carried(self):
        v1_env = V1_ENV + "\n".join([
            "YTDLP_AUTO_UPDATE=false",
            "YTDLP_AUTO_UPDATE_HOURS=6",
            "YTDLP_AUTO_UPDATE_INITIAL_SECONDS=30",
            "GALLERY_DL_AUTO_UPDATE=false",
            "GALLERY_DL_AUTO_UPDATE_HOURS=12",
            "GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS=45",
            "RHIN_TOOL_BIN_DIR=/srv/tools",
            "",
        ])
        # A v2 value for a key v1 also supplies must NOT overwrite v1's pin.
        v2_env = V2_ENV + "GALLERY_DL_AUTO_UPDATE_HOURS=48\n"
        v1, v2 = _make_roots(
            os.path.join(self.tmp.name, "auto"), v1_env=v1_env, v2_env=v2_env)
        out = os.path.join(self.tmp.name, "autostage")
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--output", out])
        self.assertEqual(rc, 0)
        with open(os.path.join(out, ".env"), encoding="utf-8") as fh:
            env = adapt_v1.parse_dotenv(fh.read())
        self.assertEqual(env["YTDLP_AUTO_UPDATE"], "false")
        self.assertEqual(env["YTDLP_AUTO_UPDATE_HOURS"], "6")
        self.assertEqual(env["YTDLP_AUTO_UPDATE_INITIAL_SECONDS"], "30")
        self.assertEqual(env["GALLERY_DL_AUTO_UPDATE"], "false")
        self.assertEqual(env["GALLERY_DL_AUTO_UPDATE_HOURS"], "12")
        self.assertEqual(env["GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS"], "45")
        self.assertEqual(env["RHIN_TOOL_BIN_DIR"], "/srv/tools")
        for key in ("YTDLP_AUTO_UPDATE", "GALLERY_DL_AUTO_UPDATE",
                    "RHIN_TOOL_BIN_DIR"):
            self.assertIn(key, report["env"]["output_keys"])
        # Values are passed through opaquely and never logged.
        self.assertNotIn("/srv/tools", json.dumps(report))

    def test_v2_session_identity_and_paths_preserved(self):
        env = self._env()
        self.assertEqual(env["WA_SESSION_ID"], "v2-stable-session")
        self.assertEqual(env["WA_AUTH_DIR"], ".auth")
        self.assertEqual(env["WA_QR_PNG_PATH"], ".auth/wa-qr.png")
        self.assertEqual(env["PORT"], "9090")

    def test_alias_and_fallback(self):
        env = self._env()
        self.assertEqual(env["WA_MAX_RECONNECT"], "7")  # from ZAPO_MAX_RECONNECT
        self.assertEqual(env["LOG_LEVEL"], "warn")      # v2-only fallback

    def test_node_only_excluded(self):
        env = self._env()
        for k in ("AI_PEL", "R2_ENABLED", "WA_MESSAGE_STORE_MAX_PER_CHAT"):
            self.assertNotIn(k, env)

    def test_double_quoted_roundtrip(self):
        # LOG_LEVEL had a literal tab in a v1 double-quoted value; but v2 wins
        # for this v2-only key, so assert the parser itself handled it earlier.
        self.assertEqual(adapt_v1.parse_dotenv(
            'K="a\\tb"')["K"], "a\tb")

    def test_owner_not_leaked(self):        # The owner number lives only in the source fixtures, never the report.
        self.assertNotIn("628000000002", json.dumps(self.report))
        self.assertNotIn("stale@example.invalid", json.dumps(self.report))

    def test_output_mode_is_private(self):
        if os.name == "nt":
            self.skipTest("POSIX mode bits not enforced on Windows")
        for name in (".env", "config.json"):
            mode = os.stat(os.path.join(self.out, name)).st_mode & 0o777
            self.assertEqual(mode, 0o600)


# --- config adaptation ------------------------------------------------------

class TestConfigAdapt(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.v1, self.v2 = _make_roots(self.tmp.name)
        self.out = os.path.join(self.tmp.name, "stage")
        self.rc, self.report = _run([
            "--v1-root", self.v1, "--v2-root", self.v2, "--output", self.out,
        ])
        self.assertEqual(self.rc, 0)
        with open(os.path.join(self.out, "config.json"), encoding="utf-8") as fh:
            self.cfg = json.load(fh)

    def tearDown(self):
        self.tmp.cleanup()

    def test_prefix_string_becomes_array(self):
        self.assertNotIn("prefix", self.cfg["cfg"])
        # v1 blank prefix -> v1 defaults, overriding the stale Go ["."].
        self.assertEqual(self.cfg["cfg"]["prefixes"],
                         [".", "!", "?", "#", "/"])

    def test_affinity_tiers_to_int_map(self):
        tiers = self.cfg["cfg"]["affinity_tiers"]
        self.assertEqual(tiers, {"stranger": 0, "homie": 400})
        unsupported = {u["key"] for u in self.report["config"]["unsupported"]}
        self.assertIn("cfg.affinity_tiers.homie.creditBonus", unsupported)
        self.assertIn("cfg.affinity_tiers.homie.name", unsupported)

    def test_ephemeral_bool_to_seconds(self):
        cfg = self.cfg["cfg"]
        self.assertEqual(cfg["ephemeral"], 86400)
        self.assertEqual(cfg["ephemeralGroup"], 86400)
        # v1 explicit null means "unset": it removes the stale v2 value rather
        # than resurrecting it.
        self.assertNotIn("ephemeralPrivate", cfg)

    def test_null_ephemeral_dropped_when_v2_absent(self):
        v2 = json.loads(json.dumps(V2_CONFIG))
        del v2["cfg"]["ephemeralPrivate"]
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        v1, v2root = _make_roots(tmp.name, v2_cfg=v2)
        out = os.path.join(tmp.name, "stage")
        rc, _ = _run(["--v1-root", v1, "--v2-root", v2root, "--output", out])
        self.assertEqual(rc, 0)
        with open(os.path.join(out, "config.json"), encoding="utf-8") as fh:
            cfg = json.load(fh)
        self.assertNotIn("ephemeralPrivate", cfg["cfg"])

    def test_unknown_keys_preserved_from_both(self):
        self.assertEqual(self.cfg["v1_root_extra"], {"keep": True})
        self.assertEqual(self.cfg["v2_root_extra"], {"keep": True})
        self.assertTrue(self.cfg["cfg"]["v2_only_flag"])

    def test_blank_v1_operator_values_win_over_stale_go(self):
        # Node v1 is authoritative: an empty v1 value is a real operator value
        # (revoked owners / blank greeting), not a reason to keep stale Go data.
        self.assertEqual(self.cfg["owner"], [])               # v2 owner revoked
        self.assertEqual(self.cfg["cfg"]["welcome"], "")      # blank greeting kept
        self.assertTrue(self.cfg["cfg"]["public"])            # v1 True wins
        self.assertEqual(
            self.cfg["cfg"]["menu"]["ownerContacts"], [])     # contacts removed

    def test_deepcopy_leaves_sources_unmutated(self):
        # build_config must not mutate its v1/v2 arguments in place.
        v1 = {"cfg": {"prefix": ".!?", "ephemeral": True}}
        v2 = {"cfg": {"welcome": "v2"}}
        merged, report = adapt_v1.build_config(v1, v2)
        self.assertEqual(v1, {"cfg": {"prefix": ".!?", "ephemeral": True}})
        self.assertEqual(v2, {"cfg": {"welcome": "v2"}})
        self.assertNotIn("prefix", merged["cfg"])
        self.assertEqual(merged["cfg"]["prefixes"], [".", "!", "?"])
        self.assertIn("prefix", report["v1_cfg_consumed"])

    def test_owner_and_identity_preserved(self):
        # v1 owns the (now empty) owner list; identity strings come from v1.
        self.assertEqual(self.cfg["owner"], [])
        self.assertEqual(self.cfg["botname"], "Rhin")
        self.assertEqual(self.cfg["ownername"], "Operator")

    def test_contacts_array_shape_kept(self):
        # v2 supports the contacts array; v1 emptied it and that wins.
        self.assertEqual(self.cfg["cfg"]["menu"]["ownerContacts"], [])

    def test_unmodeled_reported_key_only(self):
        report = self.report["config"]
        self.assertIn("registersession", report["v1_cfg_not_consumed"])
        self.assertIn("v2_only_flag", report["unknown_cfg_keys_preserved"])
        self.assertNotIn("prefix", report["v1_cfg_not_consumed"])
        blob = json.dumps(self.report)
        for secret in ("cold", "Homie", "op@example.invalid", "cfg-store-key"):
            self.assertNotIn(secret, blob)

    def test_coverage_report_is_key_only(self):
        cfg = self.report["config"]
        # v1 keys with a v2 consumer vs. carried-but-inert.
        self.assertIn("botname", cfg["v1_root_consumed"])
        self.assertIn("prefix", cfg["v1_cfg_consumed"])
        self.assertIn("registersession", cfg["v1_cfg_not_consumed"])
        # Unknown keys from both sources preserved verbatim (names only).
        self.assertIn("v1_root_extra", cfg["unknown_root_keys_preserved"])
        self.assertIn("v2_root_extra", cfg["unknown_root_keys_preserved"])

    def test_env_coverage_report(self):
        env = self.report["env"]
        self.assertIn("RHIN_API_KEY", env["v1_keys_consumed"])
        self.assertIn("ZAPO_MAX_RECONNECT", env["v1_keys_consumed"])
        self.assertIn("AI_PEL", env["v1_keys_not_consumed"])
        # Session identity is Go-owned: the Node alias is deliberately not used.
        self.assertIn("ZAPO_SESSION_ID", env["v1_keys_not_consumed"])

    def test_cookie_override_relative_reported(self):
        env = self.report["env"]
        by_key = {c["key"]: c for c in env["cookie_overrides"]}
        self.assertEqual(by_key["YTDLP_COOKIES"]["form"], "relative-target")
        self.assertFalse(by_key["YTDLP_COOKIES"]["exists"])  # not staged yet
        # The path value itself never appears in the report.
        self.assertNotIn("custom.txt", json.dumps(self.report))

    def test_tts_voices_preserved_and_typed(self):
        # tts_voices is a typed v2 root field (file.go:49), carried from v2.
        self.assertEqual(self.cfg["tts_voices"], ["FixtureVoice", "OtherVoice"])
        self.assertNotIn("tts_voices",
                         self.report["config"]["unknown_root_keys_preserved"])

    def test_shared_keys_reported(self):
        cfg = self.report["config"]
        self.assertIn("owner", cfg["shared_root_keys"])
        self.assertIn("cfg", cfg["shared_root_keys"])
        # Same-keyed shared cfg fields (not the renamed prefix/prefixes pair).
        self.assertIn("welcome", cfg["shared_cfg_keys"])
        self.assertIn("menu", cfg["shared_cfg_keys"])


class TestPrefixTransform(unittest.TestCase):
    def _prefixes(self, prefix, v2_prefixes=None):
        v1 = {"cfg": {"prefix": prefix}}
        v2 = {} if v2_prefixes is None else {"cfg": {"prefixes": v2_prefixes}}
        merged, report = adapt_v1.build_config(v1, v2)
        return merged["cfg"].get("prefixes"), report

    def test_multichar_symbol_set_splits(self):
        prefixes, _ = self._prefixes(".!?#/")
        self.assertEqual(prefixes, [".", "!", "?", "#", "/"])

    def test_dedupe_repeated_symbols(self):
        prefixes, _ = self._prefixes("..!!")
        self.assertEqual(prefixes, [".", "!"])

    def test_blank_uses_v1_defaults_and_overrides_stale_target(self):
        prefixes, _ = self._prefixes("", v2_prefixes=["."])
        self.assertEqual(prefixes, [".", "!", "?", "#", "/"])

    def test_none_is_no_prefix_and_overrides_stale_target(self):
        prefixes, _ = self._prefixes("none", v2_prefixes=["."])
        self.assertEqual(prefixes, [])

    def test_all_rejected_no_consumer(self):
        with self.assertRaises(adapt_v1.AdaptError) as cm:
            self._prefixes("all")
        self.assertIn("all", str(cm.exception))

    def test_explicit_null_keeps_target_value(self):
        prefixes, _ = self._prefixes(None, v2_prefixes=["."])
        self.assertEqual(prefixes, ["."])

    def test_array_prefix_rejected(self):
        with self.assertRaises(adapt_v1.AdaptError):
            self._prefixes([".", "!"])


class TestUnknownNullPassthrough(unittest.TestCase):
    def test_unknown_root_null_preserved(self):
        merged, _ = adapt_v1.build_config({"cfg": {}, "future": None}, {})
        self.assertIn("future", merged)
        self.assertIsNone(merged["future"])

    def test_provider_unknown_nested_null_preserved(self):
        v1 = {"cfg": {}, "api": {"xterm": {"key": "k", "future": None}}}
        v2 = {"api": {"xterm": {"key": "old"}}}
        merged, _ = adapt_v1.build_config(v1, v2)
        self.assertEqual(merged["api"]["xterm"]["key"], "k")   # v1 wins
        self.assertIsNone(merged["api"]["xterm"]["future"])

    def test_typed_null_affinity_unset(self):
        merged, _ = adapt_v1.build_config(
            {"cfg": {"affinity_tiers": None}}, {"cfg": {"affinity_tiers": {"a": 1}}})
        self.assertNotIn("affinity_tiers", merged["cfg"])      # Go default


class TestBoundsAndErrors(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()

    def tearDown(self):
        self.tmp.cleanup()

    def test_oversized_env_rejected(self):
        v1, v2 = _make_roots(self.tmp.name)
        with open(os.path.join(v1, ".env"), "w", encoding="utf-8") as fh:
            fh.write("X=" + "a" * (adapt_v1.MAX_ENV_BYTES + 1))
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("limit", report["error"])

    def test_oversized_config_rejected(self):
        v1, v2 = _make_roots(self.tmp.name)
        with open(os.path.join(v1, "toolkit", "set", "config.json"), "w",
                  encoding="utf-8") as fh:
            fh.write("x" * (adapt_v1.MAX_CONFIG_BYTES + 1))
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])

    def test_duplicate_json_key_rejected(self):
        v1, v2 = _make_roots(self.tmp.name)
        with open(os.path.join(v1, "toolkit", "set", "config.json"), "w",
                  encoding="utf-8") as fh:
            fh.write('{"owner":[],"owner":[],"cfg":{}}')
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("duplicate", report["error"])

    def test_nonfinite_json_rejected(self):
        v1, v2 = _make_roots(self.tmp.name)
        with open(os.path.join(v1, "toolkit", "set", "config.json"), "w",
                  encoding="utf-8") as fh:
            fh.write('{"cfg":{"first":{"autoai":{"max":Infinity}}}}')
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("non-finite", report["error"])

    def test_tts_voices_wrong_type_fails(self):
        bad = json.loads(json.dumps(V1_CONFIG))
        bad["tts_voices"] = "not-an-array"
        v1, v2 = _make_roots(self.tmp.name, v1_cfg=bad)
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("tts_voices", report["error"])

    def test_os_error_sanitized(self):
        import unittest.mock
        v1, v2 = _make_roots(self.tmp.name)
        with unittest.mock.patch.object(
            adapt_v1, "build_config",
            side_effect=OSError(13, "Permission denied", "C:/secret/path"),
        ):
            rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertEqual(report["error"], "filesystem error during staging")
        blob = json.dumps(report)
        for leak in ("Permission denied", "secret", "C:/"):
            self.assertNotIn(leak, blob)

    def test_growing_read_bounded_after_valid_stat(self):
        # A reader that grows the file after a small valid stat must still be
        # stopped by the byte cap enforced on the read, not judged from stat.
        path = os.path.join(self.tmp.name, "grow.txt")
        with open(path, "wb") as fh:
            fh.write(b"a" * 8)
        real_read = os.read
        state = {"n": 0}

        def growing_read(fd, n):
            state["n"] += 1
            if state["n"] == 1:
                # First read returns an over-cap slab regardless of prior stat.
                return b"a" * (adapt_v1.MAX_ENV_BYTES + 16)
            return real_read(fd, n)

        import unittest.mock
        with unittest.mock.patch.object(adapt_v1.os, "read", growing_read):
            with self.assertRaises(adapt_v1.AdaptError) as cm:
                adapt_v1._bounded_read(path, adapt_v1.MAX_ENV_BYTES, "grow")
        self.assertIn("limit", str(cm.exception))

    def test_non_regular_file_rejected(self):
        if os.name == "nt":
            self.skipTest("POSIX FIFO check")
        path = os.path.join(self.tmp.name, "fifo")
        os.mkfifo(path)
        with self.assertRaises(adapt_v1.AdaptError) as cm:
            adapt_v1._bounded_read(path, 1024, "fifo")
        self.assertIn("regular file", str(cm.exception))

    def test_posix_mode_refusal_before_secret_write(self):
        if os.name != "posix":
            self.skipTest("POSIX mode enforcement")
        import unittest.mock
        out = os.path.join(self.tmp.name, "stage")
        # fchmod is refused -> staging must fail with no file left readable.
        with unittest.mock.patch.object(
            adapt_v1.os, "fchmod",
            side_effect=OSError(1, "operation not permitted"),
        ):
            with self.assertRaises(adapt_v1.AdaptError):
                adapt_v1.write_stage(out, "X=secret\n", {"cfg": {}})
        # No file content was written before the mode was enforced.
        for name in (".env", "config.json"):
            p = os.path.join(out, name)
            self.assertFalse(os.path.exists(p) and os.path.getsize(p) > 0,
                             "%s held data despite mode refusal" % name)


class TestCookieOverrideMapping(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()

    def tearDown(self):
        self.tmp.cleanup()

    def _env_with(self, key, value):
        lines = [
            l for l in V1_ENV.split("\n")
            if not l.startswith(key + "=")
        ]
        return "\n".join(lines) + "\n%s=%s\n" % (key, value)

    def test_relative_target_that_exists_is_reported(self):
        v1, v2 = _make_roots(self.tmp.name)
        os.makedirs(os.path.join(v2, ".cookies"), exist_ok=True)
        with open(os.path.join(v2, ".cookies", "custom.txt"), "w") as fh:
            fh.write("netscape")
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 0)
        by_key = {c["key"]: c for c in report["env"]["cookie_overrides"]}
        self.assertEqual(by_key["YTDLP_COOKIES"],
                         {"key": "YTDLP_COOKIES", "form": "relative-target",
                          "exists": True, "resolved_under": "v2",
                          "final_input_safe": False})

    def test_absolute_source_preserved_and_validated(self):
        # A real file stands in for the live /opt/rhinzero absolute source path.
        abs_cookie = os.path.join(self.tmp.name, "abs-cookies.txt")
        with open(abs_cookie, "w") as fh:
            fh.write("netscape")
        v1, v2 = _make_roots(self.tmp.name,
                             v1_env=self._env_with("YTDLP_COOKIES", abs_cookie))
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 0)
        by_key = {c["key"]: c for c in report["env"]["cookie_overrides"]}
        # absolute Node path is source-only: never a safe final runtime input.
        self.assertEqual(by_key["YTDLP_COOKIES"],
                         {"key": "YTDLP_COOKIES", "form": "absolute-source-only",
                          "exists": True, "final_input_safe": False})
        self.assertNotIn("abs-cookies.txt", json.dumps(report))

    def test_absolute_missing_fails_loud(self):
        missing = os.path.join(self.tmp.name, "nope", "absent.txt")
        v1, v2 = _make_roots(
            self.tmp.name,
            v1_env=self._env_with("GALLERY_DL_COOKIES", missing))
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("GALLERY_DL_COOKIES", report["error"])
        self.assertNotIn("absent.txt", json.dumps(report))


# --- guards, dry-run, failure loud ------------------------------------------

class TestGuards(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.v1, self.v2 = _make_roots(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def test_dry_run_does_not_create_output(self):
        out = os.path.join(self.tmp.name, "stage")
        rc, report = _run(["--v1-root", self.v1, "--v2-root", self.v2,
                           "--output", out, "--dry-run"])
        self.assertEqual(rc, 0)
        self.assertFalse(os.path.exists(out))
        self.assertFalse(report["staged"])

    def test_existing_output_refused(self):
        out = os.path.join(self.tmp.name, "stage")
        os.makedirs(out)
        rc, report = _run(["--v1-root", self.v1, "--v2-root", self.v2,
                           "--output", out])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertEqual(os.listdir(out), [])

    def test_output_inside_root_refused(self):
        out = os.path.join(self.v1, "stage")
        rc, report = _run(["--v1-root", self.v1, "--v2-root", self.v2,
                           "--output", out])
        self.assertEqual(rc, 2)
        self.assertFalse(os.path.exists(out))

    def test_missing_v1_env_fails_loud(self):
        os.remove(os.path.join(self.v1, ".env"))
        rc, report = _run(["--v1-root", self.v1, "--v2-root", self.v2,
                           "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn(".env", report["error"])

    def test_corrupt_v1_config_fails_loud_no_erase(self):
        path = os.path.join(self.v1, "toolkit", "set", "config.json")
        with open(path, "w", encoding="utf-8") as fh:
            fh.write('{"owner": [broken')
        out = os.path.join(self.tmp.name, "stage")
        rc, report = _run(["--v1-root", self.v1, "--v2-root", self.v2,
                           "--output", out])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertFalse(os.path.exists(out))
        with open(path, encoding="utf-8") as fh:      # source untouched
            self.assertTrue(fh.read().startswith('{"owner": [broken'))

    def test_ambiguous_affinity_fails_loud(self):
        bad = json.loads(json.dumps(V1_CONFIG))
        bad["cfg"]["affinity_tiers"]["homie"] = {"xpReq": "many"}
        v1, v2 = _make_roots(self.tmp.name, v1_cfg=bad)
        rc, report = _run(["--v1-root", v1, "--v2-root", v2, "--dry-run"])
        self.assertEqual(rc, 2)
        self.assertFalse(report["ok"])
        self.assertIn("homie", report["error"])


# --- no data mutation -------------------------------------------------------

class TestNoDataMutation(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.v1, self.v2 = _make_roots(self.tmp.name)
        # Post-cutover Go state and v1 session files that must never be touched.
        self.guarded = {}
        for rel in ("v1/.auth/app-data.sqlite", "v1/.auth/zapo-legacy.sqlite",
                    "v2/.auth/app-data.sqlite", "v2/.cookies/cookies.txt"):
            path = os.path.join(self.tmp.name, rel)
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "wb") as fh:
                fh.write(b"FIXTURE-DB-%s" % rel.encode())
            self.guarded[path] = os.path.getmtime(path)

    def tearDown(self):
        self.tmp.cleanup()

    def _read(self, p):
        with open(p, "rb") as fh:
            return fh.read()

    def test_bytes_and_listing_unchanged(self):
        snap_before = {p: self._read(p) for p in self.guarded}
        out = os.path.join(self.tmp.name, "stage")
        rc, _ = _run(["--v1-root", self.v1, "--v2-root", self.v2,
                      "--output", out])
        self.assertEqual(rc, 0)
        for p, before in snap_before.items():
            self.assertEqual(self._read(p), before,
                             "adapter mutated %s" % p)
        staged = os.listdir(out)
        self.assertEqual(sorted(staged), [".env", "config.json"])
        self.assertFalse(os.path.exists(os.path.join(out, ".auth")))
        self.assertFalse(os.path.exists(os.path.join(out, ".cookies")))


if __name__ == "__main__":
    unittest.main()
