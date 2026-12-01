# Existing Rhinzero-Go release update

This is **not** the initial Node-to-Go cutover in `CUTOVER_RUNBOOK.md`.

## Names and source of truth

- **Node Rhinzero v1:** local sibling `../rhinzero`; installed on the VPS at
  `/opt/rhinzero`. The operator identifies the VPS copy as the latest source of
  `.env`, config, API keys, cookies and other operator/provider inputs.
- **Old Go release:** `/opt/rhinzero-go`, already running under
  `rhinzero-go.service`. Update this installation in place. Do not replace its
  WhatsApp session with Node credentials or pair again.
- **Current Go app database:** contains post-cutover activity. Importing the
  older Node profile/transaction/history snapshot over it would lose updates.
  Preserve it and let versioned Go schema migrations run. Reconcile conflicts
  separately rather than rerunning the initial import command.

## Gates before changing the running release

1. Finish the selected release batch and its tests, reconcile its writers and
   required dependencies, and review the exact diff. Unrelated lanes may continue
   in their own checkout; do not package their work in this release candidate.
2. Pass formatting, build, vet, full shuffled tests, lint, Linux race and native
   dependencies where available. Report every skip and device-only limitation.
3. Commit reviewed code/docs, push without force and verify the remote commit.
   Build a version-stamped Linux artifact from that exact commit; record SHA-256.
   Do not include `.env`, live config, `.auth`, `.cookies`, or operator files in
   the source/archive/build artifact.
4. Inspect the actual systemd unit, runtime state, install paths and disk space.
   Verify Node is inactive; never run two bot processes for the same number.
   Check `ExecStartPre` too: isolate any `-check` probe's CWD, env/config, auth
   and temp paths. Keep the real `ExecStart` operator inputs unchanged; a staged
   probe CWD must be writable by the service user, including the old binary's
   fixed-name scratch files needed for rollback verification.
5. Use an isolated source/test directory, without live env or auth, for Linux
   tests. Bound its CPU/memory/concurrency so verification cannot starve the bot.

## Incremental delivery

- Release the smallest complete, independently testable change; do not wait for
  every parity item. Keep dependent runtime/config/schema changes in one batch.
- Start each candidate from the verified remote `main` in an isolated branch and
  worktree. Never publish the shared dirty checkout or silently include historical
  recovery branches with unrelated commits.
- Commit and push the reviewed batch through a PR to `main`. Merge only after
  independent review and the candidate's required checks pass. Build the exact
  merged commit, then update the existing Go installation using the steps below.
- Deploy one batch at a time. Back up each update and verify the running commit,
  readiness, WA connection and relevant behavior before promoting another batch.
- Preserve current Go config/env/cookies on code-only updates. Adapt Node inputs
  only when the selected feature needs them, without resetting Go DB/session or
  replaying a stale Node ledger. Device-only claims remain pending until checked.

## Reusable binary upload/update

`update.ps1` uses PowerShell 7, installed `ssh`/`scp` and Go locally, plus Python
3 standard library on the remote Linux host. It does not install dependencies.

1. Copy `deploy/update.example.json` to `deploy/update.local.json`. Set the actual
   SSH target, identity path, install directory, Go/Node unit names and local
   readiness URL. Keep this config private and git-ignored; never put credentials
   in the template. Host keys must already be trusted in OpenSSH `known_hosts`.
2. Fetch `origin/main`, fast-forward the local branch and keep tracked source
   clean. The tool requires `HEAD` to match the locally fetched `origin/main`.
3. Run `pwsh -NoProfile -File deploy/update.ps1 -DryRun` to inspect the plan.
   This runs local validation only, without build or network access.
4. Run `pwsh -NoProfile -File deploy/update.ps1` to build a stamped Linux/amd64
    binary and upload only that binary to a unique file in the private `.updates`
    directory.
   The remote SHA-256 must match. This mode does not stop or start any service.
5. Use `pwsh -NoProfile -File deploy/update.ps1 -Apply` only for an authorized
   live update. It uploads again, requires Go active and Node inactive, verifies
   the effective install paths, stops Go, verifies exit, backs up the stopped
    state, then swaps the binary and updates only `WA_PROCESS_AFTER_MS` opaquely
    in the loaded operator env files. It starts Go once and verifies readiness,
    commit, hashes, effective cutoff and database integrity.

The tool targets the existing root-managed systemd install with binary
`<remoteDir>/rhinzero` and state under that directory. External auth/database or
operator state paths require a reviewed manual update. Temporary/cache files,
old backups and old staging are not copied into the new backup. Current DB/WAL,
config, env, cookies and systemd unit/drop-ins are preserved before replacement.
An exclusive Linux lock refuses overlapping updates. The tool assumes a trusted
operator and host; it is not a sandbox against a compromised local service user.

If a mutation fails or SSH disconnects, do not rerun blindly. Inspect the named
stage/backup and actual service state first. A preflight failure leaves the
service untouched. A failure after a verified stop but before start leaves Go
stopped; a failed stop/start command can have an unknown outcome. A failure after
start means started but unverified. There is no
automatic rollback, database restore, Node start or backup pruning.

Offline checks (fixtures only, no SSH or live data):

```powershell
pwsh -NoProfile -File deploy/test_update.ps1
py -m unittest discover -s deploy -p test_update_remote.py
```

## Adapt the latest Node inputs without disclosing secrets

1. Run the staged adapter described in `CONFIG_MIGRATION.md` on the VPS. It reads
   values opaquely and reports only key names/presence/transformations. Do not
   print the input/output `.env`, config JSON, cookie rows or secret hashes.
2. Source Node operator/provider settings from its live installation, not repo
   templates. Convert prefixes, affinity thresholds and ephemeral settings to
   Go's typed contract. Preserve unknown JSON keys and fail on corrupt input.
   An explicitly supplied empty Node config field remains empty; it can revoke
   stale Go operator settings. Keep the existing Go session defaults/identity,
   never fill missing Go session values from Node's session configuration.
3. Preserve Go-only session/auth paths, existing linked device and deployment
   settings. Map legacy env names only when the Go runtime really consumes them;
   do not silently retain a Node flag as an apparently active Go feature.
4. Stage needed Node cookie files in their existing Netscape format at Go's
   `.cookies` path, retain file names and restrictive permissions. Never mirror,
   prune or delete either cookie directory. Back up each target before replacing
   it; skip byte-identical files and record names/counts only. Explicit
   `YTDLP_COOKIES`/`GALLERY_DL_COOKIES` values are intermediate source hints:
   remap both to Go-owned staged jars before installation so the running
   downloader never rewrites `/opt/rhinzero` jars.
5. Validate staged JSON with the Go loader and run the stamped binary's `-check`
   **inside the isolated stage** with explicit env/config paths and media tool
   PATH. This mode must not connect/pair WhatsApp. It performs temporary store IO
   and must not run against the live auth directory.
   This validates a scratch database only; it does not migrate or verify the
   current operational database snapshot.

## One stopped-service update

1. Make a unique private backup directory. Retain the old binary, config, env,
   cookie files, systemd unit and existing Go auth/app-data state. While stopped,
   preserve SQLite files plus any WAL/SHM sidecars as a consistent set.
2. Stop only `rhinzero-go.service`; prove its main process exited. Confirm the
   Node service is still inactive. Do not stop unrelated services or delete PM2
   definitions/session files.
3. Finalize backups, then atomically replace the Go binary and reviewed staged
   env/config/cookie inputs. Keep source Node files unchanged. Set correct
   ownership, secret files mode `0600`, directories appropriately restricted.
4. Start the existing Go service once. Verify exact `-version`/checksum,
   service state/restart count, readiness, WA connection, logs and schema version.
   Check preserved app row counts/invariants against the stopped backup before
   interpreting later legitimate activity as a mismatch.
5. Verify an owner text reply and relevant media/menu/quote behavior on a device.
   Health and send ACK alone are not client-rendering evidence. If the operator
   must perform a device step, give concrete commands and record it as pending.

## Failure / rollback

- For a faulty Go update, prefer the retained old **Go binary**, not starting
  Node v1. Preserve the failed release/config/state for diagnosis.
- Stop the Go service before replacing anything. A schema rollback requires
  reviewing old-binary compatibility. If restoring the stopped DB snapshot is
  necessary, first archive the current DB/WAL and identify any intervening
  activity; never silently discard new transactions/history.
- Rehearse the actual additive upgrade on an isolated SQLite backup and reopen
  that same backup through the retained old Go store code, without booting or
  pairing a bot. Compare original table rows/invariants and unknown group keys.
  Keep schema changes additive throughout the rollback window; a green `-check`
  on an empty scratch DB does not establish old-release compatibility.
- Restore the reviewed backup binary/config/env inputs, start Go once and verify
  the same health/WA/data checks. Never run Node simultaneously.
- Record exact deployed/rollback commits, checksums, backup paths and observed
  results in `plans/PROGRESS.md`, with sensitive host details in private ops notes.

## Scope of automation

- The Go service refreshes the managed yt-dlp/gallery-dl binaries on a schedule
  (`YTDLP_AUTO_UPDATE*` / `GALLERY_DL_AUTO_UPDATE*`, `RHIN_TOOL_BIN_DIR`): the
  first check runs after the configured delay, then every interval. Each
  download must match a published SHA-256 and is smoke-tested before an atomic
  promotion that keeps the current binary usable throughout.
- `deploy/provision-deps.sh` is initial provisioning/repair only. Re-running it
  refuses to overwrite an existing tool unless `RHIN_PROVISION_FORCE=1`, so it
  can never silently downgrade a newer auto-updated binary. Do not rerun a
  placeholder checksum installer in place of working downloader binaries.
- No new daemon or generic deploy framework is needed. Commands must be
  inspectable and file-scoped. Do not call a deployment complete while a code
  gate failed or while the service has not been checked after the swap.
