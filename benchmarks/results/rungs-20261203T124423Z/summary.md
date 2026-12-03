# Local media benchmark

Synthetic fixtures; Go vs the real v1 Node pipeline. Times are wall-clock per run, bytes are final WebP/Opus bytes after EXIF.

## go-meta.json

- host: Langley
- os: windows
- arch: amd64
- go_version: go1.27.4
- gomaxprocs: 2
- ffmpeg: ffmpeg version N-127054-g9d3f0f2c58-20261001 Copyright (c) 2000-2026 the FFmpeg developers

## Static stickers

| fixture | pipeline | n | bytes | median ms | min ms | SSIM | encoder |
|---|---|---:|---:|---:|---:|---:|---|
| static-alpha.png | go-convert | 3 | 53566 | 102.5 | 101.8 | 1.000 | purego |
| static-alpha.png | go-ladder | 3 | 17386 | 109.0 | 106.6 | 0.988 | ffmpeg |
| static-alpha.png | go-purego | 3 | 53566 | 101.0 | 100.4 | 1.000 | purego |
| static-detail.png | go-convert | 3 | 62988 | 295.5 | 295.0 | 0.981 | ffmpeg |
| static-detail.png | go-ladder | 3 | 62988 | 150.1 | 150.0 | 0.981 | ffmpeg |
| static-flat.png | go-convert | 3 | 1686 | 90.1 | 89.5 | 1.000 | purego |
| static-flat.png | go-ladder | 3 | 1436 | 59.8 | 58.6 | 0.997 | ffmpeg |
| static-flat.png | go-purego | 3 | 1686 | 90.3 | 89.3 | 1.000 | purego |
| static-photo.jpg | go-convert | 3 | 2928 | 190.4 | 189.0 | 0.975 | ffmpeg |
| static-photo.jpg | go-ladder | 3 | 2928 | 78.7 | 77.0 | 0.975 | ffmpeg |
| static-text.png | go-convert | 3 | 15568 | 79.5 | 78.3 | 1.000 | purego |
| static-text.png | go-ladder | 3 | 8834 | 58.0 | 57.7 | 0.995 | ffmpeg |
| static-text.png | go-purego | 3 | 15568 | 79.6 | 79.1 | 1.000 | purego |

## Animated stickers (end-to-end)

| fixture | pipeline | n | bytes | median ms | frames | duration ms | SSIM | SSIM min | tier |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| video-audio.mp4 | go-convert | 3 | 439128 | 1274.8 | 120 | 10000 | 0.944 | 0.886 | 384/12/q20 |
| video-hard.mp4 | go-convert | 3 | 255984 | 982.5 | 40 | 10000 | 0.895 | 0.851 | 192/4/q80 |
| video-moderate.mp4 | go-convert | 3 | 439128 | 1272.5 | 120 | 10000 | 0.944 | 0.886 | 384/12/q20 |
| video-short.mp4 | go-convert | 3 | 172022 | 701.6 | 48 | 4000 | 0.945 | 0.892 | 384/12/q20 |
| video-smooth.mp4 | go-convert | 3 | 246336 | 1921.5 | 150 | 10000 | 0.995 | 0.995 | 512/15/q80 |

## Fixed rungs (10 s)

| fixture | rung | bytes | median ms | SSIM | SSIM min |
|---|---|---:|---:|---:|---:|
| video-hard.mp4 | 160/5/q60 | 181690 | 167.3 | 0.889 | 0.862 |
| video-hard.mp4 | 192/4/q60 | 189304 | 177.4 | 0.883 | 0.840 |
| video-hard.mp4 | 192/4/q80 | 255984 | 187.6 | 0.895 | 0.851 |
| video-hard.mp4 | 224/6/q20 | 210708 | 257.9 | 0.869 | 0.812 |
| video-hard.mp4 | 224/6/q40 | 294554 | 274.1 | 0.890 | 0.829 |
| video-hard.mp4 | 224/6/q60 | 356394 | 285.3 | 0.900 | 0.839 |
| video-hard.mp4 | 256/8/q20 | 342962 | 397.8 | 0.874 | 0.810 |
| video-hard.mp4 | 256/8/q60 | 580456 | 448.1 | 0.907 | 0.836 |
| video-hard.mp4 | 320/10/q20 | 601924 | 690.6 | 0.915 | 0.901 |
| video-hard.mp4 | 320/10/q60 | 1017136 | 766.9 | 0.943 | 0.931 |
| video-hard.mp4 | 384/12/q20 | 964172 | 1106.6 | 0.914 | 0.873 |
| video-hard.mp4 | 384/12/q60 | 1622108 | 1232.7 | 0.935 | 0.892 |
| video-hard.mp4 | 384/15/q60 | 2027444 | 1529.5 | 0.941 | 0.891 |
| video-hard.mp4 | 384/24/q50 | 2984774 | 2355.8 | 0.936 | 0.889 |
| video-hard.mp4 | 512/15/q60 | 3181184 | 2571.1 | 0.950 | 0.886 |
| video-hard.mp4 | 512/15/q80 | 4297308 | 2871.2 | 0.958 | 0.893 |
| video-hard.mp4 | 512/24/q60 | 5090482 | 4062.1 | 0.945 | 0.886 |
| video-hard.mp4 | 512/30/q50 | 5853476 | 5014.8 | 0.948 | 0.884 |
| video-moderate.mp4 | 192/4/q80 | 117702 | 176.6 | 0.896 | 0.865 |
| video-moderate.mp4 | 256/8/q20 | 184010 | 369.9 | 0.917 | 0.872 |
| video-moderate.mp4 | 256/8/q60 | 282546 | 372.2 | 0.922 | 0.877 |
| video-moderate.mp4 | 320/10/q20 | 300898 | 648.1 | 0.959 | 0.955 |
| video-moderate.mp4 | 320/10/q40 | 384368 | 603.8 | 0.962 | 0.958 |
| video-moderate.mp4 | 320/10/q60 | 445252 | 627.3 | 0.963 | 0.961 |
| video-moderate.mp4 | 384/12/q20 | 439128 | 1011.1 | 0.944 | 0.886 |
| video-moderate.mp4 | 384/12/q30 | 536178 | 933.9 | 0.946 | 0.888 |
| video-moderate.mp4 | 384/12/q40 | 589150 | 943.7 | 0.946 | 0.885 |
| video-moderate.mp4 | 384/12/q60 | 689028 | 984.4 | 0.945 | 0.887 |
| video-moderate.mp4 | 384/15/q60 | 861554 | 1210.8 | 0.954 | 0.887 |
| video-moderate.mp4 | 384/24/q50 | 1276962 | 1830.8 | 0.948 | 0.889 |
| video-moderate.mp4 | 512/15/q60 | 1364076 | 1921.8 | 0.963 | 0.895 |
| video-moderate.mp4 | 512/15/q80 | 1785018 | 2007.2 | 0.967 | 0.897 |
| video-moderate.mp4 | 512/24/q60 | 2181654 | 3034.2 | 0.958 | 0.895 |
| video-moderate.mp4 | 512/30/q50 | 2503744 | 3685.0 | 0.963 | 0.895 |
| video-smooth.mp4 | 192/4/q80 | 17718 | 135.1 | 0.992 | 0.991 |
| video-smooth.mp4 | 256/8/q20 | 33004 | 301.8 | 0.992 | 0.991 |
| video-smooth.mp4 | 256/8/q60 | 42742 | 287.3 | 0.992 | 0.991 |
| video-smooth.mp4 | 320/10/q20 | 56276 | 593.6 | 0.991 | 0.989 |
| video-smooth.mp4 | 320/10/q60 | 72288 | 490.9 | 0.993 | 0.992 |
| video-smooth.mp4 | 384/12/q20 | 85830 | 959.6 | 0.992 | 0.990 |
| video-smooth.mp4 | 384/12/q60 | 107122 | 806.6 | 0.994 | 0.993 |
| video-smooth.mp4 | 384/15/q60 | 133870 | 977.1 | 0.994 | 0.993 |
| video-smooth.mp4 | 384/24/q50 | 195164 | 1492.0 | 0.994 | 0.993 |
| video-smooth.mp4 | 512/15/q60 | 204136 | 1672.6 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/15/q80 | 246336 | 1711.3 | 0.995 | 0.995 |
| video-smooth.mp4 | 512/24/q60 | 326446 | 2635.1 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/30/q50 | 376992 | 3241.6 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/30/q60 | 408064 | 3243.1 | 0.995 | 0.994 |

## Encoder variants (video-moderate, 384/12/q60)

| variant | bytes | median ms | SSIM |
|---|---:|---:|---:|
| preset-icon-method6 | 689028 | 971.9 | 0.945 |
| preset-none-method4 | 617440 | 946.3 | 0.944 |
| preset-none-method6 | 617440 | 954.7 | 0.944 |

## Sound sticker

| pipeline | bitrate | n | bytes | webp | opus | median ms | SNR dB |
|---|---|---:|---:|---:|---:|---:|---:|

## Quote pipeline

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|

## Converter

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-convert-jpeg | 3 | 339380 | 58.2 |
| go-convert-png | 3 | 3754326 | 286.6 |
| go-convert-mp3 | 3 | 160957 | 96.0 |
| go-convert-mp4 | 3 | 2259495 | 572.4 |
| go-convert-opus | 3 | 69410 | 130.0 |

## Notes

- SSIM is an 8x8-window luminance score against the source at 512x512; animated values are the mean over frames.
- Sound SNR aligns the decoded Opus to the source PCM before measuring; it is a rough codec-loss proxy, not a perceptual score.
- Go and Node runs use the ffmpeg binary each pipeline resolves on that host; versions are recorded above.
- Outputs are kept under `go/` and `v1/` for re-analysis and are git-ignored; JSONL and this summary are committed.
