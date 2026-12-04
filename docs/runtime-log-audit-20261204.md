# Retained Rhinzero Go runtime logs — 4 December 2026

Read-only inspection, not a fix/deploy or a claim that all past defects remain
present. Times below are **WIB (UTC+7)** unless explicitly marked UTC.

## Scope and reproducible evidence

- Service: `rhinzero-go.service`; stdout goes to journal, stderr inherits it.
  No separate application file sink was found in source or the inspected
  runtime log locations. Legacy Node logs/config/data were not inspected.
- Read **all retained unit journal entries**, without `-n`, `-b` or `--since`,
  including archived journals. Initial scan had 12,041 entries; reconciliation
  at **17:42:18 WIB** had 12,042, because a memory tick arrived during inspection.
- Read all five `/var/log/syslog{,.1,.2.gz,.3.gz,.4.gz}` files serially,
  including compressed rotations. Reconciliation scanned **1,139,210 syslog
  lines**, filtering Go process/unit records and associated service-start/kernel
  records; unrelated service messages were not exported.
- Earliest matching record: **11 November 2026 22:43:06 WIB**. No Go record was
  found in `syslog.4.gz`, whose dates extend back to 1 November. The oldest
  matching record is a systemd unit warning, not proof of first installation.
- No matching bot record was found for **19–26 November**. Whether this reflects
  the bot being stopped, lost logs, or another cause is **not established**.
- Journal itself starts only **27 November 13:00:04 WIB**. Explicit journald
  limits are `SystemMaxUse=200M`, `SystemMaxFileSize=50M`,
  `MaxRetentionSec=2week`; retained syslog extends further back.
- Cross-source reconciliation keeps exact structured JSON once. Plain records
  use message + normalized process tag + UTC second; this is heuristic and can
  merge repeated identical records within a second. The resulting **13,648
  deduplicated records** are not a count of all events ever emitted.
- Final incremental check ends **4 December 17:45:52 WIB**; last entry in that
  check is **17:45:41 WIB**. Counts above remain the fixed reconciliation
  snapshot, rather than silently combining moving snapshots.

Local, sanitized evidence (approved temp, not committed):

`C:\Users\Rhin\AppData\Local\Temp\opencode\`

- `rhinzero-log-reconciled-20261204.json`: coverage, source contributions,
  deduplication method, all command outcomes, all 99 dispatch failure records,
  warning/error groups, and reconnect timeline.
- `rhinzero-full-log-retention-20261204.json`: journal storage/settings,
  retained boots and readiness at inspection.
- `rhinzero-full-log-detail-20261204.json`: unit-start/leftover-process timeline,
  scheduler drop values and `.tt` command completions.
- `rhinzero-log-unmatched-20261204.json`: associated startup/kernel lines.
- `rhinzero-log-final-check-20261204.json`: final incremental runtime check.
- Audit scripts with corresponding names remain in the same temp directory.
  Raw journal/syslog, chat contents, cookies, environment values and keys were
  not copied into this report. Known identifier/credential patterns are scrubbed
  in exported evidence; this is not a general-purpose privacy audit.

## Findings, with limits

### 1. Historical command failures, not a current failure rate

There are **99 `dispatch_failed` records**, spanning **47 error variants** and
24 command spellings. These include **42 older records** recovered only from
syslog and **57 records** in the newer journal period. Counts are records, not
unique user requests: a nested AI action and its parent can both log failure.

| Command spelling | Failure records |
| --- | ---: |
| `tt` | 21 |
| `rhin` | 19 |
| `ss` | 11 |
| `ttdl` | 10 |
| `s` | 7 |
| `waifu` | 5 |
| `yt`, `openimg` | 3 each |
| `pin`, `ig`, `safebooru`, `cekapikey` | 2 each |
| `listgc`, `smeme`, `hd`, `tiktok`, `x`, `burik`, `menu`, `pixiv_nsfw`, `broadcast`, `aipreset`, `listgroup`, `iqc` | 1 each |

The retained `command_latency` period is **27 November onward**, not the whole
archive: **799 completions** = 668 `ok`, 57 `failed`, 68 `unknown`, 6 `rejected`.
Older failures have no matching completion instrumentation. No global success
percentage is justified. `ok` also includes usage/help with refund
(`internal/dispatch/guards.go:392-419`), not necessarily a successful download.

Concrete historical errors include:

- Downloader temp paths on a read-only filesystem; subprocess failures, a
  no-effect completion, and API HTTP 429. Old `.tt`/aliases are affected; this
  is not evidence that today's `.tt` fails or that a particular cookie is bad.
- `.rhin`: provider JSON decode failure, timeouts, and recipient JIDs carrying a
  device part. Four newer `.rhin` failures share that send error; four additional
  `guard_reply_failed` warnings record it. There are also four earlier `.rhin`
  send failures. No recurrence test was performed on the current build.
- `.ss`: encoder timeouts, sticker size/complexity bounds and a missing binary
  in an older runtime. Input bounds being enforced are not automatically bugs.
- Provider/DNS/HTTP failures: Waifu, Pixiv, Openverse, image edit, IQC, HD,
  key checker and WhatsApp group-list 429. Logs identify returned errors, not
  their full root causes or whether later releases resolved them.

Latest dispatch failure records, all **before the current runtime start**:

| WIB time | Command | Recorded error |
| --- | --- | --- |
| 3 Dec 23:45:51 | `x` | Outbound video payload signature not recognized |
| 3 Dec 23:45:52 | `rhin` | Nested download action returned the same error |
| 4 Dec 02:46:27 | `listgroup` | WhatsApp group-list HTTP/status 429 |
| 4 Dec 03:37:17 | `burik` | Decoded image dimensions exceed safety limit |

These are evidence of historical outcomes, not a diagnosis that all four
remain broken. No fixes, provider probes or device replays were performed.

### 2. WhatsApp transport and receipt history

- **404** error records say a retry receipt refers to a message not found.
  These are not 404 failed commands or proof of 404 lost deliveries.
- **85** `wa_disconnected` records; 84 are followed by `wa_connected` before
  the next recorded shutdown/terminal event (maximum such gap **16.531s**).
  One on **2 Dec 20:50:48 WIB** is followed first by shutdown at **21:39:45 WIB**.
  Logs do not establish the user-visible availability during that gap.
- **31** participant/device-list mismatch warnings, including warnings that
  some devices may not have received a send. Device-level impact is unverified.
- **47 structured decrypt-failure warnings**, **129 unavailable-message
  warnings**, **11 identity-retry warnings**, and **7 app-state sync errors**.
  These are transport/history categories, not proof of command-specific defects.

### 3. Startup/process/resource history

- Initial **11 November** unit setup has a misplaced `StartLimitIntervalSec`,
  missing runtime-directory/mount namespace failures, and preflight store-open
  failures. This is deployment history, not evidence of today's broken DB.
- **1 Dec 20:46–20:47 WIB**: startup retries fail with permission denied on a
  preflight working directory, followed by the start-rate limit.
- **18** leftover `yt-dlp` process warnings at service starts, most recently
  **4 Dec 15:06:42 WIB**. No yt-dlp/gallery-dl/FFmpeg/ffprobe/cwebp processes were
  present at the later process snapshot. Cause and whether the processes were
  alive versus defunct at those past starts were not established; no kill done.
- **53** `scheduler_jobs_dropped` warnings: **52 have `dropped_total=0`**, one
  shutdown on 27 November has `dropped_total=40`. The event name alone does not
  mean every shutdown lost jobs (`internal/app/scheduler.go:164-189`).
- **3,910** old-inbound warnings are explicitly `before_process_after` cutoff
  rejections, not 3,910 failed new commands.
- A kernel **page allocation failure** associated with the Go service appears
  on **12 November 09:04:43 WIB**. A separate preflight process was killed with
  SIGKILL on 11 November. Neither proves an OOM kill. No panic, Go runtime fatal,
  explicit OOM-killer, DB-corruption or disk-full signature was found in the
  service-associated records scanned. This is not a whole-host kernel audit.

## Current runtime, verified separately

At **4 Dec 17:45:52 WIB**:

- `68d558ff912a`, active/running, `NRestarts=0` for this service invocation;
  this counter does not erase historical failed starts.
- `/readyz`: ready **6/6**, zero failed/warning checks; WhatsApp check passed.
- Since the current start at **17:11:27 WIB**: 28 journal entries, 25 structured
  INFO records, **no structured WARN/ERROR**. Five `command_latency` records:
  two `.tt`, three `.set`, all `ok`.
- `.tt` completions at **17:22:28** (14.740s) and **17:23:12** (12.168s), both
  `ok`, agree with the operator's report. Across the newer instrumented window,
  `.tt` has 33 `ok` and 4 `failed`; this is not an all-time `.tt` tally.

## What these logs cannot answer

`internal/app/runtime.go:603-615` logs inbound command metadata, not message
body. `internal/dispatch/guards.go:496-519` logs completion outcome/duration.
`internal/download` and the resolver chain at
`internal/commands/downloader_cmds.go:440-609` do not log the successful resolver,
URL, proxy/cookie usage or output media kind. Therefore no video/photo claim,
cookie diagnosis, resolver claim or phone-rendering proof follows from `.tt ok`.

Inspection only: no production state/config changes, restart, deployment,
cookie access, DB query, dependency install or load test. Code/file-log coverage
was checked by a read-only explorer and spot-checked by the parent; no tests
were needed for source/log inspection. Unresolved historical failures and the
19–26 November gap remain evidence gaps, not silently fixed issues.

## Follow-up: which findings were actually addressed?

Read-only source/history reconciliation after the log audit; no test reruns.
HEAD `b650813` has no runtime code changes beyond deployed `68d558f`.

- **Unresolved mechanism, not a reproduced current failure:** the device-part
  recipient error still has a matching path. `internal/wa/send.go:879` passes
  raw `to` to whatsmeow; `ToNonAD()` is used only for the error text at line881.
  The 17 Nov ledger already identified this; no subsequent normalization fix
  was found. Current inbound occurrence remains unverified.
- **Unresolved diagnostic gap:** successful downloader resolver, content class
  and transport/auth mode are not recorded. `dispatch_failed` also omits the
  message ID, while `inbound`/`command_latency` contain it. Do not fix this by
  logging raw URLs, cookie jars or subprocess stderr.
- **Privacy gap still present:** a retained slow-node warning contains a raw
  WhatsApp node with a nonempty name attribute (confirmed by boolean/count-only
  journal probe; no names exported here). `waLogger.Warnf` forwards the formatted
  string at `internal/wa/client.go:73`; `observability.RedactString` masks known
  phone/token patterns, not protocol-node name attributes. Source blame shows
  no targeted change since the original logging adapter/redactor.
- **`.x` payload remains unexplained:** the signature guard should remain. The
  yt-dlp single-video path sends the finished bytes via `SendVideo` at
  `internal/commands/downloader_cmds.go:725`, unlike the gallery normalization
  path. No fix after the 3 Dec error was found, but retained logs cannot identify
  the returned format/bytes or establish the actual root cause.
- **Leftover processes were partly addressed, not never touched:** process-tree
  cancellation already exists (`internal/proctree/proctree.go:19-28`, applied
  by downloader `runners.go:669`), but warnings continued afterward. No targeted
  post-warning fix was found; past live-versus-defunct state is unknown.
- **Addressed:** preflight staging permissions (`da81769`, `prepare` creates
  `.updates`0711 and refuses non-traversable staging); Waifu adds nekos.life
  fallback (`2e7ee34`); group-list 429 cooldown/coalescing (`30bbc11`); `.burik`
  input bounds and actual degradation rewrite (`eea3834`, follow-up `abf4424`).
  All are ancestors of the deployed runtime. Existing tests/ledger and later
  `ok` records support the group-list/burik changes, not every device outcome.
- **Deliberate semantics:** queued scheduler callbacks are dropped on cancel,
  explicitly covered by `TestSchedulerCancelDropsEveryQueuedJob`. The count40
  is one historical shutdown, not evidence of repeated current loss.

For the operator's per-platform proxy/cookie correction, controlled historical
tests and current upstream guidance are reconciled separately in
`docs/downloader-proxy-cookie-patterns-20261204.md`. The global proxy activation
was not justified by a per-platform matrix; no change to it was made here.
