# Proposal remediasi parity AI — 2026-11-30

## Steps

Keputusan D6 operator (kartu chat, 2026-11-30): **ikuti v1**, auto-AI pasif
gambar/audio yang didukung 5, teks 1; `.rhin` eksplisit tetap 1. Nested action
ditagih additive `AI + biaya trigger aksi`, masing-masing sekali. Tidak ada
back-billing, perubahan ledger historis, atau izin rilis. Guard/usage/genuine
failure/cancel/owner bypass tetap mengikuti actual reserve/commit/refund.

- [ ] F0 — Kunci sumber v1 terkini, inventory parity lengkap, dan keputusan policy/data/billing yang belum selesai.
- [ ] F1 — Tutup reset history tanpa izin dan batas input/mention sanitizer.
- [ ] F2 — Sambungkan model/API defaults dan config role ke semua provider callers.
- [ ] F3 — Lengkapi seluruh input media v1, tier vision setiap tahap, i2i aliases, dan sticker output.
- [ ] F4 — Pertahankan speaker-attributed history/summary serta tuning, retensi, dan recovery persisten.
- [ ] F5 — Selaraskan prompt/schema tools, prune tool rounds, dan agregasikan usage seluruh tahap.
- [ ] F6 — Lengkapi verified dynamic context/capabilities dan cleanup jawaban tanpa merusak isi.
- [ ] F7 — Lengkapi permission-filtered AI command catalog, facts/action memory, dan seluruh output/action interfaces v1.
- [ ] F8 — Lengkapi seluruh web/anime/lyrics/stats/info tools dan variants v1 dengan privacy Go.
- [ ] F9 — Tutup delta passive multimodal billing setelah keputusan eksplisit tarif 5 vs 1.
- [ ] Gate akhir — Tutup setiap baris inventory, jalankan gate terarah/penuh, lalu pisahkan bukti Git/rilis/provider/device sesuai izin.

**Status: target remediasi dengan implementasi parsial yang diotorisasi; belum
full parity atau izin rilis baru.** Jalankan satu subfase yang diotorisasi per PR;
jangan sekaligus mengganti AI, persona, model, harga, atau data.

**Status eksekusi 2026-11-30 (dirty tree, belum commit):** F1b, F2, F3, F4, F5,
F6, F7b, F8a-c, dan F9 sudah implemented+wired+focused-tested; F7a bridge
tersambung end-to-end (checklist nyata, family media/audio/generation/
converter/group/search/personal representatives) dengan limitasi dokumen-input
dan downloader E2E tercatat; F7c output choices tersambung (buttons/list/
chooser/download/long answer), dengan kontrol gratis dan semantic turn berbayar;
F1a current-chat reset selesai. D1/D2/D5 kini implemented dengan bulk owner-only
dan satu konfirmasi Ya/Batal, marker FIFO reset yang ditunggu, serta guard/target
grup yang diperiksa ulang saat klik. Review parent memperbaiki semantic `off`
yang sempat men-toggle AI; `ai_continue` sekarang turn berbayar1, `ai_choice`
kontrol gratis0. SourceURLs trusted caller, platform→URL, fetch receipts dan
anime recovery juga sudah direkonsiliasi dengan focused tests. Full Windows gate
terbaru PASS setelah seluruh writer terminal: build/vet/shuffled tests semua
package, lint0issues, gofmt/diff-check bersih. Tes shutdown sempat race lalu
diperbaiki dengan sinkronisasi cancellation; 20x focused + full rerun PASS.
Linux cross-build format/linkage PASS, runtime/race blocked; inventory §1
memisahkan current dari baseline.
Ini bukan klaim full parity,
bukan izin rilis; per-device/live provider belum diuji.
**Target wajib: seluruh perilaku AI v1 terkini**, termasuk complete permission-
filtered AI→command catalog, semua keluarga input/output/action interfaces,
facts/actions memory, tools/variants, config, persistence/recovery, dan kredit.
Mandat root `AGENTS.md:45-52` sudah menetapkan full v1 parity; A1 bridge dan
kemampuan inti lain **bukan opsi “hanya jika operator ingin”**. Framing audit lama
tentang apakah bridge diinginkan adalah kehati-hatian yang stale, bukan pembatalan
mandat. Fase kecil adalah urutan delivery, bukan pengurangan target akhir.

**Kelanjutan 2026-12-01 (writer reconciled; full Windows gate PASS):** gap bukti dokumen-input dan
downloader tidak lagi hanya route/no-work. Matriks runtime kini menelusuri PDF
buffer→extractor subprocess seam→range/question/history/ForceDirect, serta
URL10+typed download→real queue/plan/runner→fake CLI dengan valid FFmpeg media→
MIME/PTT/quote/output/typed committed ledger→no replay/cancel. Seluruh11mutasi
grup melalui offer→native click→actual fake transport/DB effect dibuktikan;
no-work false-success pada `group` diperbaiki. Converter11target consumer aliases
terbukti actual codec/FFmpeg+ledger, media23aliases/voice22triggers terbukti
dispatcher+fake HTTP+ledger. Bare URL current/quote dan safe provenance
normalization juga diperbaiki; resource query tidak dibuang seperti bug v1.
Explorer source/caller reconciliation menemukan draft-only coercion yang hilang;
sekarang preview/trusted-empty/history consistency diperbaiki. Parent menemukan
dan memperbaiki urutan Context callback yang sempat membiarkan empty typed text
fallback ke dokumen/transkrip; regression memakai matched runtime source, bukan
Turn override palsu. Draft tidak menulis SQL/child lease; plain false-success
refusal dipersist sebelum dikirim, terminal actual action tidak ditulis ulang.
Bukti exact dan batas dicatat di
inventory serta checkpoint terbaru. Tidak ada izin commit/push/deploy/live;
native Poppler/downloader/provider/device serta Linux execution/race belum proven.
Final build/vet/shuffled-tests seluruh package/lint0issues/format525files/
diff-check PASS. Full suite pertama membuka ingest5446ns>5000budget; streaming
URL scanner12allocs memperbaiki benchmark2435/1772/2318ns tanpa mengubah batas
atau mengurangi guard. Linux optimized cross-build format/linkage PASS, tidak
dijalankan. F0–F9 checkbox tidak diubah menjadi full/live closure dari bukti ini;
sisa gate eksternal dinyatakan di ledger/inventory, bukan fitur v1 yang dibuang.

Approval terpisah hanya untuk policy/security/privacy/data/billing yang memang
belum diputuskan serta izin implementasi/rilis. Pilihan implementasi minimum dan
runtime permission/config filter tidak menjadi alasan membuang fitur v1 dari
inventory. Batas privacy/security Go tetap dipertahankan; perbedaan berbahaya
ditutup dengan adaptasi aman atau deviasi policy eksplisit, bukan port executor
mentah dan bukan blok opsional permanen yang menyatakan full parity selesai.

## 1. Baseline, bukti, dan batas klaim

### Status eksekusi terbatas — 2026-11-30

- **Koreksi crawl operator:** crawl tidak ada. `web_crawl`/`/web/crawl` tidak
  diimplementasikan atau diiklankan, bukan gap pending. Deklarasi source v1
  tidak membuktikan endpoint provider tersedia. Fetch multi-URL/search/time
  tetap scope terpisah; penambahan crawl batch terbaru dicabut sebelum wiring.
- **Koreksi operator terbaru membatalkan acceptance model-only sebelumnya:**
  vision role v1 adalah `VISION_MODEL || AI_MODEL`, bukan model tersendiri wajib.
  Dengan empat model operator, gambar dianalisis chat `ai-chat-combo`, Fast
  `fast-combo`, fallback `chat-fallback-combo`; image generation/edit tetap
  `ag/gemini-3.1-flash-image`. Parent menemukan `provider.Complete` tidak failover
  pada TierVision, sehingga fake-tier tests belum cukup dan F3b dibuka ulang.
  Actual engine→provider request/model chain/initial vs post-tool/synthesis
  ditugaskan sesi sama; dua empty terminal handoff tidak menghasilkan code,
  sehingga parent mengambil scope idle dan memperbaikinya langsung. Tests wire
  merah→hijau membuktikan Main→Fast→Fallback, Fast→Main→Fallback, optional vision
  alias, actual image payload dan engine stage routing; model/default live tidak
  diubah. Initial Main, post-tool text Fast+Fallback, image selected-turn-model+
  Fallback, synthesis pinned selected turn model. Review pertama membuka retry/
  recovery: parent RED→GREEN menambahkan per-model default/cap3attempts1s/2s,
  timeout2attempts, fase handoff/recovery/synthesis2, invalid handoff mencoba
  fallback sebelum pinned turn-model recovery. Provider focused35.264s/PEL3.350s
  PASS; final bounded review no blocker. Full Windows build/vet/shuffled-tests/
  lint0issues/format/diff-check PASS setelah fixture PEL dikoreksi ke gateway
  validJSON-empty→directHTML. Linux runtime/race blocked (WSL no distro/no C
  compiler), cross-build ELF64 lulus. Auth400/401/403 fail-closed dan tidak
  replay seluruh turn setelah tool effect adalah improvement keamanan eksplisit.
- Multi-URL v1 wajib tersedia, bukan cukup dihapus dari prompt: F8a fetch
  schema→urls[]→validasi setiap URL→gateway→attributed pages/fallback→evidence
  sekarang dikerjakan lane tool yang sama, menjaga SSRF/bounds/cancellation.
  F5a truthful interim bukan pengganti capability parity. Multi request/response
  dan final tiny/single output-budget/canceled-lookup closure sudah dibaca
  parent+focused-tested (tools0.045s/composer0.014s/config0.011s), accepted focused.
  Crawl OUT sesuai koreksi operator, bukan outstanding; full Windows gate PASS,
  live provider/device belum.
- Instruksi operator lanjut cek lalu delegate mengizinkan dua koreksi minimum
  tanpa memilih D billing/privacy/retensi: **F5a interim tool truth** dan **F3b
  existing-image tier**. Fase lain dan izin rilis tidak ikut otomatis berubah.
- F5a: `composer/honesty.go` mengiklankan nama/schema builtins aktual
  (`web_search(query)`, `web_fetch(url|urls[])`, `get_time_wib()`); multi-URL
  kini tersedia nyata dengan bound/default/model wiring. Parent membaca diff
  dan mengulang focused regression/invariant PASS. Time/search variants,
  multi-URL forcing/cache/evidence recovery tetap target F8; satu capability
  fetch bukan closure seluruh web behavior.
- F3b: normal image direct/planning/recovery/synthesis sudah memakai existing
  TierVision dan focused parent gate PASS. Parent awalnya salah mengecualikan
  offline images: Go `runtime.go:989-1019` dan v1 `interactive.js:1223-1260`
  benar-benar meneruskannya, v1 `rhinService.js:256-261` mendahulukan vision.
  Koreksi existing offline image Vision/text Fast selesai di sesi sama;
  parent membaca switch+test dan focused PEL gate ulang PASS0.267s. Tool-free
  offline tetap. F3b bounded scope accepted/full-Windows-verified; belum
  committed/deployed/provider-tested. F3 keseluruhan dan F5 keseluruhan tetap
  belum dicentang.
- F0 belum dicentang: finite declaration count explorer dikoreksi parent menjadi
  STATIC_TOOLS39, URL_TOOL_RULES10, runtime22 dengan extraction object-region
  read-only. Count declaration bukan union offered/alias-executed; policy D1–D8
  dan mapping inventory masih unresolved. Tidak mengklaim full AI parity.

- Go sumber audit: `ae79aaa58cb0310df2a6dadd0d4e4a8ae9936c1b`.
- v1 read-only sumber audit: `e368ae356a5617e95df90e0504532b4a91b7ea09`.
- Branch dokumen: `fix/settings-menu-viewonce-20261130`. Dirty menu/settings/
  view-once/runtime/tests/docs dan `.ignore` bukan bagian remediasi AI ini.
- Sumber temuan: [`docs/ai-parity-audit-20261130.md`](../docs/ai-parity-audit-20261130.md),
  khususnya A1–A15, baris 23–117; inventory/batas bukti baris 119–152.
- Semua nomor baris Go/v1 di bawah adalah anchor baseline audit, bukan nomor
  baris yang dijamin stabil sesudah implementasi. Go anchor penting juga dibaca
  langsung saat menyusun proposal ini. **Akses sibling v1 ditolak tool pada lane
  penulis proposal**; citation v1 berasal dari audit parent, bukan inspeksi v1
  independen oleh lane ini.
- Nama function v1 hanya disebut bila tercatat dalam audit atau referensi source
  Go yang dibaca. Bila audit hanya memberi basename/region, pertahankan bentuk
  itu dan resolve path/function pada checkpoint sumber sebelum implementasi;
  jangan mengarang nama function atau lokasi penuh. Contoh: `promptBuilder.js`,
  `aiCommandPolicy.js`, `featureCosts.js` di bawah adalah basename anchor audit.
- “v1 works” di dokumen ini berarti jalur source/caller yang audit verifikasi
  wired. Tidak berarti provider v1 baru dipanggil, semua inputnya berhasil di HP,
  atau kebijakan v1 otomatis aman untuk Go.
- Tidak membaca `persona/**`, `.env`, cookies, auth/session, config live, maupun
  payload pengguna/provider. Tidak ada API/network/service/device test.

### Koreksi yang harus tetap benar saat implementasi

1. **Kedua versi punya history persisten.** v1 juga punya cache/session dengan TTL
   sekitar 30 menit dan cap sesi (`session.js:10,24-25,44-79,108-116`). Timeout
   cache bukan otomatis izin menghapus history SQL Go.
2. **Go recent 25 vs v1 10 adalah beda retensi**, bukan bukti kehilangan context.
   Masalah yang perlu ditutup: provenance, pemakaian summary/config, batas load,
   serta kontrak kegagalan compaction.
3. **Biaya v1 5 untuk image/audio berlaku passive autoAI**, bukan explicit
   `.rhin` yang tabel biayanya 1. v1 `helpers/Events/ai.js:118-255` mengatur
   info/toggle `.rhin`, bukan handler chat PEL yang sama dengan Go.
4. `command_latency`, ledger credit, dan pencatatan AI/XP Go sudah ada. A11 adalah
   agregasi token yang tidak lengkap/dead consumer, bukan observability nol.
5. Kedua chat client meminta `stream:false`; SSE bukan bug gateway terkonfirmasi.
   Jangan menambah parser SSE tanpa bukti respons yang diotorisasi.
6. **Go** `.docask/.askpdf` adalah caller provider langsung di luar PEL, tetapi
   v1 `helpers/Events/tools.js:188-204` melewati `rhinAI.ai` → `rhinService.ai`
   dengan `id/groupId/chatId` dan `enableWebSearch:false`; history/model chain
   berlaku. Jangan menyebut no-history Go sebagai parity v1. Closure tersendiri
   membandingkan history/fallback/output dengan grounding dokumen dan group
   privacy tetap; jangan menambah web tools ke pertanyaan dokumen.
7. Baseline image dikirim ke `TierFast` saat Go PEL planning dan `TierMain` saat
   synthesis. Koreksi current kini mempertahankan actual selected chat alias
   vision||Main pada image turn/fallback/recovery/synthesis (wire-tested lokal);
   keberhasilan model/provider live belum diuji.
8. A6 menyebut model search/fetch secara ringkas. Go yang dibaca menunjukkan
   `gatewaySearch` hardcode `"model": "tavily"` (`builtin.go:73-83`), sedangkan
   `newWebFetchTool` mengirim `/web/fetch` dengan `url/format/max_characters`
   (`:258-261`), **bukan field model tavily**. Wiring `WebFetchModel` harus
   mengikuti kontrak endpoint yang dibuktikan, bukan menambah field tebakan.

## 2. Keputusan operator sebelum writer mengubah perilaku

Keputusan ini dicatat parent pada ledger/PR terkait. Dokumen ini tidak memilih
harga/model/retensi atas nama operator. **Bukan keputusan apakah A1/A2/A3/A6 atau
keluarga output perlu ada:** semuanya target parity wajib. D2/D5 mengunci
policy eksekusi/delivery fitur lengkap, bukan daftar fitur opsional. Engineering
design biasa mengikuti source dan conventions; tidak perlu approval baru untuk
setiap tool/read-only capability yang memang masuk mandat.

| ID | Keputusan yang diminta | Rekomendasi minimum / batas bila belum diputuskan |
| --- | --- | --- |
| D1 | Reset grup current/personal+group dan owner bulk `private_all/group_all`: scope penghapusan, confirmation, dan privacy deviation bila perlu? | Seluruh interface reset v1 masuk target. Tutup non-admin terlebih dahulu; sebelum mengaktifkan jalur yang menghapus personal/bulk, putuskan destructive scope/confirmation dan buktikan mapping/barrier. Jangan wipe personal diam-diam; penundaan safety gate tetap outstanding, bukan feature dropped. |
| D2 | Policy complete AI command catalog: role/access tepercaya, target scope, destructive/privileged actions yang wajib konfirmasi, dan recovery? | Port seluruh action categories v1 dengan per-turn permission filter dan execution re-check. Tidak shell/eval/raw executor atau identity/provenance dari model. Owner/admin mutations mendapat guard/confirmation yang ditetapkan; bukan dihapus dari target hanya karena privileged. Tidak memberi AI akses ke arbitrary Router route di luar catalog v1. |
| D3 | Memory facts/actions: opt-in, siapa boleh menyimpan, private vs group, TTL/cap, inspect/forget, dan apakah data v1 perlu diimpor? | Tidak capture semua percakapan secara pasif. Facts private tidak masuk group. Action references chat-scoped. Tidak import data v1 atau mengubah persona MEMORY. Import, bila diminta, rencana opaque terpisah. |
| D4 | Tetap wajib config model/base URL eksplisit atau kompatibilitas hard default v1? Mapping key/model role dan precedence env vs file? | Pertahankan konfigurasi operator yang sudah eksplisit. Nilai default hanya dari source yang di-resolve dan disetujui; jangan mengisi key/model/host baru secara otomatis. Tidak network bila konfigurasi tidak memenuhi kontrak. |
| D5 | Delivery/confirmation policy seluruh output v1: direct media vs terminal text, tombol/list/chooser, voice limit, long-answer document, ambiguous send? | Semua output families wajib tersambung. Reuse sender/handler, one truthful terminal outcome, pilihan/confirmation nyata dan scoped. Pilih UX aman untuk privileged actions; jangan menjadikan tombol/list/voice/document optional. `.set`/full-menu tetap satu deliverable sesuai invariant repo. |
| D6 | Passive image/audio: parity 5 atau tetap 1? Bagaimana outer AI + nested action dibebankan? | Explicit `.rhin` tetap tabel 1 kecuali keputusan terpisah. Jangan menagih ulang, menarik selisih historis, atau mengganti semua alias menjadi 5. Putuskan tarif serta ownership lease sebelum bridge/billing diaktifkan. |
| D7 | Recent 25 vs 10, threshold/ceiling, session timeout sebagai context window atau penghapusan, sync vs async compaction, retry/cooldown? | Wiring tuning yang ada dulu. Tidak auto-expire data SQL, tidak menyalin async detached worker v1. Pilihan retensi dan fallback kehilangan data harus eksplisit dan teruji. |
| D8 | Telemetry usage: numeric event per turn, sink/retensi, cakupan failure/compaction/docask? | Reuse observability teredaksi. Token provider bukan credit pengguna atau harga uang; tidak mengarang biaya uang dari token tanpa tarif provider yang sah. |

**Guard repair dan penyelesaian capability punya risiko berbeda, tetapi keduanya
wajib dalam target.** F1/F5a/tier/alias/provenance dapat selesai lebih awal;
F7/F8 tetap langkah wajib berikutnya. Pengaktifan destructive scope, penyimpanan
memory, perubahan default/config, retensi, dan F9 billing menunggu keputusan
terkait serta izin eksekusi—bukan menunggu user diminta memilih ulang apakah fitur
inti diinginkan. Selama gate tertahan, inventory tetap unresolved; jangan klaim
full parity dari subset yang lebih aman saja.

## 3. Fase, ownership temuan, dan urutan

Setiap subfase berikut adalah unit PR; mapping adalah **follow-up terhadap step
yang dibaca**, bukan klaim step lama telah memenuhi acceptance. Blueprint
`plans/rhinzero-go-v2-blueprint.md:368-379` hanya punya M3.0–M3.7. Bila tidak ada
step tunggal yang cocok, parent mengajukan extension menurut mutation protocol
`§11`; jangan menyisipkan lintas-step ke satu PR tanpa keputusan governance.

| Fase | Temuan yang dimiliki | Unit PR / kaitan blueprint | Hasil pembanding v1 |
| --- | --- | --- | --- |
| F0 | Keputusan dan source lock | Docs/checkpoint; tidak ada implementasi | Kontrak v1, deviasi aman, dan unknowns terpisah |
| F1 | A4, A9 | F1a reset guard: follow-up M2.3; F1b sanitizer: extension ingress AI, tidak ada M3 step khusus | Reset authorized; input bounded tanpa mention literal |
| F2 | A10 | Follow-up M3.1; file config integration lintas M1.2 harus dipisah bila perlu | Konfigurasi model/API punya hasil bootstrap yang jelas |
| F3 | A3, A7, A8 | F3a media input: extension M3.7/M4b/document; F3b tier: M3.7; F3c aliases/output: M3.7, reuse M4.1 | Attachment mencapai model yang sesuai; i2i benar rute/output |
| F4 | A5, A12 | F4a provenance: extension M3.6/store; F4b tuning/compaction: M3.6; session policy tidak punya step khusus | Follow-up grup teratribusi; history/tuning/recovery nyata |
| F5 | A6 bagian truth, A14, A11 | F5a truth: M3.4; F5b pruning: M3.2; F5c usage: M3.6, sink M1.3 terpisah bila perlu | Nama/schema benar; round bounded; usage semua tahap |
| F6 | A13 | F6a runtime context: M3.4; F6b formatting: follow-up M3.2 | Context access/capability benar; jawaban bersih tanpa merusak isi |
| F7 | A1, A2 + required output closure dari inventory | F7a complete bridge, F7b memory, F7c output interfaces adalah **extension baru**; tidak ada satu M3 step yang memuat nested dispatch, ledger, consent/store/delivery sekaligus | Seluruh natural-language actions/output v1 aman dan memory benar-benar dipakai |
| F8 | A6 bagian capability | F8a web+variants; F8b anime/lyrics; F8c stats/info: extension M3.3, tiap keluarga PR tersendiri | Seluruh tools/actions v1 tersedia end-to-end sesuai permission/config, bukan nama saja |
| F9 | A15 | Extension M2.3/M2.4; tidak ada M3 step billing dinamis | Passive multimodal mengikuti keputusan harga yang tercatat |

```text
F0 source lock + D1..D8
  ├─ F1a reset guard
  ├─ F1b sanitizer ── F3a broader media input
  ├─ F2 provider config ── F3b existing-image tier / F8a web
  ├─ F3c i2i alias/output
  ├─ F4a provenance ── F4b tuning/compaction ── F5c usage
  ├─ F5a tool truth ── F5b pruning
  └─ F6a verified context + F6b formatting

       D2/D5/D6 + relevant F1/F3/F5/F6 contracts ── F7a safe bridge
       F7a action outcomes + D3 ────────────────── F7b facts/actions memory
       F5a/F5b/F6a + D2/D5 ───── F8b anime/lyrics; F8c stats/info
       F3a + trusted trigger provenance + D6 ─────── F9 passive billing
       F7a + existing senders + D5 ──────────────── F7c seluruh output interfaces
       F7a/F7b/F7c/F8 ── refresh F6a capability inventory ── full inventory gate
```

Panah berarti acceptance dependency, bukan izin menjalankan writer bersamaan.
`runtime.go`, `ai_cmds.go`, `pel/engine.go`, config, store, dispatcher adalah
shared hotspots: jalankan serial atau exact scope/worktree yang disetujui parent.
F7 tidak harus menunggu seluruh tool expansion F8; jangan menunda guard repair
demi bridge besar. F9 dapat diajukan terpisah setelah D6 dan F3 input classification.
F3b dapat memperbaiki gambar yang sudah didukung tanpa menunggu expansion F3a;
F2 diperlukan bila tier fix bergantung pada keputusan mapping/default model.
F7b facts store/reader dapat dipisah dari action-memory append bila D3 meminta
facts dulu; dependency F7a hanya untuk hasil aksi bridge yang ikut diingat.
Semua panah berakhir pada full inventory gate, bukan optional branches. F0/F7/F8
harus menutup setiap current-v1 action/tool/input/output row; policy block dicatat
dengan keputusan dan tindakan penyelesaiannya, tidak hilang dari target.

## 4. F0 — Source lock dan executable contract

Sebelum setiap implementasi, parent:

1. Verifikasi repo/sibling ada memakai `Test-Path`, branch, HEAD, status dan diff
   file yang akan disentuh. Sibling tetap read-only. Resolve basename/function
   citation v1, khususnya userFacts consumers, policy, reset, tool action schema,
   model defaults, dan biaya; rekam head sumber baru bila berubah.
2. Buat tabel kecil per perilaku: input/trigger → admission/guard → model/tool/
   command → outbound → credit → persistence/recovery. Isi outcome v1 dari
   source, outcome Go baseline, target, dan deviasi yang diputuskan. Inventory
   mencakup **semua** current-v1 AI action categories, aliases, input/output
   interfaces dan tool actions, bukan hanya A1–A15 atau first rollout family.
   Jangan mengklaim semua helper aux sudah dibaca hanya karena registration hadir.
   Tambahkan baris `.rhin/autoai/aichat/ai_interactive` info/toggle: v1
   `helpers/Events/ai.js:118-253` adalah control surface, bukan explicit-text chat
   seperti Go `ai_cmds.go:233-279`. Pertahankan chat Go sebagai kemampuan tambahan;
   buktikan routing kartu/known-toggle/unknown-arg, owner/admin guards,
   config/preference scope, output dan kredit sebelum mengklaim interface setara.
3. Pilih satu subfase dan exact write scope. Cari seluruh caller dari function
   shared sebelum edit; revisi tests/fixtures yang benar-benar terpengaruh.
4. Catat D yang diperlukan, contoh synthetic/public-safe, tests usulan di bawah,
   serta gate yang dapat dijalankan tanpa live environment.

Tidak ada fixture berisi percakapan/facts operator. Model fake memakai respons
buatan dan merekam tier/message/schema/outcome secara in-process; evidence yang
dipublish hanya assertion/count, bukan payload.

## 5. F1 — Guard destruktif dan batas input

### F1a / A4 — Reset authorized, scope tidak ambigu

**Observed Go:** `registerAICommands` (`internal/commands/ai_cmds.go:56-58`)
tidak opt-in admin; `Deps.resetAIChat` (`:590-598`) mengabaikan args dan hanya
`DB.ResetAIChat(ChatJID)`. Store menghapus messages+state atomik
(`internal/store/conversations.go:101-109`). `classifyLane` menempatkan kategori
AI pada FIFO per chat (`internal/app/runtime.go:1180-1209`); reset barrier sudah
punya tests. General guards bukan admin guard khusus reset.

**v1 target anchor:** handler reset `helpers/Events/ai.js:264-314` menolak
non-admin/non-owner di grup, membersihkan current personal+group identity, dan
punya owner scopes `private_all/group_all` (audit A4:43-47). D1 menentukan
destructive scope/confirmation atau deviasi privacy yang diperlukan, bukan
apakah seluruh reset interfaces masuk target; seluruhnya tetap tercatat.

**Edit flow minimum:**

- Parsing scope di `resetAIChat`: current/default, seluruh scope v1 dengan policy D1, unknown
  → shared `UsageError`, tidak ada delete. Alias `clearsesichat` ikut kontrak.
- Jangan sekadar menambah `AdminOnly:true`: `Dispatcher.admins` mengembalikan
  false di DM (`guards.go:521-530`), sehingga opt-in itu akan memblokir reset
  private non-owner. Terapkan group-only authorization melalui guard/resolver
  tepercaya yang dipakai bersama; DM pemilik chat tetap bisa reset sendiri.
- `CommandContext.IsGroupAdmin` tidak otomatis terisi untuk route biasa:
  dispatcher hanya resolve saat `AdminOnly/BotAdminRequired` (`guards.go:233-250`).
  Command harus mendapatkan metadata trusted, bukan mempercayai default false
  atau argumen role dari model. Metadata gagal/missing → fail-closed di grup.
- Current SQL tetap scoped parameterized; jika D1 memilih personal+group, resolve
  identity PN/LID lewat mapping terverifikasi dan lakukan satu transaksi terhadap
  target yang disetujui. Tidak derive PN dari digit LID.
- Bulk adalah sub-PR sesudah guard current. Owner-only, namespace/scope exact,
  jumlah affected rows tanpa mencetak identity/history, serta barrier yang
  mencegah queued/in-flight turn mengisi ulang history yang baru dihapus. Jangan
  menyapu semua DB dari goroutine handler tanpa ownership/join.
- Reset percakapan bukan reset ledger/profile/checklist/facts/action history.
  Hubungan dengan memory forget F7b harus diberi policy tersendiri, bukan cascade
  delete yang tidak diminta. Tidak perlu migrasi untuk guard/current.

**Output:** unauthorized satu penolakan, row tetap; successful reset satu status
scope nyata. Jika mutasi berhasil tetapi send gagal, jangan mengaku belum reset
atau otomatis replay delete. Tandai completed effect sesuai kontrak dispatcher.

**Minimal proposed tests / acceptance:**

- `TestAIParityResetAuthorization`: DM self, grup member/admin/owner, missing
  inspector/error, spoofed args, aliases; deny berarti messages+state identik,
  no provider/credit mutation.
- `TestAIParityResetScope`: invalid scope no-work; current hanya target yang
  diputuskan; unrelated chat/profile/ledger/memory unchanged; reopen DB.
- `TestAIParityResetBulkOwnerBarrier` pada sub-PR bulk sesudah D1: non-owner deny,
  namespace filtering, all selected chats wait their turn barriers, no post-reset
  stale write; exact affected state setelah reopen.

Gate F1a:

```powershell
go test ./internal/commands -run '^TestAIParityReset(Authorization|Scope|BulkOwnerBarrier)$' -count=1
go test ./internal/app -run '^Test(ResetRoutesToAILaneBarrierBehindQueuedTurn|SchedulerResetWaitsQueuedChatWork)$' -count=1
go test ./internal/store -run '^TestAIConversationsAndCompaction$' -count=1
```

Sub-PR current tidak boleh mengklaim bulk PASS. Bulk menjadi subfase lanjutan
wajib; unresolved D1 menahan destructive activation, bukan menjadikan bulk
optional atau menutup parity tanpa penyelesaian scope yang disepakati.

### F1b / A9 — Sanitasi prompt, bukan mutasi envelope routing

**Observed Go:** `rhinCommand` hanya `TrimSpace(RawArgs)`
(`ai_cmds.go:241-243`). Ada helper `aiTextLen/truncateAIChars`
(`:135-136,566-585`) untuk UTF-16 dan cap quoted transcript 1500, tetapi belum
cap input umum/mention stripping pada jalur chat. Caller tambahan `offlineTurn`
menggunakan `RawText` (`runtime.go:954-988`).

**v1 target:** `helpers/inputSanitizer.js:1-52`, dipakai `prepareAIInput` pada
`helpers/interactive/aiInput.js:240-241`: default 4000 UTF-16 units, env tunable
minimum 500, hapus JID mention (audit A9:75-79). Resolve nama env exact sebelum
menambah consumer/template; jangan menciptakan key baru tanpa kebutuhan.

**Edit flow:** reuse helper UTF-16 pada AI preparation boundary; strip token
mention sesuai kontrak source dan cap text yang benar-benar dikirim/persisted.
Pertahankan trusted mention metadata untuk trigger, role, attribution, dan action
target; jangan menghapus `Envelope.MentionedJIDs/RawText` sebelum moderation/admission.
Tetapkan ordering typed text/transcript/document/quote cap pada F3 agar cap satu
blok tidak mengizinkan gabungan tanpa batas. Quote dan dokumen tetap data
untrusted, bukan system instructions. `.docask` mempertahankan validator question
dan document-context cap miliknya; jangan menyunat semua command args global.

**Output:** teks meaningful tetap; mention literal tidak bocor ke provider;
input hanya mention/whitespace → satu usage hint, full refund, no provider,
no fake command/AI count. Truncation policy mengikuti v1 atau deviasi yang
disetujui, tidak memotong rune/emoji dan tidak diam-diam mengubah target command.

**Tests:** `TestAIParityInputSanitizer` table boundary 3999/4000/4001 units,
emoji/non-BMP, multiline, mention PN/LID token tanpa identity inference, normal
`@` prose/email, malformed tokens, configurable floor; `TestAIParitySanitizedTurn`
fake provider+DB membuktikan text input tersanitasi, current/quoted provenance
tetap, empty-after-strip no-work. Config validation test hanya jika wiring key
dibutuhkan. No schema migration; history lama tidak direwrite massal.

```powershell
go test ./internal/commands -run '^Test(AIParityInputSanitizer|AIParitySanitizedTurn|TruncateAICharsUsesV1UTF16Cap|RhinEmptyTurnSkipsProvider)$' -count=1
```

## 6. F2 / A10 — Model/API defaults dan konfigurasi yang sungguh dipakai

**Observed Go:** `provider.New` memetakan env per tier
(`internal/ai/provider/client.go:54-86`); `Complete` gagal base URL/model kosong
(`:234-244`). Komentar defaults/fallback (`:50-53`) lebih luas dari perilaku
nyata. `config.Env` dan loader memuat keys model/API
(`internal/config/env.go:42-55,224-237`); `.env.example:55-65` kosong untuk model.
`wireRuntime` membuat provider/catalog dari env (`runtime.go:147-167`), tidak
membaca role provider dari file. `AIFileCfg` adalah tuning, bukan bukti model/API
file sudah wired. **Jangan membaca `.env` aktual**; template hanya perubahan
public-safe yang diotorisasi.

**v1 target:** `services/ai/chatClient.js:17-65` / `modelForRole` dan
`toolkit/func/rhinEnv.js:17-18` menyediakan mapping role serta hard default
model/base URL (audit A10:81-85). Nilai aktual harus di-resolve dari source,
direview D4, bukan ditebak/disalin dari live config.

**Reach / edit locations:**

1. `config.Env` load/presence, `provider.New`, role lookup dan configuration-error
   boundary; bedakan unset vs explicit setting jika precedence membutuhkan itu.
2. `app.wireRuntime` provider **dan** `CatalogOptions` agar search/fetch tidak
   memakai konfigurasi yang berbeda dari chat secara diam-diam. SearchModel/
   WebFetchModel tidak boleh sekadar ditambahkan ke prompt; lihat F8a endpoint.
3. `Deps.AI.Provider` digunakan `rhinCommand`, `offlineTurn`, dan direct
   `documentCommands.docAsk`; provider yang sama juga `ImageEditP`. Audit seluruh
   `Complete/EditImage` caller sebelum mengubah error/fallback. Jangan mengubah
   model image-edit yang sudah punya default source-backed menjadi chat model.
4. Bila D4 menghendaki fallback file, inspect **type config aktif di source**,
   update parsing/validation/unknown preservation dan opaque adaptation plan;
   jangan menganggap `api.xterm` adalah Rhin chat credentials. Reuse pola env
   wins per-field yang `wireRuntime:190-201` sudah pakai untuk search XTerm.
5. Tentukan boot-time vs next-turn reload. Client env yang ditangkap saat wiring
   tidak otomatis reload; jangan menjanjikan `.set` model langsung berubah bila
   consumer masih cached. Tidak perlu hot reload/service restart otomatis.

**Target output:** fresh fixture dengan konfigurasi yang disepakati bootstrap
deterministik; missing config → satu truthful usage/config hint dan full refund,
bukan provider failure palsu. Explicit config operator tidak tertimpa; failover
tidak pindah ke model non-vision pada image turn (F3b). No API key/name/URL dalam
error/log. Koreksi komentar yang menyesatkan sesuai pilihan D4.

**Tests:** `TestAIParityProviderConfiguration` empty/partial/explicit values,
role chain, per-field precedence, invalid config, no-network missing config;
`TestAIParityProviderConfigurationCallers` chat/offline/docask/image-edit dengan
fake HTTP transport; `TestAIParityModelConfigRoundTrip` bila file mapping baru,
unknown keys dan recovery preserved. Acceptance bukan “model field ada”, tetapi
actual outgoing request memilih role/config yang disetujui.

```powershell
go test ./internal/ai/provider -run '^Test(AIParityProviderConfiguration|TierRouting|CompleteUnsetBaseReportsConfiguration|ImageModelDefaultsToSourceNotChat|CompletionExplicitlyDisablesStreaming)$' -count=1
go test ./internal/commands -run '^Test(AIParityProviderConfigurationCallers|AIIntegrityUnconfiguredProviderIsUsage|DocAskPromptIsDocumentOnlyUntrusted)$' -count=1
```

Config sub-PR menambah `go test ./internal/config -run '^TestAIParityModelConfigRoundTrip$' -count=1`.
Tidak ada SQL migration atau remote default/config update dalam fase ini.

## 7. F3 — Multimodal sampai model dan outbound

### F3a / A3 — Current voice, document, image-document, sticker/WebP

**Observed Go:** `imagePresent/collectImages` hanya MediaImage current/quoted
(`ai_cmds.go:339-344,504-529`), current image menang; `transcribeQuotedVoice`
hanya quoted audio/voice (`:536-563`). Offline current voice sudah punya jalur
`offlineTurn` (`runtime.go:957-988`), bukan bukti ordinary/passive `.rhin` memakainya.

**v1 target:** `prepareAIInput`, `helpers/interactive/aiInput.js:27-43,168-309`,
dan current voice `helpers/interactive.js:1657-1661` menerima current voice,
PDF/text, image as document, sticker/WebP (audit A3:37-41).

**Edit flow minimum dan caller:**

- `rhinCommand` preparation → selected current/quoted leaf → bounded bytes →
  transcript/extracted text/validated image → `TurnRequest.Text/Images` → model.
  Current-vs-quoted precedence dibuat table dari v1 per media; jangan mengubah
  shared `DownloadMedia` quote-first untuk semua command. Existing image-edit
  quote-first juga harus tetap (`TestImageEditKeepsQuoteFirstDownload`).
- Reuse `TranscribeOfflineAudio/transcribeOfflineAudio`
  (`internal/commands/offline_transcribe.go:36`, exported seam melalui runtime
  wiring `runtime.go:263-264`), existing 16 MiB/duration/time/output caps dan caller
  cancellation. Quoted transcript cap 1500 tetap kecuali keputusan terpisah.
  Jangan membuat provider transkripsi baru atau silently melanjutkan bila failed.
- PDF reuse `documentCommands.runExtract/resolveDocBytes/classifyExtractErr`
  (`document_cmds.go:96-148`) atau underlying `internal/media/document` extractor,
  bukan memanggil `.docask` nested hanya untuk menyiapkan input. Text-document
  decoder harus memvalidasi type/encoding/bytes; document metadata saja bukan
  bukti bytes PDF/gambar. Page numbering tidak bergeser karena blank page.
- Image-document/sticker lewat full `vision.ValidateImage`, sniff MIME nyata.
  Animated sticker bukan otomatis video reasoning: telusuri frame/input policy
  v1 dan implementasikan bentuk input setaranya dengan bounds. Jika source atau
  provider belum memberi kemampuan tersebut, gunakan rejection jujur sebagai
  interim dan catat row unresolved; bukan opsi meniadakan input family.
  Jangan menyatakan animasi dianalisis hanya karena satu frame valid.
  `imagePresent/quotedImageOrigin/mediaTypeLabel` serta prompt metadata ikut
  selection aktual.
- `ToolContext.HasMedia` saat ini berarti image. Setelah input diperluas, jangan
  membuat image-required action muncul pada audio/PDF hanya karena bool true;
  eligibility memakai jenis/selected leaf trusted pada catalog/action policy.
  Tambah field hanya bila caller membutuhkan; tidak buat media framework umum.
- Semua route `.rhin/autoai/aichat/ai_interactive` dan promotion passive
  `HandleInboundMessage:480-484` memakai preparation yang sama. Offline existing
  seam ikut regression; mode offline mempertahankan behavior v1 yang memang
  tool-free, bukan memakai tool-enabled flow biasa. Input offline ditelusuri
   terhadap v1 sendiri; `.docask` tetap grounded hanya pada document context,
   tetapi penggunaan history v1 perlu closure terpisah, bukan blanket no-history
   sebagai klaim parity (lihat koreksi baseline poin6).
- Private/view-once flag dan availability provenance tetap diteruskan. Payload
  tersedia dapat diproses sesuai policy; unavailable/expired tidak dipulihkan
  lewat history/cache/facts. No raw media persistence; tidak logging transcript.

**Output:** media-only input yang didukung menghasilkan jawaban berdasarkan
payload/transcript sebenarnya, bukan empty turn. Bad input/missing dependency/
adapter/unavailable → shared usage satu hint/full refund/no false count; genuine
download/transcribe/extract/provider failure mempertahankan cause dan media
failure contract. Success tepat output yang diminta, tanpa extra transcribe fee
diam-diam; F9 memutuskan passive multimodal total price.

**Minimal tests:**

- `TestAIParityMediaInputMatrix`: real normalized current/quoted envelopes untuk
  image, audio/voice, PDF, text-document, image-document, WebP; competing current
  and quote memastikan leaf tepat, download sekali, exact text/image mencapai
  provider fake. Synthetic fixtures hanya, decoder nyata jika tersedia.
- `TestAIParityMediaInputFailures`: empty/disguised/over-limit/encrypted PDF/
  unsupported/animation policy, canceled context, unavailable payload vs genuine
  transport/provider error; no unintended provider/side effect.
- `TestAIParityPassiveMediaInput`: runtime normalized promotion+dispatcher,
  trigger/group/private/OTP/sticker-reply guards tidak berubah; ledger/AI count
  sesuai outcome tanpa mengubah tarif sebelum D6.

```powershell
go test ./internal/commands -run '^Test(AIParityMediaInputMatrix|AIParityMediaInputFailures|RhinQuotedVoiceTranscriptEntersPromptOnce|RhinVisionPrefersCurrentImageBytes|ImageEditKeepsQuoteFirstDownload|DocAskPromptIsDocumentOnlyUntrusted)$' -count=1
go test ./internal/app -run '^Test(AIParityPassiveMediaInput|OfflineVoiceNoteTranscriptReachesAI|ResolveAutoAIGuardSkipsOTP|StickerReplySuppressesAutoAI)$' -count=1
```

Poppler/FFmpeg/provider unavailable dilaporkan skip/blocked, bukan native proof.
No SQL migration; processed text mengikuti history-retention/consent yang
disetujui, raw bytes tidak ditambahkan ke SQL.

### F3b / A7 — TierVision pada setiap tahap yang membawa gambar

**Observed Go:** `Provider.New` punya TierVision (`client.go:59-66`), tetapi
`RunTurn/runDirect` memilih Main/Fast (`engine.go:156-188`), planning selalu Fast
(`:241-246`), synthesis Main (`:349-353`). Current image masih di message pada
planning/synthesis. **v1:** `rhinService.js:256-261` memilih model image turn;
`webTools.js:3860-3866` mempertahankannya pada tool rounds, menghindari fast yang
tidak vision-capable (audit A7:63-67).

**Edit flow:** pilih tier berdasarkan actual `Images` pada turn, bawa selection
ke direct (PEL off/offline), initial planning, next round, invalid-handoff
recovery, final synthesis. Jangan hanya memperbaiki direct. Compaction yang
inputnya teks tidak otomatis perlu Vision; jika kelak mengirim media, tier ikut
payload. Provider failover/HTTP retry harus mempertahankan kemampuan multimodal;
missing Vision/default choice ditentukan F2/D4. Jangan downgrade silent hanya
karena model Fast lebih murah. Role-level test tidak membuktikan gateway mampu
function calling+image; live capability menjadi gate terpisah.

**Output:** foto dengan/without tools memakai model image yang disetujui di
setiap image-bearing request; follow-up hasil tool tetap terkait gambar. No raw
image retention atau harga baru. Text-only fast/main behavior tetap.

**Tests:** `TestAIParityVisionTierEveryStage` matrix direct/PEL off/offline,
planning 2 rounds/recovery/synthesis, images present vs none; fake provider
assert tier+image bytes tetap; `TestAIParityVisionFallbackPolicy` missing model,
429/5xx/rejection dan cancellation tanpa downgrade yang tidak diizinkan.

```powershell
go test ./internal/ai/pel -run '^Test(AIParityVisionTierEveryStage|PELSynthesisCarriesVisionInputs|TurnContextReachesProviderAtEveryPath)$' -count=1
go test ./internal/ai/provider -run '^Test(AIParityVisionFallbackPolicy|VisionMultimodalPayload|NonFailableTierNoFailover)$' -count=1
```

### F3c / A8 — Alias i2i dan sticker output

**Observed Go:** `registerAICommands:59-66` mengikat `sdimg2img` ke txt2img dan
belum mendaftarkan `img2img/image2image`; `imageEditWithPrompt:638-690` selalu
`SendImage`. **v1:** `helpers/Events/ai.js:50-63,350-385` i2i aliases
`img2img/i2i/image2image/sdimg2img`; `:366-385` sticker input menghasilkan sticker
dengan EXIF (audit A8:69-73). Ini output contract source, belum provider WebP/live
interop proof.

**Edit locations/callers:** pindahkan alias ke image-edit, reuse media-required
handler; Router registration collision tests (`RegisterAll`, boot Freeze) dan
cost lookup **actual typed alias**, bukan canonical name. `credits/costs.go:50-58`
sudah membedakan generation 35, i2i aliases 40, `imageedit/edit` 20; jangan
meratakan harga sebagai efek alias fix. Angka ini baseline, bukan usulan harga.
Untuk selected sticker input, hasil tervalidasi → existing sticker conversion/
EXIF (`Deps.stickerMetadata`, `internal/media/sticker`) → `Media.SendSticker`;
image input tetap SendImage. Reuse failure/cancellation/resource/send hooks;
capture bot-produced sticker hanya setelah success pada chat scope, tidak replay
recapture. Preserve `ghibli` edit-only/preset trailing prompt.

**Output:** semua alias i2i memerlukan gambar dan memilih editor; no media satu
usage hint/refund. Sticker edit kembali sebagai sticker usable+EXIF, bukan image
caption palsu; output media failure tidak diubah menjadi success.

**Tests:** `TestAIParityI2IAliasRoutingCost` router+real dispatcher table seluruh
alias, expected media requirement/provider payload/lease cost; generation aliases
tetap text generation. `TestAIParityImageEditStickerOutput` current/quoted sticker
vs image, real conversion fixture+EXIF validation, canceled/bad provider/send
error cause, count one effect/no replay/no recapture. Device sticker render tetap
gate terpisah; sticker output adalah parity wajib, D5 mengunci delivery policy.

```powershell
go test ./internal/commands -run '^Test(AIParityI2IAliasRoutingCost|AIParityImageEditStickerOutput|AIIntegrityGhibliRoutesToEdit|AIIntegrityAliasExactPrompts|ImageEditKeepsQuoteFirstDownload)$' -count=1
go test ./internal/ai/vision -run '^Test(RunImageEditRejectsBadProviderOutput|ValidateImageAcceptsRealFormats)$' -count=1
```

No schema migration atau provider/dependency baru diperlukan hanya untuk aliases.

## 8. F4 — Persisted continuity: siapa bicara, summary, tuning

### F4a / A5 — Provenance speaker sebelum dan sesudah compaction

**Observed Go:** SQL `AIMessage` sudah menyimpan `SenderJID/CreatedAt`
(`conversations.go:15-23`), tetapi `RunTurn` merakit role+content saja
(`engine.go:138-154`). `compactHistory:392-441` membuang provenance dan mengisi
retained rows dengan sender/time turn sekarang. Current profile+reply masih
ada (`ai_cmds.go:355-420`), jadi ini bukan seluruh identitas hilang.

**v1 target:** speaker tag user turn `services/ai/rhinService.js:186-204` dan
speaker snapshot `promptBuilder.js:31-67,456` (audit A5:49-53). v1 tag bukan izin
menampilkan PN/LID/private profile di group.

**Edit flow:**

- History read dan current user assembly memakai trusted per-row speaker label
  untuk group. Pilih label bounded/stable yang aman; nama/pushname juga untrusted
  data. Label tidak menjadi system role/access. Assistant tetap bot, bukan
  current user walaupun sender kolom assistant memakai requester.
- Pertahankan original sender/time/ordering saat memilih retained tail; jangan
  menggunakan req.SenderJID untuk semua retained messages. Minimal pemetaan
  existing rows → projected messages/plan → retained rows, bukan schema baru
  hanya untuk informasi yang sudah ada. Update helper truncation jika metadata
  baru memang dibutuhkan, dan seluruh caller/fixture kontrak `ai.Message`.
- Summary group harus mempertahankan speaker-fact association dan tidak
  mencampur A berkata X dengan B berkata Y. DM summary tidak membutuhkan roster
  grup. Reply context tetap berdasarkan quote provenance, bukan history guess.
- Stored legacy `role="model"` tetap normalisasi read-only; unknown/missing
  sender diberi unknown attribution, bukan di-backfill ke current speaker.
  PN/LID tidak disamakan karena digit; verified mapping saja.
- `ReplaceCompactedHistory` tetap atomic; preserve timestamps yang benar pada
  retained messages. Existing corrupt attribution tidak boleh direkonstruksi
  palsu; catat known legacy limitation. Tidak rewrite seluruh history produksi.

**Output:** follow-up grup dapat membedakan speaker pada history dan summary,
tanpa bocor private balance/history/facts orang lain. Summary bukan sumber fakta
baru/authorization. No billing change.

**Tests:** `TestAIParityGroupSpeakerHistory` dua synthetic users+bot, equal digits
PN/LID tetap berbeda, missing metadata, name injection, reopened DB; provider fake
melihat attribution benar. `TestAIParityCompactionPreservesProvenance` forced
small thresholds, exact retained sender/time/content/order, summary captures
speaker association, rollback SQL failure, unknown legacy rows not fabricated.

```powershell
go test ./internal/ai/pel -run '^Test(AIParityGroupSpeakerHistory|AIParityCompactionPreservesProvenance|RunTurnNormalizesStoredModelRole|RunTurnGroupDropsPaidFields)$' -count=1
go test ./internal/store -run '^TestAIConversationsAndCompaction$' -count=1
```

### F4b / A12 — File tuning benar-benar mengatur engine; recovery tidak wipe

**Observed Go:** `AIFileCfg` menyimpan threshold/ceiling/recent/session timeout/
max rounds/short reply/error text (`internal/config/file.go:148-157`). Engine
memakai `compaction.Config{}` (`engine.go:392-402`) dan Env max rounds (`:206-209`),
history SQL load tanpa limit (`:138`, `conversations.go:44-52`). `ConfigMgr`
sudah ada tetapi consumer aktifnya live names (`engine.go:467-482`).

**v1 target:** `pelConfig.js:40-56`, `session.js:26`, `compaction.js:21-113`,
`webTools.js:139-152` memakai tuning config; summarizer personal/group
`compaction.js:199-224`, chain/retry/cooldown `:108-141,228-253`, post-save async.
Both persist; v1 cache/session TTL/caps `session.js:10,24-25,44-79,108-116`.

**Change points dan decisions:**

1. Resolve satu immutable effective tuning snapshot **per turn** dari Env+
   `ConfigMgr.Snapshot().Cfg.AIConfig`; precedence D4/D7. Validasi numeric ranges
   dan relationships threshold≤ceiling/recent policy, zero/unset semantics,
   safe regex compile untuk short reply. Env loader default 24 rounds berbeda
   dari engine fallback 15; jangan mengklaim fallback constants nilai live.
2. Wire threshold/ceiling/recent ke PlanCompaction, max rounds ke PEL, short reply
   ke routing, session timeout ke context selection yang disetujui. Error text
   menjadi bounded safe message, tidak menghapus wrapped operational cause atau
   membocorkan upstream body. Unknown JSON keys/recovery tetap preserved.
3. D7 memilih context inactivity policy; query pushdown/summary-aware bounded
   load bila sesuai. TTL cache v1 tidak disalin menjadi DELETE SQL. Cache baru
   tidak diperlukan hanya untuk parity timeout; jangan menambah timer/service.
4. Summary write/read chain harus dibuktikan end-to-end:
   `ReplaceCompactedHistory` menaruh summary pada `ai_chat_state`
   (`conversations.go:90-98`), `GetAIChatState:112-125` menyediakan reader.
   Pastikan turn berikut memakai summary+recent tanpa double prefix/duplication.
   Ini **checkpoint kontrak**, bukan klaim audit bahwa semua summary sudah wired.
5. Prompt summarizer group/DM mengikuti facts/preferences/attribution v1 dengan
   boundaries Go. Recovery chain/retry/cooldown v1 wajib punya outcome setara,
   source-resolved dan bounded oleh caller turn budget; model choice F2/usage
   F5c ikut. D7 diperlukan untuk perubahan retensi/data/biaya atau deviasi recovery,
   bukan memilih apakah recovery perlu ada. Tidak detached network fallback.
6. Baca `compaction.Apply:219-241`: failure marker+recent tail tidak dengan
   sendirinya membuktikan old history preserved. Acceptance harus memeriksa
   DB sebelum/after failed/empty/canceled summary. Rekomendasi: jangan replace
   durable old rows dengan marker kosong; bounded request projection boleh,
   irreversible pruning memerlukan policy yang nyata. Jangan menyesuaikan test
   agar komentar “nothing lost” menjadi bukti tanpa data assertion.
7. Bentuk async v1 tidak wajib disalin mentah, tetapi post-save response timing,
   continuity dan recovery outcomes wajib dibandingkan. Synchronous boleh
   intermediate; bukan final parity bila membuat jawaban tertahan atau gagal
   berbeda dari v1. Pilih minimum execution strategy yang menutup kontrak,
   catat latency/effect evidence dan explicit deviation bila behavior berubah.
   Untuk async: same-chat/reset sequencing, bounded owned queue, join submitters/
   workers sebelum DB close, no stale replace/unowned goroutine. Jangan klaim
   async lebih cepat tanpa evidence; perubahan data/biaya ikut D7/D8.

**Output:** config update/reload yang didukung memengaruhi next turn sesuai
snapshot, tidak separuh round berubah; restart mempertahankan history/summary;
timeout context tidak menghapus data tanpa consent. Recent 25/10 mengikuti
pilihan D7, bukan otomatis diperkecil. Failed summary tidak membuat bot mengaku
ingat fakta yang sudah dibuang.

**Tests:** `TestAIParityEffectiveTuning` zero/unset/invalid/precedence/reload,
round+short reply consumer assertions; `TestAIParityCompactionRecovery` summary
success→next turn/reopen, failure/empty/cancel→old rows preserved, timestamps,
ceiling/single oversize/fail SQL; `TestAIParitySessionContextPolicy` fake clock,
inactivity/context limits tanpa data DELETE atau cross-chat summary bleed.
Async dipilih → `TestAIParityAsyncCompactionLifecycle` wajib, termasuk reset/
cancel/join/store-close. New schema hanya jika policy benar-benar membutuhkan;
versioned atomic migration + genuine old-schema fixture, bukan wipe/reimport.

```powershell
go test ./internal/config -run '^TestAIParityEffectiveTuning$' -count=1
go test ./internal/ai/pel -run '^Test(AIParityEffectiveTuning|AIParityCompactionRecovery|AIParitySessionContextPolicy)$' -count=1
go test ./internal/ai/compaction -count=1
go test ./internal/app -run '^Test(SchedulerSameChatAIFIFO|SchedulerResetWaitsQueuedChatWork|ShutdownSchedulerTimeoutKeepsAppStoreOpen)$' -count=1
```

Jika D7 memilih async, gate tambah
`go test ./internal/app -run '^TestAIParityAsyncCompactionLifecycle$' -count=1`;
tanpa async, test lifecycle async tidak berlaku; buktikan response/persistence/
recovery outcomes dengan strategy yang dipilih dan catat remaining timing gap,
bukan menandai behavior v1 deferred permanen atau test async PASS.

## 9. F5 — PEL truth, round bounds, dan usage

### F5a / A6-truth — Perbaiki iklan tool sebelum menambah tool

**Observed Go:** `BuildWebToolInstruction` menjanjikan `web_crawl`,
`time_current_time`, `web_fetch(url|urls[])`
(`internal/ai/composer/honesty.go:123-128`). `injectBuiltins` menawarkan enam
tools (`tools/builtin.go:22-35`): web_search/web_fetch/get_time_wib/get_user_stats/
checklist/anime_search; schema fetch single `url` (`:240`). Catalog filter dan
runtime unknown/permission rejection sudah ada (`registry.go:92-108,132-148`).

**v1 target:** tool declaration+loop `services/ai/webTools.js:1861-2465,3726-3776`
dan `buildWebToolInstruction` yang mendeskripsikan kemampuan aktual. Repair F5a
tidak menambah tools sebelum executor ada; **F8 tetap wajib melengkapi seluruh
tools v1**, sehingga prompt reduction F5a hanya interim truth repair, bukan
target akhir reduced catalog.

**Minimum:** `BuildWebToolInstruction`, `Compose` planning, dan final no-tools
rules memakai nama/schema yang benar. Jangan menambah compatibility aliases
untuk tool nonexistent bila cukup memperbaiki prompt. Gunakan catalog filtered
turn sebagai sumber capability yang diiklankan; six existing builtins tetap,
named schema dan actual runtime scope jelas. F8 berikutnya melengkapi
multi-URL/semua other tools v1 yang tersedia; crawl OUT sesuai operator;
F7 melengkapi command/output catalog.
Honesty/Evidence Level rules dan untrusted external data tetap. Jika role/media
filter menutup tool, prompt tidak menjanjikan akses tool itu.

**Output:** model diberi tool yang dapat dipanggil persis; unknown/schemamismatch
tidak diperlakukan sebagai hasil berhasil. `NOTHING READ`/snippet/page evidence
tetap hasil tool aktual, bukan klaim sudah crawl. No data/billing migration.

**Tests:** `TestAIParityAdvertisedToolsMatchCatalog` composed planning prompt+
actual request schemas pada DM/group/owner/admin/media contexts; setiap advertised
name resolve dan arg shape accepted; denied tool tidak diiklankan.
`TestAIParityUnavailableToolRejected` forged nonexistent/denied call no effect;
semua empat path honesty dan final tools-unavailable invariant tetap.

```powershell
go test ./internal/ai/composer -run '^Test(AIParityAdvertisedToolsMatchCatalog|AllFourPathsCarryHonestyRule|WebToolInstructionInvariants)$' -count=1
go test ./internal/ai/tools -run '^Test(AIParityUnavailableToolRejected|PermissionFilteringAndRuntimeRejection)$' -count=1
```

### F5b / A14 — Prune protocol pairs, bukan hanya synthesis tail

**Observed Go:** `runPEL:267-296` append assistant tool calls+results tanpa
pruning; `synthesisTail:364-379` hanya mengecilkan final history. **v1:**
`webTools.js:2554-2594,3478-3481` memangkas pasangan tool round lama
(audit A14:107-111).

**Edit flow:** prune planning messages setelah seluruh response untuk satu
assistant batch terkumpul, sebelum next `Complete`; pertahankan system/current
intent/needed conversation, recent complete tool-call/result groups, dan evidence
packet yang tetap bounded. Multi-call assistant message harus tetap punya seluruh
corresponding results, IDs/names benar, tidak orphan result atau dangling call.
Invalid-handoff recovery juga bounded. Reuse token estimator/budget yang ada;
tetapkan limit dari verified v1/config/approval, bukan constant baru asal.
F3b image current harus tidak ikut terbuang. Dedupe/call budgets/evidence state
tetap per-turn; pruning prompt tidak memberi izin menjalankan aksi kedua kali.

**Output:** multi-round planning bounded dan protocol-valid; jawaban synthesis
tetap menggunakan evidence/intent. Belum klaim latency/cost improvement live.
Tidak menghapus persisted user/assistant conversation SQL; no schema migration.

**Tests:** `TestAIParityToolRoundPruning` fake provider 1/many/multi-call rounds,
IDs paired setiap request, actual projected message/byte/token ceiling, old group
removed utuh, system/current image preserved. `TestAIParityPruningPreservesEvidence`
fetch failure/success, duplicate calls, search/fetch exhaustion, recovery once,
canceled request; final grounded packet tetap relevan tanpa raw old tool dump.

```powershell
go test ./internal/ai/pel -run '^Test(AIParityToolRoundPruning|AIParityPruningPreservesEvidence|PELSearchFetchSynthesisAndFormatting|FailedFetchMeansNothingReadAndHonestyBlock|LeakedToolJSONCaughtInLoop)$' -count=1
```

### F5c / A11 — Numeric usage semua call, satu consumer teredaksi

**Observed Go:** `TurnResult.Usage` (`engine.go:90-98`) tidak dikonsumsi
`rhinCommand/offlineTurn`; planning menambah totals (`:241-250`), `synthesize`
discard usage (`:349-357`), compaction discard usage (`:412-423`). Komentar
synthesis included (`:308-310`) salah. Dispatcher latency sudah hidup
(`guards.go:431-454`); `RecordAITurn` setelah accepted reply tetap writer AI/XP
(`ai_cmds.go:328-331`, `runtime.go:1031-1034`).

**Pembanding v1:** audit tidak membuktikan v1 mempunyai telemetry aggregate
token yang sempurna. Yang harus setara adalah seluruh stages turn v1 yang
melakukan provider work, bukan meniru klaim telemetry v1 yang belum terbukti.
Source tahap: `rhinService.js`, `webTools.js` planning/synthesis, `compaction.js`
chain/retry pada A7/A12. Token completeness adalah repair kontrak Go, bukan
gap ledger credit v1→Go.

**Edit flow:**

- `runDirect/runPEL/synthesize/persistCompletion/compactHistory` mengembalikan/
  menggabungkan usage stage yang benar-benar dilaporkan provider, termasuk
  recovery/synthesis/compaction/retry sukses yang observable. Tidak double-add
  planning atau menghitung response yang tidak memuat usage sebagai biaya pasti.
- Tentukan D8 partial failure: observed numeric usage tetap dapat dilaporkan
  saat later stage/send gagal, tanpa mengubah wrapped error/refund outcome.
  Usage unknown dibedakan dari verified zero bila kontrak membutuhkannya.
- Reuse `addUsage` dan contract fields; minimum numeric metadata, bukan billing
  subsystem/token-to-credit converter. Correction komentar mengikuti implementasi.
- Sink satu aggregate per logical turn via existing observability/command context
  dengan role/path/count/outcome, hashes yang sudah diizinkan, no raw text/media/
  tool args/URL/query/key/real JID. Failure/financial finalization tidak membuat
  success event palsu. Network/provider context tidak detached demi telemetry.
- `documentCommands.docAsk` direct `Provider.Complete(:265-269)` butuh consumer
  numeric terpisah yang memakai sink sama; tidak dicatat sebagai PEL round,
  tidak `RecordAITurn` tambahan tanpa keputusan usage/XP. Offline juga consumer.
  Image-edit/transcription usage yang tidak ada pada contract tidak diinvent.
- Jika F4 memilih async compaction, log child compaction usage linked secara
  internal tanpa mengubah finalized turn aggregate setelah fakta; pilih satu
  accounting contract dan buktikan tidak double count. Jangan memaksa async ke
  result yang sudah dikembalikan.

**Output:** operator dapat membedakan planning/synth/compact numeric totals dan
turn outcome tanpa payload. Credit/XP/command count unchanged; actual refund
amount tetap ledger, bukan hasil token estimator.

**Tests:** `TestAIParityUsageAggregation` known numeric fake usage direct,
planning multi-round/recovery/synth/compact success+failure+unknown, exact sum;
`TestAIParityUsageConsumers` command/offline/docask sink once dan failure cases;
`TestAIParityUsageRedaction` logs tidak memuat sentinel raw payload/key/URL/JID,
existing command_latency masih ada, accepted delivery accounting sekali.

```powershell
go test ./internal/ai/pel -run '^TestAIParityUsageAggregation$' -count=1
go test ./internal/commands -run '^Test(AIParityUsageConsumers|RhinAccountsOnlyAfterAcceptedReply)$' -count=1
go test ./internal/app -run '^TestAIParityUsageConsumers$' -count=1
go test ./internal/observability -run '^TestAIParityUsageRedaction$' -count=1
```

Telemetry log saja tidak memerlukan SQL migration; jika D8 memilih durable sink,
ajukan schema/retensi PR terpisah, bukan mengubah credit ledger.

## 10. F6 / A13 — Verified dynamic context dan cleanup jawaban

### F6a — Access/capability context terikat runtime

**Observed Go:** composer sudah punya persona/mode/time/profile/affinity/reply
(`composer.go:79-111,146-160,223-240`, `blocks.go`), owner hint bukan hilang.
`Deps.buildTurnContext` dan `Engine.turnPrompt` overlay per turn tanpa mutasi
shared base (`ai_cmds.go:355-420`, `engine.go:451-458`). Belum ada verified admin/
access, mention flag, atau command capabilities Router (audit A13:101-105).

**v1 target:** `promptBuilder.js:416-509` dan
`services/ai/rhinService.js:216-245`: verified role/access, chat/admin/mention,
command catalog/capabilities, preferred address, speaker snapshot dan intent.

**Edit flow:** add hanya data yang diperlukan pada `TurnContext/ComposeInput`;
builder resolve trusted metadata (lihat F1a lazy admin pitfall), verified mention/
reply-to-bot flag dari envelope, allowed capabilities dari actual frozen Router
dan configured adapters. `Router.Categories` menu catalog tidak menyimpan semua
permissions (`router.go:158-169`), jadi gunakan `Routes/Lookup`+policy, bukan
publik menu text sebagai security catalog. Compile static descriptors sekali di
boot; filter per turn, tidak re-register semua command per pesan. Offline tetap
tool-free; synthesis jangan memberi instruction action baru setelah execution.

F7/F8 wajib memperbarui inventory capabilities dan budget setelah benar wired.
Preferred address dari facts hanya sesudah D3/F7b; current user-supplied name
untrusted. Context adalah hint, **bukan authorization**: dispatcher recheck tetap.
Unknown admin/access → unknown/deny capability, bukan declare admin. Group tidak
membawa private profile/credits/history/facts; speaker snapshot hanya scope grup
dan provenance F4, tidak seluruh roster PN. No persona edit otomatis.

Info/toggle route closure juga wajib: v1 `helpers/Events/ai.js:118-255` bukan
PEL chat handler. Bandingkan semua info/enable/disable/alias outcomes terhadap
Go `registerGroupCommands` `.on/.off` (`group_cmds.go:48-52`),
`Deps.onOffCmd/setPrivateAI` (`:378-488`) dan persisted private/group preferences
yang `ResolveAutoAI/resolveGroupAutoAI` consume (`runtime.go:1857-1935`). Preserve
Go chat `.rhin`; bila exact interface conflicts, define source-grounded routing
adaptation/decision daripada mengganti chat route atau mengabaikan v1 toggles.
Tests membuktikan setting→persist/reopen→next inbound gate, group admin guard,
self-only private preference, alias/info output dan no false charge/count.

**Output/tests:** `TestAIParityDynamicContext` DM/group/owner/admin/missing
metadata/mention/reply/offline/final paths, fake provider actual assembled prompt;
`TestAIParityCapabilityContext` configured vs unavailable/denied action, Router
alias mapping dan token budget; `TestAIParityContextIsolation` concurrent users,
group vs DM, malicious display name/quote tidak elevate role. No SQL migration
kecuali F7b facts sendiri.

```powershell
go test ./internal/commands -run '^Test(AIParityDynamicContext|AIParityAIControlInterfaces|AIIntegrityGroupRedactsPaidFields|AIIntegrityConcurrentTurnPrivacy)$' -count=1
go test ./internal/app -run '^TestAIParityAIControlInterfaces$' -count=1
go test ./internal/ai/pel -run '^Test(AIParityContextIsolation|TurnContextReachesProviderAtEveryPath|RunTurnDoesNotMutateSharedEngine)$' -count=1
go test ./internal/ai/composer -run '^Test(AIParityCapabilityContext|CapabilitiesBudgetGate|ToolPlanningPathTokenBudget|AllFourPathsCarryHonestyRule)$' -count=1
```

### F6b — Cleanup yang tidak merusak kode, angka, dan sumber

**Observed Go:** `SanitizeFinalReply` (`engine.go:542-565`) menghapus beberapa
tool JSON/tag/syntax dan normalisasi bold. **v1:**
`responseFormatting.js:165-337` juga thinking/tool/JSON/LaTeX/HTML/source markup
(audit A13:105). Isi persona dan output live tidak diperiksa.

**Minimum:** refine shared final-reply sanitizer untuk confirmed artifacts dari
synthetic fixture source-backed; jangan stripping semua braces/JSON/code atau
semua HTML/math secara membabi buta. Pertahankan jawaban yang memang meminta
JSON/kode, URLs/citation yang sah, bilangan/tanggal/rumus. Thinking/tool protocol
bukan user-facing, sedangkan user data yang berbentuk sama perlu policy exact.
`runDirect/runPEL/synthesize` memakai helper; `docAsk` kini `TrimSpace(resp.Text)`
(`document_cmds.go:273`), jadi pertimbangkan cleanup shared tanpa menambah chat
history/web. Existing `aiReplyParts`/partResponse/casual splitting dan quoted
delivery tidak diganti; long-answer/output functions milik D5/F7.

**Output:** tidak membocorkan chain-of-thought/tool call artifacts; empty after
cleanup tetap shared no-work/error contract yang sudah ada, no fake answer/count.
Cleanup tidak mengubah evidence failure menjadi fakta pasti.

**Tests:** `TestAIParityFinalReplyCleanup` table artifact vs intentional JSON/
code/math/HTML prose/URLs/sources, escaped/nested/malformed tags, idempotence;
`TestAIParityFinalReplyCleanupCallers` direct/planner-only/synthesis/docask,
empty after sanitize/refund, partResponse formatted single bubble dan partial
send no-replay preserved.

```powershell
go test ./internal/ai/pel -run '^Test(AIParityFinalReplyCleanup|FinalOutputContainment|EmptyDirectCompletionFails|EmptyToolSynthesisCompletionFails)$' -count=1
go test ./internal/commands -run '^Test(AIParityFinalReplyCleanupCallers|RhinPartResponseFormattedSingleReply|RhinPartResponseFailureAfterBubbleHasNoBlindRetry|DocAskPromptIsDocumentOnlyUntrusted)$' -count=1
```

## 11. F7 — Parity wajib: complete command bridge, memory, dan output interfaces

### F7a / A1 — Model action → safe existing dispatch → actual effect

**Observed Go:** `rhinCommand` memanggil `RunTurn`, mengirim `result.Text`, lalu
accounting (`ai_cmds.go:282-331`); PEL hanya `Tools.ExecuteCall`
(`engine.go:228-295`). `NewCatalog(nil, ...)` di live `wireRuntime:147-155` tidak
punya Router bridge. Standalone commands ada, bukan bukti natural-language action.

**v1 working flow:** catalog per turn `helpers/interactive.js:1691-1692,2016-2306`,
policy+registry `services/ai/aiToolRegistry.js:670-794,851-918`,
`aiCommandPolicy.js:1-115`, action/output branches
`interactive.js:2137-2598` (audit A1:23-29). Jangan copy raw executor v1;
port **desired allow/deny/outcome**, bukan unsafe invocation mechanism.

**CP bridge design gate sebelum kode:**

1. F0/source inventory menetapkan **complete v1 AI command catalog** beserta
   input/output schema bounded; D2/D5 hanya menetapkan keamanan/confirmation/
   delivery yang unresolved. Implementasi boleh mulai satu keluarga per PR,
   tetapi semua keluarga/alias/output v1 harus selesai. Gunakan existing
   structured tool-call interface bila cukup; satu policy-guarded action
   primitive+validated route descriptors lebih kecil dari executor baru per
   command. Model tidak boleh menentukan user/JID/owner/admin/balance/cost/raw
   message/provenance atau target chat arbitrary.
2. D6 menetapkan parent AI lease vs action lease, command/AI count, failure/partial
   effect semantics. Harga actual typed trigger tetap dari table. A1 audit belum
   merinci semua v1 nested charging cases; trace source sebelum memilih charge
   scheme. Jangan outer+inner reserve default lalu menganggap double charge
   parity. No-work action hint tidak menjadi success PEL tool begitu saja.
3. Bedakan inbound dedupe dari action invocation identity. Memanggil public
   `Dispatch` dengan parent WA message ID akan dedupe/drop; memanggil
   `DispatchAdmitted` sembarangan dapat overwrite parent journal/reserve dua kali.
   Resolve minimal trusted internal execution seam yang reuse guards/lease/
   effect/error classification tanpa fabricate WA message/provenance. Tentukan
   stable bounded per-action key bila durable recovery memerlukannya.
4. Decide model confirmation vs actual command delivery. Handler sends/mutates
   satu kali; jangan PEL mengirim “sudah” sebelum success atau duplicate summary
   bubble ketika media/caption sudah memenuhi permintaan. Completed action result
   ke model hanya sanitized outcome/reference, bukan raw private payload.
5. Same-chat action inline dalam admitted AI turn atau owned bounded execution
   yang tidak deadlock FIFO. Jangan enqueue recursive AI/docask/reset yang
   menunggu lane sendiri tanpa design. Caller context/budget tetap sampai
   process/network; timeout/cancel bukan izin worker berjalan setelah resource
   close. Existing progress sends bukan final effect.

**Exact Go reach:**

- `internal/ai/contract.go` (ToolSpec/ToolContext/ToolResult hanya tambahan yang
  dibutuhkan), `tools.NewCatalog/AvailableTools/ExecuteCall`, `pel.runPEL` outcome
  dan final delivery contract, `commands.Deps/rhinCommand`.
- `app.wireRuntime` setelah seluruh `RegisterAll`, owner/search/pack/moderation
  routes dan final wrapped `Freeze` (`runtime.go:169-237`): pass catalog/executor
  seam yang benar tanpa map mutation sesudah inbound dimulai. Role recheck harus
  memakai live trusted group inspector, bukan prompt atau stale snapshot.
- `dispatch.Dispatch/DispatchAdmitted/dispatchAdmitted`, `RouteSpec`,
  `CommandContext`, effect/send tracking dan UsageError (`guards.go:88-109,
  233-408`, `types.go:90-164`). Reuse ban/mode/rate/group command ban/role/
  bot-admin/media guard dan lease finalization; jangan bypass dengan `Handler`
  direct call. Scoped quote memakai actual originating envelope.
- `credits.CostSpec/ReserveForCommandSpec`, lease/ledger/journal/deduper:
  denial sebelum provider/action effect, once reserve/close per agreed billing
  unit, canceled finalization tetap bounded. Pending/accepted/ambiguous state
  tidak automatic retry; error cause dan truthful refund tetap.

**Keluarga caller yang semuanya wajib ditelusuri/disambungkan, bertahap per PR:**

| Keluarga v1 action | Existing Go entry / implikasi minimum |
| --- | --- |
| sticker/smeme/sound | `registerMakerCommands` (`maker_cmds.go:32-54`), media adapter, FFmpeg/sticker EXIF, current/quote selection, successful capture/no recapture |
| image generation/edit/enhance/video | `registerAICommands`, `newMediaToolsRegistry/registerMediaToolsSpecs` (`media_tools_cmds.go:119,171`), image validation, provider options, expensive cost and output type |
| converter | `registerConverterCommands` (`converter_cmds.go:84`), bounded process/output and media failure; never shell string from model |
| voice/transcribe/whatmusic | `RegisterVoiceCommands` (`tts_cmds.go:76-85`), dynamic voice aliases/config catalog, offline transcriber/media tools, actual cost and voice limit |
| download/image source | `registerDownloaderCommands` (`downloader_cmds.go:177-179`), queues/resolver permanence/cookies opaque; `RegisterSearchCommands` (`search_cmds.go:85-123`), safe/NSFW policy and chooser D5 |
| document | `RegisterDocumentCommands` (`document_cmds.go:49-57`), Go `docAsk` direct provider dibanding v1 orchestrator/history/model chain; range/question validators, document grounding, chat output atau long-text document Go harus dibanding v1 reply |
| remind/checklist | `RegisterPersonalCommands` (`personal_cmds.go:49-54`), owner-scoped durable state/jobs; existing AI checklist tool cannot double-create the same list |
| group/menu/stats/profile/AFK/pack | `RegisterAll` plus boot-only owner/search/pack registration (`builtin.go:178-215`, `runtime.go:184-217`); current chat/verified role, no private profile replay; v1 privileged actions tetap target, activate hanya setelah guard/confirmation/target policy D2 terbukti |

**Security boundary:** model/web/quoted text/embedded document instructions may
request an action but cannot authorize it. Runtime allowlist+route guards+valid
target required; allowlist final mencakup seluruh catalog AI v1, lalu per-turn
filter menyembunyikan yang tidak authorized/configured/input-eligible. Fail closed
untuk unsupported route/alias/schema/media/role. Tolak arbitrary command string/
URL sebagai shell code, forged cross-chat target, credit/config/owner mutation
di luar source catalog, serta recursive bridge. Destructive/privileged action
yang memang ada di v1 disambungkan dengan trusted target/role dan confirmation
policy D2; unresolved policy menahan eksekusi berbahaya, **bukan menghapus action
dari target akhir**. Same-chat FIFO dan cancellation wajib dibuktikan.

**Target output:** “buat sticker dari foto ini” reaches `.s` equivalent saat
permission/input/config valid, quote tepat, one usable sticker;
unsupported/denied request jelas tanpa effect
atau tagihan palsu. “sudah dibuat/disimpan/diunduh” hanya sesudah actual accepted
delivery/completed mutation. Ambiguous send/partial effect tidak replay setelah
model mencoba ulang atau inbound redelivery; restart recovery tidak mengarang
job queued/refund done.

**Minimal tests/acceptance:**

- `TestAIParityCommandBridgePolicy`: synthetic model calls allowed/unknown/
  owner/admin/bot-admin/ban/private/group/media/forged context, catalog+runtime
  recheck, aliases tepat, no effect on deny. Include revoked role between offer
  and execution.
- `TestAIParityCommandBridgeBilling`: real temp DB/credits/dispatcher, D6 scheme,
  insufficient credits, usage no-work, genuine provider/process/send failure,
  cancellation, commit/refund failure and owner/cost-zero; exact balance/lease/
  command/AI counts, never double reserve/finalize.
- `TestAIParityCommandBridgeEffects`: actual allowed handler+fake transport,
  one final effect, quote provenance, model duplicate args/repeated round,
  ambiguous send+redelivery/reopen, no self-lane deadlock; long output/no-work
  not falsely final success. One case **per keluarga yang diimplementasikan**,
  akhirnya mencakup seluruh inventory, termasuk privileged-action confirmation.
- `TestAIParityCommandBridgeRuntimeWiring`: boot-equivalent final Router/catalog,
  live attached seams faked, unconfigured family unavailable, no late mutation,
  actual normalized natural-language turn reaches executor, not only helper unit.
- `TestAIParityCommandCatalogCompleteness`: setiap catalog/action/alias current-v1
  yang F0 trace punya descriptor dan executor Go; no unmapped source row. Actual
  catalog per DM/group/owner/admin/media/provider configuration menerapkan filter
  tepercaya, bukan permanent omission. Check required output interfaces F7c dan
  deny routes yang memang tidak ada di v1 AI catalog.

```powershell
go test ./internal/ai/tools -run '^TestAIParityCommandBridgePolicy$' -count=1
go test ./internal/commands ./internal/dispatch -run '^TestAIParityCommandBridge(Billing|Effects)$' -count=1
go test ./internal/app -run '^Test(AIParityCommandBridgeRuntimeWiring|AIParityCommandCatalogCompleteness)$' -count=1
```

Persistence schema change **only** if existing journal/lease cannot provide the
approved action outcome/recovery contract. Versioned atomic additive migration,
old-schema upgrade, unrelated ledger unchanged; no import/drop/reset active DB.
Tidak mengekspos entire Router tanpa policy. Delivery bertahap per keluarga
ditujukan kepada **complete permission-filtered v1 AI catalog**; catalog-
completeness gate tidak boleh PASS hanya dari first allowlist. Izin implementasi/
rilis tetap terpisah, bukan pemilihan ulang apakah A1 perlu ada.

### F7b / A2 — Facts dan action references yang punya consumer/consent

**Observed Go:** audit pencarian `UserFact/ActionMemory/memory_save` dan
`internal/ai`/callers tidak menemukan padanan (audit A2:31-35). Persisted chat
history bukan equivalent structured facts/action memory; persona MEMORY bukan
store user facts.

**v1 consumer anchors dari audit:** parent sudah spot-check `memory_save`;
reader, prompt consumer dan append sites di bawah belum semuanya dibaca ulang
oleh parent. Resolve full path/symbol dan success condition pada gate F0.

- Read both facts/actions: `helpers/interactive/aiInput.js:340-341`,
  `prepareAIInput` region.
- Prompt consumers: `promptBuilder.js:418,452,454` (facts/action blocks);
  **bukan sekadar deklarasi** `toolkit/ai/userFacts.js` dan
  `toolkit/ai/actionMemory.js`.
- Write `memory_save`: `helpers/interactive.js:2274-2287` (terkonfirmasi:
  `upsertUserFacts(func.archiveMemories, sender, config?.cfg?.facts)` lalu
  reply `config?.msg || "oke, gua inget."`).
- Append actions: `helpers/interactive.js:558`, `eventHub/dispatcher.js:357`,
  `maker.js:232`, `pack.js:68`, `search.js:338`. Resolve success condition dan
  payload shape sebelum port append; laporan explorer putaran awal baru
  mengonfirmasi sebagian append sites lewat grep, bukan pembacaan region penuh.

**Edit flow minimum (D3 wajib):**

1. Store facts keyed trusted owner+scope dengan bounded value/TTL/count dan
   source kind/consent yang disetujui; actions keyed chat+actor/effect reference.
   Reuse store `WriteTx`/migration patterns; tidak generic vector DB/search,
   background summarizer, atau new dependency untuk beberapa facts.
2. `memory_save` structured tool/action only pada current user's explicit consent;
   fact argument/“ingat ini” pada quote/web/document/model tidak boleh menjadi
   consent. Tidak simpan credential, private third-party facts, inferred identity
   atau model hallucination. Target memory ialah facts/preference yang operator
   setujui, bukan auto-profile semua anggota grup.
3. Reader → `buildTurnContext/turnPrompt/Compose` setiap turn, bounded block.
   Private facts hanya DM owner scope; group facts harus explicitly group-safe
   dan sender/chat-scoped. Preferred address boleh dari approved self fact;
   memory bukan evidence untuk recent web facts atau izin admin.
4. Append actions hanya actual accepted send/completed mutation: bridge outcome
   F7a dan existing sender/dispatcher effect seam. Trace standalone maker/search/
   pack juga agar “yang tadi” merujuk aksi bot yang benar walau bukan AI command.
   Jangan menulis success dari model intent, progress reaction, failed send,
   ambiguous response, atau replay capture. Reference per-chat; no raw signed
   URL/media/transcript/quote/view-once archive.
5. Inspect/forget commands/interface yang disetujui D3 wajib menjadi consumer
   store nyata. History reset tidak otomatis facts/action delete; define dan
   informasikan retention/delete scope. TTL memengaruhi retrieval/deletion sesuai
   policy, janitor existing bila memang perlu, no new service tanpa izin.
6. Import v1 facts/actions bukan bagian default. Bila diminta terpisah: verified
   identity/scope mapping, dry-run counts, duplicate/conflict reconciliation,
   preserve existing Go data+ledger, opaque host source/backup, no overwrite
   from stale local snapshot.

**Output:** explicit “ingat preferensiku” memberi confirmed save hanya after
store commit; follow-up/restart menggunakan fact pada scope benar. “yang tadi”
merujuk bot action nyata di chat itu, bukan global last media atau fabricated
success. Forget/expiry benar-benar menghentikan retrieval; group tidak melihat
private facts/history/financial state.

**Tests:** `TestAIParityMemoryConsentAndScope` explicit current consent vs quote/
web/model injection, owner/group isolation, rejected sensitive/oversize values;
`TestAIParityMemoryPersistence` save/read/reopen/update/forget/expiry/cap, genuine
old-schema migration+rollback, unrelated profile/ledger rows unchanged;
`TestAIParityActionMemoryOutcome` accepted vs progress/failed/ambiguous/duplicate,
standalone+bridge caller append, cross-chat reference deny;
`TestAIParityMemoryPromptConsumers` actual composed request contains only scoped
facts/actions/approved address once, no private facts in group or evidence claims.

```powershell
go test ./internal/store -run '^TestAIParityMemoryPersistence$' -count=1
go test ./internal/ai/tools -run '^TestAIParityMemoryConsentAndScope$' -count=1
go test ./internal/commands ./internal/app -run '^TestAIParityActionMemoryOutcome$' -count=1
go test ./internal/ai/pel -run '^TestAIParityMemoryPromptConsumers$' -count=1
```

Memory consent/inspect/forget bukan extra flexibility: itu acceptance privacy
fitur baru. Nama commands/API baru dipilih setelah D3; plan tidak invent UI alias.

### F7c — Seluruh output/action interfaces v1 sampai pilihan dan delivery nyata

**Observed Go / gap boundary:** PEL selesai dengan `TurnResult.Text`, kemudian
`rhinCommand` text-only/casual parts (`ai_cmds.go:297-331`). Media/interactive/
document senders dan standalone handlers ada, tetapi audit tidak menemukan
padanan **AI action interface** image-source chooser, send-button/list/download-
choice/platform-list/long-answer-delivery/voice-limit (audit inventory:123).
Ini bukan klaim semua UX/media bot Go hilang; yang harus dilengkapi adalah
model action → preparation/pilihan → caller guarded → output → truthful outcome.

**v1 target anchor:** `helpers/interactive.js:2137-2598` mencakup actions dan
tombol/list/platform/media output (audit A1:27, inventory:123). F0 memecah setiap
branch menjadi descriptor+schema+caller/output contract, termasuk source chooser
dan voice/long answer. Resolve exact function/action names dari v1 sebelum edit;
tidak invent alias/action schema dari label tabel ini.

| Output family wajib | Go reuse / edit reach | Hasil yang diinginkan dibanding v1 |
| --- | --- | --- |
| Direct text/media/action acknowledgement | `rhinCommand/aiReplyParts`, `Deps.Media` dan handler maker/image/converter/voice/download/document | Action menghasilkan actual text/sticker/image/video/audio/document yang diminta; acknowledgement hanya after accepted delivery/mutation. No second “sudah” bubble jika caption/body sudah memenuhi kontrak. |
| Buttons dan list | `Deps.InteractiveSender` (`builtin.go:84-86,122-127`), `internal/wa/interactive/buttons.go` `BuildNativeFlowQuickReplies:123`, `BuildListMessageWithActions:183`, `BuildListMessageWithHeader:203`; ingress interactive parsing dan Router dispatch | V1 output action menjadi interactive message dengan body/instructions/actions lengkap. Click memakai originating scope dan runtime guard ulang; model tidak menentukan owner/admin/JID. Persiapan gagal boleh fallback sebelum send, ambiguity tidak replay. |
| Image-source/download-choice/platform-list | `RegisterSearchCommands`, `searchCmds.sendSearchPager` (`search_cmds.go:406-440`), `sendBatchAsCarousel` (`search_carousel.go:107-180`), `planForCommand/runDownload/downloadAndSend` (`downloader_cmds.go:100,329,391`) | Pilihan sumber/platform nyata sesuai catalog/provider yang wired, order dan label benar; setelah user memilih, actual existing command berjalan dengan media/quote/cost tepat. Pilihan kosong/tidak tersedia bukan fabricated download success. Tidak mengganti UX standalone/menu yang sedang dirty. |
| Long answer / text-document | `documentCommands.sendText` (`document_cmds.go:156-169`), existing `documentMessenger.SendDocument` (`downloader_cmds.go:124`), `internal/media/document` text/output bounds | Jawaban panjang lengkap terkirim dengan strategi v1 source-backed; tidak truncate diam-diam atau membuang citations. Short answer tetap text, document fallback/preparation sesuai bounds, no retry setelah accepted/ambiguous send. |
| Voice output dan batas | `RegisterVoiceCommands/ResolveVoices`, `voiceCommands.synthesizeAndSend` (`tts_cmds.go:160-188`), real provider validation/output caps | AI voice action memakai configured/source voice dan limit v1 yang ditelusuri; voice-limit output jujur dan single. Tidak synthesize dulu baru menghitung charge, tidak silently clip text/audio atau invent biaya/limit. |

**Flow dan batas:**

1. F7a typed action contract membawa hanya validated output intent/args yang
   source v1 butuhkan; handlers/senders memegang quote/target/permission/config.
   Bounded output choice shape, button count/ID length/text/media sizes mengikuti
   helpers existing dan source, tidak generic new UI protocol.
2. Picker follow-up perlu trusted scope/provenance dan lifetime/bounds bila state
   dibutuhkan. Reuse ingress/Router flow; kalau ada durable choice state baru,
   key chat+actor/source action, consent/expiry D3, parameterized store migration.
   Jangan chat-global replay/private data capture atau fabricate incoming WA ID.
3. Pilihan user bukan model command string arbitrary. Recheck D2/rate/ban/media/
   credits pada click dan tentukan D6 reserve/charge unit untuk preparation vs
   execution; no double charge dan no charge atas no-work picker. Persist action
   references F7b sesudah effect nyata, bukan saat choice baru ditawarkan.
4. Outbound success/partial/ambiguous/preparation failure ikut effect tracking
   F7a; media body/caption/list menyampaikan hasil/instruksi nyata. Keep current
   menu/settings one-deliverable invariant, no broad menu redesign pada AI phase.
5. Semua output families tetap required. Runtime adapter/provider belum
   configured adalah outcome unavailable teruji, bukan alasan menghilangkan
   descriptor/executor permanently dari parity catalog. D5 menyelesaikan
   confirmation/multipart/fallback policy yang genuine unresolved saja.

**Minimal tests / acceptance:** `TestAIParityOutputInterfaceMatrix` source action
matrix complete → fake model+real action preparation/handler+fake sender, assert
kind/body/actions/quote/count; every required family present, payloads bounded.
`TestAIParityOutputChoiceRoundTrip` normalized interactive click → same-scope
guarded command, forged/expired/cross-chat/foreign-actor choice deny, role change
recheck, correct alias/lease once. `TestAIParityOutputFailureContract` preparation
vs ambiguous send/partial delivery, no replay/false acknowledgement, complete
long answer and voice-limit no-work/cancel; stored choice/action state reopen if
any. Tests memakai synthetic data, no device/WA API; native click/render/playback
tetap separate device gate.

```powershell
go test ./internal/commands -run '^TestAIParityOutput(InterfaceMatrix|ChoiceRoundTrip|FailureContract)$' -count=1
go test ./internal/app ./internal/wa/ingest -run '^TestAIParityOutputChoiceRoundTrip$' -count=1
go test ./internal/wa/interactive -run '^Test(BuildNativeFlowQuickReplies|BuildListNativeFlow|CarouselBuilderShape)$' -count=1
```

F7c selesai ketika **semua** source output/action interfaces punya caller/delivery
dan test, bukan satu successful sticker atau existing menu proto. SQL migration
tidak perlu untuk builders; tambah hanya jika validated choice/recovery contract
benar membutuhkan state, preserve unrelated data/ledger.

## 12. F8 / A6-capability — Seluruh tool families v1, bertahap tanpa registry rewrite

F5a terlebih dahulu menghapus klaim tidak benar dalam repair PR; F8 wajib
melengkapi **seluruh tools/actions/variants v1**. D2/D5 menyelesaikan unresolved
security/privacy/delivery policy, bukan menentukan optional feature subset.
Catalog/execute/permission/budget/evidence/usage
integration harus ikut setiap tool. Tool standalone route dan AI tool dapat
reuse underlying service, tetapi jangan memanggil send-producing command sebagai
tool text-only tanpa memilih outcome/billing F7a.

### F8a — Web multi-URL/search/time dan role backend (crawl OUT)

**Go baseline:** `newWebSearchTool/gatewaySearch/newWebFetchTool` memberi
web_search+single-url fetch (`builtin.go:39-285`), direct guarded HTML fallback
sudah ada (`:274-281`), `CatalogOptions` punya SearchBackend/API
fields (`registry.go:31-42`), search model tavily hardcoded. **v1:**
`webTools.js:1861-2465,3726-3776` search/fetch/time dan variants, multi-URL
forcing, empty retry/cache/evidence recovery pada A6. Exact action schemas,
endpoint/request/status/fallback branches harus di-resolve dahulu, bukan
infer HTTP API dari nama `TierWebFetch`.

**Minimal stages:**

1. Config roles F2 → actual backend request sesuai kontrak yang diverifikasi;
   search model per role, fetch field hanya sesuai endpoint yang tersedia.
2. Multi-URL fetch schema+runtime: bounded URL count source-backed (prompt Go
   sekarang mengklaim 1–5), each URL validated, result per URL dengan provenance/
   failure, aggregate budget; URL supplied harus benar fetched sebelum “ga bisa
   baca”. Partial success tidak membuat semua URLs diklaim read.
3. Crawl **OUT**: jangan membuat endpoint/tool/schema/advertisement. Fetch cache
   scoped+bounded, no cross-chat response replay; SSRF DNS/pinned dial/redirect
   revalidation tidak dilonggarkan. Tidak URL credentials/signed query dump
   atau cookie/auth transfer.
4. Lengkapi recovery kosong/query rewrite/P2 evidence fallback/per-turn fetch
   cache sesuai behavior source v1; reuse jalur Go yang sudah menutup kontrak,
   bounded rounds F5b/turn budget, sekali/terbatas sesuai contract, no infinite
   retry atau false source claims. Person/public-profile search variants dan
   extra search types juga masuk inventory wajib. Telusuri access/field/consent
   boundary D2/D3 sebelum privacy-sensitive activation; jangan port private
   secrets/contact exposure mentah atau menutup row sebagai optional.

**Output:** seluruh pertanyaan/tool variants v1 yang permission-eligible mendapat
attributable evidence; failed/empty/irrelevant page → honest unverified/partial
result, bukan “user salah”.
Search snippets bukan PAGE READ otomatis. Time tool nama actual sama dengan
prompt; timezone behavior source-backed, no alias-only masquerade.

**Tests:** `TestAIParityWebToolSchemaAndRoles` actual fake request name/shape/model,
no empty config network; `TestAIParityWebMultiURL` count/bytes/cache/
per-URL provenance/cancel/partial/empty/redirect private/DNS rebind;
`TestAIParityWebEvidenceRecovery` real PEL+fake HTTP evidence state, first URL
fetch, bounded rewrite/recovery, final rules and token usage totals;
`TestAIParityWebVariants` source action/search-type matrix lengkap, empty retry,
per-turn cache isolate/cap, public-person lookup privacy policy, missing/forged
consent/role deny tanpa membuang permitted variants dari catalog.

```powershell
go test ./internal/ai/tools -run '^Test(AIParityWebToolSchemaAndRoles|AIParityWebMultiURL|AIParityWebVariants|SafeFetchRedirectToLoopbackBlocked|PinnedDialBlocksRebindAndDialsIP|SafeFetchNeverLeaksURLQueryOrBody)$' -count=1
go test ./internal/ai/pel -run '^Test(AIParityWebEvidenceRecovery|FailedFetchMeansNothingReadAndHonestyBlock)$' -count=1
```

No durable content cache/import or new provider contract invented; prices remain
D6. Actual gateway behavior still provider-unverified until approved safe probe.

### F8b — Anime multi-action dan lyrics

**Go baseline:** `newAnimeSearchTool` memberi `anime_search` only
(`builtin.go:408-447`), `searchAniList/searchKitsu` primary/fallback with guards/
caps; standalone `animesearch` in search commands is
trace.moe image recognition (`search_cmds.go:100-102`), **bukan** multi-action
catalog anime. Lyrics standalone keberadaan/behavior perlu trace service/caller
sebelum reuse; tidak dianggap AI tool hanya karena price table ada.

**v1:** `services/ai/animeTools.js:686-916` actions, `lyricsTool.js:1-45`
(audit A6:59). CP source: inventory exact action enum, args, providers/fallback,
result fields/output, safe/adult policy. Jangan invent action names/endpoints
atau unify anime image search dengan title/catalog search.

**Edit flow:** extend registered tool(s) untuk **semua actions/schema v1**,
reuse AniList/Kitsu client/parsing/SSRF/error bounds where possible; reuse lyrics
service underlying existing command melalui bounded text outcome. Send-producing
actions v1 memakai guarded bridge F7, bukan helper yang bypass dispatcher.
Track budgets/dedupe/result
caps/usage, catalog+prompt truth F5a, group-safe output/privacy. No automatic
adult/NSFW mode, cookies/provider keys, or copyrighted full-lyrics promise baru.

**Output/tests:** seluruh anime action v1 benar-benar returns expected evidence/
fields, fallback semantic vs transport errors tetap dibedakan; lyrics query
returns source-grounded permitted result atau honest unavailable, bukan fabricated
lyrics. `TestAIParityAnimeActions` table setiap source action schema+fake transport/
semantic fallback/cap; `TestAIParityLyricsTool` query validation/result/no-config/
error/cancel/output bounds; `TestAIParityAnimeLyricsWiring` PEL actual catalog→
execution→synthesis, unknown action deny tanpa success/count.

```powershell
go test ./internal/ai/tools -run '^Test(AIParityAnimeActions|AIParityLyricsTool|AnimeCapTwoPerTurn|AniListGraphQLErrorBoundAndDoesNotFallBack|AnimeProvidersRejectPrivateDNSAndRedirect)$' -count=1
go test ./internal/ai/pel -run '^TestAIParityAnimeLyricsWiring$' -count=1
```

### F8c — Group/user info, stats, leaderboard dengan privacy Go

**Go baseline:** `newUserStatsTool` / `get_user_stats` hanya current speaker;
group path membaca group-local counters, DM plan/credits (`builtin.go:303-335`).
No AI tool group info/group stats/leaderboard/user info (audit A6:59). Existing group metadata
surface `Deps.GroupLister.GroupInfo`, store `group_member_stats`, profile/credit
service dapat direuse; listing all group identities bukan default tool result.

**v1:** `webTools.js:1861-2465,3726-3776` branches stats/info/leaderboard; exact
target resolution/access/output fields wajib di-resolve source sebelum port.
Working v1 output yang expose private data **tidak** dijadikan acceptance Go.

**Edit flow:** tools registered with per-chat/role target policy; resolve targets
verified PN/LID mapping, no digits inference. Group stats/leaderboard hanya
group-local public activity dan bounded rows; group info current group metadata
yang aman, no invite link/admin action tanpa izin. Self private stats memakai
credits service dengan current scope, bukan raw foreign profile. Other-user
private info/history/balance tetap deny meski model meminta. Config/store query
pushdown, no scan all profiles in prompt. Tool results sanitized and evidence
distinguish local stats from web verification. Existing checklist owner-scoped
boundary tetap.

**Output/tests:** `TestAIParityInfoStatsPrivacy` group/DM/current/foreign target,
spoofed PN/LID, unavailable metadata, field allowlist+no secrets, bounded rankings;
`TestAIParityInfoStatsWiring` actual catalog/permission→service/query→final
response no cross-chat leak. `TestAIParityToolCatalogCompleteness` setiap v1
web/anime/lyrics/group-user-info/stats/leaderboard/time action dari F0 punya schema,
runtime caller dan permitted output, setiap intentionally restricted field
ditandai policy deviation, no permanently missing tool row. SQL migration hanya
bila missing counter benar dibuktikan, preserve existing counters/ledger,
old-schema fixture.

```powershell
go test ./internal/ai/tools -run '^Test(AIParityInfoStatsPrivacy|UserStatsPrivacyBoundary)$' -count=1
go test ./internal/ai/pel -run '^TestAIParityInfoStatsWiring$' -count=1
go test ./internal/ai/tools -run '^TestAIParityToolCatalogCompleteness$' -count=1
```

## 13. F9 / A15 — Passive multimodal billing, bukan blanket `.rhin=5`

**Observed Go:** `HandleInboundMessage` mengubah passive input menjadi command
`rhin` (`runtime.go:480-484`; offline promotion terpisah `:537-540`); static
table `rhin/autoai/aichat/ai_interactive=1` (`credits/costs.go:44-47`). Dispatcher
memilih typed trigger cost lalu reserve (`guards.go:294-305`), tanpa dynamic
image/audio override. Local `autoAI` dipakai lane, bukan proven immutable
dispatcher price provenance.

**v1 working comparison:** passive `helpers/interactive.js:1705-1730` image/audio
5, text 1. Explicit command table `featureCosts.js:13` rhin 1;
`helpers/Events/ai.js:118-255` info/toggle, bukan Go chat handler equivalent.
Aux costs source-checked match pada audit A15:117; jangan mengganti aux prices
atau semua aliases tanpa source/caller evidence.

**Edit flow sesudah D6:**

1. Trusted origin explicit/passive/offline dan media billing classification dari
   runtime admission, bukan field/args dari pengguna/model. Simpan minimal
   internal provenance sampai reserve; alias `autoai` yang diketik tetap explicit
   sesuai keputusan, bukan passive hanya karena nama.
2. Resolve chosen `CostSpec` sebelum provider/process effect dan sebelum reserve.
   Image/audio classifier sesuai actual supported selected media F3 dan v1 cost
   source; current vs quoted and failed decode case perlu table. Unsupported/
   unavailable/empty media tetap shared full-refund no-work, bukan successful
   multimodal charge. Tidak menagih transcribe helper kedua kali diam-diam.
3. Jika origin tidak dapat dibuktikan, jangan infer dari `HasMedia`/category atau
   overwrite harga global. D6 memutuskan fallback policy. PDF/sticker/animation/
   offline tidak diberi harga 5 hanya karena “multimodal”; source v1 rate coverage
   untuk tiap route harus dibuktikan atau keputusan terpisah.
4. Preserve owner/cost-zero bypass, actual typed alias cost for nested actions,
   reserve→commit/refund once, cancel finalize budget, dedupe/no blind replay.
   Feedback menyebut actual ledger charge/refund; tidak claim delta charged jika
   tidak terjadi. F5c token totals bukan price selection.
5. No back-billing, balance migration, retroactive correction, SQL data import,
   plan-window reset, atau silent production toggle. Tarif baru hanya future
   requests setelah rollout disetujui dan pemberitahuan operator sesuai D6.

**Output:** bila D6 parity 5, passive supported image/audio successful turn
charge 5 dan text 1; explicit rhin tetap 1. Bila D6 memilih tetap 1, catat
intentional billing deviation, tutup A15 sebagai keputusan bukan pretend parity.
Denied/usage/provider/send outcome tetap mengikuti finansial nyata.

**Tests:** `TestAIParityPassiveBillingMatrix` full normalized runtime+dispatcher+
temp ledger text/current image/quoted image/current/quoted audio, explicit aliases,
owner/offline/unsupported types sesuai keputusan; success actual amounts;
`TestAIParityPassiveBillingFailure` no-work/insufficient/cancel/provider/process/
send/commit/refund failures, one lease closure/one honest message/no count false;
`TestAIParityPassiveBillingDedupe` repeated inbound/model action/reopen tidak
menagih dua kali atau mengubah historic balance.

```powershell
go test ./internal/app -run '^TestAIParityPassiveBilling(Matrix|Failure|Dedupe)$' -count=1
go test ./internal/dispatch ./internal/credits -run '^TestAIParityPassiveBilling(Matrix|Failure|Dedupe)$' -count=1
```

## 14. Verified interface drift yang lebih rendah prioritasnya

Daftar ini bukan tambahan P0/backlog “semua rusak”. Audit membuktikan interface/
source differences, tetapi belum membuktikan user outcome gagal untuk semua
variants. Trace tetap bagian inventory full v1 dan dikerjakan pada fase terkait,
bukan hanya bila operator meminta fitur lagi. “Lebih rendah prioritas” berarti
urutan/evidence depth, bukan permanent optional/deferred. Bila Go sudah memenuhi
behavior, catat ported+test; bila belum, tutup di F7/F8 atau documented policy
adaptation, bukan inflasi label gap tanpa bukti.

| Drift source-backed | Batas klaim / kapan ditangani |
| --- | --- |
| v1 person OSINT/search variants, empty retry, multi-URL forcing, per-turn fetch cache, P2/rewrite evidence fallback (`webTools.js`, audit A6:59) | Basic Go search/fetch dan direct guarded fallback sudah ada. Seluruh variants ditelusuri/ditutup F8a; person privacy choices D2/D3 tidak membenarkan raw private disclosure atau permanent omission tanpa keputusan. Jangan beri label missing web seluruhnya. |
| Image-source chooser, send-button/list/download-choice/platform-list/long-answer/voice-limit sebagai AI action interface (`interactive.js:2137-2598`, audit inventory:123) | Wajib closure F7c; standalone senders bukan bukti AI output interface wired. D5 mengunci delivery policy, bukan memilih apakah output perlu ada; jangan duplicate send/menu pipeline atau claim native render dari proto. |
| v1 anime multi-action vs Go title search; trace.moe standalone berbeda | F8b mencakup semua action list source-backed; tidak invent enum/provider atau menganggap recognition tool menutup catalog tool. |
| v1 session cache TTL/caps vs Go SQL reads; sync vs post-save async compaction | F4b policy/performance difference, bukan persistence superiority. Async tidak diwajibkan hanya demi bentuk v1. |
| Recent 25 vs 10 dan byte/token estimator trade-off | Retention/calibration D7, bukan lost context otomatis. Provider token numeric F5c terpisah dari estimate. |
| v1 `.rhin` info/toggle vs Go chat route dan alias UX | F0/F6 menelusuri seluruh info/toggle/alias consumer dan Go `.on/.off`/settings equivalent. Pertahankan chat route Go; tutup outcome info/toggle melalui routing yang kompatibel tanpa menebak .rhin v1 sebagai PEL. Interface conflict unresolved dicatat, bukan UX optional. |
| v1 defensive SSE parser vs Go non-stream JSON | Clients `stream:false`; investigasi hanya jika approved provider evidence menunjukkan response SSE. Tidak gap runtime terkonfirmasi. |
| Image-edit WebP input/provider fallback/model-chain interop | Source output intent ada, real gateway support belum diperiksa. F3c fake+decoder bukan provider/device proof; probe hanya authorized. |
| Many aux alias costs / every helper's complete internals | Audit memeriksa subset family costs/callers, belum ratusan aliases end-to-end. F0/F7 wajib melengkapi source inventory dan harga/rute/output tests setiap current-v1 AI alias sebelum final completeness; tidak blanket claim dari sample. |

## 15. Gate eksekusi, artefak bukti, dan definition of done

### Gate per subfase

1. **Source gate:** parent resolve exact v1 paths/functions/roles/cost/config
   dan source HEAD; baca dirty diff scope sebelum edit. Update checkpoint
   `plans/PROGRESS.md` oleh parent, bukan lane proposal ini.
2. **Policy/authorization gate:** D yang genuine unresolved tercatat. Mandat
   full parity sudah memberi target semua kemampuan; proposal ini sendiri belum
   mengotorisasi implementasi/rilis, collect memory/delete data/change price atau
   perubahan live model/config. D2/D5 bukan optional capability election; guard/
   confirmation/config menentukan siapa dan kapan executor lengkap boleh jalan.
3. **Focused gate:** tests bernama `TestAIParity...` di atas adalah **usulan,
   belum dibuat/belum dijalankan**. Implementer membuat hanya tests relevan,
   verifikasi discovery dengan `go test <package> -list '^TestAIParity...'`, lalu
   jalankan exact `-run` fase. `[no tests to run]` bukan PASS acceptance. Existing
   tests di command block sudah ada pada source yang dibaca; inspect ulang nama
   sesudah merge/rebase. Semua checks menggunakan temp DB/config/fake transport.
4. **Integration gate:** actual normalized envelope → runtime admission/lane →
   dispatcher → provider/tool/action → send/effect → balance/state/reopen. Helper
   unit-only tidak cukup untuk capability yang akan diiklankan.
5. **Full inventory gate:** command/tool/action/alias/input/output/facts/reset/
   config/store/provider/billing/recovery matrix current-v1 tidak memiliki
   unmapped/unwired row. Intermediate family rollout boleh, tapi policy-blocked
   atau evidence-unverified row tetap outstanding dengan next closure step;
   tidak disebut full parity hanya karena tidak diiklankan.
6. **Full gate parent** sesudah seluruh writer terminal/reconciled, bukan lane
   parallel. Format hanya scope writer; cek semua tracked/new Go saat final.

```powershell
go build ./...
go vet ./...
go test -count=1 -shuffle=on ./...
golangci-lint run
git diff --check
```

Go dipin 1.27.4; `go.mod` aktual adalah sumber dependency build. `STACK.md`
memiliki sebagian pin lama berbeda dari go.mod; proposal tidak repin/install
toolchain/dependency untuk menutupnya. Full Linux/amd64 execution/CI dan race
gate mengikuti root AGENTS; Windows PASS/cross-compile bukan Linux execution.
Race hanya host aman dengan CGO+C compiler tersedia; blocked/unrun ditulis jujur.

Linux/amd64 cross-build mengikuti runbook/gate repo dengan `GOOS=linux`,
`GOARCH=amd64`, `CGO_ENABLED=0`, output unik di approved
`<local-evidence-dir>`, `Test-Path` dahulu dan restore
process env sesudahnya. Inspect exit/output dan format/linkage sebelum klaim
static binary; artifact gate bukan release. Tidak menjalankan `cmd/rhinzero`
dengan live env/session untuk smoke. No service/API calls dari full unit gate.

### Evidence artifacts per PR (minimum, tidak menggandakan backlog)

- Baseline/head/diff scope, resolved Go/v1 path:function:region, keputusan D dan
  intentional deviation; source-caller diagram singkat bila shared flow berubah.
- Test names+commands+read output/exit/shuffle seed/skips; fixture berasal dari
  synthetic/public-safe input, bukan operator data.
- Provider fake request assertions: tier/schema/selected payload kinds/counts,
  no payload dump; actual gateway probe hanya bila separately authorized.
- Financial assertions: before/after synthetic balance, lease status/count,
  actual price/refund/count effect; tidak real identity/ledger produksi.
- Persistence assertions: row scopes/provenance/summary/retention/reopen,
  old-schema migration+rollback bila schema berubah, unrelated data untouched.
- Send/effect assertions: count/type/quote provenance, ambiguity/no replay;
  artifact proto/decoder ≠ render/device acceptance.
- Remaining unknowns dan next operator device/provider scenario. Parent mencatat
  perkembangan di ledger; jangan persentase parity tanpa inventory denominator.

### Status yang tidak boleh dilompati

| Status | Bukti yang diperlukan |
| --- | --- |
| proposed | Kontrak/decisions/gates dalam dokumen ini; belum runtime change |
| implemented | Minimal code+regression tests ada, error/security/data invariant dipertahankan |
| wired | Live boot/caller/registration/config/provider/dispatch/send/store consumers tersambung; tidak hanya interface/stub |
| focused-tested | Exact focused tests dieksekusi, output dibaca, skips dilaporkan |
| full-verified | Reconciled full gates dan Linux/race evidence atau explicit blocks; bukan claim live parity |
| committed / merged / pushed | Git receipts terpisah, reviewed PR policy CONTRIBUTING, main memuat perubahan rilis terbaru |
| deployed | Instruksi operasional baru, opaque backup/in-place preserve DB/session, hash/service evidence fresh; tidak initial cutover ulang |
| device/provider-verified | Operator-approved actual scenario, model capability/effect/output/render/cost hasil nyata; ACK/proto/readyz bukan bukti ini |

**Done per behavior:** target Go dan comparison v1 terjawab atau deviasi approved
tercatat; input/guard/caller/provider/outbound/billing/persistence/recovery diuji;
semua required source functions benar wired, bukan hanya yang kebetulan sudah
diiklankan; privacy improved tetap. **Done seluruh plan:** complete permission-
filtered AI command catalog dan seluruh tool/input/output/action-memory families
v1 tertutup pada current-source matrix, dengan policy/data/billing deviations
eksplisit. Tidak ada permanent optional capability blocks. Pending policy atau
source/provider/device evidence tetap ditulis unresolved/unverified; batch source
complete tidak otomatis deployed/device-verified atau parity seluruh repo.

### Yang tidak dilakukan otomatis

- Tidak implementasi dari proposal ini; no code/tests/config/provider/persona/
  history/credits/menu/view-once changes, no stage/commit/PR/push/merge/deploy.
- Tidak enable Router tanpa filter atau menjalankan actions otomatis dari
  proposal ini. Target implementasi tetap complete permission-filtered v1 AI
  catalog; no raw executor/shell/eval, fabricate quote/sender/admin, retry
  ambiguous action, atau replay old media. Non-v1 arbitrary Router commands
  bukan target tambahan.
- Tidak import/drop/overwrite SQL/history/facts/session/config dari local v1;
  tidak retrocharge/price change/default model injection/cookie/secret access.
- Tidak read/write persona untuk menyesuaikan capability; persona change adalah
  request/review terpisah. Runtime capability context bisa diperbaiki tanpa itu.
- Tidak start/restart/rollback Go karena Node bermasalah. Ledger root guide
  memuat larangan auto-operasi; operational state memerlukan pemeriksaan dan
  instruksi baru, bukan infer dari milestone lama.
- Future release harus reviewed PR→gate→main synchronization, bukan berhenti
  di branch deploy; merge dan deploy divalidasi terpisah. Preserve dirty work,
  backups, v1 anchor, Go DB/session, dan `.ignore` operator.

## 16. Handoff proposal dan limitasi validasi lane

- Write scope lane: hanya file baru
  `plans/ai-parity-remediation-plan-20261130.md`; parent owns audit/PROGRESS.
- CP1: A1–A15 dipetakan non-overlapping (A6 sengaja split truth vs expansion).
  CP2: load-bearing Go caller/source dibaca dan v1 citations memakai audit.
  CP3: proposed focused gates dan D1–D8/security/billing/data checkpoints tersedia.
  Koreksi scope lanjutan: `## Steps` checklist ditambahkan; full current-v1 AI
  parity wajib, A1/F7/F8 bukan optional feature election. F7c output closure dan
  command/tool catalog-completeness gates menutup target final, sementara policy/
  money/data approval serta izin implementasi/rilis tetap terpisah.
  CP4: artifact dibuat dan dibaca ulang penuh. Tool `functions.grep` khusus file
  dengan regex `[\t ]+$|^(<<<<<<<|=======|>>>>>>>)` memberi **No matches found**
  untuk trailing whitespace/conflict markers; ini bukan Git diff-check PASS.
  Tidak ada tests/build/provider call, sesuai brief.
- Lane toolset tidak mempunyai PowerShell/process executor, sehingga
  `Test-Path`, `git status --short`, `git diff --check -- plans/ai-parity-remediation-plan-20261130.md`
  **tidak dapat dieksekusi oleh lane ini**. Keberadaan plan dicek glob sebelum
  add (absent); branch/HEAD dibaca dari `.git/HEAD` dan branch ref, bukan claim
  `git status`/Git gate PASS. Parent wajib menjalankan file diff-check dan review
  full artifact setelah lane terminal. File baru untracked tidak tercakup oleh
  `git diff --check -- <path>` biasa: gunakan pemeriksaan new-file yang mencakup
  isinya (misalnya `git diff --no-index --check -- NUL .\plans\ai-parity-remediation-plan-20261130.md`
  pada Git Windows), baca output/exit, tanpa stage hanya untuk validasi.
- Akses read sibling v1 mendapat `Permission denied: external_directory`;
  tidak dicoba ulang lewat tool/path alternatif. Exact v1 basename/function
  resolution tetap source gate parent sebelum implementasi, terutama F7b
  userFacts/actionMemory consumer symbols dan F8 action schemas.
- Belum diverifikasi: gateway multimodal/role support, WebP image-edit interop,
  native output/device UX, latency/token live, active production config/data,
  seluruh aux helper/alias. Risiko utama: nested action billing/dedupe,
  history/facts consent/deletion, metadata role yang lazy, dan summary recovery;
  keputusan/gate di atas harus ditutup sebelum kemampuan diaktifkan.

**Koreksi parent setelah review (2026-11-30):** Akses sibling v1 pada lane
penulis memang ditolak; parent kemudian membaca langsung dan mengonfirmasi
anchor beban utama: `helpers/Events/ai.js:259-313` (reset scope/owner/admin),
`helpers/interactive.js:2274-2287` (`memory_save`), `featureCosts.js:13,17,22`
(rhin 1, docask 5, sdimg2img 40), `toolkit/func/rhinEnv.js:17-18` (base URL
default). Anchor yang belum dibaca ulang tetap wajib source gate F0 sebelum
implementasi.
