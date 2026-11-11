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
| M1.1b | **DONE** | `feat/m1-1b-governance` (232fc4b, merged 9c45cdc) | SHA-256 ke-7 file `persona/**` vs v1 `mismatches=0`; secret scan `0`; `README`, `CONTRIBUTING`, `SECURITY`, `LICENSE`, PR/Issue templates, `CODEOWNERS`, `dependabot.yml` | — |
| M1.2 | **DONE** | `feat/m1-2-config` (5d8715d, merged fbc6801) | `go test ./internal/config` PASS; `BenchmarkSnapshot` = **0.4–3.0 ns/op, 0 allocs**; recovery 0-byte→`.bak` & corrupt→`.invalid` (`ErrConfigInvalidPreserved`) teruji; unknown JSON fields preserved; `configs/config.example.json` `owner=[]` | Tanpa rewrite-tick 20 detik v1; menulis hanya saat `.set` mutasi |
| M1.3 | **DONE** | `feat/m1-3-4-observability-health` (08cb719, merged 9a06fed) | `go test ./internal/observability` PASS; PII redactor JID/phone/token/key precompiled + ASCII pre-scan (`6.9 µs/op`); `CommandTimer` µs monotonic; `HashSender` SHA-256 | — |
| M1.4 | **DONE** | `feat/m1-3-4-observability-health` (f515d00, merged 9a06fed) | `go test ./internal/health` PASS; `/health`, `/health?details=1` (30s TTL cache, 20 concurrent calls = 1 probe), `/livez`, `/readyz` (200/503 di semua trigger), `404 {"status":"not_found"}` cocok v1 | — |
| M1.5 | **DONE** | `feat/m1-5-store` (20540db, merged ddd9d59; fix 8e7c53e/1248130) | 16/16 test PASS; 20-goroutine reserve race → tepat 10 sukses / 10 `ErrInsufficientCredits`, saldo akhir 0, `0 SQLITE_BUSY`; `TestWhatsmeowContainerSmoke` PASS; **lookup @10k rows p99 = 0.520 ms** (budget <10 ms → **19× lebih kencang dari budget**); cross-window WIB expiry test ditambahkan | Split SQLite: `.auth/whatsmeow-<session>.sqlite` + `.auth/app-data.sqlite`, writer 1 conn `BEGIN IMMEDIATE` + reader pool `NumCPU()` `query_only` |
| M1.6 | **DONE** | `feat/m1-6-app-wiring` (202b934, merged 9fbcd41) | `go test ./internal/app ./internal/jobs ./internal/wa/... ./cmd/rhinzero` PASS; boot-to-ready <3s budget PASS; ordered shutdown (`flag → janitor → WA → store → HTTP`) + `/readyz` 503 saat shutdown teruji; `rhinzero -check` smoke PASS; cross-build `linux/amd64` static exit 0 | Zero globals; `GOMEMLIMIT` default 120 MiB; `interactive/` buttons/list/carousel + `<biz>`/`<bot>` nodes produksi |
| M2.1 | **DONE** | `feat/m2-1-ingest` (165ff01, merged) | `go test ./internal/wa/ingest` PASS; `BenchmarkNormalize` = **1.19–1.43 µs/op, 10 allocs** (budget <5 µs); unwrap 8-depth cap, `NativeFlow` button ID routing, dedupe journal retry-once (first→process, dup→drop, failed→1× retry lalu lock) | — |
| M2.2 | **DONE** | `feat/m2-dispatch-commands` (fa80fea, merged 2af01e3) | `BenchmarkLookup` = **7.6–7.9 ns/op, 0 B/op, 0 allocs** (budget <1 ms → **126,000× lebih kencang dari budget**); duplicate alias collision ditolak saat boot | Menghilangkan re-registrasi `O(29)` per perintah + queue serial di v1 `dispatcher.js:40` |
| M2.3 | **DONE** | `feat/m2-dispatch-commands` (fa80fea, merged 2af01e3) | Guard chain (`dedupe → private → group ban → reaction AbortReaction → Owner/Group/Private/Admin/BotAdmin → rate-limit → reserve → handler → commit/refund`) + panic recovery + full refund teruji | — |
| M2.4 | **DONE** | `feat/m2-4-credits` (24a0233, merged) | 17/17 test PASS; `soulbound` owner-only invariant (10M XP non-owner = `inseparable`); WIB 12h rollover; zero-DB-write bypass untuk owner/cost-0; `PublicGroupSummary()` zero plan/balance leak | — |
| M2.5 | **DONE** | `feat/m2-dispatch-commands` (fa80fea, merged 2af01e3) | `.menu`, `.about`/`.help`/`.ping`, `.profile`/`.limit`/`.credit` (DM vs Group boundary), `.pricing`, `.affinity`, `.set` (atomic `ConfigMgr.Update`), `.d`/`.del` teruji | — |
| M3.0 | **DONE** | `feat/m3-0-4-5-ai-composer` (6c07808, merged) | `internal/ai/contract.go`: `Provider`, `ImageEditProvider`, `Tool`, `Registry`, 7 `ModelTier`, 4 `PromptPath` | — |
| M3.1 | **DONE** | `feat/m3-ai-runtime` (d894f66, merged 3ab6293) | `go test ./internal/ai/provider` PASS; routing 7 `ModelTier`, multimodal payload, failover otomatis `TierMain`/`TierFast` → `TierFallback` pada HTTP 429/5xx/timeout | 100% stdlib `net/http` |
| M3.2 | **DONE** | `feat/m3-ai-runtime` (d894f66, merged 3ab6293) | `go test ./internal/ai/pel` PASS; short-reply `"oi"` = 0 tool rounds (`TierFast`) + `RecordAITurn` sole-writer (`ai_usage_count=1, xp=3`); search→fetch→synthesis inject `[EVIDENCE STATUS: PAGE READ]`; fetch HTTP 500 inject `NOTHING READ`; `SanitizeFinalReply` menahan raw `{"tool_calls":...}` JSON & mengubah `**bold**` → `*bold*` | — |
| M3.3 | **DONE** | `feat/m3-ai-runtime` (d894f66, merged 3ab6293) | `go test ./internal/ai/tools` PASS; SSRF guard memblokir `127.0.0.1`, `10/8`, `172.16/12`, `192.168/16`, `169.254.169.254`, CGNAT, `::1`, dan redirect ≤5 hop; runtime permission re-check; exact-duplicate call dedupe; cap `anime_search` 2/turn | — |
| M3.4 | **DONE** | `feat/m3-0-4-5-ai-composer` (6c07808, merged) | 19/19 test `internal/ai/composer` PASS; `PersonaCache` di atas `os.Root` dgn invalidasi `(ModTime,Size)`; `ExtractCoreSection` cap 1850 char; DM vs Group privacy boundary teruji | — |
| M3.5 | **DONE** | `feat/m3-0-4-5-ai-composer` (6c07808, merged) | Honesty invariant (`NOTHING READ` / `SEARCH SNIPPETS ONLY` / `PAGE READ` + anti-dismissal `halu`/`fanfic`/`hoax`/`ngarang`/`spoiler palsu`) terbukti hadir di **ke-4 jalur prompt** (`direct_default`, `direct_offline`, `tool_planning`, `final_synthesis`) | Menutup temuan Adversarial Review #7 |
| M3.6 | **DONE** | `feat/m3-0-4-5-ai-composer` (6c07808, merged) | 10/10 test `internal/ai/compaction` PASS; threshold 64k / ceiling 256k / keep 25; paste tunggal 300k token masuk `ActionTruncateOversizedSingle` dgn marker eksplisit (tidak pernah silent drop) | — |
| M3.7 | **DONE** | `feat/m3-ai-runtime` (d894f66, merged 3ab6293) | `go test ./internal/ai/vision` PASS; batas 8 MiB + magic-byte MIME check (`jpeg`/`png`/`webp`), base64 data-URI, katalog penuh preset (`ghibli`, `disney`, `naruto`, dll.) & filter (`hitamkan`, `chibi`, `jadifigur`, dll.) | — |
| M4.1 | **DONE** | `feat/m4-media` (6df5fb5, merged f2159ff) | `go test ./internal/media/sticker` PASS; RIFF/WEBP muxer + 22-byte TIFF `AW` UserComment EXIF pure-Go **byte-exact vs `node-webpmux` v1**, upgrade `VP8 `/`VP8L` → `VP8X` (`0x08`), idempotent replacement | — |
| M4.2 | **DONE** | `feat/m4-media` (6df5fb5, merged f2159ff) | `go test ./internal/media/ffmpeg` PASS; 10-tier animated & static quality ladder dari `exif.js:35-50`; pure-Go static fast path (`imaging.Fit` 512 + `nativewebp.Encode` + `InjectEXIF` tanpa spawn ffmpeg); discrete argv `exec.CommandContext` | — |
| M4.3 | **DONE** | `feat/m4-media` (6df5fb5, merged f2159ff) | `go test ./internal/media/image` PASS; `ResizeFit512`, `ApplyBurik`, `FlipHorizontal`/`Grayscale`/`Invert`, `DecodeBounded` menolak 50,000×50,000 PNG decompression bomb sebelum alokasi piksel | — |
| M4.4 | **DONE** | `feat/m4-media` (6df5fb5, merged f2159ff) | `go test ./internal/media/upload` PASS; Cloudflare R2 / S3 SigV4 (`AWS4-HMAC-SHA256`) zero-dependency uploader + presigned GET URL + batas `MaxUploadMB` | — |
| M5.1 | **DONE** | `feat/m5-m6-dl-groups` (ce962e8, merged ca686fc) | `go test ./internal/download` PASS; bounded worker queue `yt-dlp` (`NearCapacity` @ 80%, `Saturated` @ 100% → `/readyz`), reaksi `⏳`/`✅`/`❌`, discrete CLI argv | — |
| M5.2 | **DONE** | `feat/m5-m6-dl-groups` (ce962e8, merged ca686fc) | `GalleryDLRunner` + `CookieCache` berbasis mtime/snapshot (1 write di 50 request konkurensi, menghilangkan sync disk I/O per download di v1) | — |
| M5.3 | **DONE** | `feat/m5-m6-dl-groups` (ce962e8, merged ca686fc) | `VerifyBinary` dengan verifikasi eksistensi + pin checksum SHA-256 | — |
| M6.1 | **DONE** | `feat/m5-m6-dl-groups` (ce962e8, merged ca686fc) | `go test ./internal/groups` PASS; admin/botAdmin guard, antilink (`off`/`delete`/`kick`), antibot, antitoxic, bancmd/unbancmd | — |
| M6.2 | **DONE** | `feat/m5-m6-dl-groups` (ce962e8, merged ca686fc) | `go test ./internal/wa/ephemeral` PASS; lulus ke-6 acceptance test quirks v1 (`TestQuirkA..F`: tolak `duration=0`, group OFF via `setSetting(jid,"ephemeral",false)`, rewrite `setDisappearingMode`, sweep concurrency 6 + jitter 120–400ms + abort 5 gagal berurutan, resolve group metadata dulu, `ApplySendPolicy`) | — |
| M6.3 | **DONE** | `feat/m5-m6-dl-groups` (ce962e8, merged ca686fc) | `ForgetChat` + `PruneStaleGroups` lulus acceptance test: raw `400`/`403 not-authorized` **tidak pernah** memicu prune grup tanpa konfirmasi `QueryAllGroups` + `GroupStillExists` | — |
| Core wiring + M8.0/M8.2 | **DONE** | `feat/core-domain-commands-wiring` (01005af, merged a94ceaa) | 27 paket PASS, `BenchmarkLookup` tak berubah; every-command smoke 50+ case lintas family (DM & grup) + credit commit/refund/owner-bypass; `internal/app` e2e `HandleInboundMessage` dari `*events.Message` (`.menu`, `.about`, dedupe, noise drop, auto-AI lane) | Lane pernah terhenti ECONNRESET → dilanjutkan di session sama; panic `Deduper=nil` diperbaiki orchestrator |
| WA adapter penutup | **DONE** | `feat/final-wa-adapters` (8a9c4f2 + c693486, merged e92bba3) | **NOL stub** (grep `not wired\|TODO\|FIXME` = 0); `DownloadMedia` via `Client.DownloadAny` (quoted diutamakan, media absen/gagal → error ⇒ kredit refund); 6 IQ grup via `GetGroupInviteLink`/`SetGroupAnnounce`/`GetGroupInfo`/`UpdateGroupParticipants`; **BUG ditemukan & diperbaiki**: polaritas `open/close` terbalik (`adapter.go` `!locked`) → dikoreksi + test `TestGroupSetOpenAnnouncePolarity` | 30 paket PASS; cross-build linux 29.7 MB static |
| Audit pembersihan | **DONE** | `fix/deadcode-cleanup` (d240b74, merged 5de1cb3) | Audit paladin (read-only) + verifikasi mandiri; `estimateBytes`/`webpQualityScale`/`videoEstimateMargin`, package `internal/media/upload` (R2) + field `R2Config`/env, `TraceFrom`, `FlipHorizontal`/`Grayscale`/`Invert`, `StripDevice`/`EffectiveDailyAllowance`, `Plan.RecentTokens`/`TrimToCap`, `RunVisionTurn`/`DataURI`/`mimeOf`, `VerifyBinary`, `Backoff`, `PersonaCache.Close`/`Warnings`, `Service.PairManager`/`PairManager.Code`/`QRWritten`, keepalive `var _ = json.Valid` — semua dihapus (**−1130 baris**); 29 paket hijau | Temuan sengaja dipertahankan: `sticker.ExtractMetadata`/`HasEXIF` (mekanisme assert round-trip EXIF) |
| Fix runtime wiring & korektnes | WIP | `fix/runtime-wiring-correctness` (worktree) | Menutup CRITICAL audit: `Dispatcher.Reply`/`AbortReaction`/`Groups` tak di-set di produksi (crash nil-func saat reaction + balasan guard dibuang diam-diam); alias terbalik `.off`/`.demote`/`.add`/`.setleave`; queue tak ditutup saat shutdown; param `Refund(mediaFailed)` mati + komentar bohong | findings: lihat "Keputusan di Lapangan" |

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

- **2026-11-11 (audit putaran-2):** Audit read-only menemukan layer milestone yang **ter-compile + ter-test tapi belum tersambung** ke `cmd/rhinzero`/`internal/app` (bukan sekadar kosmetik): (a) `Dispatcher.Reply`/`AbortReaction`/`Groups` tak pernah di-set di produksi → **crash nil-func saat frame reaction** (recover `Dispatch` tak menutup guards) + semua balasan guard (private/owner/admin/rate-limit/kredit-kurang) dibuang diam-diam; (b) alias paired-verb terbalik (`.off` menyalakan, `.demote` promote, `.add` kick, `.setleave` tulis welcome) karena `env.Command` membawa kata yang diketik tapi handler hardcode satu arti; (c) queue download tak di-`Close()` saat shutdown (goroutine leak). Semua diverifikasi manual oleh orchestrator (bukan percaya laporan) → lane `fix/runtime-wiring-correctness` menutupnya.
- **2026-11-11 (cleanup):** Dead code & over-engineering dibuang (**−1130 baris**): `estimateBytes`+`webpQualityScale`+`videoEstimateMargin` (ladder estimasi yang tak pernah dipakai), package `internal/media/upload` (R2) + `R2Config`/env-nya (0 import produksi), `wa/interactive` **TETAP ADA tetapi belum dipakai `.menu`** (dicatat sebagai gap interaktif, bukan dihapus), keepalive `var _ = ...` ala slop, dll. `sticker.ExtractMetadata`/`HasEXIF` **sengaja dipertahankan** karena dipakai test untuk membuktikan round-trip EXIF.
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
| `plans/parity-inventory.md` | Inventory 138 command + services + toolkit + env v1 → status v2 (M0.5) |
| `plans/STACK.md` | Pin per dependency + tanggal + sumber; acuan M1.1a & audit |
| `plans/PROGRESS.md` | File ini — ledger kemajuan + keputusan lapangan (§2.2) |
| `docs/adr/0001..0004-*.md` | ADR: Go+whatsmeow, module path tanpa `/v2`, modernc SQLite, RIFF EXIF writer |
| `cmd/rhinzero/main.go` | Entrypoint biner, signal handling, health HTTP server |
| `internal/buildinfo/` | Versi/commit/Go toolchain via `-ldflags` + fallback VCS |
| `internal/config/` | Loader `.env` + `config.json` (recovery `.bak`/`.invalid`, unknown fields preserved, atomic `Snapshot()`) |
| `internal/observability/` | `slog` JSON/text dengan PII/panel redactor, `CommandTimer`, `TraceMeta` |
| `internal/health/` | Preflight checks + `/health`, `/livez`, `/readyz` (kontrak JSON v1 + cache 30s) |
| `internal/store/` | SQLite normalized (`modernc`), split WA/app DB, WAL writer(1)+reader(NumCPU) pool, atomic credit ledger |
| `internal/wa/ingest/` | Unwrap pesan berlapis (max depth 8), normalisasi `Envelope`, `NativeFlow` button routing, dedupe journal retry-once |
| `internal/credits/` | Tabel cost command O(1), WIB 12h window, affinity tier (`soulbound` owner-only), `OwnerMatcher` atomic, DM vs Group boundary |
| `internal/ai/` · `composer/` · `compaction/` | Kontrak AI, `PersonaCache` (`os.Root`), komposisi 4 jalur prompt + Honesty Invariant, compaction 64k/256k |
| `persona/**` | 7 file prompt sistem Rhin disalin verbatim dari v1 (SHA-256 verified) |
| `configs/config.example.json` · `.env.example` | Template konfigurasi public-safe (`owner=[]`, tanpa secret) |

## Deviasi dari v1

- **IMPROVED — Storage (`internal/store` vs `toolkit/db/sqliteClient.js`):** v1 membaca seluruh tabel + `JSON.parse` tiap `findOne` (`O(N)`), serta menyimpan `creditTransactions` & `messages` sebagai JSON array di dalam blob profil. v2 memakai tabel SQL ternormalisasi + index (`O(log N)`, terukur `p99 = 0.520 ms @ 10k profil`), split file `.auth/whatsmeow-<session>.sqlite` vs `.auth/app-data.sqlite` agar ratchet Signal tidak berebut writer lock dengan ledger kredit, serta pool writer 1 koneksi (`BEGIN IMMEDIATE`) + reader `NumCPU()` (`query_only`).
- **IMPROVED — Config persistence (`internal/config` vs `detector.js` 20s tick):** v1 menulis ulang `config.json` dari memori tiap 20 detik (rawan menimpa edit manual operator). v2 hanya menulis secara atomik (`temp + fsync + rename` + `.bak`) saat `Manager.Update` dipanggil oleh `.set`, dan membaca hot-path lewat `atomic.Pointer` (`~0.4–3 ns/op, 0 alloc`).
- **IMPROVED — Toolchain reproduciblity (`go.mod`):** direktif `go 1.27.4` membuat Go mengunduh dan memakai toolchain exact `1.27.4` tanpa menyentuh instalasi global mesin.
