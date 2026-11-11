# Cutover Runbook — v1 (Node/PM2) → v2 (Go/systemd)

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

```bash
pm2 stop rhinzero || true
pm2 delete rhinzero           # free the session: one process per number
pgrep -af node               # verify nothing still holds the session
systemctl stop rhinzero-go 2>/dev/null || true

# Backup EVERYTHING before touching data
TS=$(date +%Y%m%d-%H%M%S)
cp -a /opt/rhinzero/.auth /opt/rhinzero/backup-auth-$TS
cp -a /opt/rhinzero-go/config.json /opt/rhinzero/backup-config-$TS.json   # live config only
sha256sum /opt/rhinzero/.auth/app-data.sqlite | tee /opt/rhinzero/backup-auth-$TS/app-data.sha256
```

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

- Copy the WhatsApp session so v2 sees the same device: `.auth/whatsmeow-<session>.sqlite` is created on first v2 start; re-pair from the phone is the fallback (never reuse a possibly-corrupt session silently).
- **Do NOT copy any `config.json` from the repo/template over the live one.** If a key must change, edit the live file now, while the process is down.

## 5. Start v2

```bash
systemctl start rhinzero-go
journalctl -u rhinzero-go -f          # watch boot
curl -fsS http://127.0.0.1:8080/readyz # wait for 200 "ready"
```

## 6. Verify (≤ 10 minutes)

- [ ] `/readyz` 200 within 2 minutes of start
- [ ] Ping the bot from the owner device; get a reply (basic text round-trip)
- [ ] Run a credit-costing command; check the credit balance changed correctly (`GET /health?details=1`, or query `user_profiles`)
- [ ] Spot-check a migrated user's credits/XP vs v1 backup numbers from the migration report
- [ ] Media command (sticker/download) — proves provisioned binaries work

## 7. Rollback triggers (ANY one → roll back now)

| Trigger | Threshold |
|---|---|
| `/readyz` 503 | > 2 minutes after start |
| Basic text message | no reply / send failure |
| systemd crash-loop | > 3 restarts (`StartLimitBurst=5` hits) |
| Credit/XP data | any inconsistency vs migration report |

## 8. Rollback (target: 60 seconds)

```bash
systemctl stop rhinzero-go                      # 1. stop v2
rm -f /opt/rhinzero-go/.auth/app-data.sqlite    # 2. remove migrated v2 data (v1 backup intact)
cp -a /opt/rhinzero/backup-auth-$TS/.auth/. /opt/rhinzero/.auth/   # 3. restore .auth (idempotent; backup was read-only-verified)
pm2 resurrect || pm2 start rhinzero             # 4. start v1
curl -fsS http://127.0.0.1:8080/health          # 5. v1 health green
```

Then send the test message from the owner device to confirm v1 answers.
v2 data file stays deleted until a new migration window: rollback never
half-merges two stores.

## 9. After success

- `pm2 unstartup && pm2 delete rhinzero` (ensure v1 cannot auto-restart)
- v1 → maintenance-only freeze (M8.4): stays installed at `/opt/rhinzero`, no new features
- Record the migration report JSON in the ops log
