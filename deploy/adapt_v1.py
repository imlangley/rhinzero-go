#!/usr/bin/env python3
"""Bounded Node Rhinzero v1 -> Go v2 deployment input adapter (staging only).

Terminology (user clarification 2026-11-13):

- **Node v1** is `../rhinzero` locally and `/opt/rhinzero` on the VPS. That
  installation holds the AUTHORITATIVE latest operator inputs: `.env`, config,
  API keys, cookies and other data. Never replace it with local templates.
- **Old Go release** is `/opt/rhinzero-go`, already running under
  `rhinzero-go.service`. This is updated IN PLACE; there is no initial cutover
  and the Go WhatsApp session/pairing is preserved, never replaced by Node
  credentials.

Reads the Node v1 inputs (`.env`, `toolkit/set/config.json`) and the existing Go
v2 inputs (`.env`, `config.json`), then writes a NEW staging directory holding
adapted `.env` and `config.json` (mode 0600).

Hard boundaries (see deploy/CONFIG_MIGRATION.md):

- Never writes to either source tree; never copies databases, WhatsApp sessions
  or cookie files. Post-cutover Go data and the linked Go session survive.
- Staging only happens with an explicit, unique, non-existent `--output` that
  lies outside both roots. `--dry-run` never writes.
- The report prints key names, presence, mapping and counts only -- never a
  value, URL, phone number, secret, or any parsed payload.

Standard library only. Usage:

    python3 deploy/adapt_v1.py --v1-root /opt/rhinzero \\
        --v2-root /opt/rhinzero-go --dry-run
    python3 deploy/adapt_v1.py --v1-root /opt/rhinzero \\
        --v2-root /opt/rhinzero-go --output /opt/rhinzero-go-stage-<ts>
"""

import argparse
import copy
import json
import os
import stat
import sys

# Bounded input reads: refuse oversized inputs rather than parse them, so a
# malformed/huge source cannot exhaust memory or hide data in the report.
MAX_ENV_BYTES = 1 << 20        # 1 MiB per .env
MAX_CONFIG_BYTES = 4 << 20     # 4 MiB per config.json

# ---------------------------------------------------------------------------
# Contract tables (key NAMES only; no values live in this file)
# ---------------------------------------------------------------------------

# Typed env contract from internal/config/env.go (LoadEnv). Output .env is a
# subset of this allowlist; nothing is invented.
ALLOWLIST = [
    # Runtime
    "ENV_MODE", "PORT", "WA_PHONE_NUMBER", "BOT_OWNER_NUMBERS", "TEMP_ROOT",
    "STRICT_PREFLIGHT", "GO_MEM_LIMIT",
    # WhatsApp session
    "WA_SESSION_ID", "WA_AUTH_DIR", "WA_MAX_RECONNECT", "WA_PAIRING_MODE",
    "WA_PAIRING_RETRY_MS", "WA_PAIRING_RETRY_MAX", "WA_QR_PNG_PATH",
    "WA_MARK_ONLINE", "WA_DEVICE_BROWSER", "WA_DEVICE_OS_NAME",
    "WA_DEVICE_OS_VERSION", "WA_MEDIA_FETCH_TIMEOUT_MS", "WA_GROUP_META_TTL_MS",
    # AI
    "RHIN_API_KEY", "RHIN_API_BASE_URL", "AI_MODEL", "FAST_MODEL",
    "FALLBACK_MODEL", "VISION_MODEL", "IMAGE_EDIT_MODEL", "SEARCH_MODEL",
    "WEB_FETCH_MODEL", "PEL_ENABLED", "AI_MAX_TOKENS", "AI_MAX_TOOL_ROUNDS",
    "AI_TURN_BUDGET_MS", "PEL_MAX_SEARCH", "PEL_MAX_FETCH",
    "AI_TOOL_RESULT_CHAR_BUDGET",
    # Downloaders
    "YTDLP_CONCURRENCY", "YTDLP_MAX_QUEUE", "GALLERY_DL_BINARY",
    "DOWNLOADER_PROXY", "YTDLP_COOKIES", "GALLERY_DL_COOKIES",
    # Downloader auto-update + managed bin dir (Go runtime refreshes binaries)
    "YTDLP_AUTO_UPDATE", "YTDLP_AUTO_UPDATE_HOURS",
    "YTDLP_AUTO_UPDATE_INITIAL_SECONDS", "GALLERY_DL_AUTO_UPDATE",
    "GALLERY_DL_AUTO_UPDATE_HOURS", "GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS",
    "RHIN_TOOL_BIN_DIR",
    # Provider keys
    "XTERM_API_KEY", "XTERM_API_URL", "TERMAI_CDN_KEY", "TENOR_API_KEY",
    "PIXIV_REFRESH_TOKEN",
    # Observability
    "LOG_LEVEL", "PANEL_REDACTION", "HEALTH_READINESS_CACHE_MS",
]

# Legacy Node names the Go loader still reads as fallbacks (env.go). They are
# remapped onto the canonical key and NOT emitted under their old name.
LEGACY_ALIASES = {
    "ZAPO_SESSION_ID": "WA_SESSION_ID",
    "ZAPO_MAX_RECONNECT": "WA_MAX_RECONNECT",
}
_ALIASES_BY_CANONICAL = {}
for _alias, _canon in LEGACY_ALIASES.items():
    _ALIASES_BY_CANONICAL.setdefault(_canon, []).append(_alias)
del _alias, _canon

# v2 session identity / deployment values are preserved (post-cutover install).
V2_PREFERRED = {
    "ENV_MODE", "PORT", "TEMP_ROOT", "STRICT_PREFLIGHT", "GO_MEM_LIMIT",
    "WA_SESSION_ID", "WA_PHONE_NUMBER", "WA_PROCESS_AFTER_MS",
}
# Auth/QR paths belong to the Go deployment: take the v2 target value or omit;
# never carry the Node path (it points at the old session directory).
V2_PATH_ONLY = {"WA_AUTH_DIR", "WA_QR_PNG_PATH"}

# Cookie override env vars carry a file PATH. The Go runners anchor a relative
# path under the bot root (WorkingDirectory=/opt/rhinzero-go), so a bare
# basename resolves to /opt/rhinzero-go/<basename>. A letter drive or a leading
# slash is an absolute source path (e.g. /opt/rhinzero/.cookies/...).
COOKIE_PATH_KEYS = ("YTDLP_COOKIES", "GALLERY_DL_COOKIES")

# v1 default command prefixes (helpers/utils.js:10 DEFAULT_COMMAND_PREFIXES):
# applied when cfg.prefix is blank.
DEFAULT_PREFIXES = [".", "!", "?", "#", "/"]

EPHEMERAL_ON_SECONDS = 86400

# v2 typed schema (internal/config/file.go). Anything else is preserved verbatim
# but has no v2 typed consumer -> reported as an unmodeled key.
V2_KNOWN_ROOT = {
    "owner", "botname", "botfullname", "botnickname", "ownername", "locale",
    "cfg", "api", "tts_voices",
}
V2_KNOWN_CFG = {
    "public", "ai_interactive", "autotyping", "autoreadsw", "autoreadpc",
    "autoreadgc", "linkpreview", "welcome", "prefixes", "similarCmd",
    "ai_voice", "ai_config", "ephemeral", "ephemeralGroup", "ephemeralPrivate",
    "affinity_tiers", "first", "menu", "call", "reactsw", "private_auto_ai_guard",
}


class AdaptError(Exception):
    """A value-free failure: the message names keys/paths only."""


# ---------------------------------------------------------------------------
# .env parsing (mirrors internal/config/dotenv.go parseDotEnvLine/unescapeDouble)
# ---------------------------------------------------------------------------

def _unescape_double(s):
    if "\\" not in s:
        return s
    out = []
    i, n = 0, len(s)
    while i < n:
        if s[i] == "\\" and i + 1 < n:
            c = s[i + 1]
            if c == "n":
                out.append("\n")
                i += 2
                continue
            if c == "t":
                out.append("\t")
                i += 2
                continue
            if c in ("\\", '"'):
                out.append(c)
                i += 2
                continue
        out.append(s[i])
        i += 1
    return "".join(out)


def parse_dotenv(text):
    """Parse dotenv text exactly like the Go loader. No shell, no ${} expansion.

    First occurrence of a key wins (the Go loader only sets unset variables).
    """
    out = {}
    for raw in text.split("\n"):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export "):]
        key, sep, rest = line.partition("=")
        if not sep:
            continue
        key = key.strip()
        if not key:
            continue
        val = rest.strip()
        if len(val) >= 2 and val.startswith("'") and val.endswith("'"):
            val = val[1:-1]
        elif len(val) >= 2 and val.startswith('"') and val.endswith('"'):
            val = _unescape_double(val[1:-1])
        else:
            idx = val.find("#")
            if idx >= 0:
                val = val[:idx].strip()
        if key not in out:
            out[key] = val
    return out


def _quote_env(val):
    escaped = (
        val.replace("\\", "\\\\")
        .replace('"', '\\"')
        .replace("\n", "\\n")
        .replace("\t", "\\t")
    )
    return '"' + escaped + '"'


def _validate_env_value(key, val):
    # A NUL byte would corrupt the staged file; anything else the Go dotenv
    # parser reads verbatim (it round-trips tabs/newlines via escapes).
    if "\x00" in val:
        raise AdaptError("env %s: NUL byte in value" % key)


# ---------------------------------------------------------------------------
# Recursive merge. Node v1 is the operator's authoritative source: a key v1
# explicitly supplies wins, INCLUDING empty values (empty owner list = revoked
# owners, empty prefixes, removed contacts, blank botname). v2 contributes keys
# v1 does not mention (Go-only fields), so those are preserved. An explicit v1
# JSON null means "unset" and removes any stale v2 value for that key. Nested
# dicts present in both recurse, so v2-only sub-keys survive.
# ---------------------------------------------------------------------------

def merge(v1, v2):
    if isinstance(v1, dict) and isinstance(v2, dict):
        out = dict(v2)
        for k, v in v1.items():
            existing = out.get(k)
            if isinstance(v, dict) and isinstance(existing, dict):
                out[k] = merge(v, existing)
            else:
                # v1 explicitly supplies the key: it wins, INCLUDING empty/blank/
                # false/null. A source null is preserved verbatim (unknown keys
                # pass through as-is); typed handling for nulls (e.g. ephemeral
                # unset) happens later in the transforms, not here.
                out[k] = v
        return out
    if v1 is None:
        return None
    return v1


# ---------------------------------------------------------------------------
# env build
# ---------------------------------------------------------------------------

def _v1_env_value(canonical, v1):
    for name in [canonical] + _ALIASES_BY_CANONICAL.get(canonical, []):
        if v1.get(name, "") != "":
            return v1[name], name
    return "", None


def _v2_env_value(canonical, v2):
    # Same loader contract as env.go: canonical first, then legacy fallback.
    for name in [canonical] + _ALIASES_BY_CANONICAL.get(canonical, []):
        if v2.get(name, "") != "":
            return v2[name], name
    return "", None


def build_env(v1, v2, report, v1_root, v2_root):
    pairs = []
    alias_remap = []
    v2_fallback = []
    cookie_overrides = []
    used_v1_keys = set()
    for canon in ALLOWLIST:
        v1val, vsrc = _v1_env_value(canon, v1)
        v2val, _ = _v2_env_value(canon, v2)
        if canon in V2_PATH_ONLY or canon in V2_PREFERRED:
            # Go deployment/session identity: v2 value, else omit so the Go
            # default applies. NEVER borrow the Node value here.
            val, origin = (v2val, "v2") if v2val else ("", None)
        else:
            if v1val:
                val, origin, vsrc_used = v1val, "v1", vsrc
            elif v2val:
                val, origin, vsrc_used = v2val, "v2", None
            else:
                val, origin, vsrc_used = "", None, None
        if val == "":
            continue
        _validate_env_value(canon, val)
        if canon in COOKIE_PATH_KEYS:
            cookie_overrides.append(
                _cookie_override_report(canon, val, v1_root, v2_root)
            )
        pairs.append((canon, val))
        if origin == "v1":
            if vsrc_used:
                used_v1_keys.add(vsrc_used)
            if vsrc_used and vsrc_used != canon:
                alias_remap.append({"from": vsrc_used, "to": canon})
        elif origin == "v2":
            v2_fallback.append(canon)

    consumed = sorted(used_v1_keys)
    not_consumed = sorted(k for k in v1 if k not in used_v1_keys)
    alias_seen = sorted(k for k in v1 if k in LEGACY_ALIASES)
    report["env"] = {
        "source_present": {"v1": True, "v2": report["env_v2_present"]},
        "v1_keys_seen": len(v1),
        "v1_keys_consumed": consumed,
        "v1_keys_not_consumed": not_consumed,
        "output_keys": [k for k, _ in pairs],
        "output_count": len(pairs),
        "alias_seen": alias_seen,
        "alias_remap": alias_remap,
        "v2_fallback_keys": sorted(v2_fallback),
        "go_only_default_keys": sorted(V2_PATH_ONLY | V2_PREFERRED),
        "excluded_node_only_keys": [
            k for k in not_consumed if k not in LEGACY_ALIASES
        ],
        "cookie_overrides": cookie_overrides,
    }
    return pairs


def _is_absolute_path(value):
    # POSIX absolute, or a Windows drive / UNC prefix (forward or back slash).
    return (
        value.startswith("/")
        or value.startswith("\\\\")
        or (len(value) >= 2 and value[1] == ":")
    )


def _bounded_read(path, max_bytes, label):
    """Read a regular file up to max_bytes based on the OPEN fd, never on a
    prior stat (which a racing writer could grow). Closes the fd in all paths.

    O_NOFOLLOW / O_NONBLOCK are used where the platform provides them, to
    refuse a symlink swap or a FIFO open; the if lag on platforms without them."""
    flags = os.O_RDONLY
    flags |= getattr(os, "O_NOFOLLOW", 0)
    flags |= getattr(os, "O_NONBLOCK", 0)
    try:
        fd = os.open(path, flags)
    except OSError:
        raise AdaptError("%s: cannot open" % label)
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise AdaptError("%s: not a regular file" % label)
        if st.st_size > max_bytes:
            raise AdaptError("%s: exceeds %d byte limit" % (label, max_bytes))
        chunks = []
        remaining = max_bytes + 1
        while remaining > 0:
            chunk = os.read(fd, min(remaining, 1 << 16))
            if not chunk:
                break
            chunks.append(chunk)
            remaining -= len(chunk)
        data = b"".join(chunks)
    except OSError:
        raise AdaptError("%s: cannot read" % label)
    finally:
        os.close(fd)
    if len(data) > max_bytes:
        raise AdaptError("%s: exceeds %d byte limit" % (label, max_bytes))
    try:
        return data.decode("utf-8")
    except UnicodeDecodeError:
        raise AdaptError("%s: not valid UTF-8" % label)


def _read_text(path, label, max_bytes):
    return _bounded_read(path, max_bytes, label)


def _cookie_override_report(key, value, v1_root, v2_root):
    """Classify a cookie override path without ever returning its value.

    This is an INTERMEDIATE classification only: the staged override value is
    never a guaranteed final runtime input. yt-dlp may rewrite a cookie jar in
    place, so an absolute Node source path must NOT be installed as the live
    override. The parent stages the needed files into the Go-owned `.cookies`
    namespace and remaps the staged env opaquely before install. Hence
    `final_input_safe` is always False here.

    - absolute source path (e.g. /opt/rhinzero/.cookies/x.txt): the live Node
      input; classified source-only and validated to exist.
    - relative path (e.g. .cookies/x.txt): would resolve under the Go root, but
      the parent still remaps it. Existence is reported (checked under v2 then
      v1) but not fatal -- staging may happen after the adapter runs.
    """
    if _is_absolute_path(value):
        exists = os.path.isfile(value)
        if not exists:
            raise AdaptError("env %s: absolute cookie path does not exist" % key)
        return {"key": key, "form": "absolute-source-only", "exists": True,
                "final_input_safe": False}
    if os.path.isfile(os.path.join(v2_root, value)):
        return {"key": key, "form": "relative-target", "exists": True,
                "resolved_under": "v2", "final_input_safe": False}
    if os.path.isfile(os.path.join(v1_root, value)):
        return {"key": key, "form": "relative-target", "exists": True,
                "resolved_under": "v1", "final_input_safe": False}
    return {"key": key, "form": "relative-target", "exists": False,
            "resolved_under": None, "final_input_safe": False}


def render_env(pairs):
    lines = [
        "# Generated by deploy/adapt_v1.py from Node v1 operator inputs.",
        "# Opaque operator/provider settings -- do not commit.",
        "",
    ]
    for key, val in pairs:
        lines.append("%s=%s" % (key, _quote_env(val)))
    return "\n".join(lines) + "\n"


# ---------------------------------------------------------------------------
# config build
# ---------------------------------------------------------------------------

def _transform_prefix(cfg, report):
    """Map v1 cfg.prefix -> v2 cfg.prefixes per helpers/utils.js getConfiguredPrefixes:

    - blank/absent -> v1 defaults [".", "!", "?", "#", "/"]
    - "all"  -> any-symbol mode (NULL in v1). Go has no consumer for this yet:
                reject loudly until an explicit mode is wired; do not claim it.
    - "none" -> no prefix ([]).
    - else   -> the SET OF SINGLE CHARACTERS (split, drop blanks, dedupe).
    """
    if "prefix" not in cfg:
        return
    p = cfg.pop("prefix")
    if p is None:
        # Explicit unset -> keep v2's value if it exists, else no prefixes.
        return
    if isinstance(p, list):
        raise AdaptError("cfg.prefix: expected a string, got an array")
    if not isinstance(p, str):
        raise AdaptError("cfg.prefix: unsupported type")

    raw = p.strip()
    if raw == "":
        cfg["prefixes"] = list(DEFAULT_PREFIXES)
        report.append("cfg.prefix: blank -> v1 default prefixes")
        return
    low = raw.lower()
    if low == "all":
        raise AdaptError(
            "cfg.prefix 'all' (any-symbol mode): Go has no consumer yet")
    if low == "none":
        cfg["prefixes"] = []
        report.append("cfg.prefix: 'none' -> no prefix")
        return
    seen = []
    for ch in raw:
        if ch and ch not in seen:
            seen.append(ch)
    cfg["prefixes"] = seen
    report.append("cfg.prefix: symbol set -> cfg.prefixes (split+dedupe)")


def _transform_affinity_tiers(cfg, report, unsupported):
    if "affinity_tiers" in cfg and cfg["affinity_tiers"] is None:
        cfg.pop("affinity_tiers")   # explicit unset -> Go default ladder
        report.append("cfg.affinity_tiers: null -> unset (Go default)")
        return
    at = cfg.get("affinity_tiers")
    if at is None:
        return
    if not isinstance(at, dict):
        raise AdaptError("cfg.affinity_tiers: not an object")
    converted = {}
    for name, tier in at.items():
        if isinstance(tier, bool):
            raise AdaptError("cfg.affinity_tiers.%s: unsupported type" % name)
        if isinstance(tier, int):
            converted[name] = tier
            continue
        if not isinstance(tier, dict):
            raise AdaptError("cfg.affinity_tiers.%s: unsupported type" % name)
        if "xpReq" not in tier:
            raise AdaptError("cfg.affinity_tiers.%s: missing xpReq" % name)
        xp = tier["xpReq"]
        if isinstance(xp, bool) or not isinstance(xp, int):
            raise AdaptError("cfg.affinity_tiers.%s.xpReq: not an integer" % name)
        if xp < 0:
            raise AdaptError("cfg.affinity_tiers.%s.xpReq: negative" % name)
        converted[name] = xp
        dropped = sorted(set(tier) - {"xpReq"})
        for field in dropped:
            unsupported.append(
                {"key": "cfg.affinity_tiers.%s.%s" % (name, field),
                 "reason": "no v2 typed field (dropped)"}
            )
    cfg["affinity_tiers"] = converted
    report.append("cfg.affinity_tiers.xpReq -> int map")


def _transform_ephemeral(cfg, report):
    for key in ("ephemeral", "ephemeralGroup", "ephemeralPrivate"):
        if key not in cfg:
            continue
        v = cfg[key]
        if isinstance(v, bool):
            cfg[key] = EPHEMERAL_ON_SECONDS if v else 0
            report.append("cfg.%s: bool -> seconds (%d/0)" % (key, EPHEMERAL_ON_SECONDS))
        elif isinstance(v, int):
            continue  # already a v2 duration
        elif v is None:
            cfg.pop(key)
        else:
            raise AdaptError("cfg.%s: unsupported type" % key)


def _validate_config(root):
    for key in ("botname", "botfullname", "botnickname", "ownername", "locale"):
        if key in root and not isinstance(root[key], str):
            raise AdaptError("config.%s: expected string" % key)
    if "owner" in root and not isinstance(root["owner"], list):
        raise AdaptError("config.owner: expected array")
    if "owner" in root and not all(isinstance(x, str) for x in root["owner"]):
        raise AdaptError("config.owner: expected array of strings")
    if "tts_voices" in root:
        tv = root["tts_voices"]
        if not (isinstance(tv, list) and all(isinstance(x, str) for x in tv)):
            raise AdaptError("config.tts_voices: expected array of strings")
    cfg = root["cfg"]
    if "prefixes" in cfg:
        pr = cfg["prefixes"]
        if not (isinstance(pr, list) and all(isinstance(x, str) for x in pr)):
            raise AdaptError("cfg.prefixes: expected array of strings")
    for key in ("ephemeral", "ephemeralGroup", "ephemeralPrivate"):
        if key in cfg and (isinstance(cfg[key], bool) or not isinstance(cfg[key], int)):
            raise AdaptError("cfg.%s: expected integer" % key)
    at = cfg.get("affinity_tiers")
    if at is not None and not (
        isinstance(at, dict)
        and all(isinstance(v, int) and not isinstance(v, bool) for v in at.values())
    ):
        raise AdaptError("cfg.affinity_tiers: expected map of integers")
    menu = cfg.get("menu")
    if isinstance(menu, dict) and "ownerContacts" in menu:
        if not isinstance(menu["ownerContacts"], list):
            raise AdaptError("cfg.menu.ownerContacts: expected array")


def build_config(v1, v2):
    if not isinstance(v1, dict):
        raise AdaptError("v1 config: root is not an object")
    if not isinstance(v2, dict):
        raise AdaptError("v2 config: root is not an object")

    # Deep-copy so the transforms below never mutate either source's nested
    # containers (merge shares nested references with v1/v2).
    merged = copy.deepcopy(merge(v1, v2))
    cfg = merged.get("cfg")
    if not isinstance(cfg, dict):
        raise AdaptError("cfg: not an object")

    transforms = []
    unsupported = []
    _transform_prefix(cfg, transforms)
    _transform_affinity_tiers(cfg, transforms, unsupported)
    _transform_ephemeral(cfg, transforms)
    _validate_config(merged)

    v1_cfg = v1.get("cfg") if isinstance(v1.get("cfg"), dict) else {}
    v2_cfg = v2.get("cfg") if isinstance(v2.get("cfg"), dict) else {}
    out_cfg = merged.get("cfg") if isinstance(merged.get("cfg"), dict) else {}

    # v1 source keys the adapter consumed, so they are not "unmodeled".
    handled_v1_cfg = {"prefix"}

    def _consumed(cfg_keys, known, handled):
        return sorted(k for k in cfg_keys if k in known or k in handled)

    def _not_consumed(cfg_keys, known, handled):
        return sorted(k for k in cfg_keys if k not in known and k not in handled)

    report = {
        "v1_root_keys": sorted(v1),
        "v2_root_keys": sorted(v2),
        "output_root_keys": sorted(merged),
        # Coverage: which v1 source keys map to a v2 typed field vs. which have
        # no v2 consumer (carried verbatim but inert).
        "v1_root_consumed": _consumed(v1, V2_KNOWN_ROOT, set()),
        "v1_root_not_consumed": _not_consumed(v1, V2_KNOWN_ROOT, set()),
        "v1_cfg_consumed": _consumed(v1_cfg, V2_KNOWN_CFG, handled_v1_cfg),
        "v1_cfg_not_consumed": _not_consumed(v1_cfg, V2_KNOWN_CFG, handled_v1_cfg),
        # Unknown keys preserved verbatim into the output from either source.
        "unknown_root_keys_preserved": sorted(
            k for k in merged if k not in V2_KNOWN_ROOT
        ),
        "unknown_cfg_keys_preserved": sorted(
            k for k in out_cfg if k not in V2_KNOWN_CFG
        ),
        # Keys supplied by BOTH sources: Node v1 wins (including empty/null).
        "shared_root_keys": sorted(k for k in v1 if k in v2),
        "shared_cfg_keys": sorted(k for k in v1_cfg if k in v2_cfg),
        "transforms": transforms,
        "unsupported": unsupported,
    }
    return merged, report


# ---------------------------------------------------------------------------
# I/O
# ---------------------------------------------------------------------------

def _reject_constant(token):
    # json's default parser accepts NaN/Infinity/-Infinity; a config file must
    # not carry non-finite numbers into the Go loader.
    raise AdaptError("json: non-finite number %s" % token)


def _reject_duplicate_keys(pairs):
    seen = set()
    for key, _ in pairs:
        if key in seen:
            raise AdaptError("json: duplicate key %s" % key)
        seen.add(key)
    return dict(pairs)


def _load_json_object(path, label, max_bytes):
    text = _read_text(path, label, max_bytes)
    try:
        obj = json.loads(
            text,
            parse_constant=_reject_constant,
            object_pairs_hook=_reject_duplicate_keys,
        )
    except AdaptError:
        raise
    except ValueError:
        raise AdaptError("%s: invalid JSON" % label)
    if not isinstance(obj, dict):
        raise AdaptError("%s: root is not an object" % label)
    return obj


def _inside(child, parent):
    child = os.path.realpath(child)
    parent = os.path.realpath(parent)
    return child == parent or child.startswith(parent + os.sep)


def _write_private(fd, path, text):
    """Write text to an already-open private fd.

    The mode is set with fchmod on the fd BEFORE any bytes are written, so the
    secret-bearing bytes are never visible with a wider mode (even on failure).
    On POSIX a mode refusal is fatal; the partial file is retained for review.
    """
    try:
        os.fchmod(fd, 0o600)
    except (AttributeError, OSError):
        if os.name == "posix":
            raise AdaptError("output %s: cannot enforce mode 0600"
                             % os.path.basename(path))
    if os.name == "posix" and (os.fstat(fd).st_mode & 0o777) != 0o600:
        raise AdaptError("output %s: mode 0600 not in effect"
                         % os.path.basename(path))
    data = text.encode("utf-8")
    written = 0
    while written < len(data):
        written += os.write(fd, data[written:])
    os.fsync(fd)


def write_stage(output_dir, env_text, config_obj):
    try:
        os.makedirs(output_dir, mode=0o700)
    except FileExistsError:
        raise AdaptError("output directory already exists; refusing to overwrite")
    except OSError:
        raise AdaptError("output directory: cannot create")
    if os.name == "posix":
        os.chmod(output_dir, 0o700)   # makedirs mode is umask-filtered
    files = (
        (".env", env_text),
        ("config.json", json.dumps(config_obj, indent=2, sort_keys=True) + "\n"),
    )
    for name, text in files:
        path = os.path.join(output_dir, name)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        try:
            _write_private(fd, path, text)
        finally:
            os.close(fd)
    return [".env", "config.json"]


# ---------------------------------------------------------------------------
# orchestration
# ---------------------------------------------------------------------------

def run(args):
    v1_root = args.v1_root
    v2_root = args.v2_root
    v1_env_path = os.path.join(v1_root, ".env")
    v1_cfg_path = os.path.join(v1_root, "toolkit", "set", "config.json")
    v2_env_path = os.path.join(v2_root, ".env")
    v2_cfg_path = os.path.join(v2_root, "config.json")

    if not os.path.isfile(v1_env_path):
        raise AdaptError("v1 .env: missing")
    if not os.path.isfile(v1_cfg_path):
        raise AdaptError("v1 config: missing")

    v1_env = parse_dotenv(_read_text(v1_env_path, "v1 .env", MAX_ENV_BYTES))
    v2_env_present = os.path.isfile(v2_env_path)
    v2_env = (
        parse_dotenv(_read_text(v2_env_path, "v2 .env", MAX_ENV_BYTES))
        if v2_env_present else {}
    )
    v1_cfg = _load_json_object(v1_cfg_path, "v1 config", MAX_CONFIG_BYTES)
    if os.path.isfile(v2_cfg_path):
        v2_cfg = _load_json_object(v2_cfg_path, "v2 config", MAX_CONFIG_BYTES)
    else:
        v2_cfg = {}

    env_report = {"env_v2_present": v2_env_present}
    env_pairs = build_env(v1_env, v2_env, env_report, v1_root, v2_root)
    merged_cfg, cfg_report = build_config(v1_cfg, v2_cfg)

    report = {
        "ok": True,
        "v1_root_present": True,
        "v2_root_present": os.path.isdir(v2_root),
        "env": env_report["env"],
        "config": cfg_report,
        "staged": False,
        "output_dir": None,
        "files_written": [],
    }

    if args.output and not args.dry_run:
        for root in (v1_root, v2_root):
            if _inside(args.output, root):
                raise AdaptError("output path must be outside the v1/v2 roots")
        written = write_stage(args.output, render_env(env_pairs), merged_cfg)
        report["staged"] = True
        report["output_dir"] = args.output
        report["files_written"] = written
    return report


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Stage adapted Go v2 .env/config.json from Node v1 inputs "
                    "(opaque; report is key names/presence/counts only)."
    )
    parser.add_argument("--v1-root", required=True,
                        help="Node v1 root (holds .env and toolkit/set/config.json)")
    parser.add_argument("--v2-root", required=True,
                        help="Go v2 root (holds .env and config.json; fallback)")
    parser.add_argument("--output",
                        help="new staging directory (must not exist)")
    parser.add_argument("--dry-run", action="store_true",
                        help="report only; never write, even with --output")
    args = parser.parse_args(argv)

    try:
        report = run(args)
    except AdaptError as exc:
        sys.stdout.write(json.dumps({"ok": False, "error": str(exc)}) + "\n")
        return 2
    except OSError:
        # Sanitized: never echo errno/paths/permissions detail.
        sys.stdout.write(json.dumps(
            {"ok": False, "error": "filesystem error during staging"}) + "\n")
        return 2
    sys.stdout.write(json.dumps(report, indent=2, sort_keys=True) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
