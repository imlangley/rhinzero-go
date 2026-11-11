# PROGRESS.md — Ledger Kemajuan (§2.2 blueprint)

> Dibaca PERTAMA saat lanjut kerja setelah jeda. Di-update di setiap PR merge.
> Struktur: Status per Step · Keputusan di Lapangan · Peta File v2 · Deviasi dari v1.

## Status per Step

| Step | Status | PR/Commit | Bukti | Catatan |
| --- | --- | --- | --- | --- |
| M0.0 | **DONE** | `chore/m0-0-stack-refresh` (commit dgn STACK.md + file ini) | Stack refresh 2026-11-11 dibawah; sumber resmi per-baris di `plans/STACK.md` † | Prasyarat M1.1a: upgrade toolchain lokal 1.27.3 → 1.27.4 |
| M0.2 | **DONE** | `spike/m0-2-sqlite-topology` | modernc v1.62.0 × whatsmeow sqlstore PASS: `sqlstore.NewWithDB(db,"sqlite",nil)` + DSN pragma (WAL, busy_timeout 10000, FK ON); 12 worker × 30 dtk concurrent (10k profil + store whatsmeow) → **0 error** SQLITE_BUSY/locked/deadlock; p50 **1.1 ms**, p99 **13 ms** (lookup by jid); integritas `SUM(credits)=10000000` exact setelah N transfer; restart-recovery app-table + `whatsmeow_device` + `whatsmeow_sessions` OK. Limitasi: `-race` & mattn **tidak dites lokal** (cgo/`gcc` tidak ada di PATH) → follow-up CI Linux. Bukti: `spikes/sqlite-topology/RESULTS.md`, `docs/adr/0003-sqlite-driver.md` (Accepted) | Spike sengaja di-track untuk bukti, dihapus belakangan; cgo unavailable lokal |
| M0.3 | **DONE** | `spike/m0-3-4-sticker-interactive` (commit 1) | `go test ./...` di `spikes/sticker-exif/` → 5/5 PASS (TestGoldenOutputMatchesNodeWebpmux, TestOddSizeChunkPadding, TestRoundTripVP8VP8LAnimated/{vp8,vp8l,animated}, TestEXIFBasicFields, TestParseStickerJSONRejectsBadInput); 4 fixtures (VP8, VP8L, animated, golden-v1 output) | ADR-0004 **Accepted** (writer RIFF sendiri, tanpa webpexif/tanpa webpmux). Device rendering **DEFERRED ke M8 QA** |
| M0.4 | **DONE** | `spike/m0-3-4-sticker-interactive` (commit 2) | `go vet` + `go run .` di `spikes/interactive-proto/` → `buttons/list/carousel serialized`; 9 fixtures (`.bin`/`.hex`/`.json` per construct) | Compile+serialize proof ✅; biz/bot stanza node = `SendRequestExtra.AdditionalNodes` saat send (bukan proto field); **Device QA DEFERRED ke M8** |
| M0.5 | **DONE** | commit di branch ini | `plans/parity-inventory.md` (310 baris): 138 ev.on → PARITY 4 / MOCKED_UP ~30 / DEFERRED ~100 / REJECTED 3; core go-live ~35 item (§E); spot-check orchestrator 7/7 baris cocok sumber v1 | **gate M1 terbuka** |
| M0.1 | **DEFERRED** | — | butuh nomor WA aktif (O6: tidak ada nomor kedua) → digabung ke jendela QA M8.1 + cutover M8.3 | tidak menghalangi M1; M1.6 echo test jadwalkan dgn owner |
| M0.6 | **DEFERRED** | — | idem M0.1 — vision/media-large device path saat jendela QA; batas ukuran/waktu tetap diimplement di M3.7/M4 dari angka riset | idem |
| M1.1a | **DONE** | `feat/m1-1a-scaffold` (d6beaf7, merged 9ff23b0) | `go vet` bersih, `go test -shuffle=on ./...` lulus (2 paket), `gofmt -l .` kosong, cross-build `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` = 9.96MB static, `rhinzero.exe -version` → `rhinzero 0.1.0-dev (commit=b9b886b265b0, go1.27.4)`, JSON release config valid | `go.mod` = `go 1.27.4` → toolchain auto-download terbukti (tanpa ubah instalasi global). `spikes/` dihapus dari tree (bukti tetap di ADR-0003/0004 + git history) |
| M1.1b / M1.2 / M1.3+M1.4 / M1.5 | WIP | worktree terpisah: `wt-m1-1b`, `wt-m1-2`, `wt-m1-3-4`, `wt-m1-5` | — | isolasi worktree mencegah bentrok branch seperti insiden M0 |
| M1.6 | todo | — | — | menunggu M1.2/1.3/1.4 merge |

† **Bukti M0.0 (2026-11-11, semua dari sumber resmi):**

- Go: `go.dev/dl?mode=json` → stable terbaru **go1.27.4** (lokal terpasang 1.27.3; `go version`). URL: <https://go.dev/dl/?mode=json>
- whatsmeow: `proxy.golang.org/go.mau.fi/whatsmeow/@latest` → **v0.0.0-20261110152934-c88388f983b4**; `.info` → SHA `c88388f983b4bc43dfd0bcc2b46969fcde82d61f`; GitHub tags API → **kosong** (belum ada tagged release); 40 commit terakhir di-scan breaking/api-change/rename/remove → **0 hit**; commit terakhir `c88388f98` "user: return the verified business name from GetUserInfo (#1334)" (additive). URL: <https://proxy.golang.org/go.mau.fi/whatsmeow/@v/v0.0.0-20261110152934-c88388f983b4.info> · <https://api.github.com/repos/tulir/whatsmeow/commits?per_page=40>
- modernc.org/sqlite: `@latest` → **v1.62.0** (2026-11-07). URL: <https://proxy.golang.org/modernc.org/sqlite/@latest>
- mattn/go-sqlite3 (fallback): `@latest` → **v1.14.53** (2026-11-05). URL: <https://proxy.golang.org/github.com/mattn/go-sqlite3/@latest>
- disintegration/imaging: `@latest` → **v1.6.2** (2019; tagged terakhir, stabil). URL: <https://proxy.golang.org/github.com/disintegration/imaging/@latest>
- PuerkitoBio/goquery: `@latest` → **v1.13.0** (2026-08-27). URL: <https://proxy.golang.org/github.com/PuerkitoBio/goquery/@latest>
- skip2/go-qrcode: `@latest` → **v0.0.0-20200617195104-da1b6568686e** (pseudo; tak pernah tagged). URL: <https://proxy.golang.org/github.com/skip2/go-qrcode/@latest>
- HugoSmits86/nativewebp: `@latest` → **v1.3.0** (2026-05-10). URL: <https://proxy.golang.org/github.com/HugoSmits86/nativewebp/@latest>
- golangci-lint: releases/latest → **v2.15.0** (2026-10-16). URL: <https://github.com/golangci/golangci-lint/releases/tag/v2.15.0>
- goreleaser: releases/latest → **v2.20.1** (2026-11-11). URL: <https://github.com/goreleaser/goreleaser/releases/tag/v2.20.1>
- ffmpeg / yt-dlp / gallery-dl: **UNVERIFIED untuk sekarang** — sengaja dipin di M5.3 (provisioning), bukan sekarang.

## Keputusan di Lapangan

- **2026-11-11 (M0.0):** User menyebut file plan `plans/BLUEPRINT.md` — file sebenarnya
  `plans/rhinzero-go-v2-blueprint.md`. Dikonfirmasi user lewat chat; disimpan di sini
  supaya referensi salah nama tidak membingungkan nanti.
- **2026-11-11 (pra-M0.0):** Repo GitHub `imlangley/rhinzero-go` ternyata **belum ada**
  (bukan "kosong tapi sudah dibuatkan") — verifikasi `gh repo view` gagal 404, lalu
  **dibuat `gh repo create --private`** (private sekarang; public kalau owner putuskan).
  Bootstrap minimal sesuai instruksi user: `git init -b main` + `.gitignore` minimal
  (AGENTS.md/.env/*.sqlite/.auth/dist/artefak spike) + commit `29f8451 "docs: add v2
  blueprint"` langsung ke main + push. **TANPA** CI/PR template/CODEOWNERS/branch
  protection (itu M1.1a/M1.1b).
- **2026-11-11 (M0.0):** Toolchain lokal = go1.27.3, stable terbaru = go1.27.4.
  Upgrade toolchain adalah **prasyarat M1.1a**, bukan bagian M0.0 (M0.0 jangan
  sentuh lingkungan build) — dicatat agar M1.1a tidak melewatkannya.
- **2026-11-11 (M0.0):** whatsmeow belum punya tagged release sampai hari ini
  (tags API kosong) → pin pseudo-version + SHA 40-hex di STACK.md; aturan: **re-pin
  terjadi di M0.1**, jangan di sini (M0.0 hanya memverifikasi "terbaru saat ini").

## Peta File v2

| File | Fungsi satu kalimat |
| --- | --- |
| `plans/rhinzero-go-v2-blueprint.md` | Blueprint induk v2 (stack, arsitektur, M0–M8, risk, budget kinerja) |
| `plans/STACK.md` | Pin per dependency + tanggal + sumber; acuan M1.1a & audit |
| `plans/PROGRESS.md` | File ini — ledger kemajuan + keputusan lapangan (§2.2) |
| `.gitignore` | Minimal (operator-local/runtime/artefak spike) — M1.1a boleh perluas |

## Deviasi dari v1

(input M0.5 / M1 dst. — belum ada, masih blueprint)
