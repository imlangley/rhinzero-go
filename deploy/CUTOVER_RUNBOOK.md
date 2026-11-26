# Cutover Runbook — v1 (Node/PM2) → v2 (Go/systemd)

> **Existing-Go update, 2026-11-13:** The initial cutover below is historical.
> Node Rhinzero v1 is the sibling `rhinzero` codebase and its VPS installation
> `/opt/rhinzero`, which the operator identifies as the latest source of env,
> config, API keys, cookies and other inputs. `/opt/rhinzero-go` is the already-
> running **old Go release** to update in place. Do not repeat initial pairing,
> replace the Go WA session, or import Node balances over current Go activity.
> Stage adapted Node inputs separately, back up the current Go binary/config/
> env/cookies/SQLite+WAL, validate the staged config with Go, then perform one
> stopped-service swap. Preserve both installations and all data. SQL conflicts
> require reconciliation rather than a blind rerun of the initial import.
> Never print secret values or ship live inputs in a Git/build artifact.
> Use [`UPDATE_RUNBOOK.md`](UPDATE_RUNBOOK.md) for this existing-Go update.

Implements Blueprint §8 M8 (`plans/rhinzero-go-v2-blueprint.md`). One WhatsApp
number = one active process, so this is a **hard cutover inside a single
maintenance window**. Authorizer: imlangley only.

**Prerequisite (hard gate):** the rollback procedure below has been dry-run at
least once on staging. If rollback cannot be proven, cutover does not start.

---

## 0. Pre-cutover checklist (T-1 day)

- [ ] v2 binary built and staged: `rhinzero` + `rhinzero-migrate` (same commit) at `/opt/rhinzero-go/`
- [ ] `deploy/rhinzero-go.service` installed, `systemctl daemon-reload` done
- [ ] Deps provisioned & verified: `sudo ./deploy/provision-deps.sh` → ffmpeg/yt-dlp/gallery-dl present, checksums OK
- [ ] `/opt/rhinzero-go/.env` present (Node v1 environment values ported; GOMEMLIMIT set by unit)
- [ ] **`config.json` invariant:** the live `/opt/rhinzero-go/config.json` is the owner's live file. NEVER overwrite it from the repo template — the artifact must not contain a config.json at all. Any edit happens only while the process is stopped.
- [ ] `rhinzero-migrate -v1-db <copy> -dry-run -json` passes on a **copy** of the live v1 store (profiles/credits/xp/digest all match, `"dry_run":true`)
- [ ] Rollback dry-run on staging passed (v1 PM2 resurrects and answers a test message)
- [ ] Maintenance window agreed; v1 `/health` contract values known for comparison

## 1. Stop v1 and back up (window opens)

The existing v1 runtime is owned by `rhinzero-pm2.service`; stop that service
without deleting its saved PM2 definition. Verify both runtimes are inactive
before pairing or starting either one.

```bash
systemctl disable --now rhinzero-pm2
systemctl stop rhinzero-go
if systemctl is-active --quiet rhinzero-pm2 || systemctl is-active --quiet rhinzero-go; then
  echo 'STOP: a bot runtime is still active' >&2
  exit 1
fi

# Both writers are stopped; preserve the SQLite files and any WAL/SHM sidecars.
TS=$(date +%Y%m%d-%H%M%S)
cp -a /opt/rhinzero/.auth /opt/rhinzero/backup-auth-$TS
cp -a /opt/rhinzero-go/config.json /opt/rhinzero/backup-config-$TS.json
sha256sum /opt/rhinzero/.auth/app-data.sqlite > /opt/rhinzero/backup-auth-$TS/app-data.sha256
```

If an operator still runs a bot outside those units, stop that specific process
and prove it exited before continuing. Do not kill unrelated Node processes.

## 2. Dry-run migration on the real data (copy)

```bash
cp /opt/rhinzero/.auth/app-data.sqlite /tmp/mig-check.sqlite
/opt/rhinzero-go/rhinzero-migrate -v1-db /tmp/mig-check.sqlite -dry-run -json
```

Publikasikan report: `source_* == target_*` per kolom + `source_digest ==
target_digest`. **Bila `ErrCorruptV1Document` atau mismatch: STOP** — no data
is written (dry-run), fix or escalate before proceeding.

## 3. Migrate

```bash
/opt/rhinzero-go/rhinzero-migrate \
  -v1-db /opt/rhinzero/backup-auth-$TS/app-data.sqlite \
  -v2-db /opt/rhinzero-go/.auth/app-data.sqlite -json
```

- Tool opens v1 strictly read-only (`query_only`), so the backup cannot be mutated.
- Whole import is one atomic transaction; any mismatch rolls everything back and exits loud.
- Keep the v1 backup directory untouched (mapping + rollback anchor).

## 4. Session pass

- The v1 zapo session (`.auth/zapo-default.sqlite`) is **unreadable** by v2 —
  a re-pair as a new linked device is required (same number). Use the pairing
  code printed in `journalctl` (`pairing_code_ready`, format `XXXX-XXXX`;
  server-minted — cannot be chosen). The phone types it under
  Settings → Linked devices → Link with phone number instead of scanning a QR.
- **Do NOT copy any `config.json` from the repo/template over the live one.** If a key must change, edit the live file now, while the process is down.
- Schema adaptations applied to the staged v1 config (v1 → v2 typed schema):
  `cfg.prefix` (string) → `cfg.prefixes` (array); `cfg.affinity_tiers`
  (objects with `xpReq`) → map of ints; `cfg.ephemeral*` (bool) → int.
  v1's `menu.ownerContacts` (string entries) loads as-is since commit `cb8a613`.

## 5. Start v2

```bash
systemctl start rhinzero-go
journalctl -u rhinzero-go -f          # watch boot
curl -fsS http://127.0.0.1:8080/readyz # wait for 200 "ready"
```

## 6. Verify (≤ 10 minutes)

- [ ] `/readyz` 200 within 2 minutes of start
- [ ] Ping the bot from the owner device; get a reply (basic text round-trip)
- [ ] Run a credit-costing command as a non-owner; compare balance and ledger before/after through a read-only store check. `/health?details=1` does not expose credit balances. Check successful commit and an induced safe failure/refund separately.
- [ ] Spot-check migrated credits/XP against the migration report before normal production activity; later balances may legitimately differ.
- [ ] Sticker/download round-trip: check output format, watermark, delivery, and actual device rendering. A healthy dependency probe is not a media end-to-end test.
- [ ] Owner DM and group: `.menu`, category selection, `.set`, and quote preview actually render. Send ACK alone does not prove client rendering.
- [ ] Slow AI in chat A does not delay a fast command in A or B; two AI turns in A preserve history order. Deterministic local regressions establish scheduling, device checks establish observable delivery.

## 7. Rollback triggers (ANY one → roll back now)

| Trigger | Threshold |
|---|---|
| `/readyz` 503 | > 2 minutes after start |
| Basic text message | no reply / send failure |
| systemd crash-loop | > 3 restarts (`StartLimitBurst=5` hits) |
| Credit/XP data | any inconsistency vs migration report |

## 8. Rollback (availability target: 60 seconds; not a measured guarantee)

Keep both stores, sessions, and configurations intact. v1 remains installed at
`/opt/rhinzero`; switching processes does **not** require deleting v2 data or
restoring a backup over the preserved v1 store.

```bash
systemctl stop rhinzero-go
if systemctl is-active --quiet rhinzero-go; then
  echo 'STOP: v2 still active; do not start v1' >&2
  exit 1
fi
systemctl enable --now rhinzero-pm2
systemctl is-active rhinzero-pm2
curl -fsS http://127.0.0.1:8080/health
```

The v1 installation and service were observed during cutover; the full rollback
round-trip and 60-second target have **not** been established by a device test.
Send an owner test message after rollback to verify the old linked-device
session still authenticates and replies. Do not start v2 simultaneously.

Activity after cutover may exist only in v2 (credits, transactions, history).
Preserve it for a separately reviewed reconciliation before any subsequent
migration. Do not silently re-import stale v1 balances or half-merge two stores.
If reverting only a faulty v2 release, prefer swapping back the retained known-good
v2 binary while preserving its current data rather than changing runtimes.

## 9. After success

- Keep the v1 service stopped and disabled while v2 is active; verify the existing service's startup mechanism instead of deleting the preserved PM2 process definition.
- Retain v1 installation, config, session, and store unchanged as the rollback anchor.
- Record the migration report, exact deployed commit/checksum, retained binary-backup path, checks actually executed, and unverified feature/device behavior in the private ops log.
