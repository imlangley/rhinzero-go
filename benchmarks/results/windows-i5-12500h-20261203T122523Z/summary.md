# Local media benchmark

Synthetic fixtures; Go vs the real v1 Node pipeline. Times are wall-clock per run, bytes are final WebP/Opus bytes after EXIF.

## go-meta.json

- host: Langley
- os: windows
- arch: amd64
- go_version: go1.27.4
- gomaxprocs: 2
- ffmpeg: ffmpeg version N-127054-g9d3f0f2c58-20261001 Copyright (c) 2000-2026 the FFmpeg developers

## node-meta.json

- host: Langley
- arch: x64
- node_version: v26.13.1
- platform: win32
- sharp_version: 0.35.5
- v1_head: e368ae356a5617e95df90e0504532b4a91b7ea09
- cpu_model: 12th Gen Intel(R) Core(TM) i5-12500H
- cpu_count: 16

## Static stickers

| fixture | pipeline | n | bytes | median ms | min ms | SSIM | encoder |
|---|---|---:|---:|---:|---:|---:|---|
| static-alpha.png | go-convert | 3 | 53566 | 102.9 | 100.5 | 1.000 | purego |
| static-alpha.png | go-ladder | 3 | 17386 | 108.5 | 104.9 | 0.988 | ffmpeg |
| static-alpha.png | go-purego | 3 | 53566 | 101.0 | 101.0 | 1.000 | purego |
| static-alpha.png | v1-exif-img | 3 | 22554 | 87.8 | 83.4 | - |  |
| static-detail.png | go-convert | 3 | 62988 | 295.2 | 290.7 | 0.981 | ffmpeg |
| static-detail.png | go-ladder | 3 | 62988 | 149.5 | 148.8 | 0.981 | ffmpeg |
| static-detail.png | v1-exif-img | 3 | 44500 | 58.4 | 57.3 | - |  |
| static-flat.png | go-convert | 3 | 1686 | 95.6 | 95.4 | 1.000 | purego |
| static-flat.png | go-ladder | 3 | 1436 | 67.3 | 62.6 | 0.997 | ffmpeg |
| static-flat.png | go-purego | 3 | 1686 | 95.7 | 90.2 | 1.000 | purego |
| static-flat.png | v1-exif-img | 3 | 1494 | 22.2 | 21.7 | - |  |
| static-photo.jpg | go-convert | 3 | 2928 | 198.1 | 196.7 | 0.975 | ffmpeg |
| static-photo.jpg | go-ladder | 3 | 2928 | 77.0 | 76.6 | 0.975 | ffmpeg |
| static-photo.jpg | v1-exif-img | 3 | 2600 | 35.5 | 34.4 | - |  |
| static-text.png | go-convert | 3 | 15568 | 81.6 | 78.0 | 1.000 | purego |
| static-text.png | go-ladder | 3 | 8834 | 59.0 | 56.3 | 0.995 | ffmpeg |
| static-text.png | go-purego | 3 | 15568 | 81.0 | 78.2 | 1.000 | purego |
| static-text.png | v1-exif-img | 3 | 8500 | 21.8 | 21.7 | - |  |

## Animated stickers (end-to-end)

| fixture | pipeline | n | bytes | median ms | frames | duration ms | SSIM | SSIM min | tier |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| video-audio.mp4 | go-convert | 3 | 439128 | 1260.0 | 120 | 10000 | 0.944 | 0.886 | 384/12/q20 |
| video-hard.mp4 | go-convert | 3 | 255984 | 939.5 | 40 | 10000 | 0.895 | 0.851 | 192/4/q80 |
| video-moderate.mp4 | go-convert | 3 | 439128 | 1247.5 | 120 | 10000 | 0.944 | 0.886 | 384/12/q20 |
| video-short.mp4 | go-convert | 3 | 172022 | 754.3 | 48 | 4000 | 0.945 | 0.892 | 384/12/q20 |
| video-smooth.mp4 | go-convert | 3 | 246336 | 1898.7 | 150 | 10000 | 0.995 | 0.995 | 512/15/q80 |

## Fixed rungs (10 s)

| fixture | rung | bytes | median ms |
|---|---|---:|---:|
| video-hard.mp4 | 256/8/q60 | 580456 | 435.1 |
| video-hard.mp4 | 320/10/q60 | 1017136 | 767.6 |
| video-hard.mp4 | 384/12/q60 | 1622108 | 1226.8 |
| video-hard.mp4 | 384/15/q60 | 2027444 | 1515.3 |
| video-hard.mp4 | 384/24/q50 | 2984774 | 2326.1 |
| video-hard.mp4 | 512/15/q60 | 3181184 | 2515.1 |
| video-hard.mp4 | 512/15/q80 | 4297308 | 2746.7 |
| video-hard.mp4 | 512/24/q60 | 5090482 | 3990.1 |
| video-hard.mp4 | 512/30/q50 | 5853476 | 4884.2 |
| video-moderate.mp4 | 256/8/q60 | 282546 | 366.1 |
| video-moderate.mp4 | 320/10/q60 | 445252 | 620.9 |
| video-moderate.mp4 | 384/12/q60 | 689028 | 963.1 |
| video-moderate.mp4 | 384/15/q60 | 861554 | 1191.9 |
| video-moderate.mp4 | 384/24/q50 | 1276962 | 1778.0 |
| video-moderate.mp4 | 512/15/q60 | 1364076 | 1895.5 |
| video-moderate.mp4 | 512/15/q80 | 1785018 | 2006.3 |
| video-moderate.mp4 | 512/24/q60 | 2181654 | 2973.4 |
| video-moderate.mp4 | 512/30/q50 | 2503744 | 3617.7 |
| video-smooth.mp4 | 256/8/q60 | 42742 | 281.6 |
| video-smooth.mp4 | 320/10/q60 | 72288 | 483.4 |
| video-smooth.mp4 | 384/12/q60 | 107122 | 782.0 |
| video-smooth.mp4 | 384/15/q60 | 133870 | 958.7 |
| video-smooth.mp4 | 384/24/q50 | 195164 | 1453.1 |
| video-smooth.mp4 | 512/15/q60 | 204136 | 1649.2 |
| video-smooth.mp4 | 512/15/q80 | 246336 | 1694.4 |
| video-smooth.mp4 | 512/24/q60 | 326446 | 2581.1 |
| video-smooth.mp4 | 512/30/q50 | 376992 | 3173.5 |

## Encoder variants (video-moderate, 384/12/q60)

| variant | bytes | median ms |
|---|---:|---:|
| preset-icon-method6 | 689028 | 961.4 |
| preset-none-method4 | 617440 | 939.4 |
| preset-none-method6 | 617440 | 938.3 |

## Sound sticker

| pipeline | bitrate | n | bytes | webp | opus | median ms | SNR dB |
|---|---|---:|---:|---:|---:|---:|---:|
| go-opus | 32k | 3 | 53521 | - | - | 95.9 | 12 |
| go-opus | 48k | 3 | 69410 | - | - | 97.8 | 12 |
| go-opus | 64k | 3 | 84223 | - | - | 98.0 | 12 |
| go-opus | 96k | 3 | 150757 | - | - | 68.3 | 16 |
| go-makeSoundSticker |  | 3 | - | 439128 | 69410 | 1385.1 | - |
| go-waveform |  | 3 | - | - | - | 0.5 | - |

## Quote pipeline

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-encode | 3 | 88092 | 100.6 |
| go-pipeline | 3 | 88092 | 114.1 |
| go-render-image | 3 | - | 16.6 |
| go-render-png | 3 | 208924 | 50.8 |

## Converter

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-convert-jpeg | 3 | 339380 | 57.2 |
| go-convert-png | 3 | 3754326 | 307.4 |
| go-convert-mp3 | 3 | 160957 | 110.0 |
| go-convert-mp4 | 3 | 2259495 | 585.5 |
| go-convert-opus | 3 | 69410 | 144.6 |

## Notes

- SSIM is an 8x8-window luminance score against the source at 512x512; animated values are the mean over frames.
- Sound SNR aligns the decoded Opus to the source PCM before measuring; it is a rough codec-loss proxy, not a perceptual score.
- Go and Node runs use the ffmpeg binary each pipeline resolves on that host; versions are recorded above.
- Outputs are kept under `go/` and `v1/` for re-analysis and are git-ignored; JSONL and this summary are committed.
