# rhinzero-go v2 — Construction Blueprint

| Field | Value |
| --- | --- |
| Status | **v0.3** — matang; semua temuan review ditangani; keputusan O1/O2/O6 terkunci |
| Plan ID | `rhz-go-v2-blueprint` |
| Owner | imlangley |
| Repo | `github.com/imlangley/rhinzero-go` (kosong, greenfield) |
| Source of truth v1 | `github.com/imlangley/rhinzero` |
| Created | 2026-11-11 |
| Machine | Windows 11, Go 1.27.3, Node 26.13, gh 2.96 |
| Deploy host | Tailscale-only host, app root `/opt/rhinzero-go` |

> **Model kerja:** v2 adalah **proyek baru**, bukan port in-place. v1 tetap produksi
> sampai cutover (M8). **Satu nomor WA = satu proses aktif** (aturan operator v1),
> jadi v2 **tidak pernah** dipasangkan ke nomor produksi kecuali di dalam
> *maintenance window* resmi (lihat §8 M8, Runbook Cutover). Setiap langkah =
> satu PR. Setiap langkah punya context brief mandiri supaya agen baru bisa
> mengeksekusi tanpa membaca langkah sebelumnya.

---

## 1. Objective

Bangun **rhinzero-go**: generasi ke-2 bot WhatsApp rhinzero, ditulis **100% Go**,
sebagai proyek terpisah dari v1 Node.js.

Sukses berarti:

1. **Paritas fungsional inti** — AI chat + tool routing, sticker/image, downloader,
   grup & admin, credits, persona, health endpoints.
2. **Perbaikan kelas masalah v1** (bukan sekadar bahasa baru):
   - RSS turun dari cap 768MB Node → target 40–80MB (biner tunggal).
   - Storage SQL asli + index pushdown dari hari-1 (v1: `sqliteClient.js:463`
     baca seluruh tabel + `JSON.parse` tiap `findOne` → O(N) per operasi).
   - Command table statis dibangun sekali saat boot (v1: re-registrasi handler
     tiap perintah, `dispatcher.js:40`, queue serial per file).
   - Dependency eksplisit (struct `App`), tanpa 391 `global.*` + prototype patch.
3. **Deploy lebih sederhana** — biner tunggal, health/readiness kontrak v1
   dipertahankan supaya monitoring lama tetap jalan.
4. **Repo & versioning lebih rapi** dari v1 (v1: 0 tag, `docs/` di-ignore, tanpa
   PR template/CODEOWNERS/Dependabot).

### 1.1 Definisi "core go-live" (mengatasi CRITICAL #2)

Sumber kebenaran scope = **`plans/parity-inventory.md`** (dibuat di M0.5, lihat §8).
"Core go-live" **didefinisikan eksklusif dari inventory**, dan M8.1 tidak boleh
mulai sebelum matrix itu 100% terisi dengan status per item:

| Status di inventory | Artinya | Go-live? |
| --- | --- | --- |
| `MOCKED_UP` | sudah diimplement di v2, teruji unit + smoke | wajib |
| `PARITY` | diimplement + teruji di device | wajib untuk item interactive/menu/set/am, sticker |
| `IMPROVED` | v2 sengaja lebih baik dari v1 (bukan bug paritas) + alasan + angka kinerja | wajib dicatat |
| `DEFERRED` | keputusan eksplisit "not in core go-live" + alasannya | opsional, ekor M7 |
| `REJECTED` | fitur v1 yang memang ditinggalkan + alasan | tidak |

Scope minimal core go-live (dari v1): AI chat dgn tool routing & vision, sticker
pack (termasuk EXIF), downloader video/gambar, grup (admin, welcome, ephemeral),
credits/rate limit, affinity, `.menu`/`.set`/`.am`, health endpoints.
**Sisanya** (converter, tools, document, profile, pack, about, broadcast, games,
tts, lyrics, search/image-source)—mengikuti inventory, `DEFERRED` default-nya
on-demand di M7, kecuali user override.

**Catatan O6 (2026-11-11, user):**tidak ada nomor WA kedua. QA paralel tak
mungkin; M8.1 QA matrix harus dilakukan lewat integrasi + smoke + device check di
maintenance window, dan cutover (M8.3) jadi gerbang QA nyata pertama —
rollback runbook (M8.0) wajib sudah teruji di staging dulu.

## 2. Non-goals

- **Bukan** port baris-per-baris; perilaku boleh berubah bila v1-nya bug.
- **Tidak** menyentuh repo v1 sampai langkah go-live.
- **Tidak** mengejar fitur baru di luar paritas pada fase inti.
- **Tidak** mengubah persona/jiwa bot — `persona/**` disalin **verbatim**.
- **Tidak** memindahkan `AGENTS.md` operator v1 (itu lokal, git-ignored).

### 2.1 Mandat kinerja & kebijakan data v1 (direktif user, 2026-11-11)

1. **Paritas bukan target — perbaikan adalah target.** "Tidak harus 1:1 dengan
   v1; tujuannya lebih baik dengan kinerja yang sangat optimal." Artinya:
   - v2 **membenahi kelemahan v1**, bukan sekadar meniru (itu sudah ada di
     §1 poin 2: storage pushdown, dispatch statis, deps eksplisit, RSS kecil).
   - Bila perilaku v1 jelas suboptimal, v2 boleh memilih desain yang lebih baik
     — asalkan dicatat di parity-inventory sebagai `IMPROVED` (bukan
     dianggap bug paritas).
   - Setiap milestone punya angka kinerja yang diukur, bukan diklaim:
     lihat **§7b Performance Budget**.
2. **Data v1 = aset yang dilanjutkan, bukan dibuang, tetapi tidak mentah-mentah.**
   - **Migrasi** (dipakai): session `.auth/` (agar nomor tetap terpasang),
     profil/credits/XP/rate-limit dari `app-data.sqlite`, persona, `.env`
     (nama var; nilai diisi ulang aman di maintenance window).
   - **Transformasi** (tidak mentah-mentah): data v1 yang tersimpan sebagai
     JSON blob/embbeded array (recon: `creditTransactions` array JSON
     di `user_profiles`, `messages` array JSON di `ai_conversations`)
     **di-remodel ke baris/tabel SQL** saat migrasi (M8.0 tool migrasi) —
     ini justru poin utama perbaikan v2, bukan sekadar copy-paste data.
   - **Divalidasi**: jumlah/INTEGRITAS baris sumber = target; checksum
     per-tabel; kalau ada yang ada-то tak cocok, tool migrasi gagal LOUD, bukan
     bisu.
   - **Dibuang** (eksplisit, dicatat): JSON legacy fallback files
     (`toolkit/db/*.json`, dsb. — v1 sendiri menyatakan legacy), file message
     store in-memory cache, artefak runtime sementara.

### 2.2 Ledger kemajuan (wajib dijaga saat eksekusi)

Saat eksekusi dimulai, agent wajib memelihara **`plans/PROGRESS.md`** (tracked,
di-update setiap PR merge):

- satu baris per step: ID, status (`DONE`/`BLOCKED`/`WIP`), PR/link/MR, bukti
  (perintah verifikasi + hasil), catatan keputusan yang diambil di lapangan;
- bagian "Keputusan di lapangan" — apa yang dipilih di luar plan & kenapa
  (supaya audit/refactor nanti tidak bingung);
- bagian "Peta file v2" — file yang dibuat per paket + fungsinya satu kalimat
  (supaya refactor/audit cold-start tahu ke mana harus lihat);
- bagian "Deviasi dari v1" — setiap tempat v2 sengaja berbeda, dengan alasan
  (supaya audit tidak salah menganggapnya bug).

Ini file pertama yang harus dibaca saat melanjutkan setelah jeda, dan file
yang akan 'menghemat bingung' saat audit/refactor — sesuai permintaan user.

---

## 3. Locked Stack

Semua versi **di-pin** (bukan floating). Keputusan kontroversial punya ADR sendiri.

| Concern | Pilihan | Alasan | Risk |
| --- | --- | --- | --- |
| Bahasa | **Go 1.27.x** (pin patch terbaru; mesin punya 1.27.3) | biner static, GC modern, `GOMEMLIMIT` | rendah |
| WA transport | **`go.mau.fi/whatsmeow`** (pin pseudo-version) | implementasi Go multi-device paling terpelihara | interaktif = medium |
| Store WA | `whatsmeow/store/sqlstore` + driver SQLite terpilih | store resmi, foreign keys wajib | **spike M0.2** — WAJIB teruji gabungan dengan app-data (kritik review #3) |
| DB app | **`modernc.org/sqlite`** (pure Go, tanpa cgo) | cross-compile Windows→Linux mulus | **spike M0** (fallback: mattn + CI Linux) |
| HTTP | `net/http` ServeMux (pola Go 1.22+) | cukup untuk `/health /livez /readyz` | rendah |
| Log | `log/slog` (JSON + level) | stdlib, terstruktur | rendah |
| Config | env + `config.json` (kontrak v1) | operator sudah paham | rendah |
| Image | `disintegration/imaging` (+ `nativewebp` bila perlu encode) | pure Go, tanpa cgo | medium |
| Sticker EXIF | **penulis RIFF/WebP sendiri** (diuji golden) — fallback `webpexif` muda / bundle `webpmux` | `node-webpmux` tak ada padanan matang | **spike M0 — risiko #1** |
| Scraping | `PueriBoi/goquery` | setara `cheerio` | rendah |
| Audio/video | **`ffmpeg` binary eksternal** via `exec.CommandContext` | tak ada pure-Go yang menandingi | rendah |
| PDF | evaluasi UniPDF vs `pdfcpu`/`rsc.io/pdf` pada file nyata | v1 pakai `pdf-parse` | medium |
| QR | `skip2/go-qrcode` (PNG) untuk pairing | ganti `qrcode` | rendah |
| Release | **GoReleaser v2** + **release-please** (Conventional Commits) | artifact multi-OS + release PR direview | rendah |
| Lint | **golangci-lint v2** (pin) | CI disiplin | rendah |
| Deps bot | Dependabot (`gomod` + `github-actions`) | v1 tak punya | rendah |

**Catatan (critique review #11):** "rhinzero-go v2" = nama generasi produk;
semver repo ini independen (mulai `v0.x` → `v1.0.0` saat core go-live). Ini
dinyatakan eksplisit di ADR-0002 + dikonfigurasi di release-please manifest di
M1.1a, supaya tooling tidak mengira major-nya 2.

**Tool eksternal di host:** `ffmpeg` (media), `yt-dlp`, `gallery-dl`. Provisioning
= **arch-pinned + checksum terverifikasi**, tanpa auto-update otomatis (kritik
review #12) — update hanya kalau diminta owner, dengan prosedur rollback
(re-install versi pin sebelumnya). `/readyz` melapor `DEPENDENCY_UNAVAILABLE`
kalau biner tiba-tiba hilang.

### 3.1 Refresh pin & verifikasi stack saat eksekusi dimulai (direktif user: "pastikan stack terupdate")

Tanggal plan ini (2026-11-11) adalah tanggal riset stack. **Sebelum M0.1 dimulai**,
langkah M0.0 menjalankan refresh:

1. `go.mau.fi/whatsmeow` — cek versi/commit terbaru + breaking change log,
   re-pin (riset: belum ada tagged stable; pin pseudo-version + commit SHA).
2. `modernc.org/sqlite` — versi terbaru; re-verifikasi interop sqlstore.
3. `golangci-lint` (v2.x), `goreleaser` (v2.x), `Go toolchain` — re-pin patch
   terbaru yang stabil.
4. Go minor: plan dibuat dgn Go 1.27.3 — bila 1.28/1.29 sudah rilis stabil,
   evaluasi menambah di M1.1a; **jangan** auto-upgrade di tengah milestone.
5. Semua pin konkret ditulis di `plans/STACK.md` (file tracked, satu baris per
   dep: modul, versi pin, tanggal pin, alasan, sumber telaah) — supaya audit
   nanti tahu apa yang "terupdate" pada saat itu dan kapan terakhir dicek.

### ADR index

| ADR | Topik | Status |
| --- | --- | --- |
| `docs/adr/0001-go-and-whatsmeow.md` | Go sebagai bahasa + whatsmeow sebagai transport | Accepted |
| `docs/adr/0002-module-path-and-versioning.md` | module path tanpa `/v2` + skema tag | Accepted |
| `docs/adr/0003-sqlite-driver.md` | driver SQLite | **Proposed → Spike** |
| `docs/adr/0004-sticker-exif-writer.md` | strategi EXIF sticker | **Proposed → Spike** |

---

## 4. Architecture

### 4.1 Layout

```
rhinzero-go/
├── cmd/rhinzero/main.go        # entry: config load, health server, App wiring, launch, shutdown
├── internal/
│   ├── app/                    # struct App: dependensi eksplisit; wired di main()
│   ├── wa/                     # whatsmeow: connect, pair, reconnect supervisor, send pipeline, ingest
│   │   ├── interactive/        # buttons/list/carousel proto builder (pengganti carousel.js)
│   │   └── ephemeral/          # kebijakan disappearing-message global (port ephemeralPolicy.js)
│   ├── dispatch/               # command table statis, guards (owner/admin/credit), reserve→commit
│   ├── commands/               # modul perintah per-domain (ai, downloader, group, maker, ...)
│   ├── ai/                     # provider clients, PEL tool loop, tool registry, prompt composer,
│   │   ├── prompts/            #   compaction, evidence/honesty invariant, vision
│   │   └── tools/
│   ├── media/                  # sticker (webp+exif), ffmpeg ladder, image edit, upload/download
│   ├── download/               # queue yt-dlp/gallery-dl, reaksi, cookie sync
│   ├── store/                  # SQLite schema, migrasi, repositori tipis, app-data
│   ├── credits/                # feature costs, credit core, window WIB, affinity tier
│   ├── groups/                 # admin guard, metadata grup, chat archive
│   ├── jobs/                   # sweeper terpusat, reminder, scheduler
│   ├── config/                 # env + config.json loader (recovery, no silent reset)
│   ├── health/                 # /health /livez /readyz
│   ├── observability/          # slog setup, command timing, send context
│   └── ...                     # am, tts, games, broadcast, lyrics, personal, ...
├── persona/                    # disalin verbatim dari v1 (7 file; offline.md punya placeholder runtime)
├── plans/                      # TRACKED (blueprint + parity-inventory + plan index)
├── docs/adr/                   # TRACKED (keputusan arsitektur)
├── deploy/                     # systemd unit, provisioning ffmpeg/yt-dlp/gallery-dl, runbook
├── .github/                    # workflows, PR template, ISSUE template, CODEOWNERS, dependabot
├── .githooks/pre-commit        # gofmt + lint gate
├── Makefile                    # run, test, lint, build, release-dry (cross-platform)
├── .goreleaser.yml
├── .golangci.yml
├── go.mod / go.sum
├── CHANGELOG.md                # dihasilkan release-please
├── README.md · SECURITY.md · CONTRIBUTING.md · LICENSE (MIT)
└── AGENTS.md                   # operator, git-ignored (gaya v1)
```

### 4.2 Alur pesan (target)

```
whatsmeow event  →  wa.Ingest (normalisasi kontrak pesan, drop noise)
                 →  dispatch.Router (command table statis, lookup O(1))
                 →  dispatch.Guards (owner/admin/credit/limit)
                 →  commands.<domain>.Handler
                 →  wa.Send (apply ephemeral policy)  /  ai.PEL loop
```

### 4.3 Alur kredit

`dispatch` reserve → handler jalan → commit saat sukses → refund saat error/media-gagal
(dengan `refundRatio`), TTL reserved 30 menit. Semua operasi = baris SQL, **bukan**
array JSON di blob. Data lama v1 yang bentuknya array JSON (`creditTransactions`
di `user_profiles`, `messages` di `ai_conversations`) dipecah jadi baris tabel
oleh tool migrasi (M8.0) — perbaikan struktural, bukan copy-paste blob.

### 4.4 Prompt & honesty invariant

`persona/**` = 7 file Markdown (recon: `AGENTS.md` 153 LOC, `SOUL.md` 123,
`CAPABILITIES.md` 20, `MEMORY.md` 19, `modes/{default,offline,persona_runtime_guard}.md`
3+7+5). Disalin **verbatim**; `modes/offline.md` punya runtime placeholder yang
harus tetap ter-resolve oleh composer v2. Persona bukan "language-neutral" —
sebagian besar berbahasa Indonesia (campuran Inggris); itu tidak masalah karena
Go membacanya sebagai teks biasa.

Dibaca dengan cache bagian (port `sectionCache`). Aturan honesty (jangan menyajikan
memori tak terverifikasi sebagai fakta; kegagalan fetch ≠ user salah) harus mencapai
**semua jalur prompt** (v1 punya 4 jalur; ~65% turn adalah `finalPath=direct`).
Di Go: satu fungsi `ai.EvidenceStatus(...)` + test komposisi per jalur yang
mengunci perilakunya (M3.5).

---

## 5. Versioning & Release

- **Module path:** `github.com/imlangley/rhinzero-go` — **tanpa** suffix `/v2`
  (dipakai sebagai aplikasi, bukan library yang di-import). Lihat ADR-0002.
- **Skema tag:** `v0.x.y` selama pembangunan → **`v1.0.0`** saat paritas go-live
  siap. "v2" hidup sebagai **nama generasi produk**, bukan major semver.
- **Commits:** Conventional Commits; `.githooks/pre-commit` jalankan `gofmt -l` + lint.
- **Changelog:** `CHANGELOG.md` dihasilkan release-please (format Keep a Changelog).
- **Artifact:** GoReleaser → GitHub Releases: `linux/amd64` (+ `linux/arm64` bila
  host butuh), `windows/amd64` untuk dev, `checksums.txt`, SBOM.
- **Versi disuntik** ke biner via `-ldflags "-X main.version=..."`; endpoint health
  melaporkan versi + commit SHA.

## 6. Repo Governance (kerapian yang diminta)

- Branch protection `main`: PR-only, required checks (CI), review wajib,
  dismiss stale approval, require conversation resolution.
- `.github/PULL_REQUEST_TEMPLATE.md` — what/why, test, dampak config/data/operasional.
- `.github/CODEOWNERS` untuk path sensitif (`internal/wa/`, `internal/ai/prompts/`,
  `persona/`, `deploy/`).
- `.github/dependabot.yml` — `gomod` + `github-actions`.
- `SECURITY.md`, `CONTRIBUTING.md`, `README.md`.
- **`plans/` dan `docs/adr/` TRACKED** (v1 salah: `docs/` di-ignore).
- `AGENTS.md` operator git-ignored, hanya path (tanpa secret) — gaya v1.

---

## 7. Verification Strategy

| Lapis | Cara | Kapan |
| --- | --- | --- |
| Unit | `go test ./...`, `-race` | setiap PR |
| Golden file | sticker EXIF, ladder ffmpeg, formatting teks WA | PR yang menyentuhnya |
| Integrasi store | migrasi + query pada SQLite sementara | PR store |
| Kontrak health | assert body `/health /livez /readyz` cocok v1 | PR health |
| Device QA (manual, wajib) | `.menu`, `.set`, `.am`, sticker, carousel di device nyata (Android+iOS+Web) | sebelum go-live & tiap bump whatsmeow |
| Smoke dogfood | `.rhin` di grup test pribadi | tiap milestone |
| Load/leak | 30 menit trafik sintetis, pantau RSS vs `GOMEMLIMIT` | sebelum go-live |

**Aturan:** perintah verifikasi wajib ada di setiap langkah. Klaim tanpa output =
belum selesai. Jangan rebaseline kegagalan — perbaiki sebabnya.

## 7b. Performance Budget (mandat: "lebih baik + kinerja sangat optimal", bukan 1:1)

Angka ini **target terukur**, diverifikasi sebelum go-live (bagian dari M8.1).
Bila milestone melanggar budget, itu bug — bukan komentar. Baseline pembanding
= v1 Node (diukur di host yang sama, dicatat di PROGRESS.md saat M0).

| Metrik | v1 (baseline) | Budget v2 | Cara ukur |
| --- | --- | --- | --- |
| RSS steady-state | ~150MB+ (cap 768MB, OOM restart loop nyata) | **< 150MB, target 40–80MB** | 30 menit trafik sintetis, sampling RSS |
| Latensi `findOne` profil | O(N) — memburuk seiring waktu seiring jumlah user | **O(log N) via index; p99 < 10ms @ 10k profil** | benchmark store (M1.5, M0.2) |
| Latensi dispatch perintah | re-registrasi O(commands-per-file) + queue serial | **O(1) map lookup; < 1ms overhead dispatch** | benchmark dispatch (M2.2) |
| Boot → ready | tidak terukur di v1 | **< 3 detik** (tanpa re-registrasi, lazy AI) | time dari systemd start ke `/readyz` 200 |
| Memori saat transfer media besar | risiko spike → OOM | **delta RSS < 2× ukuran file**, bounded timeout | spike M0.6, load test |
| GC overhead | V8 GC + parse JSON besar | GOMEMLIMIT diset ~80% budget RSS; Green Tea GC (Go 1.26+) |.monitor metrik runtime |

Prinsip tambahan: hanya optimasi berbasis profil (bukan spekulasi); PGO dipertimbangkan
**setelah** core jalan & ada profil trafik nyata. Setiap keputusan `IMPROVED` atas
v1 wajib menyertakan angka di parity-inventory.

---

## 8. Milestones & Steps

Urutan **spike-first**: M0 mematikan 3 unknown teknis sebelum kode serius.
Tiap step = 1 PR. `‖` = bisa paralel. Kolom **Lane** = penulis yang berbeda.

### M0 — Discovery & De-risk (spikes, throwaway)

| Step | Isi | Verifikasi | Exit | Lane | Scope files |
| --- | --- | --- | --- | --- | --- |
| M0.0 | Refresh stack (§3.1): cek versi terkini whatsmeow/modernc/golangci/goreleaser/Go, re-pin, tulis `plans/STACK.md` | file STACK.md terisi dgn tanggal + sumber | semua pin terkini & terdokumentasi | A | `plans/STACK.md` |
| M0.1 | Spike: whatsmeow connect + pair + kirim/terima teks + echo | biner jalan, pesan echo masuk device | teks bolak-balik | A | (spike, dibuang) |
| M0.2 | Spike: `sqlstore` + `modernc.org/sqlite` — **di topologi produksi**: WA-store + app-data SQLite **satu proses**, WAL, FK on, akses baca/tulis bersamaan, restart-recovery, graceful close, contention test (50%+ toleransi busy timeout) | profil `go test` gabungan + kriteria pass/fail tertulis (mis. p99 read < 50ms @ 10k baris profile, tanpa deadlock di 30 menit trafik sintetis) | **ADR-0003 diterima/ditolak** — hanya bila topologi gabungan aman, bukan sekadar dialekt cocok | A |
| M0.3 | Spike: penulis RIFF/WebP + EXIF sticker, round-trip + uji device nyata | sticker render packname/author benar di WA (Android + Web) | **ADR-0004 diterima/ditolak** | B |
| M0.4 | Spike: buttons/list/carousel proto manual (ganti injeksi `<biz>` zapo) | render benar di Android+iOS+Web | keputusan interaktif | B |
| M0.5 | **Inventory parity penuh** (gate CRITICAL #2): baca semua modul `helpers/Events/*` + `services/*` + `toolkit/*`, tulis `plans/parity-inventory.md` — per fitur: sumber v1 (file:line), perilaku wajib, milestone v2, cara verifikasi, status awal `MOCKED_UP`/`PARITY`/`DEFERRED`/`REJECTED` | matrix terisi 100% + core go-live scope dikunci (§1.1) | **Gate M1**: M1 tidak mulai sebelum ini done | C |
| M0.6 | Spike: vision + media besar via whatsmeow (ganti kritis review #5): kirim/terima foto, ingest payload vision, unduh media besar dgn batas ukuran/waktu + pengukuran RSS | tercatat: batas ukuran, waktu, RSS saat transfer; cancel mid-transfer aman | keputusan streaming/vision scope | B |

> M0.2 dan M0.4 menentukan apakah stack final tetap; bila gagal, ADR diperbarui
> sebelum M1 dimulai. M0.5 adalah **gate M1**, bukan spike teknis — hasilnya file
> tracked yang tidak dibuang. Spike M0.1–M0.4/M0.6 dibuang sesudahnya.

### M1 — Foundation

| Step | Isi | Verifikasi | Exit | Lane | Scope files |
| --- | --- | --- | --- | --- | --- |
| M1.1a | Scaffold minimum: `go.mod`, `cmd/rhinzero/main.go` hello + health stub, Makefile (run/test/lint), `.golangci.yml`, CI workflow (build+vet+test+lint) | CI hijau di repo | pipeline jalan | A | root, `.github/workflows/` |
| M1.1b | Governance: PR template, CODEOWNERS, Dependabot, SECURITY.md, CONTRIBUTING.md, README.md, LICENSE | semua file ada + CI lulus | repo rapi | A | `.github/`, root docs |
| M1.2 | `internal/config`: loader env + `config.json` (recovery, no silent reset); **invarian deploy**: host config tidak pernah ikut artifact (lihat §8 M8.2) | unit test parse + recovery + assert `config.json` tidak masuk `.goreleaser.yml` | kontrak config v1 port | A | `internal/config/`, go.mod |
| M1.3 | `internal/observability`: slog, command timing, versi+commit via ldflags | log JSON terstruktur | siap dipakai | B | `internal/observability/` |
| M1.4 | `internal/health`: `/health /livez /readyz` cocok body v1 (hasil recon: `/health` → `{status,uptime}`, `?details=1` → +memory+readiness; `/livez` 200 `{status:"live",...}`; `/readyz` 200/503 dgn `summary.checks/failed/warnings`) | test HTTP assert body exact | kontrak health lulus | B | `internal/health/` |
| M1.5 | `internal/store`: schema SQL + migrasi + repo tipis (profiles, credits, rate limit, XP) + index | test migrasi + query pushdown | **`_load()` O(N) hilang** | C | `internal/store/` |
| M1.6 | `internal/app` + `cmd/rhinzero`: wiring deps eksplisit, launch, graceful shutdown mengikuti urutan v1 (flag → timers → socket → store flush → app-data close → HTTP close → exit) | biner connect + echo; test shutdown order | kerangka hidup | C | `internal/app/`, `cmd/` |

### M2 — Ingest & Dispatch

| Step | Isi | Verifikasi | Exit | Lane | Scope files |
| --- | --- | --- | --- | --- | --- |
| M2.1 | `internal/wa/ingest`: normalisasi kontrak pesan, drop `status@broadcast`/newsletter/loopback/dedupe | unit test kontrak | ingest bersih | A | `internal/wa/ingest*` |
| M2.2 | `internal/dispatch`: command table statis (dibangun sekali), lookup O(1) | benchmark lookup | **re-registrasi hilang** | A | `internal/dispatch/router*` |
| M2.3 | `internal/dispatch`: guards owner/admin/credit/limit + reserve→commit/refund. **SERIAL setelah M2.2** (kritik review #6 — sama paket) | unit test guards | kredit aman | A | `internal/dispatch/guards*` |
| M2.4 | `internal/credits`: feature costs, window WIB, affinity tier, reserved TTL | unit test WIB + tier | paritas kredit | B | `internal/credits/` |
| M2.5 | `commands`: modul `.menu` + 1 perintah baca sebagai pola (`.about` sebagai contoh ringan) | smoke | pola command jadi | C | `internal/commands/` |

### M3 — AI Core

| Step | Isi | Verifikasi | Exit | Lane | Scope files |
| --- | --- | --- | --- | --- | --- |
| M3.0 | **Kontrak interface AI** (gate review #6): definisikan `Provider`, `Tool`, `Composer` interface dulu — SATU PR, reviewed, sebelum implementasi apapun | review interface + unit stub | boundary jadi | A | `internal/ai/contract*` |
| M3.1 | Provider client: RHIN API (chat) | mock server | 1 provider jalan | A | `internal/ai/provider/` |
| M3.2 | PEL tool loop + caps + recovery | unit + mock tools | loop paritas | A | `internal/ai/pel/` |
| M3.3 | Tool registry + filter izin/konteks/media/URL | unit + test izin | tools aman | B | `internal/ai/tools/` |
| M3.4 | `promptComposer` (persona cache) + capability budget test | test budget | prompt paritas | C | `internal/ai/composer/` |
| M3.5 | Evidence status + honesty invariant — **test = komposisi prompt, bukan helper** (kritik review #7): assert per jalur (direct/final & tools/synthesis) bahwa aturan honesty & evidence-status teks muncul di assembled prompt akhir, + test kasus user asli (klaim user tak boleh di-cap `halu` saat fetch gagal) | test komposisi per path | invariant terkunci | C | `internal/ai/composer/`, `internal/ai/pel/` |
| M3.6 | Compaction (threshold 64k / ceiling 256k) + usage/XP single-writer | unit | paritas | B | `internal/ai/compaction/` |
| M3.7 | Vision + image-edit path (dipisah per review #8) | mock + device | paritas | A | `internal/ai/vision/` |

### M4 — Media

| Step | Isi | Verifikasi | Exit | Lane | Scope files |
| --- | --- | --- | --- | --- | --- |
| M4.1 | Sticker: WebP + EXIF writer (produksi, dari M0.3) + golden test | golden + device | sticker paritas | A | `internal/media/sticker/` |
| M4.2 | Ladder ffmpeg (fidelity) + golden constants (port `exif.js:35–50`) | golden | kualitas sama | A | `internal/media/ffmpeg/` |
| M4.3 | Image edit / resize (imaging + nativewebp bila perlu) | unit + device | paritas | B | `internal/media/image/` |
| M4.3b | Image search providers (port dari v1 `search.js` + `services/media`, scope dari parity-inventory M0.5) | device | paritas sesuai inventory | B | `internal/media/search/` |
| M4.4 | Upload/download + CDN (R2 family) | integrasi | media end-to-end | B | `internal/media/upload/` |

### M4b — Transcription / video enhancement / music search
Dipisahkan dari M4 (critique review #2 → item services/media terpisah). Scope per
parity-inventory. Milestone: M4b, on-demand M7 default.

### M5 — Downloaders

| Step | Isi | Verifikasi | Exit | Lane |
| --- | --- | --- | --- | --- |
| M5.1 | Queue yt-dlp + reaksi status | smoke | download jalan | A |
| M5.2 | Queue gallery-dl + cookie sync (async, keluar hot path) | smoke | download jalan | A |
| M5.3 | Auto-update + provisioning biner (version pin) | deploy test | biner terkelola | B |

### M6 — Groups & Ephemeral

| Step | Isi | Verifikasi | Exit | Lane | Scope files |
| --- | --- | --- | --- | --- | --- |
| M6.1 | Admin guards + metadata grup | device | paritas | A | `internal/groups/` |
| M6.2 | Kebijakan ephemeral global (port `ephemeralPolicy.js`). **Acceptance test wajib** (kritik review #9): (a) `setEphemeralDuration(jid,0)` = tolak/`400` → gunakan 86400 saat ON; (b) group-OFF ≠ duration-0 — pakai `setSetting(jid,"ephemeral",false)`; (c) 1:1 default akun via `setDisappearingMode` ditulis-ulang tiap toggle privat/semua; (d) sweep paralel concurrency 6, jitter 120–400ms, abort 5 gagal berurutan; (e) resolve metadata grup dulu sebelum aksi; (f) send guard `applyEphemeralPolicy` di SEMUA jalur kirim | test unit per-quirk (a–f) + device | paritas + quirks terdokumentasi | A | `internal/wa/ephemeral/`, `internal/wa/send*` |
| M6.3 | Chat archive `forgetChat` (drop threads + metadata saat keluar/kick). **Acceptance test**: raw `400`/`403` BUKAN bukti bot keluar — `403 not-authorized` = bukan admin = gagal nyata; prune hanya dari `queryAllGroups` + konfirmasi `groupStillExists` per grup | test unit + device | bug 400 v1 hilang, quirks dijaga | B | `internal/groups/archive*` |

### M7 — Long Tail

`am`, `tts`, `games`, `broadcast`, `lyrics`, `personal` (reminder), `document`.
Dikerjakan **on-demand** setelah core live; tiap modul 1 PR + smoke.

### M8 — Go-live & Cutover

> **Konteks (keputusan O2, dipilih user):** nomor v1 yang **sama**, cutover keras
> saat go-live. Karena satu nomor WA = satu proses aktif, v2 **tidak bisa** dogfood
> di nomor produksi sebelum cutover. Validasi pra-cutover memakai kombinasi:
> (a) grup test pribadi di **nomor dev terpisah kalau tersedia**, atau (b) kalau
> tidak ada nomor kedua, hanya integrasi mock + smoke + device QA di jendela
> maintenance (lihat runbook).

#### Runbook Cutover (jadi file `deploy/CUTOVER_RUNBOOK.md` di M8.0)

Prasyarat wajib sebelum M8.1:
- Rollback teruji: **prosedur rollback di-dry-run once** di staging/dev sebelum
  di produksi. Bila rollback tak bisa dibuktikan, cutover **tidak boleh** jalan.
- Nilai `/health`, `/livez`, `/readyz` v2 identik dengan v1 (M1.4 memastikan).
- Daftar lengkap quirks v1 yang ter-port + teruji (M6.2/M6.3 acceptance test lulus).
- Slot maintenance disepakati user (authorizer tunggal: imlangley).

Urutan cutover (dilakukan di **satu** maintenance window; orang: imlangley):

1. **Backup** — stop PM2 v1; backup `.auth/` (zapo session sqlite + app-data
   sqlite), `.env`, `toolkit/set/config.json` live, tarik snapshot file live v1.
2. **Stop v1** — pastikan proses mati (`pm2 stop rhinzero && pm2 delete rhinzero`,
   verifikasi tidak ada Node process hidup pegang session).
3. **Migrasi data** — jalankan tool migrasi (M8.0) yang baca app-data.sqlite v1 →
   tulis schema SQL v2 (profiles, credits, rate limits, XP, transactions). Verifikasi
   jumlah baris masuk = jumlah baris sumber. Simpan backup lama.
4. **Pass session** — salin `.auth/` sesuai kebutuhan store v2 (session file, config
   template). **Jangan** menimpa `config.json` live; kalau perlu edit, lakukan saat
   proses mati (aturan v1 dipertahankan).
5. **Start v2** — `systemctl start rhinzero-go`; tunggu `/readyz` 200 `ready`.
6. **Verify** — ≤ 10 menit: kirim pesan dari device owner, cek log, cek health,
   cek navigasi. Bila gaya pesan/response aneh tapi tidak fatal → lanjut, catat.
7. **Rollback trigger** (salah satu → rollback): `/readyz` 503 > 2 menit; gagal
   kirim pesan teks basic; crash-loop > 3 restart systemd; data credit tidak konsisten.
   **Prosedur rollback**: stop systemd v2 → restore `.auth/` + config dari backup →
   `pm2 start rhinzero` (atau `pm2 resurrect`) → verifikasi `/health` v1 →
   kirim pesan test.

| Step | Isi | Verifikasi | Exit | Lane |
| --- | --- | --- | --- | --- |
| M8.0 | Runbook cutover (file `deploy/CUTOVER_RUNBOOK.md`) + **tool migrasi data v1→v2** + dry-run rollback di staging. Tool migrasi (lihat §2.1): baca app-data.sqlite v1 → tulis schema SQL v2; **remodel** JSON blob/array jadi baris (creditTransactions → tabel transaksi; messages → tabel pesan); validasi jumlah/checksum per tabel; **gagal LOUD** bila ketidakcocokan; simpan mapping + backup lama | runbook direview; migrasi dry-run di copy staging: jumlah baris sumber = target, checksum tabel cocok; rollback staging lulus | rollback terbukti + data v1 dilanjutkan dgn validasi | C |
| M8.1 | Dogfood / QA matrix (scope per parity-inventory M0.5, bukan "penuh" ambigious): navigasi menu, .set carousel, .am, sticker flow, download flow, admin guard, credits | QA matrix terisi per item (vektor: grup test, device, owner) | sebelum M8.2 | A |
| M8.2 | Deploy ke produksi: systemd unit + provisioning (ffmpeg, yt-dlp, gallery-dl — **arch pinned**, checksum terverifikasi, tanpa auto-update kecuali diminta) + invarian: artifact TIDAK berisi live `config.json` | health hijau di host Tailscale (`/opt/rhinzero-go`) | siap cutover | A |
| M8.3 | **Eksekusi runbook cutover** (urutan di atas) di slot yang disepakati; verifikasi device + health | health hijau + pesan test bolak balik | v2 produksi | A |
| M8.4 | **Freeze v1** → maintenance-only; v1 dibiarkan di /opt/rhinzero tapi tidak dapat fitur baru; dokumentasikan | dokumen + status repo v1 | anti-ngober | A |

---

## 9. Parity Matrix

> Sumber kebenaran scope go-live = **`plans/parity-inventory.md`** (dibuat M0.5).
> Matrix di bawah adalah ringkasan tingkat-tinggi; matrix penuh per fitur/perintah
> (dengan file:line v1, perilaku wajib, cara verifikasi, status) ada di file itu.
> **Gate M1**: M1 tidak boleh mulai sebelum M0.5 selesai.

| Domain | Sumber v1 | Milestone v2 | Status |
| --- | --- | --- | --- |
| AI chat + tools + vision | `services/ai/*`, `toolkit/ai/*` | M3 | todo (detail: parity-inventory) |
| Sticker/maker | `helpers/Events/maker.js`, `toolkit/media` | M4 | todo |
| Downloader | `helpers/Events/downloader.js`, `toolkit/downloaders` | M5 | todo |
| Group/admin/ephemeral | `helpers/Events/group.js`, `connection/ephemeralPolicy.js` | M6 | todo |
| Credits/rate limit | `toolkit/credit/*` | M2 | todo |
| Health/deploy | `index.js`, `toolkit/runtime/preflight.js` | M1 | todo |
| Persona | `persona/*` (7 file, 153+123+20+19+3+7+5 LOC — dgn runtime placeholder di `offline.md`) | M1/M3 | todo |
| Search/image-source providers | `helpers/Events/search.js`, `services/media` (termasuk Pixiv, Tenor, dsb.) | M4.3b / M7 | todo (scope via parity-inventory) |
| Converter/tools/document | `helpers/Events/{converter,tools}.js`, `services/document` | M7 (DEFERRED default) | todo (scope via parity-inventory) |
| Profile/affinity/pack/about | `helpers/Events/{profile,affinity,pack,about}.js` | M2.5 / M7 | todo |
| Long tail | `services/{am,tts,games,broadcast,lyrics,personal}` | M7 (DEFERRED default) | todo |
| Config/env | `toolkit/set/config.json` + **123 env var names** (recon: `.env.example`) | M1.2 | todo |
| AM (auto-message)/amforge | `services/am`, `AMFORGE_ROOT` env, Cloudflare worker `infra/cloudflare/am-email-inbox` | M7 | todo |

---

## 10. Risk Register

| # | Risiko | Dampak | Mitigasi | Gerbang |
| --- | --- | --- | --- | --- |
| R1 | EXIF sticker pure-Go tak matang | sticker rusak di semua device | spike M0.3, golden + device test, fallback `webpmux`/`exiftool` | M0.3 |
| R2 | `modernc` ↔ `sqlstore` dialect/topologi gabungan gagal (WA store + app-data satu proses) | bongkar driver di tengah jalan | spike M0.2 **topologi penuh**; fallback mattn + build Linux di CI | M0.2 |
| R3 | Interaktif whatsmeow (buttons/list/carousel) tak render | fitur `.menu/.set/.am` rusak | spike M0.4; uji device tiap bump | M0.4 |
| R4 | Ekor breadth (games/am/broadcast/tts) menyeret | bosan di tengah → ngober | go-live criteria jelas; ekor on-demand sesudah core live | M8 |
| R5 | WhatsApp protocol volatile | break tak terduga | pin whatsmeow; device QA wajib; update terkurasi | berkelanjutan |
| R6 | Disiplin freeze v1 gagal | dua codebase dipegang = ngober | M8.4 wajib; v1 maintenance-only | M8.4 |
| R7 | Perbedaan perilaku v1→v2 (quirks hilang) | user-visible ("kok menu beda") | `PORTING_CHECKLIST.md` dari AGENTS.md quirks + test acceptance per-quirk (M6.2, M6.3) | M1–M6 |
| R8 | **Cutover keras merusak nomor/session produksi** (kritik review #1, #4) | bot mati / session hilang / credit hilang | runbook cutover + rollback teruji (M8.0), prasyarat M8.1, authorizer tunggal | M8.0–M8.3 |
| R9 | Tidak ada nomor kedua untuk dogfood | QA produksi tak terjadi sebelum cutover | QA matrix di M8.1 = integrasi mock + smoke + device QA dalam maintenance window | M8.1 |
| R10 | Vision/media besar (ganti critique #5) | OOM / hang di media besar | spike M0.6; batas ukuran/waktu; RSS diukur | M0.6 |
| R11 | Kontrak `config.json` tertimpa saat deploy (critique #10) | owner/contact/key hilang di produksi | invarian M1.2 + M8.2: artifact tanpa live config; patch hanya saat proses mati | M1.2, M8.2 |
| R12 | Biner eksternal (ffmpeg/yt-dlp/gallery-dl) tidak tersedia di host | fitur media mati tanpa jelas | provisioning arch-pinned + checksum; `/readyz` lapor `DEPENDENCY_UNAVAILABLE` | M5.3, M8.2 |
| R13 | Stack stale antara plan dan eksekusi | pin basi / breaking change meleset | M0.0 refresh + `plans/STACK.md` (pin+tanggal+sumber per dep) | M0.0 |
| R14 | Migrasi data v1 kehilangan/corrupt profil-credit-XP | user kehilangan saldo/tier (data nyata) | tool migrasi M8.0 + validasi jumlah/checksum per tabel + gagal LOUD + backup wajib | M8.0 |

---

## 11. Plan Mutation Protocol

Plan ini hidup. Perubahan dicatat, bukan dilakukan diam-diam:

- **Split** — langkah >1 PR dipecah; step baru dapat ID `<parent>.a`.
- **Insert** — langkah baru diberi ID `<milestone>.N+1` dan alasan tertulis.
- **Skip** — tandai `SKIPPED` + alasan; jangan hapus (audit trail).
- **Reorder** — hanya bila dependency graph mengizinkan; update ADR bila menyentuh keputusan.
- **Abandon** — tandai `ABANDONED` + alasan; ADR terkait di-`Superseded`.
- Setiap mutasi menambah baris di **Changelog Plan** (di bawah).

## 12. Changelog Plan

| Versi | Tanggal | Perubahan |
| --- | --- | --- |
| v0.1 | 2026-11-11 | Draft awal: stack terkunci, layout, M0–M8, risk register |
| v0.2 | 2026-11-11 | Replay adversarial review (3 CRITICAL + 7 MAJOR): (1) keputusan akun WA dikunci = nomor v1 sama, cutover keras; ditambah Runbook Cutover + rollback trigger + dry-run wajib (M8.0); (2) scope "core go-live" dikunci lewat `plans/parity-inventory.md` sebagai gate M1 (M0.5 baru), status item `MOCKED_UP/PARITY/DEFERRED/REJECTED`; (3) M0.2 diperluas → spike topologi penuh (WA store + app-data satu proses, WAL, contention, recovery); (4) M0.6 baru = spike vision + media besar; (5) M1.1 dipecah M1.1a/b; (6) M3.0 baru = kontrak interface AI sebelum implementasi; M2.3 di-serial-kan ke M2.2; (7) M6.2/M6.3 acceptance test per-quirk v1 (0-duration, setSetting, 400/403 semantics); (8) invarian deploy `config.json` eksplisit (M1.2, M8.2); (9) M4 dipecah (image vs search provider; M4b transcription); (10) R8–R12 baru; (11) O1/O2 dijawab user (systemd, nomor v1 sama); scope files per langkah agar lane tidak tabrakan |
| v0.3 | 2026-11-11 | Direktif user putaran akhir: (1) O6 = tidak ada nomor WA kedua → catatan resmi di §1.1, R9 tetap; (2) mandat kinerja "lebih baik, bukan 1:1" → §7b Performance Budget (6 metrik terukur) + status `IMPROVED` di inventory; (3) data v1 dilanjutkan tapi tidak mentah-mentah → §2.1 (migrasi/transformasi/validasi/dibuang eksplisit) + tool migrasi M8.0 diperkuat (remodel blob→baris, checksum, gagal LOUD) + R14; (4) ledger kemajuan wajib → §2.2 `plans/PROGRESS.md` (status per step, keputusan lapangan, peta file, deviasi dari v1) untuk audit/refactor; (5) stack wajib terkini → M0.0 refresh + `plans/STACK.md` + R13 |

## 13. Open Decisions

| # | Keputusan | Default sementara | Pemilik |
| --- | --- | --- | --- |
| O1 | Runner deploy v2 | **systemd unit** ✅ dijawab user | ✅ |
| O2 | Strategi akun WA | **nomor v1 sama, cutover keras** ✅ dijawab user | ✅ |
| O3 | Driver SQLite final | tunggu spike M0.2 (ADR-0003) | spike |
| O4 | Strategi EXIF sticker final | tunggu spike M0.3 (ADR-0004) | spike |
| O5 | Cakupan long tail saat go-live | core dulu, ekor on-demand (DEFERRED default) — dikonfirmasi via parity-inventory M0.5 | user (via M0.5) |
| O6 | Ada nomor WA kedua untuk dev/dogfood? | **TIDAK ada** ✅ dijawab user 2026-11-11 — QA via mock+smoke+maintenance window; cutover = QA nyata pertama | ✅ |
| O7 | Target kinerja | **bukan 1:1 — harus lebih baik** ✅ direktif user; dituangkan di §7b Performance Budget + status `IMPROVED` di inventory | ✅ |
| O8 | Data v1 | **dipakai/dilanjutkan, tidak mentah-mentah** ✅ direktif user; dituangkan di §2.1 + tool migrasi M8.0 | ✅ |
| O9 | Catatan kemajuan untuk audit/refactor | **wajib** ✅ direktif user; dituangkan di §2.2 (`plans/PROGRESS.md`) | ✅ |

---

## Execution Rules (untuk agen)

1. Baca langkah → context brief → **kerjakan hanya itu**. Jangan lompat milestone.
2. **M0.0 dulu** (refresh stack) — jangan eksekusi apa pun sebelum `plans/STACK.md` terisi.
3. Satu langkah = satu PR; Conventional Commits.
4. Sertakan output perintah verifikasi sebagai bukti. Klaim tanpa output = belum selesai.
5. Jangan rebaseline tes yang gagal. Perbaiki sebabnya.
6. Jangan ambil step yang Lane-nya sama secara bersamaan, dan jangan langkah berbeda lane yang menyentuh scope files yang sama.
7. `persona/**` = verbatim; jangan edit sebagai tugas docs.
8. Tanpa secret di file tracked — nama env & path saja.
9. **Update `plans/PROGRESS.md` di setiap PR merge** (§2.2) — status, bukti, keputusan lapangan. Ini yang membuat audit/refactor nanti tidak bingung.
10. Data v1 = aset (§2.1): tidak dibuang, tidak dimasukkan mentah-mentah; model ulang di tool migrasi M8.0.
