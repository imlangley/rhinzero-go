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
| static-alpha.png | go-convert | 3 | 53566 | 107.2 | 105.5 | 1.000 | purego |
| static-alpha.png | go-ladder | 3 | 17386 | 106.1 | 105.6 | 0.988 | ffmpeg |
| static-alpha.png | go-purego | 3 | 53566 | 101.9 | 101.4 | 1.000 | purego |
| static-alpha.png | v1-exif-img | 3 | 22554 | 87.6 | 86.1 | - |  |
| static-detail.png | go-convert | 3 | 62988 | 321.4 | 314.0 | 0.981 | ffmpeg |
| static-detail.png | go-ladder | 3 | 62988 | 159.1 | 151.5 | 0.981 | ffmpeg |
| static-detail.png | v1-exif-img | 3 | 44500 | 57.6 | 56.8 | - |  |
| static-flat.png | go-convert | 3 | 1686 | 88.3 | 87.6 | 1.000 | purego |
| static-flat.png | go-ladder | 3 | 1436 | 60.7 | 60.1 | 0.997 | ffmpeg |
| static-flat.png | go-purego | 3 | 1686 | 91.2 | 86.7 | 1.000 | purego |
| static-flat.png | v1-exif-img | 3 | 1494 | 23.3 | 21.7 | - |  |
| static-photo.jpg | go-convert | 3 | 2928 | 202.9 | 194.3 | 0.975 | ffmpeg |
| static-photo.jpg | go-ladder | 3 | 2928 | 93.5 | 93.2 | 0.975 | ffmpeg |
| static-photo.jpg | v1-exif-img | 3 | 2600 | 36.0 | 32.8 | - |  |
| static-text.png | go-convert | 3 | 15568 | 79.3 | 79.0 | 1.000 | purego |
| static-text.png | go-ladder | 3 | 8834 | 67.6 | 60.5 | 0.995 | ffmpeg |
| static-text.png | go-purego | 3 | 15568 | 81.4 | 78.8 | 1.000 | purego |
| static-text.png | v1-exif-img | 3 | 8500 | 24.5 | 21.5 | - |  |

## Animated stickers (end-to-end)

| fixture | pipeline | n | bytes | median ms | frames | duration ms | SSIM | SSIM min | tier |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| video-audio.mp4 | go-convert | 3 | 439128 | 1266.9 | 120 | 10000 | 0.944 | 0.886 | 384/12/q20 |
| video-hard.mp4 | go-convert | 3 | 255984 | 962.1 | 40 | 10000 | 0.895 | 0.851 | 192/4/q80 |
| video-moderate.mp4 | go-convert | 3 | 439128 | 1287.3 | 120 | 10000 | 0.944 | 0.886 | 384/12/q20 |
| video-short.mp4 | go-convert | 3 | 172022 | 714.2 | 48 | 4000 | 0.945 | 0.892 | 384/12/q20 |
| video-smooth.mp4 | go-convert | 3 | 246336 | 1933.8 | 150 | 10000 | 0.995 | 0.995 | 512/15/q80 |

## Fixed rungs (10 s)

| fixture | rung | bytes | median ms | SSIM | SSIM min |
|---|---|---:|---:|---:|---:|
| video-hard.mp4 | 192/4/q80 | 255984 | 184.7 | 0.895 | 0.851 |
| video-hard.mp4 | 256/8/q20 | 342962 | 397.1 | 0.874 | 0.810 |
| video-hard.mp4 | 256/8/q60 | 580456 | 439.6 | 0.907 | 0.836 |
| video-hard.mp4 | 320/10/q20 | 601924 | 687.4 | 0.915 | 0.901 |
| video-hard.mp4 | 320/10/q60 | 1017136 | 776.5 | 0.943 | 0.931 |
| video-hard.mp4 | 384/12/q20 | 964172 | 1110.9 | 0.914 | 0.873 |
| video-hard.mp4 | 384/12/q60 | 1622108 | 1254.0 | 0.935 | 0.892 |
| video-hard.mp4 | 384/15/q60 | 2027444 | 1540.2 | 0.941 | 0.891 |
| video-hard.mp4 | 384/24/q50 | 2984774 | 2358.9 | 0.936 | 0.889 |
| video-hard.mp4 | 512/15/q60 | 3181184 | 2537.5 | 0.950 | 0.886 |
| video-hard.mp4 | 512/15/q80 | 4297308 | 2784.4 | 0.958 | 0.893 |
| video-hard.mp4 | 512/24/q60 | 5090482 | 4036.9 | 0.945 | 0.886 |
| video-hard.mp4 | 512/30/q50 | 5853476 | 4897.0 | 0.948 | 0.884 |
| video-moderate.mp4 | 192/4/q80 | 117702 | 176.9 | 0.896 | 0.865 |
| video-moderate.mp4 | 256/8/q20 | 184010 | 375.1 | 0.917 | 0.872 |
| video-moderate.mp4 | 256/8/q60 | 282546 | 372.0 | 0.922 | 0.877 |
| video-moderate.mp4 | 320/10/q20 | 300898 | 645.4 | 0.959 | 0.955 |
| video-moderate.mp4 | 320/10/q60 | 445252 | 624.1 | 0.963 | 0.961 |
| video-moderate.mp4 | 384/12/q20 | 439128 | 1020.5 | 0.944 | 0.886 |
| video-moderate.mp4 | 384/12/q60 | 689028 | 990.0 | 0.945 | 0.887 |
| video-moderate.mp4 | 384/15/q60 | 861554 | 1209.0 | 0.954 | 0.887 |
| video-moderate.mp4 | 384/24/q50 | 1276962 | 1831.3 | 0.948 | 0.889 |
| video-moderate.mp4 | 512/15/q60 | 1364076 | 1922.6 | 0.963 | 0.895 |
| video-moderate.mp4 | 512/15/q80 | 1785018 | 1983.1 | 0.967 | 0.897 |
| video-moderate.mp4 | 512/24/q60 | 2181654 | 3037.6 | 0.958 | 0.895 |
| video-moderate.mp4 | 512/30/q50 | 2503744 | 3697.5 | 0.963 | 0.895 |
| video-smooth.mp4 | 192/4/q80 | 17718 | 137.8 | 0.992 | 0.991 |
| video-smooth.mp4 | 256/8/q20 | 33004 | 301.3 | 0.992 | 0.991 |
| video-smooth.mp4 | 256/8/q60 | 42742 | 292.1 | 0.992 | 0.991 |
| video-smooth.mp4 | 320/10/q20 | 56276 | 611.1 | 0.991 | 0.989 |
| video-smooth.mp4 | 320/10/q60 | 72288 | 538.1 | 0.993 | 0.992 |
| video-smooth.mp4 | 384/12/q20 | 85830 | 972.0 | 0.992 | 0.990 |
| video-smooth.mp4 | 384/12/q60 | 107122 | 803.1 | 0.994 | 0.993 |
| video-smooth.mp4 | 384/15/q60 | 133870 | 984.8 | 0.994 | 0.993 |
| video-smooth.mp4 | 384/24/q50 | 195164 | 1505.6 | 0.994 | 0.993 |
| video-smooth.mp4 | 512/15/q60 | 204136 | 1679.8 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/15/q80 | 246336 | 1721.7 | 0.995 | 0.995 |
| video-smooth.mp4 | 512/24/q60 | 326446 | 2642.5 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/30/q50 | 376992 | 3236.1 | 0.995 | 0.994 |

## Encoder variants (video-moderate, 384/12/q60)

| variant | bytes | median ms | SSIM |
|---|---:|---:|---:|
| preset-icon-method6 | 689028 | 984.4 | 0.945 |
| preset-none-method4 | 617440 | 966.3 | 0.944 |
| preset-none-method6 | 617440 | 962.0 | 0.944 |

## Sound sticker

| pipeline | bitrate | n | bytes | webp | opus | median ms | SNR dB |
|---|---|---:|---:|---:|---:|---:|---:|
| go-opus | 32k | 3 | 53521 | - | - | 96.8 | 12 |
| go-opus | 48k | 3 | 69410 | - | - | 99.4 | 12 |
| go-opus | 64k | 3 | 84223 | - | - | 99.5 | 12 |
| go-opus | 96k | 3 | 150757 | - | - | 60.4 | 16 |
| v1-opus-48k |  | 3 | 69410 | - | - | 100.0 | - |
| go-makeSoundSticker |  | 3 | - | 439128 | 69410 | 1427.0 | - |
| go-waveform |  | 3 | - | - | - | 0.0 | - |
| v1-waveform |  | 3 | 64 | - | - | 45.5 | - |

## Quote pipeline

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-encode | 3 | 88092 | 99.4 |
| go-pipeline | 3 | 88092 | 116.0 |
| go-render-image | 3 | - | 18.1 |
| go-render-png | 3 | 208924 | 50.9 |

## Converter

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-convert-jpeg | 3 | 339380 | 57.6 |
| go-convert-png | 3 | 3754326 | 293.1 |
| go-convert-mp3 | 3 | 160957 | 95.9 |
| go-convert-mp4 | 3 | 2259495 | 585.3 |
| go-convert-opus | 3 | 69410 | 130.4 |

## Notes

- SSIM is an 8x8-window luminance score against the source at 512x512; animated values are the mean over frames.
- Sound SNR aligns the decoded Opus to the source PCM before measuring; it is a rough codec-loss proxy, not a perceptual score.
- Go and Node runs use the ffmpeg binary each pipeline resolves on that host; versions are recorded above.
- Outputs are kept under `go/` and `v1/` for re-analysis and are git-ignored; JSONL and this summary are committed.
