# rhinzero-go

Generation 2 of [rhinzero](https://github.com/imlangley/rhinzero) — a WhatsApp automation bot rewritten in **pure Go**, built on [`whatsmeow`](https://github.com/tulir/whatsmeow) for the WhatsApp multi-device protocol and [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite) (CGO-free SQLite) for storage.

**Single static binary. No Node.js, no CGO, no external database server.** Target footprint: 40–80 MB RSS.

## Architecture

```
cmd/rhinzero/        entrypoint: flags, JSON slog logging, HTTP health server, graceful shutdown
internal/
  buildinfo/         version/commit/date stamped at build time
  ...                later blueprint steps add: config, store, dispatch, wa, ai, credits, ...
```

The runtime boots an HTTP server (default `:8080`, override with `PORT`) exposing health endpoints, then runs the WhatsApp session and command pipeline as later milestones land. Everything is staged against the [v2 blueprint](plans/rhinzero-go-v2-blueprint.md) with decision records in [`docs/adr/`](docs/adr/).

### Health endpoints

| Endpoint  | Purpose                                  |
|-----------|------------------------------------------|
| `/health` | Overall status + uptime (JSON)           |
| `/livez`  | Liveness probe for orchestrators         |
| `/readyz` | Readiness probe (once dependencies land) |

## Quick start

Prerequisites: Go 1.27.4 (`GOTOOLCHAIN=auto`), `make`, `golangci-lint` for linting.

```bash
cp .env.example .env                      # then fill in your values locally — never commit .env
cp configs/config.example.json config.json  # live config, git-ignored; keep owner fields empty in tracked templates
make build
./dist/rhinzero
```

Check `./dist/rhinzero -version`, or hit `http://localhost:8080/health` once running.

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

CI runs these gates on every PR. See [`CONTRIBUTING.md`](CONTRIBUTING.md) for the one-PR-per-blueprint-step workflow, Conventional Commits rules, and secret hygiene. Security issues go through [`SECURITY.md`](SECURITY.md) — never a public issue.

## License

[MIT](LICENSE)
