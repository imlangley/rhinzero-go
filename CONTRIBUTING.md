# Contributing to rhinzero-go

Thanks for helping. This bot replaces an earlier Node.js version, so some behaviors are kept on purpose; say so in your pull request when you change one.

## Before you open a pull request

```bash
make fmt          # gofmt -s -w .
make vet
make test         # go test -shuffle=on ./...
make lint         # golangci-lint run
make build-linux  # CGO_ENABLED=0 linux/amd64
```

CI runs the tests and the linter on Linux, with the race detector everywhere except `commands`, `media/pack` and `media/quote`. `make hooks` installs a pre-commit format and vet check.

## Guidelines

- Keep a change small and complete, with a test that fails without it.
- Follow the names and interfaces of the surrounding package. Reuse existing helpers before adding code or dependencies.
- Pass `context.Context` first and propagate cancellation. Join workers before closing what they use.
- Wrap errors with `%w`. Never show upstream response bodies, keys or other users' data in replies.
- Validate input at trust boundaries; bound response bytes, image dimensions, queues and process output.
- Bot replies are Indonesian. `internal/commands/copy_rules_test.go` checks the wording; a new setting must be added to `.env.example`.
- `persona/**` is the bot's live prompt. Changing it changes behavior, so it needs its own discussion.
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/): `feat:`, `fix:`, `perf:`, `refactor:`, `docs:`, `test:`, `chore:`.

## Privacy

Never commit, paste or screenshot:

- `.env`, API keys, tokens or cookies
- `.auth/` (WhatsApp session and app data) or a live `config.json`
- Real phone numbers or JIDs, IP addresses, hostnames or host paths

Use made-up numbers in tests. See [SECURITY.md](SECURITY.md).
