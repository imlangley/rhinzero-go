# Security Policy

## Reporting a Vulnerability

**DO NOT** open a public issue for security vulnerabilities.

Report privately via the GitHub **Security** tab → **Report a vulnerability**.

Include: description, reproduction steps, potential impact, and a suggested fix if available.

This is a hobby project: reports are handled on a best-effort basis, the most severe first.

## Supported Versions

Only the latest commit on `main` is supported.

## Security Essentials

### Secrets — never commit these

Never paste, commit, or attach any of the following to issues, PRs, or logs:

- `.env` and API keys (e.g. `RHIN_API_KEY` or any provider token)
- Phone numbers, real JIDs (`@s.whatsapp.net` / `@g.us`), or chat identifiers
- WhatsApp session SQLite and app-data SQLite (`.auth/`) — treat them like passwords
- Cookies, session tokens, or QR provisioning material
- Local IPs, hostnames, or absolute host paths from a live deployment
- Live `config.json` — commit only `config.example.json`-style templates with empty owner fields

`.env` and `.auth/` are git-ignored; keep it that way. `persona/**` files ARE tracked — they are live system prompts shipped with every clone, not secret storage: keep owner phone numbers, private tuning, and production identifiers OUT of them.

### Session & storage files

`rhinzero-go` stores WhatsApp credentials and state in local SQLite (via `modernc.org/sqlite`, pure Go — no CGO). There is no external database server. Treat all files under `.auth/` like passwords: restrictive permissions, never shared, delete a session before switching devices.

### Runtime rules for contributors

- Always set timeouts on outbound HTTP calls and subprocesses.
- Validate and sanitize user-provided URLs before fetching; reject non-ASCII model-invented URLs.
- Never log API keys, tokens, JIDs, or phone numbers — redact sensitive fields.
- Keep AI tool permission, eligibility, repeat limits, and output validation in runtime code, not removable prose.
- Keep honesty rules (never present unverified memory as fact, never dismiss a user's specific claim) in runtime code and persona files, locked by tests.

### Opt-in private conversation diagnostics

The operator approved a separate diagnostic recording of interactions with the
bot, with a maximum 7-day retention and 100 MiB total capacity. It does not relax
ordinary runtime-log redaction. Conversation diagnostics are private operator
data under the auth directory, use chat/sender hashes, and must not be committed,
published, exposed over HTTP or inserted into the AI bot's context. No media
bytes or view-once/session/credential contents may be archived. See
[`docs/diagnostic-conversations.md`](docs/diagnostic-conversations.md) for the
scope and evidence limitations; unknown unlabelled secrets cannot be reliably
identified by pattern matching, so restricted access remains necessary.

## Dependencies

```bash
go get -u ./...
go mod tidy
go test ./...
```
