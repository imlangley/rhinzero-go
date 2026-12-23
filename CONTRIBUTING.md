# Contributing to rhinzero-go

Thanks for contributing! This repo replaces the Node.js rhinzero bot in Go. Check what the old bot did before you change a behavior.

## Toolchain

- **Go**: the version in `go.mod`. Set `GOTOOLCHAIN=auto` and Go picks it by itself.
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

## Workflow

1. Keep one change small and complete, with its tests.
2. Commit messages follow Conventional Commits: `feat:`, `fix:`, `perf:`, `refactor:`, `docs:`, `test:`, `chore:`.
3. The owner may work on `main` directly. Everyone else opens a pull request from a branch.
4. Say which commands you ran and what they printed.
5. Commit, push and deploy are separate steps. Each needs the owner's OK.

## ⚠️ Two AGENTS.md files — do not confuse them

| File | Tracked? | Role |
|------|----------|------|
| `/AGENTS.md` (repo root) | **No** — git-ignored | Local operator guide for coding agents. Edit freely, it never ships. |
| `persona/AGENTS.md` | **Yes** | Live system prompt source. **NEVER edit `persona/**` casually** — those files are the bot's runtime prompt, loaded at process start. Any change there is a behavioral change and must be asked for and reviewed on its own. |

## Secret & privacy hygiene

Never commit, paste, or screenshot:

- `.env`, API keys, tokens, cookies
- `.auth/` (WhatsApp session SQLite and app-data SQLite)
- Real phone numbers or JIDs (`@s.whatsapp.net`, `@g.us`)
- Live `config.json`, local IPs, hostnames, or absolute host paths

Commit only `.example` templates with empty owner fields. See [`SECURITY.md`](SECURITY.md) for the full policy.

## Reporting bugs

Use the bug report issue form. For security vulnerabilities, follow [`SECURITY.md`](SECURITY.md) — never open a public issue.
