# Static sticker encoder comparison — 2026-12-04

Five synthetic fixtures, four encoders, two phases, five rotated samples after
warmup. All runs are on the production VPS (2 vCPU, low recorded load), serial
with `nice -n 19`, `GOMAXPROCS=2`. Source commit `5ea0a3f1dbf6`.

| Component | Version |
| --- | --- |
| Go | 1.27.4 |
| FFmpeg | 6.1.1-3ubuntu5 (libwebp) |
| cwebp | 1.3.2 (system package `webp=1.3.2-0.4build3`) |
| Sharp | 0.35.5, libvips 8.18.7, bundled libwebp 1.6.0 |
| Node | 22.23.5 |

Method: `internal/media/ffmpeg/encoder_compare_test.go` (`ENCODER_COMPARE=1`).
The timed window includes decode/staging, resize where applicable, encode,
output read and the same EXIF injection for every tool. SSIM/alpha scoring is
outside the window. `full` lets each tool decode the original and stretch to
512×512; `encode-only` gives every tool the same Go-normalized 512×512 PNG.
Lossy q80 is **not** equal quality across encoders; SSIM is reported, not
assumed.

Raw evidence: 550 rows, 0 failures, kept outside Git (private temp
`encoder-compare-20261204/encoder-compare.jsonl`). Fixtures are synthetic; no
operator media, config, DB or session was read.

## Full pipeline — lossy q80 (median ms / bytes after EXIF / SSIM)

| Fixture | Sharp | cwebp m4 | FFmpeg icon (current Go) | FFmpeg none m4 |
| --- | ---: | ---: | ---: | ---: |
| photo | **44.9** / 3020 / .97 | 49.5 / 3008 / .97 | 126.8 / 2928 / .97 | 119.6 / 3036 / .97 |
| detail | 128.8 / 65660 / .98 | **100.1** / 68594 / .97 | 216.0 / 62988 / .98 | 190.3 / 62000 / .98 |
| flat | **26.6** / 1494 / 1.00 | 31.2 / 1420 / 1.00 | 85.5 / 1436 / 1.00 | 84.1 / 1472 / 1.00 |
| text | **27.6** / 8500 / .99 | 29.8 / 8080 / .99 | 87.7 / 8836 / .99 | 90.6 / 8346 / .99 |
| alpha | 115.1 / 23866 / .94 | **88.7** / 19940 / .96 | 149.5 / 18722 / .99 | 150.5 / 18746 / .99 |

## Encode-only — same 512×512 pixels (median ms / bytes / SSIM)

| Fixture | Sharp q80 | cwebp m4 | FFmpeg icon | FFmpeg none m4 |
| --- | ---: | ---: | ---: | ---: |
| photo | 27.9 / 3010 / .97 | **26.4** / 3010 / .97 | 96.8 / 2922 / .97 | 77.7 / 3010 / .97 |
| detail | 73.2 / 65534 / .98 | **51.0** / 65534 / .98 | 105.1 / 67898 / .98 | 106.2 / 65534 / .98 |
| flat | 16.9 / 1500 / 1.00 | 17.3 / 1500 / 1.00 | 77.6 / 1408 / 1.00 | 67.2 / 1500 / 1.00 |
| text | 19.1 / 8478 / .99 | 19.3 / 8478 / .99 | 68.5 / 8974 / 1.00 | 68.9 / 8478 / .99 |
| alpha | 103.7 / 20156 / .99 | **76.8** / 23648 / .99 | 142.1 / 23544 / .99 | 128.4 / 23648 / .99 |

## Lossless (encode-only, bytes / ms)

| Fixture | Sharp | cwebp z0 | cwebp z6 | FFmpeg m0 | nativewebp speed/best |
| --- | ---: | ---: | ---: | ---: | ---: |
| photo | 239378 / 213.8 | 262786 / **23.2** | 239468 / 155.3 | 239468 / 210.0 | 260050 / 106.4 · 258050 / 119.4 |
| detail | 439710 / 352.4 | 671302 / **24.6** | 439264 / 219.8 | 439264 / 299.0 | 507770 / 114.5 · 508642 / 136.5 |
| flat | **1136 / 7.5** | 27380 / 12.3 | 1136 / 11.3 | 1136 / 61.1 | 1654 / 99.6 · 1686 / 108.5 |
| text | **12390 / 34.6** | 40922 / 14.2 | 12390 / 29.3 | 12390 / 78.8 | 16074 / 94.9 · 15568 / 106.0 |
| alpha | 36632 / 153.9 | 76754 / **18.6** | 36628 / 126.7 | 36628 / 208.6 | 53782 / 118.5 · 53566 / 143.7 |

`cwebp z0` is the fastest lossless mode but its files are far over the 100 KiB
static budget on photo/detail; only `z6` is usable there. `nativewebp` remains
pure Go and dependency-free but is slower and larger than cwebp/sharp on every
fixture.

## Verdict

- **Fastest overall, and the best drop-in for this Go binary: cwebp.**
  It wins full-pipeline detail and alpha, is within 10% of Sharp on photo/text,
  and beats the current FFmpeg path by roughly 1.4–2.5×. It is a host binary,
  so the Go binary stays `CGO_ENABLED=0`; when absent, FFmpeg remains a fallback.
- **Sharp/libvips is the fastest on photo, flat and text**, but it needs a
  resident Node worker and the v1 `node_modules`; it is not a Go-native option
  and adds a second runtime to the bot.
- **Current FFmpeg/libwebp path is the slowest static encoder** on all five
  fixtures, even with `-threads 1`. `-preset none -method 4` helps detail/text
  but remains slower than cwebp/Sharp.
- **nativewebp is not a speed win.** Keep it only for the dependency-free
  fallback/lossless quality path.

Do not read this as q80 parity: SSIM differs by up to 0.05 on alpha/detail, and
each tool uses its own resampler in `full`. Bytes are close between Sharp and
cwebp, which makes cwebp the closer drop-in to v1's output, but only a device
check and a ladder recalibration can confirm the production choice.

## If adopted

1. Add cwebp as an optional static encoder with an FFmpeg fallback; keep the
   static ladder and its byte model, but recalibrate `qualityScale` because
   cwebp output size differs.
2. Re-run this harness on the VPS with the new ladder, then device-check
   stickers. Do not deploy from this comparison alone.
3. Do not add libvips/CGO; that breaks the static single-binary deploy.

No production encoder was changed by this measurement.
