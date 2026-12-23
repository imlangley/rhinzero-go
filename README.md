# rhinzero-go

Generation 2 of [rhinzero](https://github.com/imlangley/rhinzero) — a WhatsApp automation bot rewritten in **pure Go**, built on [`whatsmeow`](https://github.com/tulir/whatsmeow) for the WhatsApp multi-device protocol and [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite) (CGO-free SQLite) for storage.

**Single static binary. No Node.js, no CGO, no external database server.**

## Architecture

```
cmd/rhinzero/        the bot: flags, config, health server, graceful shutdown
cmd/chatlog/         reads the private diagnostic recording
internal/
  app/               lifecycle, message pipeline, scheduler, WhatsApp adapters
  wa/                whatsmeow session, pairing, message parsing, interactive messages
  dispatch/          command routing, permissions, rate limits, credits per command
  commands/          every command and its texts
  ai/                chat providers, prompt, tools, actions the AI may run
  credits/ store/    prices and the SQLite data
  media/ download/   ffmpeg, stickers, documents, search, yt-dlp and gallery-dl
  rhinapi/ xterm/    clients for the capability gateway and Termai
  groups/ jobs/      moderation rules, reminders, cleanup
  config/ health/    settings, readiness
  netguard/          blocks private and local addresses
persona/             the bot's prompt, loaded at start
```

The bot opens an HTTP server (default `:8080`, override with `PORT`) for the health endpoints, then connects to WhatsApp and starts handling messages.

### Health endpoints

| Endpoint  | Purpose                                  |
|-----------|------------------------------------------|
| `/health` | Overall status + uptime (JSON)           |
| `/livez`  | Liveness probe for orchestrators         |
| `/readyz` | Readiness probe |

## Quick start

Prerequisites: Go (version in `go.mod`, `GOTOOLCHAIN=auto`), `make`, `golangci-lint` for linting.

```bash
cp .env.example .env                      # then fill in your values locally — never commit .env
cp configs/config.example.json config.json  # live config, git-ignored; keep owner fields empty in tracked templates
make build
./dist/rhinzero
```

Check `./dist/rhinzero -version`, or hit `http://localhost:8080/health` once running.

### RhinAPI integration

`RHINAPI_BASE_URL` and `RHINAPI_API_KEY` configure the standalone capability
gateway, independently of RhinAI's `RHIN_API_BASE_URL` / `RHIN_API_KEY`. Set the
gateway URL explicitly; neither its URL nor its key inherits another provider's
settings. A blank URL disables the gateway without a startup network probe;
migrated commands then report the feature unavailable (for example
`fitur ini belum aktif...` or `RhinAPI belum tersedia.`).
The key is optional only when the gateway itself permits keyless access; use
authenticated HTTPS for remote access or a trusted same-host loopback endpoint.

Lyrics commands and the AI `search_lyrics` tool share the gateway client, as do
the unified upload aliases, supported downloader fallbacks, media tools, TTS,
public search, stalk/catalog/info utilities, quiz/game data, and Threads
delivery. Upload replies name the actual provider; `.catbox` and `.tmpfiles`
no longer select a particular host. Saved quoted-audio URLs require a known
durable provider.

RhinAI stays primary for web search and image generation/editing. RhinAPI is a
compatible fallback, not a second generation attempt after an ambiguous failure.
Unsupported semantic options skip that fallback. Chat remains RhinAI-only, and
web fetch keeps its existing implementation. Each integrated route keeps its
explicit tariff and existing local fallback/guard contract. Client calls are
bounded, cancellable, do not retry automatically, and never follow redirects
carrying credentials.

### Cross-compile (Linux/amd64, static)

```bash
make build-linux   # produces dist/rhinzero-linux-amd64
```

## Development

```bash
make test   # go test -shuffle=on ./...
make vet    # go vet ./...
make lint   # golangci-lint run
```

Project-local tool binaries live in `.bin/` (git-ignored). Prepend it to PATH so
`make lint` and the ffmpeg/yt-dlp/gallery-dl consumers resolve those exact
versions; the production unit does the same via `deploy/rhinzero-go.service`.
`GALLERY_DL_BINARY` can override only the gallery-dl path (see `.env.example`).

Static sticker encoding prefers the host's `cwebp` (validated with 1.6.0), or
`CWEBP_BINARY` when set. Small stills and rendered quotes try lossless WebP
before the byte-budget ladder; an existing 512px sticker can reuse its pixels.
Without cwebp, the pure-Go/FFmpeg fallback remains. Animated/video/audio paths
still use FFmpeg. The cwebp input safety cap is 16 MiB, 8192px per side and
32 Mi pixels; static stickers must fit 100 KiB including EXIF. No CGO is needed.

CI runs these gates on every push. See [`CONTRIBUTING.md`](CONTRIBUTING.md) for the workflow, commit rules, and secret hygiene. Security issues go through [`SECURITY.md`](SECURITY.md) — never a public issue.

## Update an existing server

Use [`deploy/update.ps1`](deploy/update.ps1) from PowerShell 7 with installed
OpenSSH and Go. The remote server requires Python 3; no Paramiko or extra Python
package is needed. Copy `deploy/update.example.json` to
`deploy/update.local.json`, then set the host and SSH identity path locally.
The local config, keys, build outputs, backups and staging files are git-ignored.

```powershell
pwsh -NoProfile -File deploy/update.ps1 -DryRun  # inspect; no build or network
pwsh -NoProfile -File deploy/update.ps1          # build + upload; service untouched
pwsh -NoProfile -File deploy/update.ps1 -Apply   # backup, swap, restart and verify
```

Run only from a clean commit matching local `origin/main`; fetch and fast-forward
`main` first. Upload mode is not a deployment. `-Apply` refuses an inactive Go
service or an active Node service. It never imports data, replaces operator
config/session, or starts Node. Review [`deploy/UPDATE_RUNBOOK.md`](deploy/UPDATE_RUNBOOK.md)
before the first live update. A failed or ambiguous update needs inspection;
the script never restores databases or retries a mutation automatically.

## License

[MIT](LICENSE)
