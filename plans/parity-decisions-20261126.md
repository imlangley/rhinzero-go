# Parity decisions + progress — 2026-11-26

Session notes (operator-authorized record; parent still owns `plans/PROGRESS.md`).

## Operator decisions (2026-11-26, verbatim intent)

| # | Area | Decision |
|---|------|----------|
| 1 | **Data migration (rhinzero → rhinzero-go)** | WAJIB diperbaiki. Sinkronisasi data antara v1 dan Go harus mulus: pilih salah satu, migrasi langsung tanpa masalah. |
| 2 | **didYouMean / saran command** | JANGAN diterapkan di Go. |
| 3 | **Register gate + LID DM join notice** | Kalau memang sepenting itu → WAJIB ditambah (nilai dulu, lalu port kalau nyata). |
| 4 | **gTTS** | Sesuaikan sebaik mungkin, minimal setara v1 (chunking/param/UA). |
| 5 | **Downloader** | WAJIB optimal, LEBIH BAIK dari v1. Resolver wajib olah shortlink multi-platform; deteksi tipe isi (image/sound/video/carousel image/video/campur); routing yt-dlp vs gallery-dl + fallback API Termai; WAJIB metadata di caption. |
| 6 | **R2** | Harus lebih baik dari v1 (public base default + cap besar). |
| 7 | **web_crawl** | Gak usah (v1 pun gak dipakai). **Anime tools**: cari + test API publik mentah dulu sebelum port (Jikan/AniList dkk). |

Ruangan MBE: `.upswownergc` + semua AM tetap excluded (keputusan 2026-11-26).

## Status sesi (Lane C + A selesai, gate hijau)

- Lane C (5 item API): selesai + test. Files: `internal/xterm/*`, `internal/ai/provider/{client,imageedit}*.go`, `internal/ai/tools/{builtin,registry,gateway_test}.go`, `internal/config/env.go` (alias TERMAI_*), `internal/commands/{util_cmds,tts_cmds,ai_cmds,document_cmds}.go`, runtime.go wiring.
- Lane A (2 item): album LIVE (`waAdapter.SendAlbum`), reaction emoji lengkap (translation/kick/recolor).
- Gate: `go build/vet` OK; `go test -shuffle=on ./...` OK (36 pkg); golangci-lint 0; `git diff --check` bersih (CRLF warning lama di plans/).

## Current active non-overlap work

- **gTTS**: ported 200-char word-boundary chunks + hard split, v1 language allowlist, `total/idx/textlen/client` query args, concatenated MP3 validation, 16 MiB aggregate cap. Focused test PASS (`go test -count=1 ./internal/commands -run TestGtts`). UA rotation still not ported; Go's existing fetch seam has no per-request headers. Decide whether adding a narrow UA seam is worth it after migration/downloader lanes finish.
- **Anime tool**: raw API checks 2026-11-26 — AniList GraphQL POST worked for anime, manga, character; Kitsu GET worked for anime; Jikan timed out at 10–20s. Port now AniList primary + Kitsu fallback, includes anime+manga search, bounded SSRF-guarded requests. Hermetic tool tests PASS (`go test -count=1 ./internal/ai/tools/...`). No request to add `/web/crawl`.
- **Registration gate**: intentionally skipped after source recon. v1 `cfg.register` defaults `false` (`toolkit/set/global.js:143`, `config.json:298`); no `.register`/`.daftar` handler exists; the gate uses volatile `ArchiveMemories` membership (`toolkit/usr.js:5-23`). If enabled in Go without a real enrollment flow it would lock out all users. Go keeps unknown `cfg.register` in extras; no runtime effect. Revisit only with a separate operator request and an actual registration workflow.

## Status batch (update terakhir sesi ini)

| # | Item | Status |
|---|---|---|
| 1 | **Migrasi data v1 → Go** | **SELESAI — diterima.** Fixer implement + 2 putaran koreksi review (tipe `ai_interactive` boolean persis v1 `helpers/client.js:184`; strict nested jadwal; konflik `legacy_users` tidak ditimpa; hitungan dokumen `cmd`; verifikasi payload per-entry). Sumber: 10 file JSON di `toolkit/db/*.json` + `user/users.json` (BUKAN tabel SQLite — koreksi premis dari recon). Default ON: `preferences`, `audio`. Consent: `-import-lids`, `-import-users`, `-import-setcmd-chat`. Selalu skip (dilaporkan): `cmd`, `badwords`, `links`, `fquoted`, `response`. Flag: `-v1-data-dir`, `-lenient`, `-dry-run`. Tes 12 PASS, idempoten. |
| 2 | **Downloader** | **SELESAI — diterima.** Slice 1: resolver plan typed, shortlink HEAD 5 hop, caption metadata (yt-dlp `--write-info-json` satu proses, gallery sidecar), fallback typed. Slice 2: API Termai final fallback (YouTube/TikTok/Facebook/Instagram/Pinterest, bentuk JSON persis v1), retry 3x (1s/2s), proxy→direct sebagai rantai penuh (bukan per-attempt), 429/rate-limit fail-fast, API transient di-retry. Setiap item divalidasi magic/MIME sebelum kirim. |
| 3 | **Register gate** | Sengaja TIDAK diport (v1 default OFF, tanpa handler `.register`). LID DM join notice: belum dikerjakan. |
| 4 | **gTTS** | SELESAI — diterima. Chunk 200 unit UTF-16 persis v1, allowlist bahasa, UA rotasi, `total/idx/textlen`, validasi MP3, cap input 2000. |
| 5 | **R2** | Tidak diubah: Go sudah lebih baik dari v1 (fail-closed, tanpa default bucket publik tenant lain). Keputusan: pertahankan. |
| 6 | **Anime tool** | SELESAI — diterima. AniList primary + Kitsu fallback (Jikan timeout dari host ini). |
| — | didYouMean, web_crawl | Tidak diport (keputusan operator). |

Belum terverifikasi: semua device/live provider. Full gate dijalankan parent setelah slice 2 downloader selesai.

## Full gate final (parent, 2026-11-26)

- `go build ./...` OK; `go vet ./...` OK; `.bin/golangci-lint.exe run --timeout=5m` → 0 issues; `go mod verify` → all modules verified.
- `go test -count=1 -shuffle=on ./...` → 36 pkg ok, 0 FAIL.
- `gofmt -l internal cmd` kosong; `git diff --check` bersih (hanya warning CRLF lama di `plans/PROGRESS.md`, `plans/STACK.md`).
- Tidak ada commit/push/deploy/service. Race check tetap blocked/unrun (butuh CGO + compiler C).

## Sisa gap yang disadari (belum dikerjakan)

- LID DM join notice (`helpers/client.js:277-318`) — belum diport; butuh query invite + metadata addressingMode.
- Process-tree kill — SELESAI 2026-11-26 (`internal/proctree`): Windows `taskkill /T /F`, Unix process group + SIGTERM→SIGKILL (grace 3s); dipasang di `SystemExec.Run`, ffmpeg runner, sound sticker. Jalur Unix hanya compile + vet di host ini; CI Ubuntu membuktikan perilakunya. `ffmpeg/convert.go` + ffprobe belum dipasang (di luar scope lane).
- Queue caps + priority lane — SELESAI 2026-11-26: gallery 3/50 dari env (`GALLERY_DL_CONCURRENCY`, `GALLERY_DL_MAX_QUEUE`; sebelumnya 2/20), yt 2/50, `SubmitPriority` untuk yt-dlp saja saat `YTDLP_PRIVATE_PRIORITY=1` dan chat pribadi, teks antre penuh versi v1.
- `/api/search/youtube` (search interaktif) — tidak dibutuhkan: command butuh URL, bukan query bebas.
- Panel admin owner + monitoring — belum ada (server cuma health endpoints).
- `cmd`, `badwords` global, `links` global, `fquoted`, `response` — sengaja tidak diimport migrasi (tidak ada target Go); dilaporkan di report migrasi.
- Race check, device render, live provider (Termai/Langley/Google TTS/AniList/Kitsu/yt-dlp/gallery-dl) — semuanya belum diverifikasi live.

## Persiapan rilis (2026-11-26, BERJALAN)

- Keputusan operator: lewat branch `feat/parity-integration-20261126` + PR; agent boleh merge ke `main` hanya bila semua gate hijau (deviasi dari CONTRIBUTING atas perintah eksplisik operator).
- Kondisi repo: lokal `main` `5164dbf` vs `origin/main` `1330cc4`, +156/-31, merge-base `0a61ca4`. Simulasi merge committed tree = 12 file konflik; 30 file sisi GitHub juga dirty lokal. Lihat `plans/PROGRESS.md` checkpoint 2026-11-26.
- Target runtime: **Linux only** (operator, 2026-11-26). Jalur Unix `internal/proctree` = jalur produksi dan harus dibuktikan di Linux; jalur Windows (`taskkill`) hanya dev/tes lokal.
- Review proctree/queue selesai: oracle ACCEPT WITH FIXES → koreksi diterapkan (batas `taskkill`, guard pid, tes cucu Unix, de-flake tes); ditolak: ubah kontrak `CloseContext`, probe SIGKILL. Bukti Linux hanya lewat CI Ubuntu (operator: tidak memasang WSL).
- Dokumen yang di-push (keputusan operator 2026-11-26: jangan banyak dokumen di GitHub): `plans/PROGRESS.md`, `plans/STACK.md`, file ini, `plans/v1-reading/{README.md,coverage.md,porting-contracts.md,inventory.py,test_inventory.py}`, `deploy/**` (runbook + script + tes). Catatan kerja lain (37 file: notes per lane, records JSON, `inventory.tsv`, audit stack, detail porting, port notes pack) hanya ada di mesin operator dan di-ignore lewat `.gitignore`.
- Hygiene sebelum commit (sudah dikerjakan parent): `__pycache__/` masuk `.gitignore`; `.ignore` (artefak oh-my-opencode-slim) tidak di-stage; 8 path absolut `C:\Users\...` di 7 file notes diganti path relatif; scan pola secret/token/JID/IP pada semua file berubah: tidak ada kredensial asli terdeteksi (fixture test saja). `deploy/adapt_v1.py` + `stage_cookies.py` bersih menurut pola; belum dibaca baris per baris.
- Gate tree gabungan dan CI belum dijalankan; status dirilis setelah Phase 2.

## UI/UX WhatsApp (mandat operator 2026-11-26)

- Semua teks buatan bot wajib seragam dan lebih baik dari v1 (v1 = referensi, bukan untuk disalin).
- List interactive: row hanya `title` + `id` (tanpa `description`/`desc`), section memakai `highlight_label`; audit field lengkap mengikuti v1 (`single_select`, `quick_reply`, `cta_url`).
- Tanpa emoji; hanya ASCII plus satu keluarga garis kotak. "Font" = format asli WhatsApp (tebal/miring/coret/monospace), tanpa Unicode pseudo-font.
- `.menu` multi-tipe seperti v1 (`default`, `catalog`, `location`, `document`, `linkpreview`, `rich`, `interactive-product`, `interactive-order`) dengan thumbnail config-driven (default kosong).
- Peringatan fallback di `.menu`: list/tombol bisa tidak muncul di sebagian device → ketik `.allmenu` atau `.menuall` (command baru; tidak ada di v1).

## Inventaris gap terverifikasi (explorer, 2026-11-26)

Baseline v1 `e368ae3`, Go `5164dbf` + worktree. Denominator 148 blok command v1: 139 ported+wired (18 keluarga) ditambah 15 keluarga pasif/runtime; 10 missing; 2 implemented-not-wired; 8 excluded. "Ported" berarti route + handler ada, bukan bukti perilaku live. Tabel lengkap hanya di mesin operator (`%TEMP%\opencode\gap-inventory-20261126.md`), tidak di-push.

Missing, terurut menurut dampak:
1. Panel admin owner + monitoring (L): Go hanya punya `/health`, `/livez`, `/readyz`.
2. Auto-update yt-dlp + gallery-dl (M masing-masing): tidak ada di Go, jadi binary menua di VPS.
3. `.badword` global (M): Go hanya `.antitoxic` per grup.
4. `.blacklist`/`.unblacklist` (M): data dimigrasi tapi command tidak ada; enforcement belum terlacak.
5. `.set fquoted` (M): tidak ada konsepnya di Go.
6. `.backup`, `.csesi` (M/S): sebelumnya sengaja tidak diport.
7. `.setthumb`/`.setvideo` (S); `.colong`/`.colongplay` (S, `.rvome` menggantikan view-once).

Implemented-not-wired: replay sound-sticker (S); import `response` (S): fitur ada di `custom_cmds.go` tapi import dilewati di `migrate/docs.go`, sehingga auto-response lama hilang saat migrasi.

Lima koleksi yang dilewati migrasi: `cmd` (target ada, butuh chat key), `badwords` (fitur global tidak ada), `links` (hanya default global; per-grup sudah ikut `preferences`), `fquoted` (tidak ada konsep), `response` (belum disambung).

Dicek parent: `.game` tanpa renderer dulu mengembalikan nil sehingga lease di-commit. Diperbaiki 2026-11-26 menjadi `dispatch.UsageError` (refund penuh + satu teks bantuan); tes `TestGameWithoutRendererIsUsageOutcome`. Di produksi renderer selalu dipasang (`internal/app/runtime.go:281`), jadi jalur ini hanya terjadi tanpa wiring.
