# PROGRESS.md — Ledger Kemajuan (§2.2 blueprint)

> Dibaca PERTAMA saat lanjut kerja setelah jeda. Di-update di setiap PR merge.
> Struktur: Status per Step · Keputusan di Lapangan · Peta File v2 · Deviasi dari v1.
> **Koreksi recovery:** status milestone lama mencatat implementasi/check saat itu, bukan bukti kesetaraan penuh atau hasil render di WhatsApp. Checkpoint terbaru di bawah mengalahkan klaim lama yang sudah terbantahkan.

## M2.5 Rhinzero message theme — 2026-11-15 (not deployed)

- Use the public v1 `toolkit/ui/messageText.js` frame consistently for six core
  surfaces: menu text/interactive metadata, about, profile, pricing, affinity and
  settings hub. One shared renderer supplies bold `✦` titles, `▸` rows and the
  short hexagon footer; preserve meaningful Unicode rather than stripping user
  content. Runtime BotName supplies menu branding, with Rhinzero as the default.
- Native-flow construction/nodes, command IDs and quoting stay unchanged. No
  schema, authorization, pricing, charging or config-write behavior changes.
  About keeps the full build commit; client-side wrapping is not claimed fixed.
  Raw AI/media/provider results and other command-family one-liners are outside
  this core pass. No new assets, dependencies, theme options or invented creator.
- Actual about and menu-primary-header regressions ran RED before their fixes.
  Golden and integration tests cover all six frames, exact setting values,
  37 routes/six categories, runnable IDs, prices/credit figures/order, default
  branding, Unicode and quote arguments. Existing group balance privacy and
  config persistence/toggle tests remain intact.
- Parent final gate passed build/vet/shuffled tests (28 packages, 550 pass events,
  no failures/skips), lint 0 issues, formatting (122 Go files), diff-check and
  CGO0 Linux ELF inspection. All 125 code/dependency/workflow fingerprints stayed
  unchanged. Evidence: `rhinzero-theme-gate-20261114T173810442Z`; the capture name
  records the tool clock, not a claim that the harness date is still November 14.
  Independent static review found no patch-specific behavior-preservation blocker.
  Published-head CI/race and themed-message device QA remain required. Any
  deployment is binary-only with current data/session/config preserved.

## M2.5 native-flow menu wire correction — 2026-11-14 (not deployed)

- Reported outcome: `.menu` had no visible reply. The activated source sends a
  bare legacy ListMessage, while Node v1 `helpers/initialize.js:337–379` uses a
  view-once InteractiveMessage with a native-flow `single_select` button. The
  pinned transport automatically adds legacy list biz metadata, not native-flow
  metadata. This proves a wire-shape gap; its render effect still needs a device.
- Reuse the existing builder signature and catalog. Emit the v1 primary native
  envelope and JSON sections/row IDs/bottom-sheet; classify its wrapped leaf
  with the existing bounded unwrap helper before selecting additional nodes.
  Private chats carry biz+bot, groups biz only; legacy caller-node dedup remains.
  Empty optional footer stays omitted, no copyright is invented. Category text
  and absent-sender fallback remain unchanged; no new provider or dependency.
- Tests executed RED on the baseline (legacy envelope/missing native biz), then
  GREEN; an additional optional-footer reproducer also ran RED→GREEN. Tests pin
  JSON escaping, row IDs and counts, native selection extraction, serialization,
  node dedup and caller/default preservation. Parent full gate passed build/vet/
  shuffled tests (28 packages, 536 pass events, no failures/skips), lint 0 issues,
  formatting (120 Go files), diff-check and CGO0 Linux ELF inspection. All 123
  code/dependency/workflow fingerprints remained unchanged during the gate.
  Evidence: `menu-nativeflow-gate-20261114T141142302Z`.
  Focused interactive-package coverage is 90.6%; this is not repo-wide coverage.
- Exact published-head CI/race and device render remain pending. No schema,
  ledger/history/config/session migration is part of this fix; deploy the binary
  only after release gates and retain current operator state and backups.

## M3.1 explicit non-streaming provider request — 2026-11-14 (not deployed)

- The activated recovery release `645a33f` accepts JSON completions, but its wire
  request omitted `stream`. The gateway answered with SSE (`data:`), producing
  JSON decode failures on `.rhin`. Node v1 explicitly sends `stream:false`.
- Add one non-omitempty boolean to the existing request struct. Its zero value
  makes every shared completion call explicitly non-streaming; no streaming
  parser, new config, credential change or provider routing change is added.
- Regression fake gateway emits SSE unless the raw request contains exactly
  `stream:false`. It failed on the unchanged baseline with invalid character
  `d`, then the full provider package passed after the one-field correction.
  Parent full gate passed build/vet/shuffled tests (28 packages, 534 pass events,
  no failures/skips), lint 0 issues, formatting (120 Go files), diff-check and
  Linux CGO0 ELF inspection; all 123 fingerprints stayed unchanged. Independent
  review found no patch-specific blocker. Gate:
  `provider-nonstream-gate-20261114T084503983Z`. Published-head CI and live
  provider/device QA remain required; this final update changes prose only.
- Existing Go data was reconciled before activation: both stopped stores backed
  up, 49 committed transactions and 86 retained messages appended without
  deleting old Go rows; the operator accepted 20 messages already evicted by
  Node retention. This provider hotfix must not re-import or restore that data.

## Recovery landing — 2026-11-14 (not deployed)

- The operator explicitly approved self-merge of the reviewed recovery PRs.
  Prerequisite #9 (cookie fixture + health cache) landed at `974a1f6`; owner #7
  landed at `0c70612`. Existing commits and all branches/worktrees are retained.
- This AI branch incorporates merged main without changing the already reviewed
  AI or owner hunks. Only progress prose conflicted; both historical entries below
  are preserved. Parent combined-source gate and published-head CI must pass
  before #10 lands. No production data, session or service operation occurred.
- Deployment remains conditional on backups of both stopped stores with
  WAL/SHM and tested latest Node delta reconciliation against the preserved Go
  ledger. Do not overwrite histories, import a full snapshot or pair again.

## M3.2 empty AI completion recovery slice — 2026-11-14 (not released)

- Sanitized-empty provider output is now a real generation failure on direct,
  offline, planner-only and final-synthesis paths, before assistant persistence
  or completed-turn XP/usage. The user's real message remains retained; the
  rhin handler propagates errors instead of returning an empty nil-success.
- This slice extracts only three production hunks from the verified recovery
  candidate. Baseline prompt/context/config and store signatures stay unchanged.
  New synthetic tests reproduced the baseline failure before the fix, then
  passed focused checks. Real dispatcher/store tests cover full refund, zero
  counters, an actual canonical retry and third-delivery duplicate.
- The baseline dispatcher still sends no feedback for real handler errors;
  financial-feedback work is a separate prerequisite, not claimed by this
  slice. Provider/transport are fakes; no device, production or local race proof.
  This branch includes independent cookie fixture #8 and readiness cache #9
  prerequisites. Parent combined-source gate at `7cdf8de` passed build/vet,
  full shuffled tests (28 packages, 521 pass events, no failures/skips), lint
  0 issues, formatting (119 Go files), diff-check and Linux/amd64 CGO0 ELF
  inspection. Source hashes and parent build environment were unchanged.
  Evidence: `ai-pr-final-gate-20261114T060555627Z`. Independent source review
  found no patch-specific blocker. Exact published-head CI/race remains required;
  this final progress update changes documentation only, not gate-tested code.
- No schema/config/session migration or production activation. Preserve both
  stores and pairing; Go activation still requires tested Node-delta/Go-ledger
  reconciliation on copies and backups of both stopped stores plus sidecars.

## M2.4 owner identity recovery slice — 2026-11-14 (not released)

- This isolated slice starts from remote main `dcd306a`, not the shared dirty
  integration checkout. Owner phone identities and explicitly configured LIDs
  now use separate keys; digit collisions, group JIDs and unknown namespaces
  cannot grant owner privilege. Phone formatting, device suffixes and atomic
  owner-list reload remain supported. There is no data/config/schema migration.
- A synthetic regression reproduced incorrect matches and rejected opaque LIDs
  on the baseline before the fix. Source is identical to the verified recovery
  candidate's owner matcher; other candidate work is not included. Parent ran
  build/vet/full shuffled tests (28 packages, 521 pass events, no failures/skips),
  lint (0 issues), formatting (118 Go files) and diff-check: PASS. Linux/amd64
  CGO0 ELF inspection passed; child-only build env and source manifest unchanged.
  Evidence: `owner-pr-final-gate-20261114T042436795Z` in approved local temp.
  Independent source review found no patch-specific issue. PR #7 was published
  at `c03dab8`; initial Linux CI failed an unrelated cookie fixture assertion
  (not a reported race). Test-only prerequisite PR #8 is included below; owner
  source is unchanged. Head `c9f6dea` CI passed Linux/race, lint and Windows.
  Health prerequisite #9 below closes a separately reproduced cold-cache gap;
  the next combined head must still pass CI before landing.
- Upstream PN/LID mappings still need verified provenance. This slice does not
  establish complete runtime access parity or authorize production changes.
  Node remains selected until the separate Node-delta/Go-ledger reconciliation
  and stopped-store backup gate succeeds. Preserve both stores and pairing.

## M1.4 readiness cache refresh — 2026-11-14 (not released)

- Concurrent cold `/health?details=1` requests could all miss the cache before
  any computation published its result. Linux CI and repeated local execution
  reproduced multiple readiness probes despite the single-refresh contract.
- Keep the existing mutex across cache lookup, computation and publication.
  Reuse cached detail snapshots within the TTL; forced `/readyz` recomputation
  and independent `/livez` handling remain unchanged. No new worker/dependency.
  Existing concurrency assertions are preserved rather than skipped or relaxed.
- This M1.4 slice is stacked on the test-only cookie fixture prerequisite #8.
  The unchanged concurrency test failed before the fix and passed 100 repeats
  afterward. Parent build/vet/full shuffled tests (28 packages, 509 pass events,
  no failures/skips), lint 0 issues, format/diff and Linux CGO0 ELF checks passed.
  Evidence: `health-cache-gate-20261114T054757689Z`. Source and parent build env
  did not drift; independent source review found no patch-specific blocker.
  Exact-head CI/race remains required. A slow readiness callback still delays
  readiness requests, not liveness. No production data or pairing changes.

## M5.2 deterministic cookie-cache fixture — 2026-11-14 (not released)

- The cookie-cache refresh regression wrote new contents after setting a future
  mtime. That write replaced the intended timestamp and could land in the same
  millisecond as the previous source, causing a false refresh failure in Linux
  CI. A repeated local run also reproduced the assertion failure on the baseline.
- Set the fixture mtime after writing the replacement contents. Preserve the
  same refreshed-body/no-second-sync assertions; no sleep, skip, assertion
  relaxation or production cache change. Only synthetic temp-cookie files are
  used. Parent full gate passed: build/vet, shuffled tests (28 package passes,
  509 test/subtest pass events, no failures/skips), lint 0 issues, formatting
  and diff-check. The same focused test passed 100 repetitions after failing
  on the baseline. Linux/amd64 CGO0 ELF inspection passed with child-only env;
  source hashes and parent env did not drift. Evidence identifier:
  `cookie-fixture-gate-20261114T051611424Z`. Independent source review found no
  patch-specific issue; exact-head CI/race remains required before landing.
- This is a test-only M5.2 prerequisite for isolated recovery PRs. It does not
  activate Go or change live cookies, stores, config or WhatsApp pairing. The
  separate Node-delta reconciliation/stopped-store backup gate still applies.

## Incremental release candidate — 2026-11-13 (not released)

- **Final local candidate reconciliation:** lint writer is terminal/frozen.
  Parent inspected its 21-file diff and verified 20 file fingerprints plus the
  sole unused-helper deletion. A subsequent fingerprint check confirms the 18
  unchanged files; only adapter.go/test have the reviewed parent revoke fix.
  Deprecated DownloadAny is replaced with the same typed-leaf precedence.
  Revoke retains the old own-bot-only boundary: malformed/unknown/foreign
  senders and same digits across PN/LID namespaces are refused, never mapped to
  own-self. Shared Sender is still used; foreign moderation deletion is not
  newly authorized by an API replacement.
  - Regression `TestRevokeMessageRequiresOwnSender` genuinely FAILed before the
    fix for foreign/unknown/wrong-namespace senders, then PASSed. Initial hook
    expectations were corrected because the disconnected check precedes hooks;
    the shared sender implementation was not changed to satisfy the test.
  - Parent ran focused app tests/vet, then `go build ./...`, `go vet ./...`,
    `go test -count=1 -shuffle=on ./...` and `golangci-lint run`: all PASS,
    lint `0 issues`. The formatter's deleted-file input was corrected; all 117
    remaining tracked Go files and `git diff --check` PASS. No code changed
    after these gates. Local race remains unrun; final-head CI and independent
    review must be refreshed after the pending cleanup commit/push.
- **Operational recovery, separate from this code candidate:** the downloader
  failure was temp-directory creation on a read-only filesystem. A backed-up
  service temp override is active; namespace create/read/cleanup and the real
  service PATH's yt-dlp/gallery-dl/ffmpeg version probes PASS. Go was observed
  ready/WA-connected with zero automatic restarts; Node inactive. The old binary
  `d69299aa6876`, DB/session, env/config/cookies and pairing were preserved.
  The failed first override attempt was rolled back; the successful second
  attempt has a stopped-state-verified backup. Host/key details stay in private
  ops notes. Actual TikTok download/send and device rendering remain unverified.
- **Release boundary:** cleanup is still uncommitted at head `0e94f01` here.
  No provider, broadcast, operator, group/runtime, native-status or shared dirty
  main work is included. Next: commit/push this bounded scope, final-head review
  and CI, merge only this PR, rebuild exact merged SHA, backed-up binary-only
  update preserving the temp override and all operator state.

- Latest gate state for pushed head `0e94f01`: CI `43365015433` completed;
  Linux full race/budget/vet/cross-build and Windows jobs PASS; lint FAIL with
  34 baseline findings, so the overall run FAILS. Independent review of the
  exact eight-file diff plus two context files found no patch-specific blocker,
  not release approval or approval of unfinished lint work.
- Exact-source Linux artifact: static ELF/commit stamp verified, SHA-256
  `E81D472CF24DCABDF6077F26067599A430C91041B22824E611A12D2F9B2BA165`.
  Child-only environment rebuild is byte-identical and leaves parent env
  unchanged; original false restoration record is preserved with companion
  evidence. No bot execution, install, merge, deploy or production-data action.
- Lint writer remains active/exclusive; no terminal artifact acceptance yet.
  Full candidate gates and the separate lint commit wait for its handoff.
  Historical pending statements below describe earlier checkpoints only.

- User approved incremental delivery: one complete batch through commit, PR,
  independent review, merge and a backed-up in-place Go update. Unrelated parity
  work need not finish first; production DB/session must remain intact.
- This candidate starts from remote `main` at
  `0a61ca49dccde7fdbaceaedebaae03cfaebd37c2`, not the shared dirty local `main`
  or historical recovery branches. Those contain unpublished work and remain
  outside this release.
- First slice committed and pushed as `18ab4dfec49f0fa5ed453f214c3cb79cf402d41d`:
  CLI `-check` owns its scratch SQLite databases in a unique child of TempRoot
  and preserves preexisting CWD/auth files. Parent build/vet/full shuffled tests
  PASS on an exported exact-commit Windows snapshot. Actual CLI fixture probe
  PASS: seven sentinels preserved, scratch cleaned, strict/invalid-TempRoot
  refusal exercised, no WhatsApp Boot or pairing.
- Separate prerequisites: baseline lint cleanup; portable ffmpeg test fixtures;
  synchronized ephemeral sweep jitter; and the unchanged 5-us normalize budget
  measured without race instrumentation. Keep these changes reviewable apart
  from the scratch-database fix. No schema, provider or persona changes.
- Prerequisites committed separately: `2d4a73f` serializes ephemeral RNG draws;
  `0e94f01` makes argv fixtures portable and keeps the 5-us budget in a required
  uninstrumented CI step. Parent focused tests/vet/format checks PASS;
  normalization measured 1254 ns/op locally. Linux race proof remains pending.
- Draft PR #6: <https://github.com/imlangley/rhinzero-go/pull/6>. Its initial
  `18ab4df` CI run passed Windows but failed baseline lint and Linux/race. Do not
  reuse that old run as evidence for the newly pushed commits. Full lint on the
  exact CLI-only commit has 34 baseline findings; its writer has not handed off.
- After remaining writer handoff: inspect exact artifacts, run build/vet/shuffled tests,
  lint, formatting/diff checks, then validate the Linux artifact and CI race
  results. Local Windows has no C compiler or WSL distribution: race is unrun,
  not PASS. A green focused test alone does not authorize rollout.
- Independent review was blocked by a provider rate-limit error, not approved;
  it has been resumed on the three-commit diff. No merge or deploy yet. Remote
  main also contains previously undeployed anti-call/story behavior; evaluate
  that deployment delta before any binary swap. Historical production checks
  below are not fresh health, data or device evidence.

## Checkpoint recovery — 2026-11-12

### Batas bukti dan produksi

- **Produksi terakhir yang diverifikasi:** binary `d69299aa6876`; service v2 active/running, WA connected, `/readyz` ready, `NRestarts=0`; v1 inactive. Bukti SSH read-only diperbarui `2026-11-11T20:37:22Z` (uptime 11.408 s, start tetap 17:27:14Z). Ini snapshot health/connection, bukan tes fitur end-to-end; tidak ada service restart atau data write.
- **Main:** `d403c9c`, bersih dan `origin/main...HEAD = 0 0` pada pemeriksaan recovery. `c950200` (anti-call) dan `629db0b` (story react/read) ada di main tetapi belum deployed. Perubahan worktree tidak live.
- **Data:** migrasi awal 130 profil / 876 transaksi / 228 pesan dan digest sumber==target adalah bukti saat cutover; bukan bukti saldo/history terkini tetap sama setelah aktivitas produksi. v1 tetap utuh sebagai anchor; rollback tidak boleh menghapus DB v2 atau menimpa data v1 tanpa keputusan pemulihan terpisah.
- **Rilis belum disetujui.** Compilation, test mock, send ACK, dan `/readyz` tidak membuktikan client merender menu/quote/media atau semua perilaku v1 sudah terport.

### Lane dan ownership

| Lane | Scope write | Status pada checkpoint | Validation owner |
| --- | --- | --- | --- |
| `audit/parity-gap` / `wt-gap` | group/utilities, group transport dan wiring runtime terkait; writer tunggal `fix-25` | `3e37208`, `e40db93`, `0bfad78`, `ae752fc` committed lokal; tujuh-file port sedang dikoreksi; belum merged/deployed | Writer: kontrak provider, permissions, fetch/size/context/media/timer tests. Parent: review artefak dan integration/release. |
| `fix/core-integrity` / `wt-core-integrity` | ingest identity, private-AI guard, known-key config, AI input/history/prompt | Writer `fix-26` berjalan; belum ada hasil yang diterima parent | Writer: regressi identity/privacy/AI dengan fake provider. Parent: caller wiring dan full verification. |
| `fix/runtime-recovery` / `wt-runtime-recovery` | WA service/shared sender, boot/shutdown, terminal run loop | Writer `fix-27` diping ulang di sesi yang sama: completion pertama hanya meneruskan catatan, **tidak mengimplementasikan** tugas. Fase 1 berjalan; fase 2 belum dimulai. | Writer: deterministic lifecycle tests. Parent: admission ordering, reconciliation, race/build/release. |
| `fix/downloader-integrity` / `wt-downloader-integrity` | downloader handlers, queue dan runner lifecycle/format | Writer `fix-28` berjalan; `.ytmp4` video vs `.playvn` voice-note, format/cookie/size boundaries serta cancellation/join queue | Writer: alias output + queue cancellation tests. Parent: media transport dan final release. |
| `fix/dispatch-integrity` / `wt-dispatch-integrity` | dispatcher guards/presence dan test terpisah | Writer `fix-29` berjalan; typing renewal, actual refund/financial cleanup, trigger-specific billing | Writer: deterministic presence/refund/cancel regressions. Parent: command usage-seam dan credit-table reconciliation. |
| Menu protocol / UX / parity / maintenance / security | Read-only source; laporan terpisah | Menu dan UX tersimpan; UX factual corrections diterima. Inventory scanner revision 2 ditolak sebagai complete karena melewatkan named arrays; source-parser correction berjalan. Security tetap parsial. | Reviewer: source anchors, bukan izin deploy. Parent wajib membaca hasil dan menolak klaim tanpa bukti. |

### Koreksi klaim dan release blockers

1. **LID opaque.** `lidDigitsOf`/suffix PN adalah asumsi tidak valid, berisiko target grup/owner keliru. Hanya stanza pair ternormalisasi atau mapping store yang terverifikasi boleh digunakan; unknown tetap LID. Core lane mengoreksi dan menguji, belum dianggap selesai.
2. **Guard private-AI belum benar.** Uppercase-only OTP bisa lolos; cache keyword global tidak aman untuk concurrency; owner bypass tertulis tetapi belum di-wire; typed config keys baru belum tercakup seluruhnya di known-key table. Security report tidak menjalankan tests dan tidak bisa membaca staged utilities.
3. **Runtime belum bebas blocking.** Pump FIFO global masih menjalankan semua handler serial, enqueue penuh bisa menahan stream, callback memakai `context.Background`, worker tidak di-join sebelum DB close. `Sender()` memberi pointer baru sehingga hook ephemeral yang diregistrasi tidak selalu mengenai send adapter. Stored credentials harus menentukan pairing, terminal event harus masuk shutdown run loop. Fase 1 tidak boleh mengklaim FIFO AI + fast-command isolation selesai sebelum admission fase 2.
4. **Menu `479` adalah send rejection yang diamati, penyebab belum terbukti.** v1 default `.menu` memakai bare `InteractiveMessage`; helper `nativeSelectList` memakai wrapper. Pinned whatsmeow tidak menginjeksi biz untuk InteractiveMessage, sehingga manual node path diperlukan. Tidak semua menu v1 di-wrap. Error timeout bukan penolakan pasti; fallback setelah timeout berisiko double delivery. Usulan text-first + optional interactive adalah improvement v2, bukan bukti dua kiriman terpisah v1.
5. **Quote belum lengkap.** Participant telah ditambahkan, tetapi `QuotedMessage{Conversation:""}` masih placeholder. Leaf asli dan ID/sender harus merujuk pesan yang sama: command inbound berbeda dari `env.Quoted.RawQuoted` yang merupakan pesan yang direply user. UI menu/set, quick_reply, typing renewal, penggunaan natural, dan honest refund masih pekerjaan berikutnya.
6. **Burik bukan parity exact.** Perubahan full-resolution/saturate/sharpen/contrast di `e40db93` adalah adaptasi. v1 memakai downscale/noise/`-q:v 22`. Screenshot bubble stiker kecil tidak membuktikan defect resolusi; kedua pipeline fit ke 512. Jangan menambah filter atau menyatakan root cause berdasarkan screenshot saja.
7. **Watermark default tepat:** `『 R 』` untuk pack dan publisher (`internal/commands/maker_cmds.go`); catatan lama `R R` salah. Metadata tetap harus dibuktikan pada output hasil pipeline, bukan komentar saja.
8. **Inventory trigger belum diterima sebagai complete.** Angka `355/265`, `262/114`, serta revisi `364/141/175` dan missing `245/213` tidak boleh menjadi bukti parity: rerun scanner revisi 2 memang menghasilkan output sama, tetapi source `profile.js:23–26,75–76` memakai named `STATUS_COMMANDS` yang terlewat (sehingga `.profile/.credit/.limit` keliru disebut v2 inventions). Spread `i2i`/`stableDiffusionI2i` dan static `Object.keys` juga belum di-resolve; Go multiline literals masih berisiko terlewat. Structural subtotals dari snapshot menunjukkan main 37 dan `wt-gap` 51 specs, tetapi total trigger perlu parser + coverage/unresolved-expression report. Revisi berbasis AST diminta; jangan menambah tambalan regex atau mengubah tes untuk mempertahankan angka lama.
9. **Defect command yang harus ditutup:** `.ytmp4` terdaftar sebagai voice-note audio; `.d` kehilangan permission/ownership dan revoke sender identity; `.swm`/`.aipreset` serta alias tertentu berbeda cost v1; group AI switches dan reset scopes belum terport. Quote-store fallback dan family search, converter, personal, AM, games, pack, broadcast serta banyak owner/tools masih absent/partial. Registry presence tidak membuktikan handler berhasil.
10. **Anti-call:** main baru memberi notice block tanpa aksi block dan komentar "no block API" tidak benar; runtime writer harus memakai API pinned yang nyata dan hanya menyatakan sukses setelah berhasil. Story/call network work masih synchronous/untracked pada baseline, belum release-ready hanya karena config terbaca.

### Artefak dan verifikasi berikutnya

- Reports (lokal, bukan source perubahan): `rhinzero-v1-v2-parity-review.md`, `rhinzero-menu-protocol-review.md`, `rhinzero-parity-ux-review.md`, dan `rhinzero-parity-security-review.md` di approved temp OpenCode. Security terakhir dipersist parent sebagai **partial**, tanpa tests; maintenance report belum diterima pada checkpoint.
- Satu pemilik untuk setiap write scope. Perubahan UI hanya diberikan kembali ke designer setelah `wt-gap` handoff; file runtime fase 2 tidak ditulis bersamaan dengan group writer. Koreksi agent yang terhenti diteruskan di sesi yang sama. Completion lifecycle yang hanya meneruskan catatan telah ditolak; tidak ada kode fase 1 pada completion itu.
- Scheduler phase 2 diputuskan setelah review: ordered single Normalize admission; control lane terpisah dari slow ordinary/media dan AI; canonical Router lookup menentukan history-turn AI, pinned FIFO per chat, map dibuang saat drain. Fixed workers/queue caps, service-owned ctx diteruskan handler→job. Saturated AI memberi busy attempt tanpa reserve; control/ordinary memakai cancellation-aware backpressure. Shutdown harus join sebelum DB close, timeout tidak boleh menutup store di bawah worker. Ini masih **brief**, bukan implementasi/hasil test.
- Gate integration: baca diff dan source v1/provider yang benar; deterministic targeted regressions tiap lane; rekonsiliasi semua writer; parent menjalankan `gofmt` check, `go vet ./...`, `go test -count=1 -shuffle=on ./...`, Linux race yang tersedia, Linux/amd64 static cross-build. Jangan menjalankan suite penuh per tweak.
- Gate deploy: committed+pushed checksum/commit jelas, binary backup retained, swap binary saja, config/cookies/session/DB tidak disentuh, satu service aktif per nomor. Verifikasi version, connection, logs, data boundary, dan device reply/render yang bisa diamati. Yang belum diuji tetap ditulis **unverified**, bukan finished.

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
| Fix runtime wiring & korektnes | **DONE** | `fix/runtime-wiring-correctness` (6a5bf73, merged bb6fa39) | Blocker lebih dalam ditemukan: `attachWhatsAppRuntime` jalan **sebelum** `wireRuntime` → produksi tak pernah attach apa pun (diperbaiki: wireRuntime lalu attach). `Reply`/`AbortReaction`/`Groups` kini di-set (+nil-guard) → crash nil-func reaction hilang; alias `.off/.demote/.add/.setleave` diperbaiki (v1 `group.js` parity) + 8 subtest per-verb; queue `Close()` idempotent saat shutdown; `Refund(mediaFailed)` jujur baca rasio | 28 paket hijau |
| Wire subsystem sisa | **DONE** | `feat/wire-final-subsystems` (efff464, merged 952cb81) | `.set ephemeral` → `ToggleScope`+`SweepGroups` (transport: `SetDisappearingTimer` durasi>0 vs `0`=IQ boolean `<not_ephemeral>` — quirk v1 aman; `SetDefaultDisappearingTimer`); handler `events.GroupInfo` → `ForgetChat` saat bot keluar/kick; janitor `groups_archive_prune` → `PruneStaleGroups` (400/403 **tidak** prune); `CookieCache` boot+janitor (off hot-path); `.menu` → `BuildListMessage` interaktif (row `.cmd` balik masuk router); builder tak terpakai dihapus | 27 paket hijau |
| Cleanup final | **DONE** | `chore/final-cleanup` (79decaf, merged b6e0f01) | `groups/moderation.go` guard duplikat test-only (`RequireAdmin`/`RequireBotAdmin`/`RequireParticipant`/`BannedCmdVerdict`/`GroupSnapshot`/sentinel) dihapus — jalur hidup ada di adapter/dispatcher; `moderateGroup` sekarang **menegakkan** verdict (delete→`RevokeMessage`, kick→`GroupKick`) tidak lagi log+drop; slop `var _ = store.ErrNotFound` dibuang | **deadcode 92 → 10** (sisa = API sah: Stringer, `error` method, accessor smoke-test, helper round-trip EXIF); 28 paket hijau; cross-build 28.5 MB |
| Deploy VPS (M8.3 cutover) | **DONE** | host `100.109.30.108` (`control-furina-sg`, Ubuntu 24.04 x86_64) | v2 **live & paired**: `rhinzero-go.service` active+enabled, WA `connected`, `/readyz` **ready** (0 failed/0 warnings), `Successfully paired` + `Successfully authenticated`. Data v1 utuh di v2: 130 profil · 876 tx · 228 pesan · `sum(credits)=85.179.750.035` · `sum(xp)=40.506` · digest SHA-256 sumber==target (`a4691bc2…`). **RSS v2 = 67 MB** vs v1 ~124 MB. v1 PM2 **stopped + disabled** (data `/opt/rhinzero` utuh = anchor rollback) | Sesi WA v1 (zapo) tak bisa dibaca v2 → pair ulang sebagai linked device (nomor sama). Adaptasi schema: `cfg.prefix`→`prefixes[]`, `affinity_tiers` obj→int, `ephemeral` bool→int, + **bug nyata**: `Menu.ownerContacts` `[]string` tak terbaca v2 (fix `cb8a613`). Unit: `ReadWritePaths` multi-path bikin namespace gagal → `ReadWritePaths=/opt/rhinzero-go`. Rollback: `systemctl stop rhinzero-go && systemctl enable --now rhinzero-pm2` |
| Fix live parity batch 2 | **DEPLOYED — correctness repair open** | `d69299a` live binary | Private auto-AI guard dan typed config sudah deployed. Audit recovery membantah parity penuh: uppercase OTP lolos, cache keyword race, owner bypass belum wired, known-key coverage perlu koreksi. | Historical full test 28 packages dan ready/connected pasca-deploy tidak menutup defect ini. Core lane mengoreksi; lihat checkpoint recovery. Backup binary berikutnya wajib retained, tidak dihapus hanya karena health hijau. |
| Fix live parity batch 1 | **DEPLOYED — residual defects open** | identity/UX commits merged; deployed `f7624d3`, sekarang superseded binary `d69299a` | Perubahan nyata: stanza PN/LID canonicalization, plain-DM RawArgs=RawText, quote participant, single composing/paused, watermark `『 R 』` (pack+publisher), `.s` usage tanpa media, FIFO async pump, autoreadpc/gc. Residual: LID suffix mapping tidak valid; quote content masih kosong; typing tidak renew; FIFO global tetap serial dan queue-full blocking. | Historical 28 paket/test/vet/format hijau dan connected/ready pasca-deploy; tidak ada bukti semua residual atau rendering sudah teratasi. Core/runtime/UX lanes menutup scope masing-masing. |
| Fix live parity batch 3 (SS 00:52/00:54) | **IN PROGRESS — corrected** | main `c950200` + `629db0b`; local `wt-gap` commits through `ae752fc` | Native-flow menu/contact/logging dan group notices ada lokal; koreksi group/utilities masih berjalan. Burik full-res adalah adaptasi, bukan exact v1. Penyebab 479 dan client rendering belum terbukti; angka trigger lama dicabut. Anti-call block, lifecycle, identity, privacy, settings/quote/typing dan costs masih open. | Focused historical checks tidak menyetujui rilis. Batch 3 belum deploy; ownership, residual dan verification gate ada di checkpoint recovery di atas. |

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

- **DEVIASI (antilink/antitoxic) — belum 1:1, dicatat jujur:** v1 (`helpers/interactive.js` + `helpers/utils.js#warnGc`) memberi **peringatan dulu** lalu kick setelah ambang N pelanggaran; v2 (`internal/app/runtime.go#moderateGroup`) **menegakkan pada hit pertama** (delete atau kick sesuai mode) tanpa tangga warn-count. Aksi & pemetaannya sudah v1-parity (delete→revoke, kick→`GroupKick`); yang belum diport hanya persistensi hitungan peringatan. Kandidat follow-up M7.
- **DEVIASI (grup open/close) — sudah diperbaiki:** adapter sempat mengirim `SetGroupAnnounce(jid, !locked)` (open malah menutup grup); kini `announce = locked` sesuai v1 `group.js:133-135`, dikunci regression test.
- **IMPROVED — Storage (`internal/store` vs `toolkit/db/sqliteClient.js`):** v1 membaca seluruh tabel + `JSON.parse` tiap `findOne` (`O(N)`), serta menyimpan `creditTransactions` & `messages` sebagai JSON array di dalam blob profil. v2 memakai tabel SQL ternormalisasi + index (`O(log N)`, terukur `p99 = 0.520 ms @ 10k profil`), split file `.auth/whatsmeow-<session>.sqlite` vs `.auth/app-data.sqlite` agar ratchet Signal tidak berebut writer lock dengan ledger kredit, serta pool writer 1 koneksi (`BEGIN IMMEDIATE`) + reader `NumCPU()` (`query_only`).
- **IMPROVED — Config persistence (`internal/config` vs `detector.js` 20s tick):** v1 menulis ulang `config.json` dari memori tiap 20 detik (rawan menimpa edit manual operator). v2 hanya menulis secara atomik (`temp + fsync + rename` + `.bak`) saat `Manager.Update` dipanggil oleh `.set`, dan membaca hot-path lewat `atomic.Pointer` (`~0.4–3 ns/op, 0 alloc`).
- **IMPROVED — Toolchain reproduciblity (`go.mod`):** direktif `go 1.27.4` membuat Go mengunduh dan memakai toolchain exact `1.27.4` tanpa menyentuh instalasi global mesin.
