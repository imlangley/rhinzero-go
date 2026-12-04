# Static sticker encoder comparison — latest tools (2026-12-04)

Five synthetic stills, four encoders, two phases, five rotated samples after
warmup, all on the production VPS (2 vCPU, serial, `nice -n 19`,
`GOMAXPROCS=2`). Source commit `fd53a15eae55`.

| Component | Version |
| --- | --- |
| Go | 1.27.4 |
| cwebp | **1.6.0** (official prebuilt, static) |
| FFmpeg | **n9.1** static build (2026-12-03) |
| Sharp | **0.35.6**, libvips 8.18.8, libwebp 1.6.0 |
| Node | **26.14.0** (worker only) |

Method: `internal/media/ffmpeg/encoder_compare_test.go` (`ENCODER_COMPARE=1`).
Timed window = decode/staging + resize (full only) + encode + read + common EXIF.
Scoring is outside. `full` uses each tool's resampler; `encode-only` gives every
tool the same Go-normalized 512×512 PNG. Lossy q80 is not equal quality across
encoders; SSIM is reported, not assumed.

Raw evidence: 550 rows, 0 failures, private temp `encoder-compare-20261204/`
(`latest-encoder-compare.jsonl`). No operator media/config/DB/session read.

## Full pipeline — lossy q80 (median ms / bytes / SSIM)

| Fixture | cwebp m4 | Sharp | FFmpeg icon | FFmpeg none m4 |
| --- | ---: | ---: | ---: | ---: |
| photo | **46.8** / 3008 / .97 | 50.8 / 3020 / .97 | 74.4 / 2928 / .97 | 74.0 / 3036 / .97 |
| detail | **94.3** / 68594 / .97 | 138.8 / 65660 / .98 | 157.6 / 62988 / .98 | 159.1 / 62000 / .98 |
| flat | 29.3 / 1420 / 1.00 | **25.3** / 1494 / 1.00 | 51.3 / 1436 / 1.00 | 51.2 / 1472 / 1.00 |
| text | **25.4** / 8080 / .99 | 25.9 / 8500 / .99 | 48.1 / 8834 / .99 | 48.1 / 8346 / .99 |
| alpha | **81.8** / 19932 / .96 | 126.3 / 23866 / .94 | 114.1 / 17386 / .99 | 109.9 / 17412 / .99 |

## Encode-only — same 512×512 pixels (median ms / bytes)

| Fixture | cwebp m4 | Sharp | FFmpeg icon | FFmpeg none m4 |
| --- | ---: | ---: | ---: | ---: |
| photo | **27.5** / 3010 | 28.6 / 3010 | 49.6 / 2922 | 44.3 / 3010 |
| detail | **40.7** / 65534 | 48.4 / 65534 | 63.6 / 67898 | 59.0 / 65534 |
| flat | **13.7** / 1500 | 17.1 / 1500 | 30.6 / 1408 | 31.2 / 1500 |
| text | **15.5** / 8478 | 23.5 / 8478 | 33.3 / 8980 | 33.2 / 8478 |
| alpha | **84.1** / 20156 | 116.8 / 20156 | 319.5 / 20050 | 92.9 / 20156 |

## Lossless (encode-only, fastest usable)

| Fixture | Fastest | Within 100 KiB? |
| --- | --- | --- |
| photo | cwebp z0 20.6 ms / 262794 B | no; z6 239468 B still over |
| detail | cwebp z0 19.4 ms / 671302 B | no; z6 439264 B still over |
| flat | Sharp 7.0 ms / 1136 B (cwebp z6 8.8 ms) | yes |
| text | cwebp z0 11.5 ms / 40922 B | yes; z6 12390 B |
| alpha | cwebp z0 16.1 ms / 78566 B | yes |

`cwebp z0` is fastest but only fits flat/text/alpha; photo/detail need lossy.
nativewebp remains pure Go but is slower and larger than cwebp/Sharp everywhere.

## System FFmpeg 6.1.1 vs latest 9.1 (same Go args, full lossy q80)

| Fixture | FFmpeg 6.1.1 icon | FFmpeg 9.1 icon | Change |
| --- | ---: | ---: | ---: |
| photo | 126.8 ms | 74.4 ms | **−41%** |
| detail | 216.0 ms | 157.6 ms | **−27%** |
| flat | 85.5 ms | 51.3 ms | **−40%** |
| text | 87.7 ms | 48.1 ms | **−45%** |
| alpha | 149.5 ms | 114.1 ms | **−24%** |

The production VPS still runs FFmpeg 6.1.1. Upgrading the host FFmpeg is the
cheapest improvement to the existing Go path: no Go code change, ~24–45% faster
static encodes. The 9.1 build was a static tarball in private temp, not a
production install; it must be installed and re-verified before adoption.

## Verdict

- **cwebp 1.6.0 is the best drop-in for the Go binary**: fastest on 3/5 full
  fixtures and on 4/5 encode-only, within 4 ms of Sharp on flat, and ~1.5–2×
  faster than FFmpeg 9.1. Host binary, no CGO; FFmpeg stays the fallback.
- **Sharp 0.35.6 wins flat and is close elsewhere**, but needs a resident Node
  worker and is not a Go-native dependency.
- **FFmpeg 9.1 is dramatically faster than the installed 6.1.1** and is the
  lowest-risk immediate upgrade; cwebp still wins overall.
- **nativewebp is not a speed win**; keep it as the dependency-free fallback.

Caveats: q80 SSIM differs (up to ~0.05 on alpha/detail); each `full` tool uses
its own resampler; five samples cannot rank sub-5% differences; Node version
affects worker overhead, not libvips encode. Production adoption of cwebp needs
ladder recalibration and a device check; upgrading FFmpeg needs a host install
and a fresh VPS run. No production encoder, ladder, service or data was changed.
