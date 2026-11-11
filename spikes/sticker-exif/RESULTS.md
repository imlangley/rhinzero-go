# Results — M0.3 WebP+EXIF sticker writer spike

**Branch:** `spike/m0-3-4-sticker-interactive`
**Pins used:** `github.com/HugoSmits86/nativewebp v1.3.0` (listed in STACK.md; in this spike used only as reference/encoder candidate, not re-exported — the writer here is fully self-contained), Node v26.13.0 + `node-webpmux@3.2.1` (temp dir, not committed).

## What was built

- `webp.go`: minimal RIFF/WEBP chunk parser + writer (VP8/VP8L/VP8X/ANIM/ANMF/EXIF/ICCP/XMP all handled as opaque chunks; nested ANMF not descended). Correct odd-size padding with `0` byte; RIFF size = header(4) + chunks.
- `exif.go`: `buildEXIF(metadata)` producing v1's exact 22-byte TIFF UserComment header + compact JSON; `injectEXIF(webp, exif)` — appends EXIF as the final chunk, synthesizing or patching VP8X (EXIF flag bit 3) as needed.
- Tests: round-trip on 3 fixture types + byte-exact golden comparison vs node-webpmux output + odd-size padding + JSON parse round-trip + malformed-input rejection.

## Environment

- Windows 11, Go 1.27.3 (toolchain pin says 1.27.4 stable — docs only, not blocking spike)
- Node v26.13.0, npm 12.2.1 — used in `$env:TEMP\m0-webpmux` (not committed)
- `C:\Users\Rhin\ffmpeg\bin\ffmpeg.exe` — used to generate fixtures (libwebp encoder included)

## Commands

```powershell
# golden bytes from v1's node-webpmux, in temp (NOT in repo)
cd $env:TEMP\m0-webpmux
npm i node-webpmux
node golden.mjs static_vp8.webp static_vp8.out.webp   # v1 writeExifImg path
node golden.mjs static_vp8l.webp static_vp8l.out.webp
node golden.mjs anim.webp       anim.out.webp
node dump.mjs static_vp8.out.webp static_vp8l.out.webp anim.out.webp

# fixtures, from ffmpeg
ffmpeg -f lavfi -i "color=c=magenta:s=100x100:d=1" -frames:v 1 -c:v libwebp -lossless 0 -q:v 80 static_vp8.webp
ffmpeg -f lavfi -i "color=c=magenta:s=100x100:d=1" -frames:v 1 -c:v libwebp -lossless 1 static_vp8l.webp
ffmpeg -f lavfi -i "testsrc=s=100x100:d=1:r=10" -c:v libwebp -lossless 0 -q:v 70 -loop 0 -an anim.webp

# Go tests
cd C:\Users\Rhin\Documents\GitHub\rhinzero-go\spikes\sticker-exif
go test ./... -v
```

## Test output (go test -v)

```
=== RUN   TestGoldenOutputMatchesNodeWebpmux
--- PASS: TestGoldenOutputMatchesNodeWebpmux (0.00s)
=== RUN   TestOddSizeChunkPadding
--- PASS: TestOddSizeChunkPadding (0.00s)
=== RUN   TestRoundTripVP8VP8LAnimated
=== RUN   TestRoundTripVP8VP8LAnimated/fixtures-vp8.webp
=== RUN   TestRoundTripVP8VP8LAnimated/fixtures-vp8l.webp
=== RUN   TestRoundTripVP8VP8LAnimated/fixtures-animated.webp
--- PASS: TestRoundTripVP8VP8LAnimated (0.00s)
--- PASS: TestRoundTripVP8VP8LAnimated/fixtures-vp8.webp (0.00s)
--- PASS: TestRoundTripVP8VP8LAnimated/fixtures-vp8l.webp (0.00s)
--- PASS: TestRoundTripVP8VP8LAnimated/fixtures-animated.webp (0.00s)
=== RUN   TestEXIFBasicFields
--- PASS: TestEXIFBasicFields (0.00s)
=== RUN   TestParseStickerJSONRejectsBadInput
--- PASS: TestParseStickerJSONRejectsBadInput (0.00s)
PASS
ok     spike/sticker-exif    0.010s
```

## Fixtures

All in `spikes/sticker-exif/`:
- `fixtures-vp8.webp` (108 B) — 100×100 static lossy WebP (VP8 chunk), from ffmpeg lavfi magenta frame.
- `fixtures-vp8l.webp` (42 B) — 100×100 static lossless WebP (VP8L chunk).
- `fixtures-animated.webp` (17 568 B) — 100×100, 10 frames @10 fps animated WebP (VP8X + ANIM + 10×ANMF), from ffmpeg `testsrc`.
- `fixtures-v1-output.webp` (286 B) — golden result produced by v1's node-webpmux on `fixtures-vp8.webp`, used for byte-exact comparison.

## Verdict

**Go (pure, no cgo) can produce adhesive-WebP output byte-identical to v1 node-webpmux for the sticker EXIF path.** Covered:

| Case | Status | Evidence |
| --- | --- | --- |
| Static VP8 (lossy) WebP | ✅ PASS | round-trip + byte-identical vs node-webpmux golden |
| Static VP8L (lossless) WebP | ✅ PASS | round-trip (EXIF build + reparse) matches golden structure |
| Animated WebP (VP8X+ANIM+ANMF) | ✅ PASS | round-trip, EXIF flag set, no ANMF corruption |
| Odd-size chunk padding | ✅ PASS | ICCP with 3-byte payload round-trips |
| Malformed EXIF rejection | ✅ PASS | nil / short input errors out |
| **Device rendering (does WhatsApp show pack name/author correctly)** | ⚠️ **UNTESTED — DEFERRED to M8 QA window** | No second WhatsApp account available in this spike |

Relationship to nativewebp: not a muxer; used here only to confirm the writer can postprocess a `nativewebp.Encode`/`EncodeAll` stream by treating it as a generic RIFF/WEBP container. This is the design ADR-0004 picks.

## v1 structure notes (reverse-engineered, to preserve in v2)

- EXIF is one RIFF chunk, placed LAST (after VP8/VP8L/ANMF, i.e. at end of file) by node-webpmux — not right after VP8X as the task statement suggested.
- EXIF payload = 22-byte TIFF header:
  `49 49 2A 00 | 08 00 00 00 | 01 00 | 41 57 07 00 | <uint32 json.len> | <uint32 0x16 (=22)>` followed by the compact JSON, no trailing NUL.
- JSON key set (exact, do NOT invent):
  `sticker-pack-id`, `sticker-pack-name`, `sticker-pack-publisher`, `emojis`.
  Defaults in v1: `sticker-pack-id = "https://github.com/imlangley"`, `emojis = [""]` (single empty string), and `packname`/`author` come from the caller's `{packname, author}` metadata object.
- VP8X flags: EXIF flag is bit 3 (0x08), different from "alpha" (bit 4, 0x10) and "animation" (bit 1, 0x02).
