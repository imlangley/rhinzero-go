# QA_MATRIX.md — Gate M8.1 (Core Go-Live Verification Matrix)

> Referensi: `plans/rhinzero-go-v2-blueprint.md` §7, §7b, §8 M8.1, dan `plans/parity-inventory.md` §E.
> Karena keputusan **O6** (tidak ada nomor WhatsApp kedua), setiap item Core Go-Live
> diuji melalui:
> 1. **Automated Unit / Integration / Every-Command Smoke (`go test ./...`)** — diverifikasi sebelum cutover.
> 2. **Live Maintenance-Window Device Check (≤ 10 menit saat Cutover M8.3)** — dilakukan oleh owner (`imlangley`) sesuai `deploy/CUTOVER_RUNBOOK.md`.

## A. Performance Budget Verification (§7b)

| Metrik | Baseline v1 (Node.js) | Budget v2 (Go 1.27.4) | Hasil Terukur v2 | Status |
| --- | --- | --- | --- | --- |
| RSS steady-state | ~150 MB+ (cap 768 MB, OOM loop) | `< 150 MB` (target 40–80 MB, `GOMEMLIMIT=120MiB`, `MemoryMax=150M`) | Idle/test heap < 15 MB; hard-capped di `systemd` & `debug.SetMemoryLimit(120 MiB)` | **PASS** |
| Point lookup `GetProfile` @ 10k profil | `O(N)` full-table `JSON.parse` | `O(log N)` indexed; `p99 < 10 ms` | **`p50 = 0.000 ms`, `p99 = 0.520 ms`** (`19.5 µs/op` parallel) — **19× di bawah budget** | **PASS** |
| Command dispatch lookup | Re-registrasi `O(29)` per perintah + queue serial | `O(1)` static map; `< 1 ms` | **`7.63 ns/op`, `0 B/op`, `0 allocs/op`** — **126,000× di bawah budget** | **PASS** |
| Config `Snapshot()` hot-path | Global mutable object + rewrite-tick 20s | Atomic pointer; zero lock | **`0.40–3.00 ns/op`, `0 B/op`, `0 allocs/op`** | **PASS** |
| Message `Normalize` ingest | `helpers/utils.js` multi-pass | `< 5 µs` | **`1.19–1.43 µs/op`, `10 allocs/op`** | **PASS** |
| Boot → `/readyz` 200 | Tidak terukur | `< 3 detik` | **`< 100 ms`** di `TestAppLifecycleAndShutdownOrder` | **PASS** |
| Migrasi data nyata v1 (`.auth/app-data.sqlite`) | — | 100% parity jumlah baris, sum kredit/XP, SHA-256 digest | **134 profil, 949 tx, 6 conv, 186 msg → digest `4df544b7...` 100% identik** | **PASS** |

---

## B. Core Go-Live Feature & Command Matrix (`parity-inventory.md` §E)

| Kategori | Command / Invarian | Automated Test Gate (`go test`) | Device QA Gate (M8.3 Cutover Window) | Status |
| --- | --- | --- | --- | --- |
| **Navigasi & Interaktif** | `.menu` (`m`, `commands`, `allmenu`) | `internal/commands` + `internal/wa/interactive` | Kirim `.menu` di DM & Grup (Android/iOS/Web) | Automated PASS · Device @ M8.3 |
| **Navigasi & Interaktif** | `.about` (`help`, `info`, `ping`, `runtime`) | `internal/commands` | Kirim `.ping` & `.about`, cek versi + latensi | Automated PASS · Device @ M8.3 |
| **Navigasi & Interaktif** | `.set` (`public`, `autotyping`, `ephemeral ...`) | `internal/commands` + `internal/config` | Owner kirim `.set` & `.set ephemeral on/off` | Automated PASS · Device @ M8.3 |
| **Credits & Status** | `.profile` (`limit`, `credit`, `me`, `status`, `cek`) | `internal/commands` + `internal/credits` | Cek di DM (tampil plan/saldo) vs Grup (plan/saldo disembunyikan!) | Automated PASS · Device @ M8.3 |
| **Credits & Status** | `.pricing` (`plan`, `topup`) & `.affinity` (`tier`, `xp`) | `internal/commands` + `internal/credits` | Cek output tabel plan & tier (`soulbound` owner-only) | Automated PASS · Device @ M8.3 |
| **AI Core** | `.rhin` (`autoai`, `aichat`) — short reply & PEL loop | `internal/ai/pel` + `internal/commands` | Kirim `.rhin oi` (fast path) & pertanyaan fakta/berita | Automated PASS · Device @ M8.3 |
| **AI Core** | Honesty Invariant (4 jalur prompt + anti-dismissal) | `internal/ai/composer` + `internal/ai/pel` | Klaim fakta saat fetch gagal tidak boleh dicap `halu`/`hoax` | **LOCKED (Automated PASS)** |
| **AI Core** | `.txt2img`, `.imageedit`, `.aipreset`, `.aiedit`, `.resetaichat` | `internal/ai/vision` + `internal/commands` | Reply gambar dengan `.imageedit` / `.ghibli` / `.hitamkan` | Automated PASS · Device @ M8.3 |
| **Sticker & Media** | `.s` (`sticker`, `stiker`) & `.swm` (custom pack/author EXIF) | `internal/media/sticker` (byte-exact vs `node-webpmux`) + `ffmpeg` | Kirim gambar/video pendek dengan `.s`, tap sticker di WA untuk cek packname/author | Automated PASS · Device @ M8.3 |
| **Sticker & Media** | `.burik`, `.smeme`, `.qc`, `.brat`, `.triggered` | `internal/media/image` + `internal/commands` | Kirim `.burik` pada gambar & `.brat teks` | Automated PASS · Device @ M8.3 |
| **Downloader** | `.ytdlp` (22 alias), `.ytmp3`/`.play`/`.ytmp4` | `internal/download` + `internal/commands` | Unduh 1 klip pendek, verifikasi reaksi `⏳` → `✅` | Automated PASS · Device @ M8.3 |
| **Downloader** | `.tiktok`, `.instagramdl`, `.facebookdl`, `.pinterestdl` | `internal/download` + `internal/commands` | Unduh 1 link TikTok/IG/Pin, cek refund otomatis bila URL gagal | Automated PASS · Device @ M8.3 |
| **Grup & Ephemeral** | `.group`, `.kick`, `.add`, `.promote`, `.demote` | `internal/groups` + `internal/commands` | Tes guard non-admin ditolak, admin diizinkan | Automated PASS · Device @ M8.3 |
| **Grup & Ephemeral** | `.on`/`.off`, `.antilink`, `.antibot`, `.antitoxic`, `.bancmd`, `.setwelcome` | `internal/groups` + `internal/commands` | Toggle `.antilink` & `.bancmd` di grup test | Automated PASS · Device @ M8.3 |
| **Grup & Ephemeral** | Quirks Ephemeral M6.2 (a–f) & Archive `forgetChat` M6.3 | `internal/wa/ephemeral` (`TestQuirkA..F`) + `internal/groups` | Verifikasi grup OFF tidak mengirim `duration=0` (`400`) & raw `403` tidak mem-prune grup | **LOCKED (Automated PASS)** |
| **Health & Ops** | `/health`, `/health?details=1`, `/livez`, `/readyz` | `internal/health` + `internal/app` | `curl -fsS http://127.0.0.1:8080/readyz` saat cutover | **LOCKED (Automated PASS)** |
