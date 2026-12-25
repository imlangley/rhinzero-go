# rhinzero-go

[![CI](https://github.com/imlangley/rhinzero-go/actions/workflows/ci.yml/badge.svg)](https://github.com/imlangley/rhinzero-go/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Rhin, a WhatsApp bot written in pure Go on [`whatsmeow`](https://github.com/tulir/whatsmeow) and [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite). One static binary: no Node.js, no CGO, no database server. It is the second generation of an earlier Node.js bot.

The bot talks to its users in Indonesian.

> **Unofficial client.** This project is not affiliated with WhatsApp or Meta. Automating an account can get it banned; use a number you can afford to lose.

## Features

- AI chat with tools (needs an OpenAI-compatible `/chat/completions` service)
- Stickers, memes, quote images, sticker packs, audio and video conversion
- Downloaders for common social and video sites
- Search and information lookups
- Group moderation, welcome messages, reminders, games
- Per-user credits and plans

## Requirements

- Go, version in `go.mod` (`GOTOOLCHAIN=auto` fetches it)
- Optional tools on `PATH` or in `.bin/`: `ffmpeg`, `yt-dlp`, `gallery-dl`, `cwebp`. Features that need a missing tool do not work.
- A WhatsApp account to link

## Quick start

```bash
cp .env.example .env                        # set WA_PHONE_NUMBER and BOT_OWNER_NUMBERS
cp configs/config.example.json config.json  # runtime settings
make build
./dist/rhinzero
```

On first start the bot prints a pairing code; enter it in WhatsApp under **Linked devices**. Set `WA_PAIRING_MODE=qr` to pair with a QR image instead.

`.env`, `config.json` and the session in `.auth/` are git-ignored. Keep them that way.

### Configuration

Every setting is described in [`.env.example`](.env.example). External services are optional and not included:

| Settings | Used for | When empty |
|----------|----------|------------|
| `RHIN_API_BASE_URL`, `RHIN_API_KEY`, `AI_MODEL` | AI chat, image generation, web search | AI features are unavailable |
| `RHINAPI_BASE_URL`, `RHINAPI_API_KEY` | lookups, uploads, media tools, download fallback | those commands say the feature is not available |

### Web panel

An optional owner panel for monitoring and settings, off by default. Set the `PANEL_` settings to turn it on; it is reachable only inside your Tailscale network. Its page is embedded in the binary: run `make panel` (Node 26) before `make build`, otherwise the panel shows a placeholder.

### Health endpoints

Served on `:8080` (change with `PORT`): `/health` (status and uptime), `/livez` (liveness), `/readyz` (readiness).

## Running in production

Production target is Linux/amd64.

```bash
make build-linux   # dist/rhinzero-linux-amd64
```

Run it under a process manager that restarts on failure: the bot exits non-zero when the WhatsApp session ends. `rhinzero -check` validates settings and storage and exits, which suits a pre-start step.

## Layout

```
cmd/rhinzero/        the bot: flags, boot, graceful shutdown
cmd/chatlog/         reader for the private diagnostic recording
internal/
  app/               lifecycle, message pipeline, scheduler, WhatsApp adapters
  wa/                session, pairing, message parsing, interactive messages
  dispatch/          routing, permissions, rate limits, credits per command
  commands/          commands and their texts
  ai/                providers, prompt, tools, actions the AI may run
  credits/ store/    prices and SQLite data
  media/ download/   ffmpeg, stickers, documents, search, yt-dlp, gallery-dl
  rhinapi/           client for the RhinAPI gateway
  groups/ jobs/      moderation rules, reminders, cleanup
  config/ health/    settings, readiness
  netguard/          blocks private and local addresses
persona/             the bot's prompt, loaded at start
docs/                design decisions and reference notes
```

## Contributing and security

```bash
make test   # go test -shuffle=on ./...
make vet
make lint   # golangci-lint
```

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE) for the code in this repository. The emoji images in `internal/media/quote/assets/emoji/` are Apple artwork and are **not** covered by that license. Fonts are not bundled; see [data/README.md](data/README.md).
