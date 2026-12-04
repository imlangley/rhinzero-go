# STACK.md — Pin & Tanggal (M0.0)

> Satu baris per dependency. Update tiap kali re-pin. Sumber = URL yang memuat
> versi tersebut pada tanggal pin. Plan referensi: `rhinzero-go-v2-blueprint.md` §3.1.

| Modul / Tool | Pin | Tanggal pin | Alasan | Sumber |
| --- | --- | --- | --- | --- |
| Go toolchain | **1.27.4** (stable; lokal 1.27.3 → upgrade sebelum M1.1a) | 2026-11-11 | patch stabil terbaru `go.dev/dl`; mendahului什 pin modul | <https://go.dev/dl/?mode=json> |
| `go.mau.fi/whatsmeow` | **v0.0.0-20261202155347-f9f3b1a41006** (SHA `f9f3b1a41006e943fb35f90a72958c2415ec9a9c`) | 2026-12-04 | upstream HEAD diperiksa; belum tagged release.13 commit sejak pin494ae5d, perubahan unwrap/send/media integrity ditinjau; focused WA/store gates PASS, full/deploy pending | <https://proxy.golang.org/go.mau.fi/whatsmeow/@v/v0.0.0-20261202155347-f9f3b1a41006.info> · <https://github.com/tulir/whatsmeow/compare/494ae5d707ac...f9f3b1a41006> |
| `modernc.org/sqlite` | **v1.64.0** | 2026-12-04 | pure-Go/CGO0; update dari1.63.0. Focused store/credits/WA gates PASS; full/deploy pending. Spike lama ADR-0003 tetap riwayat, bukan benchmark pin baru | <https://proxy.golang.org/modernc.org/sqlite/@v/v1.64.0.info> |
| `github.com/mattn/go-sqlite3` | **v1.14.53** (fallback ADR-0003 bila M0.2 gagal) | 2026-11-05 | fallback resmi kalau dialect modernc×sqlstore tak jalan; butuh cgo → build via CI Linux. **M0.2 verdict: tidak dites lokal** (tak ada toolchain C); M0.2 PASS → fallback tidak aktif; tetap dipin kalau -race CI menemukan bug modernc | <https://proxy.golang.org/github.com/mattn/go-sqlite3/@latest> |
| `github.com/disintegration/imaging` | **v1.6.2** | 2026-11-11 | rilis tagged terakhir; stabil (tidak rilis sejak 2019 — terima, scope resize/convert sederhana) | <https://proxy.golang.org/github.com/disintegration/imaging/@latest> |
| `github.com/PuerkitoBio/goquery` | **v1.13.0** | 2026-08-27 (rilis); dipin 2026-11-11 | scraping (ganti `cheerio` v1) | <https://proxy.golang.org/github.com/PuerkitoBio/goquery/@latest> |
| `github.com/skip2/go-qrcode` | **v0.0.0-20200617195104-da1b6568686e** | 2026-11-11 | QR pairing PNG; tak ada rilis tagged (pseudo-version); alternatif `rsc.io/qr` bila perlu | <https://proxy.golang.org/github.com/skip2/go-qrcode/@latest> |
| `github.com/HugoSmits86/nativewebp` | **v1.3.0** | 2026-05-10 (rilis); dipin 2026-11-11 | encoder WebP pure-Go (bukan muxer — EXIF writer sendiri per ADR-0004/M0.3). **M0.3 verdict: PASS** — writer RIFF sendiri + nativewebp; byte-identical dgn node-webpmux (round-trip VP8/VP8L/animated ✅); **M0.4 verdict: PASS** — buttons/list/carousel constructible + marshal ✅ via whatsmeow pin. | <https://proxy.golang.org/github.com/HugoSmits86/nativewebp/@latest> |
| `golangci-lint` (tool) | **v2.15.0** (terpasang global + lokal `.bin`) | 2026-10-16 (rilis); diverifikasi 2026-11-25 masih latest | linter v2 config; dipin di CI + `make lint` | <https://api.github.com/repos/golangci/golangci-lint/releases/latest> |
| `goreleaser` (tool) | **v2.20.4** | diverifikasi 2026-12-04 | release artifact multi-OS; pin CI `goreleaser-action@v7.3.0` ikut di-update | <https://github.com/goreleaser/goreleaser/releases/tag/v2.20.4> |
| `ffmpeg` (binary host) | **9.1 stable**; lokal `.bin/ffmpeg.exe` + `.bin/ffprobe.exe`; VPS `.bin/ffmpeg`+`.bin/ffprobe` n9.1 (deployed `7031d20`) | 2026-11-20 (rilis hulu); VPS 2026-12-04 | gyan.dev lokal `b9bbbb3a…`; VPS BtbN static archive SHA `08424433…` dan executable `c96969e7…`/`c7a23931…`. `.blur` clamp radius small-plane kompatibel9.1; build master global tidak ditimpa | <https://ffmpeg.org/releases/> · <https://github.com/FFmpeg-Builds/FFmpeg-Builds/releases/tag/latest> |
| `cwebp` (binary host) | **1.6.0**, VPS `/usr/local/bin/cwebp` | 2026-12-04 | Static encoder opsional, `CWEBP_BINARY`/PATH, pure-Go/FFmpeg fallback bila absen; executable SHA256 `5ac7ece6bdda1587f3c169ce74ab2734994f9d14e07fc5358208443c1b29edec`; native gates PASS dan integrasi deployed8c58e4b943dd | <https://developers.google.com/speed/webp/docs/precompiled> |
| `yt-dlp` (binary host) | **2026.11.23**; lokal `.bin/yt-dlp.exe` | 2026-11-23; dipin 2026-11-25 | `yt-dlp.exe` sha256 `622ed48023cac1daa52a3bf3a6ac38f03514de214b5f0fa069389fd0f6d17e5c`; Linux `yt-dlp_linux` `249ddb058234276bc449b9cd9492aad9f133bda5923c61a9e39983ae114ef17d` | <https://github.com/yt-dlp/yt-dlp/releases/tag/2026.11.23> · `SHA2-256SUMS` |
| `gallery-dl` (binary host) | **v1.32.21**; lokal `.bin/gallery-dl.exe`; VPS efektif wrapper privat `v1.32.21` + Python3.15.2 (deployed `7031d20`) | 2026-11-21; VPS 2026-12-04 | rilisan pindah ke Codeberg (GitHub release **0 asset**); wheel `gallery_dl` `f3f3e62b…`; wrapper `.tools/stack-20261204/gallery-dl` di luar `.bin` agar updater tidak menimpa (auto-update manual, log `not_managed`) | <https://codeberg.org/mikf/gallery-dl/releases/tag/v1.32.21> · <https://pypi.org/pypi/gallery-dl/1.32.21/json> |
| `PySocks` (opsional gallery-dl VPS) | **1.7.1** | 2026-11-29 | Dukungan SOCKS app-local; wheel `py3-none-any` SHA256 `2725bd0a9925919b9b51739eea5f9e2bae91e83288108a9ad338b2e3a4435ee5`. Aktif bersama gallery-dl 1.32.21; proxy tetap opt-in, bukan global. | <https://pypi.org/pypi/PySocks/1.7.1/json> |

## Pin action CI/release (2026-12-04)

`ci.yml`/`release.yml` memakai `actions/checkout@v7.0.1`,
`actions/setup-go@v7.1.0`, `golangci/golangci-lint-action@v9.3.0`,
`googleapis/release-please-action@v5.0.0`, `goreleaser/goreleaser-action@v7.3.0`;
semua `action.yml` resmi dibaca 2026-12-04 (runtime Node24, input yang dipakai
tetap ada, runner hosted `ubuntu-latest`/`windows-latest`). Biner linter tetap
`v2.15.0`; versi Go tetap dari `go.mod`. GoReleaser lokal2.20.4 diunduh dengan
SHA256 asset penerbit3b5e25996943988bf3046cc040876783f640f0ba98ae1a1abb1efd71845a1e03,
versi dan `goreleaser check` PASS. Workflow baru belum dijalankan dan rilis
belum dipublikasikan.

## Breaking-change scan whatsmeow

40 commit terakhir (per 2026-11-11) di-scan untuk sinyal `breaking|api change|rename|remove`
— **0 hit**. Commit terakhir (`c88388f98`, 2026-11-10): `user: return the verified
business name from GetUserInfo (#1334)` — additive. Karena tak ada tagged release,
**re-pin ulang di M0.1** untuk ambil versi terbaru saat itu; catat SHA penuh.

## Yang belum divalidasi (sengaja, jangan anggap done)

- Interop `modernc.org/sqlite` × `whatsmeow/store/sqlstore` → **M0.2** (ADR-0003).
- ~~EXIF sticker writer~~ → **M0.3 DONE** (ADR-0004 accepted: writer RIFF sendiri; bukti `spikes/sticker-exif/RESULTS.md`); `webpexif` tetap TIDAK dipin.
