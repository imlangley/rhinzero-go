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
| static-alpha.png | go-convert | 3 | 53566 | 99.1 | 97.4 | 1.000 | purego |
| static-alpha.png | go-ladder | 3 | 17386 | 100.1 | 99.9 | 0.988 | ffmpeg |
| static-alpha.png | go-purego | 3 | 53566 | 97.9 | 97.6 | 1.000 | purego |
| static-alpha.png | v1-exif-img | 3 | 22554 | 88.6 | 87.1 | - |  |
| static-detail.png | go-convert | 3 | 62988 | 145.5 | 144.0 | 0.981 | ffmpeg |
| static-detail.png | go-ladder | 3 | 62988 | 141.1 | 140.6 | 0.981 | ffmpeg |
| static-detail.png | v1-exif-img | 3 | 44500 | 58.5 | 58.4 | - |  |
| static-flat.png | go-convert | 3 | 1686 | 90.2 | 87.7 | 1.000 | purego |
| static-flat.png | go-ladder | 3 | 1436 | 50.3 | 49.7 | 0.997 | ffmpeg |
| static-flat.png | go-purego | 3 | 1686 | 86.6 | 86.5 | 1.000 | purego |
| static-flat.png | v1-exif-img | 3 | 1494 | 22.8 | 21.8 | - |  |
| static-photo.jpg | go-convert | 3 | 2928 | 77.1 | 74.8 | 0.975 | ffmpeg |
| static-photo.jpg | go-ladder | 3 | 2928 | 70.9 | 68.0 | 0.975 | ffmpeg |
| static-photo.jpg | v1-exif-img | 3 | 2600 | 34.3 | 32.9 | - |  |
| static-text.png | go-convert | 3 | 15568 | 79.8 | 77.6 | 1.000 | purego |
| static-text.png | go-ladder | 3 | 8834 | 49.0 | 49.0 | 0.995 | ffmpeg |
| static-text.png | go-purego | 3 | 15568 | 79.3 | 77.1 | 1.000 | purego |
| static-text.png | v1-exif-img | 3 | 8500 | 22.5 | 21.0 | - |  |

## Animated stickers (end-to-end)

| fixture | pipeline | n | bytes | median ms | frames | duration ms | SSIM | SSIM min | tier |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| video-audio.mp4 | go-convert | 3 | 384368 | 1424.2 | 100 | 10000 | 0.962 | 0.958 | 320/10/q40 |
| video-hard.mp4 | go-convert | 3 | 356394 | 1003.0 | 60 | 10000 | 0.900 | 0.839 | 224/6/q60 |
| video-moderate.mp4 | go-convert | 3 | 384368 | 1412.0 | 100 | 10000 | 0.962 | 0.958 | 320/10/q40 |
| video-short.mp4 | go-convert | 3 | 224716 | 514.2 | 40 | 4000 | 0.967 | 0.965 | 320/10/q80 |
| video-smooth.mp4 | go-convert | 3 | 408064 | 3352.8 | 300 | 10000 | 0.995 | 0.994 | 512/30/q60 |

## Fixed rungs (10 s)

| fixture | rung | bytes | median ms | SSIM | SSIM min |
|---|---|---:|---:|---:|---:|
| video-hard.mp4 | 160/5/q60 | 181690 | 151.7 | 0.889 | 0.862 |
| video-hard.mp4 | 192/4/q60 | 189304 | 165.0 | 0.883 | 0.840 |
| video-hard.mp4 | 192/4/q80 | 255984 | 174.0 | 0.895 | 0.851 |
| video-hard.mp4 | 224/6/q20 | 210708 | 243.1 | 0.869 | 0.812 |
| video-hard.mp4 | 224/6/q40 | 294554 | 257.3 | 0.890 | 0.829 |
| video-hard.mp4 | 224/6/q60 | 356394 | 270.3 | 0.900 | 0.839 |
| video-hard.mp4 | 256/8/q20 | 342962 | 380.2 | 0.874 | 0.810 |
| video-hard.mp4 | 256/8/q60 | 580456 | 422.3 | 0.907 | 0.836 |
| video-hard.mp4 | 320/10/q20 | 601924 | 669.8 | 0.915 | 0.901 |
| video-hard.mp4 | 320/10/q60 | 1017136 | 746.4 | 0.943 | 0.931 |
| video-hard.mp4 | 384/12/q20 | 964172 | 1071.0 | 0.914 | 0.873 |
| video-hard.mp4 | 384/12/q60 | 1622108 | 1212.9 | 0.935 | 0.892 |
| video-hard.mp4 | 384/15/q60 | 2027444 | 1500.9 | 0.941 | 0.891 |
| video-hard.mp4 | 384/24/q50 | 2984774 | 2326.9 | 0.936 | 0.889 |
| video-hard.mp4 | 512/15/q60 | 3181184 | 2494.9 | 0.950 | 0.886 |
| video-hard.mp4 | 512/15/q80 | 4297308 | 2724.9 | 0.958 | 0.893 |
| video-hard.mp4 | 512/24/q60 | 5090482 | 3959.1 | 0.945 | 0.886 |
| video-hard.mp4 | 512/30/q50 | 5853476 | 4810.5 | 0.948 | 0.884 |
| video-moderate.mp4 | 192/4/q80 | 117702 | 164.2 | 0.896 | 0.865 |
| video-moderate.mp4 | 256/8/q20 | 184010 | 346.3 | 0.917 | 0.872 |
| video-moderate.mp4 | 256/8/q60 | 282546 | 339.7 | 0.922 | 0.877 |
| video-moderate.mp4 | 320/10/q20 | 300898 | 606.6 | 0.959 | 0.955 |
| video-moderate.mp4 | 320/10/q40 | 384368 | 566.6 | 0.962 | 0.958 |
| video-moderate.mp4 | 320/10/q60 | 445252 | 592.1 | 0.963 | 0.961 |
| video-moderate.mp4 | 384/12/q20 | 439128 | 974.1 | 0.944 | 0.886 |
| video-moderate.mp4 | 384/12/q30 | 536178 | 883.8 | 0.946 | 0.888 |
| video-moderate.mp4 | 384/12/q40 | 589150 | 894.2 | 0.946 | 0.885 |
| video-moderate.mp4 | 384/12/q60 | 689028 | 938.2 | 0.945 | 0.887 |
| video-moderate.mp4 | 384/15/q60 | 861554 | 1156.1 | 0.954 | 0.887 |
| video-moderate.mp4 | 384/24/q50 | 1276962 | 1744.9 | 0.948 | 0.889 |
| video-moderate.mp4 | 512/15/q60 | 1364076 | 1897.1 | 0.963 | 0.895 |
| video-moderate.mp4 | 512/15/q80 | 1785018 | 1933.1 | 0.967 | 0.897 |
| video-moderate.mp4 | 512/24/q60 | 2181654 | 2928.4 | 0.958 | 0.895 |
| video-moderate.mp4 | 512/30/q50 | 2503744 | 3565.6 | 0.963 | 0.895 |
| video-smooth.mp4 | 192/4/q80 | 17718 | 131.7 | 0.992 | 0.991 |
| video-smooth.mp4 | 256/8/q20 | 33004 | 278.6 | 0.992 | 0.991 |
| video-smooth.mp4 | 256/8/q60 | 42742 | 266.8 | 0.992 | 0.991 |
| video-smooth.mp4 | 320/10/q20 | 56276 | 562.8 | 0.991 | 0.989 |
| video-smooth.mp4 | 320/10/q60 | 72288 | 464.0 | 0.993 | 0.992 |
| video-smooth.mp4 | 384/12/q20 | 85830 | 932.1 | 0.992 | 0.990 |
| video-smooth.mp4 | 384/12/q60 | 107122 | 756.5 | 0.994 | 0.993 |
| video-smooth.mp4 | 384/15/q60 | 133870 | 928.1 | 0.994 | 0.993 |
| video-smooth.mp4 | 384/24/q50 | 195164 | 1437.8 | 0.994 | 0.993 |
| video-smooth.mp4 | 512/15/q60 | 204136 | 1629.1 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/15/q80 | 246336 | 1647.9 | 0.995 | 0.995 |
| video-smooth.mp4 | 512/24/q60 | 326446 | 2559.4 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/30/q50 | 376992 | 3131.0 | 0.995 | 0.994 |
| video-smooth.mp4 | 512/30/q60 | 408064 | 3179.8 | 0.995 | 0.994 |

## Encoder variants (video-moderate, 384/12/q60)

| variant | bytes | median ms | SSIM |
|---|---:|---:|---:|
| preset-icon-method6 | 689028 | 970.0 | 0.945 |
| preset-none-method4 | 617440 | 949.0 | 0.944 |
| preset-none-method6 | 617440 | 951.1 | 0.944 |

## Sound sticker

| pipeline | bitrate | n | bytes | webp | opus | median ms | SNR dB |
|---|---|---:|---:|---:|---:|---:|---:|
| go-opus | 32k | 3 | 53521 | - | - | 94.6 | 18 |
| go-opus | 48k | 3 | 69410 | - | - | 98.5 | 18 |
| go-opus | 64k | 3 | 84223 | - | - | 98.3 | 18 |
| go-opus | 96k | 3 | 150757 | - | - | 59.2 | 22 |
| v1-opus-48k |  | 3 | 69410 | - | - | 96.7 | - |
| go-makeSoundSticker |  | 3 | - | 384368 | 69410 | 1554.7 | - |
| go-waveform |  | 3 | - | - | - | 0.5 | - |
| v1-waveform |  | 3 | 64 | - | - | 43.3 | - |

## Quote pipeline

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-encode | 3 | 88092 | 98.7 |
| go-pipeline | 3 | 88092 | 117.4 |
| go-render-image | 3 | - | 17.2 |
| go-render-png | 3 | 208924 | 51.5 |

## Converter

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-convert-jpeg | 3 | 339380 | 57.6 |
| go-convert-png | 3 | 3754326 | 287.4 |
| go-convert-mp3 | 3 | 160957 | 96.0 |
| go-convert-mp4 | 3 | 2259495 | 564.7 |
| go-convert-opus | 3 | 69410 | 130.4 |

## Notes

- SSIM is an 8x8-window luminance score against the source at 512x512; animated values are the mean over frames.
- Sound SNR aligns the decoded Opus to the source PCM before measuring; it is a rough codec-loss proxy, not a perceptual score.
- Go and Node runs use the ffmpeg binary each pipeline resolves on that host; versions are recorded above.
- Outputs are kept under `go/` and `v1/` for re-analysis and are git-ignored; JSONL and this summary are committed.
