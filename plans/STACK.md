# STACK.md — Pin & Tanggal (M0.0)

> Satu baris per dependency. Update tiap kali re-pin. Sumber = URL yang memuat
> versi tersebut pada tanggal pin. Plan referensi: `rhinzero-go-v2-blueprint.md` §3.1.

| Modul / Tool | Pin | Tanggal pin | Alasan | Sumber |
| --- | --- | --- | --- | --- |
| Go toolchain | **1.27.4** (stable; lokal 1.27.3 → upgrade sebelum M1.1a) | 2026-11-11 | patch stabil terbaru `go.dev/dl`; mendahului什 pin modul | <https://go.dev/dl/?mode=json> |
| `go.mau.fi/whatsmeow` | **v0.0.0-20261110152934-c88388f983b4** (SHA `c88388f983b4bc43dfd0bcc2b46969fcde82d61f`) | 2026-11-11 | commit terbaru upstream; **belum ada tagged release** (tag list kosong) — pseudo-version + SHA wajib | <https://proxy.golang.org/go.mau.fi/whatsmeow/@v/v0.0.0-20261110152934-c88388f983b4.info> · <https://api.github.com/repos/tulir/whatsmeow/commits> |
| `modernc.org/sqlite` | **v1.62.0** | 2026-11-11 | rilis terbaru proxy; pure-Go, kandidat utama ADR-0003 (spike M0.2 yang memutuskan). **M0.2 verdict: PASS** — 12 worker × 30 dtk concurrent + whatsmeow sqlstore, 0 error SQLITE_BUSY/deadlock, p50 1.1 ms/p99 13 ms, integritas SUM(credits) exact, restart-recovery OK (`spikes/sqlite-topology/RESULTS.md`, ADR-0003 Accepted) | <https://proxy.golang.org/modernc.org/sqlite/@latest> |
| `github.com/mattn/go-sqlite3` | **v1.14.53** (fallback ADR-0003 bila M0.2 gagal) | 2026-11-05 | fallback resmi kalau dialect modernc×sqlstore tak jalan; butuh cgo → build via CI Linux. **M0.2 verdict: tidak dites lokal** (tak ada toolchain C); M0.2 PASS → fallback tidak aktif; tetap dipin kalau -race CI menemukan bug modernc | <https://proxy.golang.org/github.com/mattn/go-sqlite3/@latest> |
| `github.com/disintegration/imaging` | **v1.6.2** | 2026-11-11 | rilis tagged terakhir; stabil (tidak rilis sejak 2019 — terima, scope resize/convert sederhana) | <https://proxy.golang.org/github.com/disintegration/imaging/@latest> |
| `github.com/PuerkitoBio/goquery` | **v1.13.0** | 2026-08-27 (rilis); dipin 2026-11-11 | scraping (ganti `cheerio` v1) | <https://proxy.golang.org/github.com/PuerkitoBio/goquery/@latest> |
| `github.com/skip2/go-qrcode` | **v0.0.0-20200617195104-da1b6568686e** | 2026-11-11 | QR pairing PNG; tak ada rilis tagged (pseudo-version); alternatif `rsc.io/qr` bila perlu | <https://proxy.golang.org/github.com/skip2/go-qrcode/@latest> |
| `github.com/HugoSmits86/nativewebp` | **v1.3.0** | 2026-05-10 (rilis); dipin 2026-11-11 | encoder WebP pure-Go (bukan muxer — EXIF writer sendiri per ADR-0004/M0.3). **M0.3 verdict: PASS** — writer RIFF sendiri + nativewebp; byte-identical dgn node-webpmux (round-trip VP8/VP8L/animated ✅); **M0.4 verdict: PASS** — buttons/list/carousel constructible + marshal ✅ via whatsmeow pin. | <https://proxy.golang.org/github.com/HugoSmits86/nativewebp/@latest> |
| `golangci-lint` (tool) | **v2.15.0** (terpasang global + lokal `.bin`) | 2026-10-16 (rilis); diverifikasi 2026-11-25 masih latest | linter v2 config; dipin di CI + `make lint` | <https://api.github.com/repos/golangci/golangci-lint/releases/latest> |
| `goreleaser` (tool) | **v2.20.3** | 2026-11-20 (rilis); diverifikasi 2026-11-25 | release artifact multi-OS; pin CI ikut di-update | <https://api.github.com/repos/goreleaser/goreleaser/releases/latest> |
| `ffmpeg` (binary host) | **9.1 stable** (bukan prerelease/master); lokal `.bin/ffmpeg.exe` + `.bin/ffprobe.exe` | 2026-11-20 (rilis hulu); dipin 2026-11-25 | gyan.dev release-essentials zip `b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd`; build master 2026-10-01 global sengaja tidak ditimpa | <https://ffmpeg.org/releases/> · <https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip.sha256> |
| `cwebp` (binary host) | **1.6.0**, VPS `/usr/local/bin/cwebp` | 2026-12-04 | Static encoder opsional, `CWEBP_BINARY`/PATH, pure-Go/FFmpeg fallback bila absen; executable SHA256 `5ac7ece6bdda1587f3c169ce74ab2734994f9d14e07fc5358208443c1b29edec`; versi/user layanan/native gates diverifikasi, bukan berarti integrasi sudah deploy | <https://developers.google.com/speed/webp/docs/precompiled> |
| `yt-dlp` (binary host) | **2026.11.23**; lokal `.bin/yt-dlp.exe` | 2026-11-23; dipin 2026-11-25 | `yt-dlp.exe` sha256 `622ed48023cac1daa52a3bf3a6ac38f03514de214b5f0fa069389fd0f6d17e5c`; Linux `yt-dlp_linux` `249ddb058234276bc449b9cd9492aad9f133bda5923c61a9e39983ae114ef17d` | <https://github.com/yt-dlp/yt-dlp/releases/tag/2026.11.23> · `SHA2-256SUMS` |
| `gallery-dl` (binary host) | **v1.32.21**; lokal `.bin/gallery-dl.exe` | 2026-11-21; dipin 2026-11-25 | rilisan pindah ke Codeberg (GitHub release **0 asset**); `gallery-dl.exe` sha256 `310018a5d4581a217419e30e1a55fec4b15552687efe4d3411a0bb42a4add8ae`, `gallery-dl.bin` `a0adde5c659a621218ab3d5e41e7b8c5d1578827cc2765436aa2767488a8b180` | <https://codeberg.org/mikf/gallery-dl/releases/tag/v1.32.21> · `SHA256SUMS` |
| `PySocks` (opsional gallery-dl VPS) | **1.7.1** | 2026-11-29 | Dukungan SOCKS app-local; wheel `py3-none-any` SHA256 `2725bd0a9925919b9b51739eea5f9e2bae91e83288108a9ad338b2e3a4435ee5`. Aktif bersama gallery-dl 1.32.21; proxy tetap opt-in, bukan global. | <https://pypi.org/pypi/PySocks/1.7.1/json> |

## Breaking-change scan whatsmeow

40 commit terakhir (per 2026-11-11) di-scan untuk sinyal `breaking|api change|rename|remove`
— **0 hit**. Commit terakhir (`c88388f98`, 2026-11-10): `user: return the verified
business name from GetUserInfo (#1334)` — additive. Karena tak ada tagged release,
**re-pin ulang di M0.1** untuk ambil versi terbaru saat itu; catat SHA penuh.

## Yang belum divalidasi (sengaja, jangan anggap done)

- Interop `modernc.org/sqlite` × `whatsmeow/store/sqlstore` → **M0.2** (ADR-0003).
- ~~EXIF sticker writer~~ → **M0.3 DONE** (ADR-0004 accepted: writer RIFF sendiri; bukti `spikes/sticker-exif/RESULTS.md`); `webpexif` tetap TIDAK dipin.
