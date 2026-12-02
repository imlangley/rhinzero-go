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

## Restored decision (2026-12-02, operator)

`.colong`/`.c` + `.colongplay`/`.cp` dipulihkan dari daftar rejected. Relay ini alat
debug payload: menampilkan proto persis yang dikirim fitur bot, bukan jalan pintas
privasi. Batas tetap: hanya pesan yang di-reply oleh pemanggil, sender-bound, sekali
pakai, TTL 10 menit, cap 20. Go memakai `env.Quoted.RawQuoted` karena tidak ada message
store. `.colongplay` tetap tersembunyi dari `.menu` (`RouteSpec.Hidden`, parity `listmenu:false`).
Catatan: `RawQuoted` adalah proto yang disematkan klien pada quote (bukan salinan store
penuh); payload media memuat mediaKey/URL sensitif dan hanya dikirim ke DM pengirim.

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
- `cmd`, `links` global, `fquoted`, `response` — sengaja tidak diimport migrasi (tidak ada target Go); dilaporkan di report migrasi. `badwords` global diimport sejak lane moderasi (2026-11-26).
- Race check, device render, live provider (Termai/Langley/Google TTS/AniList/Kitsu/yt-dlp/gallery-dl) — semuanya belum diverifikasi live.

## Persiapan rilis (2026-11-26, BERJALAN)

- Keputusan operator: lewat branch `feat/parity-integration-20261126` + PR; agent boleh merge ke `main` hanya bila semua gate hijau (deviasi dari CONTRIBUTING atas perintah eksplisik operator).
- Kondisi repo: lokal `main` `5164dbf` vs `origin/main` `1330cc4`, +156/-31, merge-base `0a61ca4`. Simulasi merge committed tree = 12 file konflik; 30 file sisi GitHub juga dirty lokal. Lihat `plans/PROGRESS.md` checkpoint 2026-11-26.
- Target runtime: **Linux only** (operator, 2026-11-26). Jalur Unix `internal/proctree` = jalur produksi dan harus dibuktikan di Linux; jalur Windows (`taskkill`) hanya dev/tes lokal.
- Review proctree/queue selesai: oracle ACCEPT WITH FIXES → koreksi diterapkan (batas `taskkill`, guard pid, tes cucu Unix, de-flake tes); ditolak: ubah kontrak `CloseContext`, probe SIGKILL. Bukti Linux hanya lewat CI Ubuntu (operator: tidak memasang WSL).
- Dokumen yang di-push (keputusan operator 2026-11-26: jangan banyak dokumen di GitHub): `plans/PROGRESS.md`, `plans/STACK.md`, file ini, `plans/v1-reading/{README.md,coverage.md,porting-contracts.md,inventory.py,test_inventory.py}`, `deploy/**` (runbook + script + tes). Catatan kerja lain (37 file: notes per lane, records JSON, `inventory.tsv`, audit stack, detail porting, port notes pack) hanya ada di mesin operator dan di-ignore lewat `.gitignore`.
- Wajib port sebelum rilis (operator 2026-11-26): `.blacklist`/`.unblacklist`, `.badword` global, auto-update yt-dlp + gallery-dl, `.setthumb` (gambar dan video, deteksi otomatis; media untuk `.menu` dan `.allmenu`). Latar `.badword`: daftar kata terlarang owner untuk command berteks bebas (search/downloader), bukan filter chat; sumber `helpers/eventHub/dispatcher.js:168-183`.
- Fase 1B scratch selesai: 21 file / 51 hunk terselesaikan, keputusan merge untuk empty completion, revoke dan tema `.menu`, fix GitHub #6-#13 terbukti bertahan di jalur hidup; gate scratch hijau sebelum pekerjaan UI (build, vet, `gofmt -s`, lint 0, full suite `-shuffle=on`, build Linux ELF).
- Koreksi antre untuk fase 2: (1) empty completion harus lewat `dispatch.UsageError` (satu pesan, refund penuh), bukan reply handler + error yang memicu pesan refund kedua; (2) C11 ditambah 2 file deploy yang termodifikasi (`deploy/CUTOVER_RUNBOOK.md`, `deploy/provision-deps.sh`); (3) snapshot scratch di-refresh dari main setelah semua patch lane (UI, moderasi, auto-update) masuk.
- Hygiene sebelum commit (sudah dikerjakan parent): `__pycache__/` masuk `.gitignore`; `.ignore` (artefak oh-my-opencode-slim) tidak di-stage; 8 path absolut `C:\Users\...` di 7 file notes diganti path relatif; scan pola secret/token/JID/IP pada semua file berubah: tidak ada kredensial asli terdeteksi (fixture test saja). `deploy/adapt_v1.py` + `stage_cookies.py` bersih menurut pola; belum dibaca baris per baris.
- Gate tree gabungan: lolos lokal 2026-11-27 (lihat bagian Rilis di bawah); CI Linux dibuktikan lewat PR.

## UI/UX WhatsApp (mandat operator 2026-11-26)

### Status lane sebelum integrasi

- Aturan delegasi operator: tidak mengirim pesan tambahan ke agent aktif kecuali revisi penting; recovery hanya setelah task berhenti/error. Maksimal 3 lane aktif.
- Auto-update: patch baseline `9ec5b21` tersedia (14 file, 81760 byte setelah koreksi). Parent menjalankan sendiri build/vet seluruh snapshot, tes toolsupdate+config (`-shuffle=on`), tes app (74s), lint terarah 0 issues, Linux cross-build + vet. Koreksi: `api.github.com` allowlist; pre-smoke + checksum + fsync lalu rename-over atomic di Linux dengan backup hardlink/copy; fail-closed checksum; env adapter + no-downgrade provision. Oracle review P1 rotasi dan env dimasukkan, lalu fixer membenahi. Bukan rilis: deployment script belum dijalankan untuk instalasi sungguhan dan tidak ada live HTTP.
- Parent membaca API release publik: yt-dlp `2026.11.23` memiliki `yt-dlp_linux` dan `SHA2-256SUMS`; gallery-dl `v1.32.21` memiliki `gallery-dl.bin` dan `SHA256SUMS`. Checksum gallery diambil dan nama/file-format GNU diverifikasi. Ini verifikasi metadata rilis, bukan eksekusi binary atau tes downloader live.
- Moderasi: patch baseline `3a906fa` tersedia (75315 byte). Parent menjalankan sendiri store/dispatch/migrate/commands tests dan vet: lolos; revisi blacklist mencakup `HandleInboundMessage`, duplicate branch dihapus, public gate urutannya dipertahankan sesuai v1, migrasi badword strict/lenient + union-cap diuji. Parent menjalankan ulang tes blacklist app 8.5s + focused command tests 0.1s. Masih perlu review patch final dan full gate gabungan; idempotent concurrent add dapat melaporkan perubahan yang terjadi paralel (ditandai residual oleh fixer).
- UI/menu: oracle menemukan P1 perubahan `commandWords` merusak separator koma; designer memperbaiki fungsi dan menambah `TestCommandWordsSplitsOnCommas` (a,b / a, b / a ,b). Parent menjalankan tes fokus + lint commands: 0 issues. Revisi UI lain: CTA harus URL absolut valid; setiap chunk menu berbingkai; `.menu all` pakai media yang sama dengan `.allmenu`. Handoff terminal patch/check masih ditunggu untuk memastikan semua perbaikan tersebut ada di patch akhir, bukan hanya di worktree. Semua koreksi itu sudah ada di kandidat terintegrasi.
- Ketiga lane (auto-update, moderasi, UI) sudah diintegrasikan ke tree gabungan dan lolos gate lokal; lihat bagian Rilis di bawah.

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
7. `.setthumb`/`.setvideo` (S).

Implemented-not-wired: replay sound-sticker (S); import `response` (S): fitur ada di `custom_cmds.go` tapi import dilewati di `migrate/docs.go`, sehingga auto-response lama hilang saat migrasi.

Lima koleksi yang dilewati migrasi: `cmd` (target ada, butuh chat key), `badwords` (fitur global tidak ada), `links` (hanya default global; per-grup sudah ikut `preferences`), `fquoted` (tidak ada konsep), `response` (belum disambung).

Dicek parent: `.game` tanpa renderer dulu mengembalikan nil sehingga lease di-commit. Diperbaiki 2026-11-26 menjadi `dispatch.UsageError` (refund penuh + satu teks bantuan); tes `TestGameWithoutRendererIsUsageOutcome`. Di produksi renderer selalu dipasang (`internal/app/runtime.go:281`), jadi jalur ini hanya terjadi tanpa wiring.

## Rilis: satu PR terintegrasi (2026-11-27)

- Keputusan operator 2026-11-27: seluruh batch masuk lewat **satu PR** ke `main`. Ini deviasi dari CONTRIBUTING ("satu PR per step").
- Branch `feat/parity-integration-20261126`, dibangun dari GitHub `main` `1330cc4`:
  - `a26a21e` snapshot pekerjaan lokal yang belum di-push (tree identik dengan snapshot scratch). Dibandingkan dengan worktree `main` saat itu, hanya beda di file game dan dua dokumen `plans/` (diperbarui di commit berikutnya), plus `.ignore` yang sengaja tidak ikut.
  - `e8b6655` merge GitHub `main` (PR #6–#13) ke snapshot itu. Cek per-path terhadap merge-base `0a61ca4`: 46 path berubah di sisi GitHub dan 343 di sisi lokal; path yang tidak identik dengan salah satu sisi hanyalah file yang memang disesuaikan saat resolusi (19 file konflik, test kedua suite, kartu menu dan pengaturan, dokumen).
  - `33c9773` fix(games): `.game` tanpa renderer kini `dispatch.UsageError`.
  - `b8f989d` feat(parity): moderasi (`.blacklist`/`.unblacklist`, `.badword` global, migrasi 7, import `badwords` v1), auto-update yt-dlp/gallery-dl, tema UI WhatsApp, `.setthumb`/`.setvideo`, `.allmenu`/`.menuall`, dan `go mod tidy`.
  - Commit docs: pembaharuan dua dokumen `plans/` ini.
- Review: oracle ACCEPT, 0 temuan P0–P2, untuk updater (checksum, smoke test, rename atomik, backup), guard badword dan urutannya, blacklist setelah public gate, tema UI, dan fix game. Tidak direview dalam: converter, document, downloader, provider AI, dan sebagian besar deploy script.
- Koreksi yang masuk saat integrasi: `commandWords` memisahkan koma lagi (`TestCommandWordsSplitsOnCommas`); CTA menu hanya untuk URL absolut http(s) valid; setiap chunk `.allmenu` berbingkai sendiri; `.menu all` memakai media dan teks yang sama dengan `.allmenu`; jawaban kosong AI menjadi usage outcome (satu pesan "hm? coba ulang / sebut lebih jelas yang mau dicari.", tanpa baris gagal kedua); emoji dihapus dari caption `.animesearch` dan bullet `.aipreset`/`.aiedit`; `TestMigrationSevenAppliesOnceToExistingVersionSixDB`.
- Gate lokal (Windows, tree `b8f989d`): `go build ./...`, `go vet ./...`, `go test -count=1 -shuffle=on ./...` (38 paket ok, 0 FAIL), `golangci-lint run` (0 issues), `gofmt -l .` kosong, `go mod tidy -diff` bersih, `git diff --check` bersih, cross-build `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` menghasilkan ELF 64-bit. Race tidak dijalankan lokal (butuh compiler C); CI Ubuntu menjalankan `go test -race`.
- CI PR #15 putaran 1 merah: `assertHeartbeatGrows` hanya dipakai tes Windows (lint Linux), `ffmpeg` tidak tersedia di runner, race di `captureMessenger` tes, dan beda huruf path Windows di `toolsupdate`. Diperbaiki di commit `test:` setelah `b8f989d`; gate lokal diulang hijau di tip baru.
- Inventaris gap (bagian di atas): butir 2 (auto-update), 3 (`.badword` global), 4 (`.blacklist`/`.unblacklist`) dan `.setthumb`/`.setvideo` sudah ada di batch ini. Butir lain di daftar itu tidak dikerjakan di batch ini.
- Belum diverifikasi: CI Linux, render di device WhatsApp (list, tombol, CTA, `highlight_label`, media menu), provider live, pemasangan nyata yt-dlp/gallery-dl. Varian `.menu` `location`, `interactive-product`, `interactive-order`, `rich` belum terport karena butuh data asli operator.
- Risiko diketahui: balasan "berubah" pada `.blacklist add` bisa keliru saat dua admin menambah bersamaan (tulisannya tetap benar); entri blacklist nomor PN dari v1 tidak cocok dengan pengirim LID tanpa mapping terpercaya; video menu lebih dari 60 detik lolos bila pesan tidak membawa durasi; `theme.go` (cyberBox, PR #13) sudah tidak punya pemanggil hidup tetapi masih diuji.
- Merge harus memakai merge commit, bukan squash atau rebase, agar histori lokal (156 commit sebelum snapshot) tercatat di `main`.
- Produksi tidak disentuh. Deploy butuh instruksi operasional baru: backup, rekonsiliasi delta Node ke Go di salinan terpisah, switch, cek device.
- Merge: PR #15 masuk ke `main` sebagai merge commit `528c303` (2026-11-27). CI hijau: Windows, Linux+race, dan lint. Tidak ada deploy. `main` lokal masih dirty dan belum disinkronkan ke `528c303`.
