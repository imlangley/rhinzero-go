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
| `golangci-lint` (tool) | **v2.15.0** | 2026-10-16 (rilis); dipin 2026-11-11 | linter v2 config; dipin via `go tool` di M1.1a | <https://github.com/golangci/golangci-lint/releases/tag/v2.15.0> |
| `goreleaser` (tool) | **v2.20.1** | 2026-11-11 (rilis saat ini) | release artifact multi-OS | <https://github.com/goreleaser/goreleaser/releases/tag/v2.20.1> |
| `ffmpeg` (binary host) | pin saat M5.3 provisioning | — | arch-pinned + checksum; versi ditentukan saat provisioning | - |
| `yt-dlp` (binary host) | pin saat M5.3 provisioning | — | idem | - |
| `gallery-dl` (binary host) | pin saat M5.3 provisioning | — | idem | - |

## Breaking-change scan whatsmeow

40 commit terakhir (per 2026-11-11) di-scan untuk sinyal `breaking|api change|rename|remove`
— **0 hit**. Commit terakhir (`c88388f98`, 2026-11-10): `user: return the verified
business name from GetUserInfo (#1334)` — additive. Karena tak ada tagged release,
**re-pin ulang di M0.1** untuk ambil versi terbaru saat itu; catat SHA penuh.

## Yang belum divalidasi (sengaja, jangan anggap done)

- Interop `modernc.org/sqlite` × `whatsmeow/store/sqlstore` → **M0.2** (ADR-0003).
- ~~EXIF sticker writer~~ → **M0.3 DONE** (ADR-0004 accepted: writer RIFF sendiri; bukti `spikes/sticker-exif/RESULTS.md`); `webpexif` tetap TIDAK dipin.
