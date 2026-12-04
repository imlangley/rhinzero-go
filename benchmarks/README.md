# Local benchmarks

The original media matrix below remains a separate, reusable dataset. The
complete-local expansion covers non-media command/tool components and isolated
state operations; see [COVERAGE.md](COVERAGE.md) for the canonical command/tool
denominator, measurement boundaries and current gates. New raw Go benchmark
logs use `*.bench.txt` (`-benchmem`), with independent safe Node local-component
comparisons. Do not merge old/new algorithms or different hosts into one timing
aggregate, or call a fake provider/WhatsApp boundary a live command measurement.

## Complete-local driver

`run-local-vps.ps1` (Windows parent) cross-compiles only packages with
`local_bench_test.go`, stages the Linux runner plus the reporter, uploads to a
fresh `/tmp/rhinzero-local-bench-*`, runs everything serially with `nice -n 19`
and `GOMAXPROCS=2`, collects focused tests before any benchmark, then downloads
raw logs, inventories, Node comparisons and `summary.json`/`summary.md`.
Prepend the pinned toolchain because `GOTOOLCHAIN=local` is enforced:

```powershell
$env:PATH = 'C:\Users\Rhin\Tools\go1.27.4\bin;' + $env:PATH
pwsh -NoProfile -File benchmarks/run-local-vps.ps1
```

The reviewed v1 comparison manifest is generated from exact allowlisted files
in the read-only sibling checkout. Four reviewed modules are CRLF locally but
LF on the VPS; only those four use a documented LF-equivalent hash. All other
modules must match exact bytes. The Node harness traps network calls, opens no
v1 bot entry point, and uses a no-op logger boundary while importing the real
SQLite store/driver for isolated synthetic DB fixtures. Provider, WhatsApp,
live DB/config/session and device rendering stay outside measurements.

Latest reconciled component evidence:
[`results/vps-local-20261203T175615Z-e6698a6d/accepted/summary.md`](results/vps-local-20261203T175615Z-e6698a6d/accepted/summary.md).
The original driver failed; its raw logs remain intact. `accepted/reconciliation.json`
explains the focused PEL recovery and replacement of 27 invalid Node mutation
rows, without replaying the 237 valid rows or the media matrix. It contains 331
Go benchmark cases (three samples each) and 88 real-v1 component scenarios
(three samples each); fake provider/WA/host-tool seams are not live performance.
See [COMPONENT-RESULTS.md](COMPONENT-RESULTS.md) for a short interpretation.
Static-encoder tool comparison (Sharp, cwebp, FFmpeg/libwebp, nativewebp):
[ENCODER-COMPARE.md](ENCODER-COMPARE.md). Five fixtures, two phases, five
samples, VPS-only; raw rows stay outside Git.
The later `.burik` v1 port supersedes the old `burik-level` and full-resolution
`burik-512` code paths. Their recorded samples remain historical, not timings
for the corrected image/video/audio command.
Published evidence replaces the machine hostname with `benchmark-vps` and
operator-local Windows paths with placeholders. `metadata-redaction.json`
records original/public hashes; raw originals remain outside Git. CPU header
padding and Git line endings are normalized. Numeric measurements and original
failed statuses are unchanged; reconciliation hashes refer to original bytes.

## Original media matrix

This directory measures the CPU-bound media features that the Go rewrite
replaced: sticker creation (static, animated, sound), the quote renderer, and
the converter paths. The goal is evidence, not a synthetic scoreboard: every
run uses the same fixture corpus and the real v1 Node modules on one host, so
the numbers show what the rewrite actually changed.

## What is measured

| Scenario | Go path | v1 comparison |
|---|---|---|
| Static sticker | `ConvertToSticker(false)`, forced pure-Go VP8L, forced ffmpeg static ladder | `writeExifImg` (sharp/libvips, ffmpeg fallback) |
| Animated sticker | `ConvertToSticker(true)` end-to-end, 9 fixed rungs (512/15 … 256/8), preset/method variants | `writeExifVid` (v1 ladder, 1 s probe, ≤3 attempts) |
| Sound sticker | `makeSoundSticker` (WebP ladder + Opus + waveform) | `convertToOpus` + `generateWaveform` |
| Opus bitrate | 32/48/64/96 kbps, decoded and aligned against source PCM | v1 fixed 48 kbps |
| Quote (`.qc`) | `quote.Render` (PNG), `quote.RenderImage`, image→sticker encode, full pipeline | no v1 equivalent in this repo snapshot |
| Converter | video→MP4/MP3/Opus, image→PNG/JPEG | `processMedia`/`convertToOpus` (Opus only) |

Each run records wall-clock time, final bytes after EXIF, encoder/tier, and
(for animated) frame count and duration. Static and end-to-end animated rows
also record SSIM against the source. Sound rows record an aligned SNR against
the decoded source PCM.

## What is not measured

- Network/provider commands (search, downloaders, AI, TTS, uploads) and
  WhatsApp upload/send latency. Those depend on providers and the WA session,
  not on the rewrite's local code.
- `.pack send` (native pack proto), meme drawtext, Poppler document extraction,
  and pack zip construction. They are I/O- or host-tool-bound and need their
  own fixtures; excluding them here is deliberate, not a claim that they are
  fast.
- Cold process start, concurrent load, and device rendering. A fast encode does
  not prove WhatsApp renders the sticker.

## Fixtures

`genfixtures` writes deterministic synthetic files (no operator media, names,
config, or secrets):

- `static-photo.jpg` 1600×1200 procedural photo-like gradient + noise.
- `static-detail.png` 1600×1200 high-frequency pattern (worst case for bytes).
- `static-flat.png` 1200×1200 flat color blocks.
- `static-text.png` 1200×800 text screenshot (real UI-like content).
- `static-alpha.png` 1024×1024 transparent blob.
- `video-moderate.mp4` testsrc2 720×1280, 15 fps, 10 s.
- `video-hard.mp4` mandelbrot 640×480, 15 fps, 10 s.
- `video-smooth.mp4` gradients 720×1280, 15 fps, 10 s.
- `video-short.mp4` testsrc2 720×1280, 15 fps, 4 s.
- `video-audio.mp4` testsrc2 + 10 s sine sweep, AAC 128 kbps.
- `audio-sweep.wav` 10 s 48 kHz PCM sweep.

`fixtures/manifest.json` records SHA-256, dimensions, duration and the ffmpeg
version that produced them. Fixtures are git-ignored; regenerate them on every
host so a run is reproducible from the command line.

## Running

Windows (local dev box):

```powershell
./benchmarks/run.ps1 -Runs 3
```

Linux with a Go toolchain:

```bash
./benchmarks/run.sh
```

VPS (no Go toolchain): cross-compile the test binaries and the fixture
generator, upload them next to `run-vps.sh` and `node/run.mjs`, then run:

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c ./internal/media/ffmpeg -o dist/ffmpeg.test
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c ./internal/commands -o dist/commands.test
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/genfixtures ./benchmarks/genfixtures
# upload dist/ + benchmarks/node/ + benchmarks/run-vps.sh, then:
BENCH_RUNS=3 nice -n 19 ./run-vps.sh
```

The VPS run uses `nice -n 19` and `GOMAXPROCS=2` so the live bot keeps
priority. It still competes for the same two vCPUs; note the load in the report
and do not treat VPS timings as idle-host numbers. VPS and laptop runs are
separate datasets: validate a VPS-targeted change on the VPS, not by rerunning
the laptop.

## Reading the data

- `go-ffmpeg.jsonl`, `go-commands.jsonl`, `node-v1.jsonl`: one row per run,
  never only the best. Failed/skipped rows carry `error`/`skipped`.
- `summary.json`: aggregated median/min per scenario/fixture/pipeline.
- `summary.md`: the human-readable comparison tables.
- `go/` and `v1/`: encoded outputs kept for re-analysis (git-ignored).

SSIM is an 8×8-window luminance score against the source at 512×512. Animated
SSIM is the mean over frames, mapped by timestamp to a 10 fps source frame
stream. It is a codec-loss proxy, not a perceptual verdict. Sound SNR aligns
the decoded Opus to the source PCM before measuring; AAC encoder delay and Opus
pre-skip make raw sample-by-sample comparison meaningless. Node rows record
bytes/time but not SSIM; do not read a Node row as a like-for-like quality
score, only as the real v1 pipeline's output size and latency.

## Fairness caveats

- Go and Node resolve different ffmpeg builds on different hosts. Recorded
  versions matter; compare within one host, not across hosts.
- v1 static stickers use sharp (libvips), Go uses a lossless VP8L fast path and
  falls back to ffmpeg. That is the real pipeline difference, not a harness
  artifact.
- The Go harness calls the packages in-process; v1 runs in Node and spawns
  ffmpeg. Process spawn is part of the measured wall-clock time for both.
- Node's `writeExifImg`/`writeExifVid` write a temp file and the harness reads
  it back; that I/O is outside the timed call, matching how v1 returns a path.
- v1's animated path passes `-vsync 0`; ffmpeg 7+ removed that alias, so on a
  host with a very new ffmpeg the v1 animated rows fail with
  `Unrecognized option 'vsync'`. The VPS ffmpeg 6.1 accepts it. Use the VPS run
  for the animated v1 comparison and keep the local failure rows visible.
- Median of 3 runs is the default. A single run is not evidence; keep the raw
  JSONL when changing the ladder.

## Privacy

Fixtures are synthetic. The harness does not read `.env`, cookies, production
databases, chat content, or operator media. Node imports only
`toolkit/media/{exif,ffmpeg,ffmpegRuntime}.js` from the v1 root; it never loads
the bot entry point or opens a socket.
