# Contributing to rhinzero-go

Thanks for contributing! This repo is a greenfield Go v2 rewrite of Node.js rhinzero, built step-by-step against a fixed blueprint.

## Toolchain

- **Go 1.27.4** — set `GOTOOLCHAIN=auto` so `go.mod`'s `go 1.27.4` directive picks the right toolchain automatically.
- Production builds use `CGO_ENABLED=0` (SQLite via `modernc.org/sqlite`). Race checks use `CGO_ENABLED=1` on a host with a C compiler; they do not change the production build.

## Development gates

Run these before every PR:

```bash
make fmt          # gofmt -s -w .
make vet          # go vet ./...
make test         # go test -shuffle=on ./...
make lint         # golangci-lint run
make build-linux  # CGO_ENABLED=0 linux/amd64 static binary
```

CI enforces the same gates. Run focused package checks while a change is in progress; run the full gates after parallel work is reconciled.

## Go conventions and parallel ownership

- Follow the surrounding package's names and interfaces; use `gofmt` and keep changes small.
- Pass `context.Context` first and propagate cancellation to network calls, jobs, and subprocesses. Join owned workers before closing their resources.
- Wrap operational errors with `%w` and classify with `errors.Is`/`errors.As`. Do not expose upstream response bodies, keys, or private request text in user replies.
- Validate input at trust boundaries and bound response bytes, decoded dimensions, queues, and process output. Never treat a truncated response as valid input.
- Reuse the existing implementation before adding helpers or dependencies. Do not keep unused scaffolding or speculative configuration.
- Each parallel lane declares its worktree, exact write paths, and validation owner. No other lane, including the coordinator, edits those paths until handoff.
- A handoff names the commit and changed files, gives focused check evidence, and states remaining limitations. Integrate serially after reading the diff; preserve unpublished work outside the agreed scope.

## Workflow — one PR per blueprint step

Every change maps to exactly one step in [`plans/rhinzero-go-v2-blueprint.md`](plans/rhinzero-go-v2-blueprint.md):

1. Find your step ID (e.g. `M1.2`, `M2.3`) in the blueprint.
2. Branch: `feat/m<step>-<slug>` (e.g. `feat/m1-2-config`).
3. One PR per step. Do not batch multiple blueprint steps into a single PR.
4. PR title follows Conventional Commits: `feat:`, `fix:`, `perf:`, `refactor:`, `docs:`, `test:`, `chore:` — include the step ID when applicable, e.g. `feat(m2.2): static command table with O(1) lookup`.
5. Include verification evidence: the exact commands you ran and their output.

Do **not** push directly to the default branch. Do not merge your own PR if you are also the implementer.

## ⚠️ Two AGENTS.md files — do not confuse them

| File | Tracked? | Role |
|------|----------|------|
| `/AGENTS.md` (repo root) | **No** — git-ignored | Local operator guide for coding agents. Edit freely, it never ships. |
| `persona/AGENTS.md` | **Yes** | Live system prompt source. **NEVER edit `persona/**` casually** — those files are the bot's runtime prompt, loaded at process start. Any change there is a behavioral change and must go through its own reviewed blueprint step. |

## Secret & privacy hygiene

Never commit, paste, or screenshot:

- `.env`, API keys, tokens, cookies
- `.auth/` (WhatsApp session SQLite and app-data SQLite)
- Real phone numbers or JIDs (`@s.whatsapp.net`, `@g.us`)
- Live `config.json`, local IPs, hostnames, or absolute host paths

Commit only `.example` templates with empty owner fields. See [`SECURITY.md`](SECURITY.md) for the full policy.

## Reporting bugs

Use the bug report issue form. For security vulnerabilities, follow [`SECURITY.md`](SECURITY.md) — never open a public issue.
