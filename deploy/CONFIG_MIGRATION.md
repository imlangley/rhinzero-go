# Config & Env Migration — Node v1 → Go v2 (staging adapter)

Companion to `UPDATE_RUNBOOK.md`. This document describes `deploy/adapt_v1.py`,
a **bounded, standard-library Python 3** tool that adapts the operator's live
**Node v1** inputs (`.env`, `toolkit/set/config.json`) into a staged Go v2
`.env` and `config.json`. It **never** copies databases, WhatsApp sessions or
cookies, and it never touches the running Go release's auth/data.

The parent session owns the actual staging, Go loader verification, backup and
cutover. This adapter stops at producing an inspectable staging directory.

## Names and direction of the update (read first)

Terminology from the operator clarification (2026-11-13):

| Name | Where | Role |
| --- | --- | --- |
| **Node v1** | `../rhinzero` locally; `/opt/rhinzero` on the VPS | Authoritative **latest** operator/provider inputs: `.env`, config, API keys, cookies. Never replaced by local templates. |
| **Old Go release** | `/opt/rhinzero-go` on the VPS (already running under `rhinzero-go.service`) | Updated **in place**. No initial cutover, no re-pairing; its WhatsApp session/auth paths are preserved. |

This is therefore an **in-place update of the existing Go install**, not the
historical Node → Go cutover in `CUTOVER_RUNBOOK.md`. The adapter's job is to
carry the newest Node operator/provider settings forward while leaving the Go
installation's own session identity, auth paths and database untouched.

### Confirmed live state (read-only VPS probe)

- The only cookie filename shared between the Node and Go installs is
  `instagram-cookies.txt`, and the prior probe observed only the **same size and
  mtime** — that does **not** prove byte equality. Have the parent confirm the
  bytes (or simply not re-copy) before relying on it.
- The Go database is AHEAD of Node (`131` profiles vs `130`; `884` tx /
  `247` messages; schema `1`). **Never import the Node database** — keep the
  Go DB and let the new binary run versioned schema migrations.
- Node v1 config source of truth: `/opt/rhinzero/toolkit/set/config.json`.
- Cookie files may be staged separately by the parent (see below); this adapter
  does not touch them.



## Why adapt instead of copy

Node v1 and Go v2 do not share the same typed schema:

| Input | v1 shape | v2 typed contract (`internal/config`) |
| --- | --- | --- |
| command prefix | `cfg.prefix` (string) | `cfg.prefixes` (`[]string`) |
| affinity tiers | `cfg.affinity_tiers.*.xpReq` (object) | `map[string]int` |
| ephemeral | `cfg.ephemeral*` (bool) | `int` seconds (`86400`/`0`), `1`/`-1`/`0` tri-state |
| session env | `ZAPO_SESSION_ID`, `ZAPO_MAX_RECONNECT` | `WA_SESSION_ID`, `WA_MAX_RECONNECT` |

`cfg.prefix` is not a literal string: per `helpers/utils.js` `getConfiguredPrefixes`
it is a **set of single-character symbols** (`".!?#/"` → `[".","!","?","#","/"]`),
blank means the v1 defaults `[".","!","?","#","/"]`, `"none"` means no prefix, and
`"all"` means any-symbol (v1 returns `null`). Go v2 consumes `cfg.prefixes []string`
(`internal/app/runtime.go` → `ingest.Normalize`), where an empty list means no
prefix, with no any-symbol mode. The adapter therefore splits/dedupes the symbol
set, expands blank to the v1 defaults, maps `"none"` to `[]`, and **rejects
`"all"` loudly** (no Go consumer until an explicit mode is wired — it is not
claimed as supported).

A blind copy would either fail the Go loader or silently re-enable/disable
features. `internal/config/file.go` also preserves unknown keys, so the adapter
must preserve them from **both** sources.

## Usage

```bash
# Report only (no writes). Always safe; prints key names/presence/counts.
python3 deploy/adapt_v1.py \
  --v1-root /opt/rhinzero \
  --v2-root /opt/rhinzero-go \
  --dry-run

# Stage into a NEW directory (must not exist; must be outside both roots).
python3 deploy/adapt_v1.py \
  --v1-root /opt/rhinzero \
  --v2-root /opt/rhinzero-go \
  --output /opt/rhinzero-go-stage-$(date +%Y%m%d-%H%M%S)
```

- `--output` is required to write anything; absent → report only, no writes.
- `--dry-run` never writes even when `--output` is given.
- The script reads `--v1-root/.env` and `--v1-root/toolkit/set/config.json`
  (must both exist) and `--v2-root/.env` + `config.json` (optional fallback).

## What it reads and writes

Reads, opaquely, only:

- v1 `.env` and `toolkit/set/config.json` (source of provider/operator values)
- v2 `.env` and `config.json` (v2-only defaults / fallback)

Writes, only inside a fresh `--output` directory, mode `0600`:

- `.env` — the adapted, allowlisted env subset
- `config.json` — the merged, transformed Go config

It never reads `.auth`, `.cookies`, any database, or the process environment
beyond its arguments. No shell is invoked and `.env` is **never** `source`d:
values are parsed with the same rules as `internal/config/dotenv.go`
(optional `export `, `#` comments, single-quote literal, double-quote escapes
for `\\ \" \n \t`) and `${VAR}` is **not** interpolated.

## Reporting contract (secret-safe)

The JSON report contains **key names, presence, mapping and counts only**:
output key names, node-only excluded key names, alias remaps (`from`/`to` key
names), v2 fallback key names, config transform descriptions, unmodeled key
names and an unsupported key list. It never prints a value, URL, phone number,
secret, or any parsed payload. Full paths are not treated as secret but payload
values are never logged.

### Source → target coverage (key-only)

The report answers "what happened to each v1 source key?" without any value:

- env: `v1_keys_consumed` (mapped to a typed key), `v1_keys_not_consumed`
  (node-only, dropped and listed), `alias_seen`/`alias_remap`, `output_keys`,
  `v2_fallback_keys`.
- config: `v1_root_consumed` / `v1_root_not_consumed` and
  `v1_cfg_consumed` / `v1_cfg_not_consumed` (a v2 typed field exists vs. none),
  `unknown_root_keys_preserved` / `unknown_cfg_keys_preserved` (carried verbatim
  from **either** source), `shared_root_keys` / `shared_cfg_keys` (supplied by
  both sources; Node v1 wins), `transforms`, and `unsupported`.

Typed coverage is exactly that — a **typed field exists**, not a proven runtime
consumer (see config rule 5).


## env adaptation rules

- Only keys in the typed allowlist (`internal/config/env.go`) can appear in the
  output; nothing is invented.
- Node-only vars (e.g. `AI_PEL`, `R2_ENABLED`, `WA_MESSAGE_STORE_*`) are
  **excluded**, not carried. They are listed by name under
  `excluded_node_only_keys`.
- Legacy aliases the Go loader still reads are remapped onto the canonical key
  (`ZAPO_SESSION_ID → WA_SESSION_ID`, `ZAPO_MAX_RECONNECT → WA_MAX_RECONNECT`)
  and never emitted under the old name.
- v2 session identity and deployment values are **preserved** and never taken
  from Node: `WA_SESSION_ID`, `WA_PHONE_NUMBER`, `PORT`, `ENV_MODE`,
  `TEMP_ROOT`, `STRICT_PREFLIGHT`, `GO_MEM_LIMIT`. When the Go install has no
  value, the key is **omitted** so the Go loader default ("default" session,
  etc.) applies — the Node value is never borrowed. This is the no-re-pair
  guarantee: the existing Go linked-device session is untouched.
- Auth/QR paths (`WA_AUTH_DIR`, `WA_QR_PNG_PATH`) come from v2 or are omitted;
  the Node path is never carried (it points at the old session directory).
- Provider/operator keys: a non-empty v1 value wins; otherwise the v2 value is
  used as fallback. A blank Node value never downgrades a configured non-empty
  v2 secret value.
- `RHIN_API_KEY` is a separate provider credential from `XTERM_API_KEY`: the AI
  gateway uses `RHIN_API_KEY`, while XTerm/Termai TTS+search use `XTERM_API_KEY`
  or the `config.json` `api.xterm.key` fallback (see `internal/commands/util_cmds.go`).
  There is **no** `RHIN_API_KEY` fallback from `api.xterm.key`. The adapter does
  not fabricate an env key in either case.
- Cookie override paths `YTDLP_COOKIES` and `GALLERY_DL_COOKIES`, and the relay
  URL `XTERM_API_URL`, are part of the Go env contract and are carried when the
  Node source sets them (v1 also honors both cookie overrides). Values are paths
  or URLs and appear in the report as key names only.
- **Cookie override path mapping (intermediate only).** Node's `YTDLP_COOKIES` /
  `GALLERY_DL_COOKIES` point at Node source paths. The staged value is **never a
  safe final runtime input**: yt-dlp may rewrite a cookie jar in place, so an
  emitted absolute Node source path must NOT be installed as the live override.
  The parent stages the needed files into the Go-owned `.cookies` namespace and
  **remaps the staged env opaquely** before install (no value in the report).
  The adapter only classifies each override under `cookie_overrides` (key name
  only), and `final_input_safe` is always `false`:
  - absolute source path (e.g. `/opt/rhinzero/.cookies/...`) → labelled
    `absolute-source-only`, validated to exist; source-only, never the final
    runtime path.
  - relative path (e.g. `.cookies/x.txt`) → `relative-target`; the Go runner
    would anchor it under `/opt/rhinzero-go`, but the parent still remaps it.
    Existence is reported (`resolved_under` = `v1`/`v2`) but is **not** fatal,
    since staging may happen after the adapter runs.
  The path value itself is never printed.

## config adaptation rules

1. Recursively merge Node v1 onto v2. Node v1 is the operator's authoritative
   source: a key v1 explicitly supplies **wins, including empty values** — an
   empty `owner` list means owners were revoked, empty `prefixes`, removed
   contacts, a blank `botname` are real operator decisions and are **not**
   replaced by stale Go values. v2 contributes keys v1 does not mention
   (Go-only fields), which are preserved. An explicit v1 `null` is preserved
   verbatim for unknown keys (passthrough); for typed fields that support an
   unset state (e.g. `ephemeralPrivate`, `affinity_tiers`) a `null` means unset
   and the key is removed so the Go default applies. Unknown keys from **both**
   sources are preserved. The merge deep-copies nested containers before
   transforms, so neither source is mutated in memory.
2. Transform typed fields:
   - `cfg.prefix` → `cfg.prefixes` (`[]string`): split the string into its set of
     single-character symbols and dedupe; blank → the v1 defaults
     `[".","!","?","#","/"]`; `"none"` → `[]`; **`"all"` is rejected loudly**
     (no Go consumer for any-symbol mode yet). An explicit `null` keeps the v2
     value. This mirrors `helpers/utils.js` `getConfiguredPrefixes`.
   - `cfg.affinity_tiers.*` (objects with numeric `xpReq`) → `map[string]int`.
     Non-numeric/negative `xpReq` fails loud; extra per-tier fields are dropped
     and reported by key name. Explicit `null` → unset (Go default ladder).
   - `cfg.ephemeral` / `cfg.ephemeralGroup` / `cfg.ephemeralPrivate` booleans →
     `86400`/`0` (Go's 24h policy). Explicit `null` is unset (dropped).
3. Keep array shapes v2 supports (e.g. `cfg.menu.ownerContacts`); root identity
   and owner fields (`owner`, `botname`, `botfullname`, `botnickname`,
   `ownername`) are preserved verbatim. `tts_voices` is a typed v2 root field
   (`internal/config/file.go`) and must be an array of strings.
4. Validate types/bounds structurally before writing and fail loud on corrupt or
   ambiguous input: invalid/missing v1 config raises without erasing the source;
   unsupported/ambiguous required transforms abort the run (exit 2). Reads are
   bounded (`1 MiB` per `.env`, `4 MiB` per `config.json`); duplicate JSON keys
   and non-finite numbers are rejected at the parse boundary.
5. **Typed coverage ≠ live consumer.** The `*_consumed` lists only mean a v2
   *typed field* exists for the key (so the Go loader will not drop it into
   extras). They do **not** prove a runtime code path reads it. Confirm actual
   consumers in `internal/**` for any key the operator depends on.

## Cookie contract (staged by the parent, not this adapter)

**Out of scope for `adapt_v1.py`**: it never reads, stages or copies cookie
files. Per `UPDATE_RUNBOOK.md` §"Adapt the latest Node inputs", the parent
stages cookie files separately while the service is stopped. The exact Go-side
contract (from `internal/download/cookies.go` and `internal/app/app.go`):

- Go reads a `.cookies` directory **relative to the process working directory**,
  which the systemd unit fixes at `/opt/rhinzero-go` (no cookie-dir config
  exists). So the target is `/opt/rhinzero-go/.cookies`.
- Hand-maintained per-provider files, joined by host (Netscape format, mode
  `0600`):
  `tiktok-cookies.txt`, `instagram-cookies.txt`, `reddit-cookies.txt`,
  `x-cookies.txt`, `pinterest-cookies.txt`, `vimeo-cookies.txt`,
  `facebook-cookies.txt`.
- Merged yt-dlp exports read for the provider sync: `cookies-active.txt`,
  `cookies.txt` (newest mtime first).
- On each run Go regenerates `instagram-`, `reddit-`, `x-cookies.txt` from the
  merged exports, but **never** downgrades a provider file that holds a login
  row. Login-session files therefore must be staged as-is.
- Overrides: env `YTDLP_COOKIES` / `GALLERY_DL_COOKIES` point at an explicit
  file and take precedence over the `.cookies` directory lookup. Because yt-dlp
  may rewrite a cookie jar in place, the parent must stage both override files
  into the Go-owned `.cookies` namespace and **remap the staged env** to those
  Go-owned paths before install — never leave an absolute Node source path as
  the final runtime override.

Parent checklist (names only, never print contents): read the Node v1 cookie
directory, copy the needed files (including any override-jar files) into the
stopped `/opt/rhinzero-go/.cookies`, set mode `0600` and restrictive directory
perms, skip byte-identical files, record file names/counts only, and remap the
staged `YTDLP_COOKIES`/`GALLERY_DL_COOKIES` env values to the Go-owned paths.
Never mirror, prune or delete either cookie directory.

## Safety guarantees

- Never overwrites a source tree or the live target: writes only into a new,
  unique, non-existent `--output` directory located outside both roots.
- Never copies or reimports databases or WhatsApp sessions: post-cutover Go data
  survives untouched. A fixture test asserts byte-identical v1/v2 `.auth` and
  `.cookies` files after a staging run.
- Reads are bounded by an explicit byte cap enforced on the **open file
  descriptor** (`O_NOFOLLOW`/`O_NONBLOCK` where available; regular-file check
  via `fstat`), not judged from a prior `stat` — so a file that grows mid-read
  is still stopped. Sizes: `1 MiB` per `.env`, `4 MiB` per `config.json`. A
  filesystem error during staging is reported **sanitized** (no errno, path or
  permission detail) so no data leaks into the report.
- Staged files get their mode from `fchmod(fd, 0600)` **before** any bytes are
  written and are `fsync`ed; on POSIX a mode that cannot be enforced is a hard
  failure (no secret byte is written under a wider mode), and the output
  directory itself is created/`chmod`ed `0700` pre-write.
- The Node `.env` is parsed, not executed.

## Verification

```bash
python -m unittest discover -s deploy -p test_adapt_v1.py
```

Fixtures are fabricated and public-safe. Tests cover: dotenv parser parity,
no interpolation, env precedence and alias remap, Go session identity never
borrowed from Node (default preserved), v2-preserved identity/ports,
node-only exclusion, config transform + unknown-key preservation, prefix
symbol-set split/dedupe + blank-default-expansion + `none` + `all` rejection,
empty-v1 operator values (owner revocation / blank greeting / removed contacts)
winning over stale Go, unknown-null passthrough (root extra + nested provider),
typed null unset (`ephemeralPrivate`, `affinity_tiers`), deep-copy leaving
source dicts unmutated, typed `tts_voices`, bounded-read rejection (including a
file that grows after a valid stat and a non-regular file), duplicate/non-finite
JSON rejection, sanitized OS error, POSIX mode refusal before any secret write,
secret non-leak of the report, loud failure on corrupt/ambiguous input,
output-directory guards, dry-run non-write, and no DB/session mutation.

After staging, the parent verifies the staged JSON with the Go loader and runs
the stamped binary's `-check` inside the isolated stage (see
`UPDATE_RUNBOOK.md`), then performs the stopped-service backup/swap.
