# Local media benchmark

Synthetic fixtures; Go vs the real v1 Node pipeline. Times are wall-clock per run, bytes are final WebP/Opus bytes after EXIF.

## go-meta.json

- host: control-furina-sg
- os: linux
- arch: amd64
- go_version: go1.27.4
- gomaxprocs: 2
- ffmpeg: ffmpeg version 6.1.1-3ubuntu5 Copyright (c) 2000-2023 the FFmpeg developers

## node-meta.json

- host: control-furina-sg
- arch: x64
- node_version: v22.23.5
- platform: linux
- sharp_version: 0.35.5
- cpu_model: AMD EPYC 7763 64-Core Processor
- cpu_count: 2

## Static stickers

| fixture | pipeline | n | bytes | median ms | min ms | SSIM | encoder |
|---|---|---:|---:|---:|---:|---:|---|
| static-alpha.png | go-convert | 3 | 53566 | 189.1 | 174.7 | 1.000 | purego |
| static-alpha.png | go-ladder | 3 | 18722 | 149.8 | 147.2 | 0.988 | ffmpeg |
| static-alpha.png | go-purego | 3 | 53566 | 160.5 | 156.6 | 1.000 | purego |
| static-alpha.png | v1-exif-img | 3 | 22554 | 124.6 | 115.5 | - |  |
| static-detail.png | go-convert | 3 | 62988 | 223.4 | 222.5 | 0.981 | ffmpeg |
| static-detail.png | go-ladder | 3 | 62988 | 262.4 | 252.4 | 0.981 | ffmpeg |
| static-detail.png | v1-exif-img | 3 | 44500 | 90.6 | 69.0 | - |  |
| static-flat.png | go-convert | 3 | 1686 | 170.5 | 151.3 | 1.000 | purego |
| static-flat.png | go-ladder | 3 | 1436 | 101.6 | 101.2 | 0.997 | ffmpeg |
| static-flat.png | go-purego | 3 | 1686 | 152.2 | 149.7 | 1.000 | purego |
| static-flat.png | v1-exif-img | 3 | 1494 | 32.6 | 32.2 | - |  |
| static-photo.jpg | go-convert | 3 | 2928 | 107.2 | 105.6 | 0.975 | ffmpeg |
| static-photo.jpg | go-ladder | 3 | 2928 | 106.1 | 104.3 | 0.975 | ffmpeg |
| static-photo.jpg | v1-exif-img | 3 | 2600 | 41.9 | 39.0 | - |  |
| static-text.png | go-convert | 3 | 15568 | 132.2 | 131.8 | 1.000 | purego |
| static-text.png | go-ladder | 3 | 8836 | 85.2 | 83.7 | 0.995 | ffmpeg |
| static-text.png | go-purego | 3 | 15568 | 133.3 | 131.4 | 1.000 | purego |
| static-text.png | v1-exif-img | 3 | 8500 | 33.5 | 29.7 | - |  |

## Animated stickers (end-to-end)

| fixture | pipeline | n | bytes | median ms | frames | duration ms | SSIM | SSIM min | tier |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| video-audio.mp4 | go-convert | 3 | 383302 | 2720.4 | 100 | 10000 | 0.963 | 0.959 | 320/10/q40 |
| video-audio.mp4 | v1-exif-vid | 3 | 506228 | 1699.9 | 0 | 0 | - | - |  |
| video-hard.mp4 | go-convert | 3 | 356354 | 1784.1 | 60 | 10000 | 0.900 | 0.840 | 224/6/q60 |
| video-hard.mp4 | v1-exif-vid | 3 | 342724 | 2221.3 | 0 | 0 | - | - |  |
| video-moderate.mp4 | go-convert | 3 | 383302 | 2855.3 | 100 | 10000 | 0.963 | 0.959 | 320/10/q40 |
| video-moderate.mp4 | v1-exif-vid | 3 | 506228 | 1705.6 | 0 | 0 | - | - |  |
| video-short.mp4 | go-convert | 3 | 224186 | 889.0 | 40 | 4000 | 0.967 | 0.965 | 320/10/q80 |
| video-short.mp4 | v1-exif-vid | 3 | 466248 | 1375.5 | 0 | 0 | - | - |  |
| video-smooth.mp4 | go-convert | 3 | 227848 | 3154.1 | 150 | 10000 | 0.999 | 0.998 | 512/15/q80 |
| video-smooth.mp4 | v1-exif-vid | 3 | 227848 | 3129.1 | 0 | 0 | - | - |  |

## Fixed rungs (10 s)

| fixture | rung | bytes | median ms | SSIM | SSIM min |
|---|---|---:|---:|---:|---:|
| video-hard.mp4 | 160/5/q60 | 181610 | 406.7 | 0.889 | 0.862 |
| video-hard.mp4 | 192/4/q60 | 189440 | 441.7 | 0.884 | 0.840 |
| video-hard.mp4 | 192/4/q80 | 255702 | 454.8 | 0.895 | 0.852 |
| video-hard.mp4 | 224/6/q20 | 210742 | 594.3 | 0.869 | 0.813 |
| video-hard.mp4 | 224/6/q40 | 294728 | 606.7 | 0.890 | 0.827 |
| video-hard.mp4 | 224/6/q60 | 356354 | 601.0 | 0.900 | 0.840 |
| video-hard.mp4 | 256/8/q20 | 342724 | 697.9 | 0.874 | 0.810 |
| video-hard.mp4 | 256/8/q60 | 580050 | 732.8 | 0.907 | 0.836 |
| video-hard.mp4 | 320/10/q20 | 602080 | 1046.9 | 0.915 | 0.902 |
| video-hard.mp4 | 320/10/q60 | 1017204 | 1218.4 | 0.943 | 0.931 |
| video-hard.mp4 | 384/12/q20 | 964024 | 1640.5 | 0.914 | 0.874 |
| video-hard.mp4 | 384/12/q60 | 1622036 | 1992.7 | 0.935 | 0.892 |
| video-hard.mp4 | 384/15/q60 | 2027068 | 2194.3 | 0.941 | 0.891 |
| video-hard.mp4 | 384/24/q50 | 2985260 | 3278.6 | 0.936 | 0.890 |
| video-hard.mp4 | 512/15/q60 | 3181908 | 3752.4 | 0.950 | 0.886 |
| video-hard.mp4 | 512/15/q80 | 4299178 | 4633.4 | 0.958 | 0.893 |
| video-hard.mp4 | 512/24/q60 | 5091068 | 5597.2 | 0.945 | 0.886 |
| video-hard.mp4 | 512/30/q50 | 5853944 | 6903.7 | 0.948 | 0.884 |
| video-moderate.mp4 | 192/4/q80 | 117526 | 496.7 | 0.897 | 0.865 |
| video-moderate.mp4 | 256/8/q20 | 183522 | 787.5 | 0.917 | 0.874 |
| video-moderate.mp4 | 256/8/q60 | 282036 | 833.7 | 0.922 | 0.878 |
| video-moderate.mp4 | 320/10/q20 | 300716 | 1184.4 | 0.959 | 0.956 |
| video-moderate.mp4 | 320/10/q40 | 383302 | 1132.1 | 0.963 | 0.959 |
| video-moderate.mp4 | 320/10/q60 | 442552 | 1147.3 | 0.963 | 0.961 |
| video-moderate.mp4 | 384/12/q20 | 439040 | 1572.0 | 0.944 | 0.888 |
| video-moderate.mp4 | 384/12/q30 | 535860 | 1541.9 | 0.947 | 0.887 |
| video-moderate.mp4 | 384/12/q40 | 588036 | 1535.5 | 0.946 | 0.888 |
| video-moderate.mp4 | 384/12/q60 | 687488 | 1642.5 | 0.945 | 0.888 |
| video-moderate.mp4 | 384/15/q60 | 859598 | 1844.7 | 0.954 | 0.889 |
| video-moderate.mp4 | 384/24/q50 | 1275920 | 2715.8 | 0.949 | 0.889 |
| video-moderate.mp4 | 512/15/q60 | 1357470 | 3093.0 | 0.963 | 0.897 |
| video-moderate.mp4 | 512/15/q80 | 1772704 | 2891.6 | 0.967 | 0.898 |
| video-moderate.mp4 | 512/24/q60 | 2171196 | 4394.2 | 0.958 | 0.897 |
| video-moderate.mp4 | 512/30/q50 | 2494420 | 5382.9 | 0.963 | 0.896 |
| video-smooth.mp4 | 192/4/q80 | 15250 | 381.5 | 0.998 | 0.998 |
| video-smooth.mp4 | 256/8/q20 | 32344 | 661.4 | 0.998 | 0.998 |
| video-smooth.mp4 | 256/8/q60 | 39426 | 578.3 | 0.998 | 0.998 |
| video-smooth.mp4 | 320/10/q20 | 54818 | 1061.6 | 0.998 | 0.997 |
| video-smooth.mp4 | 320/10/q60 | 66736 | 932.5 | 0.998 | 0.998 |
| video-smooth.mp4 | 384/12/q20 | 84024 | 1470.5 | 0.998 | 0.998 |
| video-smooth.mp4 | 384/12/q60 | 101942 | 1344.2 | 0.998 | 0.998 |
| video-smooth.mp4 | 384/15/q60 | 127364 | 1790.4 | 0.998 | 0.998 |
| video-smooth.mp4 | 384/24/q50 | 205272 | 2443.4 | 0.998 | 0.998 |
| video-smooth.mp4 | 512/15/q60 | 194080 | 2318.3 | 0.999 | 0.998 |
| video-smooth.mp4 | 512/15/q80 | 227848 | 2885.5 | 0.999 | 0.998 |
| video-smooth.mp4 | 512/24/q60 | 310272 | 3585.3 | 0.999 | 0.998 |
| video-smooth.mp4 | 512/30/q50 | 393648 | 4386.6 | 0.999 | 0.998 |
| video-smooth.mp4 | 512/30/q60 | 387952 | 4425.7 | 0.999 | 0.998 |

## Encoder variants (video-moderate, 384/12/q60)

| variant | bytes | median ms | SSIM |
|---|---:|---:|---:|
| preset-icon-method6 | 687488 | 1616.2 | 0.945 |
| preset-none-method4 | 616564 | 1599.4 | 0.945 |
| preset-none-method6 | 616564 | 1645.6 | 0.945 |

## Sound sticker

| pipeline | bitrate | n | bytes | webp | opus | median ms | SNR dB |
|---|---|---:|---:|---:|---:|---:|---:|
| go-opus | 32k | 3 | 53546 | - | - | 182.0 | 18 |
| go-opus | 48k | 3 | 68583 | - | - | 185.7 | 18 |
| go-opus | 64k | 3 | 83945 | - | - | 189.1 | 18 |
| go-opus | 96k | 3 | 139352 | - | - | 131.9 | 22 |
| v1-opus-48k |  | 3 | 68583 | - | - | 217.5 | - |
| go-makeSoundSticker |  | 3 | - | 383302 | 68583 | 2855.0 | - |
| go-waveform |  | 3 | - | - | - | 0.6 | - |
| v1-waveform |  | 3 | 64 | - | - | 134.4 | - |

## Quote pipeline

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-encode | 3 | 88092 | 173.0 |
| go-pipeline | 3 | 88092 | 206.8 |
| go-render-image | 3 | - | 30.1 |
| go-render-png | 3 | 208924 | 83.5 |

## Converter

| pipeline | n | bytes | median ms |
|---|---:|---:|---:|
| go-convert-jpeg | 3 | 339380 | 93.0 |
| go-convert-png | 3 | 3754326 | 428.1 |
| go-convert-mp3 | 3 | 161479 | 190.8 |
| go-convert-mp4 | 3 | 2249691 | 2180.8 |
| go-convert-opus | 3 | 68596 | 293.4 |

## Blocked / failed rows

- 6×  sticker-static/go-purego: pure-Go path did not fit

## Notes

- SSIM is an 8x8-window luminance score against the source at 512x512; animated values are the mean over frames.
- Sound SNR aligns the decoded Opus to the source PCM before measuring; it is a rough codec-loss proxy, not a perceptual score.
- Go and Node runs use the ffmpeg binary each pipeline resolves on that host; versions are recorded above.
- Outputs are kept under `go/` and `v1/` for re-analysis and are git-ignored; JSONL and this summary are committed.
