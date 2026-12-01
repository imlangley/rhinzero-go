# Audit AI rhinzero-go dibanding rhinzero v1 — 2026-11-30

Status: **audit baseline source/caller pada ruang lingkup di bawah; current sudah
mendapat koreksi parsial, belum full parity/device/provider verification**.
Audit awal read-only; implementasi berikutnya dicatat terpisah, bukan bukti semua
temuan tertutup.

**Pembaruan eksekusi 2026-11-30:** setelah instruksi operator untuk lanjut cek lalu
delegate, F5a prompt tool-truth, F3b actual model routing/retry/recovery, dan F8a
multi-URL fetch sudah diimplementasikan/wired/focused-tested lokal. Optional
`VISION_MODEL || AI_MODEL`, tiga alias chat operator vision-capable, image-edit
terpisah; actual engine→provider wire tests memakai empat model operator tanpa
VisionModel. Fetch source attribution/bounds/cancellation/model wiring ikut diuji.
Temuan berikut tetap baseline sebelum koreksi; status terbaru ada di
`plans/ai-parity-remediation-plan-20261130.md` dan `plans/PROGRESS.md`. Billing,
memory/retensi, persona dan konfigurasi model operator tidak diubah. Bounded
review dan full Windows build/vet/shuffled-test/lint0issues/format/diff-check
PASS; Linux cross-build ELF64 lulus, runtime Linux/race blocked lokal. Belum
commit/rilis/provider/device; crawler, bridge, memory, dan input/output lengkap
tetap outstanding.

## Baseline dan cara membaca

- **Crawl OUT (operator):** crawl tidak ada; jangan port/iklankan
  `web_crawl` atau `/web/crawl`, bukan gap pending. Sebutan crawl pada temuan
  baseline di bawah adalah deklarasi source, bukan provider availability.
- Go: `ae79aaa58cb0310df2a6dadd0d4e4a8ae9936c1b`.
- v1 read-only: `e368ae356a5617e95df90e0504532b4a91b7ea09`.
- Nomor baris di bawah mengacu source baseline di atas.
- `MISSING` berarti tidak ditemukan jalur yang wired pada pencarian dan source yang disebut; bukan berarti command standalone tak ada.
- `PARTIAL` berarti fitur ada, tetapi input/guard/context/tool/output tidak menutup seluruh kontrak.
- `REGRESSION` berarti Go memilih perilaku yang berbeda dari v1; akibat runtime mungkin tetap butuh bukti provider/perangkat.
- Tidak ada persentase: unit hitungnya perilaku/tool/caller belum punya denominator seluruh konfigurasi/model/media yang dieksekusi.

## Ringkasan eksekutif

Gap paling besar yang pasti: Go tidak memiliki jembatan agar model mengeksekusi katalog perintah bot; komponen fakta pengguna/riwayat aksi v1 wired tetapi padanan Go tidak ditemukan; semua input `.rhin` selain gambar current/quoted dan audio **yang di-reply** belum dihubungkan; reset history grup tidak membatasi admin/owner; beberapa tool yang dijanjikan prompt tidak tersedia; history grup kehilangan atribusi speaker; dan sejumlah helper/model-context/cost route berbeda.

Go mempunyai PEL/tool subsystem tersendiri, jadi ini bukan “AI tidak ada”. Gap di bawah membandingkan kontrak dan wiring khususnya. Beberapa mekanisme security/privacy Go sengaja lebih kuat daripada v1; jangan menutupinya dengan port mentah.

## Gap terkonfirmasi, diprioritaskan

### A1 — Tidak ada bridge AI → eksekusi command bot (**MISSING, P0**)

v1 menyusun katalog command per turn dan melewatkan setiap kandidat melalui policy/izin lalu nested dispatch: `helpers/interactive.js:1691-1692,2016-2306`, `services/ai/aiToolRegistry.js:670-794,851-918`, `aiCommandPolicy.js:1-115`. Go `.rhin` memanggil `RunTurn` lalu mengirim `result.Text` (`internal/commands/ai_cmds.go:282-331`); PEL menjalankan hanya `e.Tools.ExecuteCall` (`internal/ai/pel/engine.go:228-295`). Registry AI saat ini menambah 6 builtin (`internal/ai/tools/builtin.go:22-35`), bukan Router command.

Aux route standalone **bukan** bukti AI dapat menjalankannya. Pemanggil contoh: `maker_cmds.go:31-53`, `tts_cmds.go:80-85`, `document_cmds.go:52-57`, `personal_cmds.go:51-53`, `search_cmds.go:88-121`, `downloader_cmds.go:179`. Go memiliki jalur `.docask` tambahan langsung ke provider (`document_cmds.go:228-293`), tetapi itu juga tidak menjembatani katalog PEL ke command dispatcher. v1 action candidates yang dicek meliputi sticker/smeme/sound, converter, TTS, download/pemilih sumber gambar, lyrics, group admin, remind/checklist, docask, imageedit/videoenhance, memory_save serta tombol/list/platform output (`interactive.js:2137-2598`). Padanan action executor Go tidak ditemukan.

**Koreksi `.docask` setelah F0:** parent membaca v1 `helpers/Events/tools.js:151-205`
dan import `services/ai/rhinAI.js` → `rhinService.js`: dokumen melewati orchestrator
`ai()` dengan `id/groupId/chatId`, `enableWebSearch:false` dan prompt guard.
Orchestrator membaca history dan memilih model chain (`rhinService.js:146-199,256-261`).
Go `.docask` memanggil satu `Provider.Complete(TierMain)` tanpa chat history
(`document_cmds.go:258-277`); komentar yang menyebut no-history sebagai v1 salah.
Output Go tetap chat bila muat, baru `.txt` bila melampaui direct-chat cap
(`:153-170`), **bukan selalu dokumen** seperti klaim handoff explorer terakhir.
History/model fallback/output compatibility harus masuk closure tersendiri,
dengan grounding dokumen dan privacy group tetap terjaga.

**Dampak:** permintaan natural-language tidak dapat memicu sebagian besar command tersebut. Rencana minimum jika diprioritaskan: bounded action protocol → filtered catalog → runtime permission re-check → existing dispatcher dengan satu kontrak kredit/no-replay. Jangan sekadar menambah nama tool ke prompt. Tes model palsu harus membuktikan action allow/deny, route yang tepat, biaya dan tepat satu effect.

### A2 — User facts dan bot-action memory v1 hidup; Go padanan tak ditemukan (**MISSING, P1**)

v1 membaca facts/actions dalam `helpers/interactive/aiInput.js:340-341`, menyisipkannya lewat `promptBuilder.js:418,452,454`, menulis `memory_save` di `interactive.js:2274-2287`, dan mengappend bot actions dari `interactive.js:558`, `eventHub/dispatcher.js:357`, `maker.js:232`, `pack.js:68`, `search.js:338`; implementation `toolkit/ai/userFacts.js`, `actionMemory.js`. Pencarian Go `UserFact`, `ActionMemory`, `memory_save` serta semua `internal/ai/**`/callers tidak menemukan padanan.

**Dampak:** fakta/preferensi yang disimpan dan rujukan “yang tadi”/aksi bot lintas turn tidak punya kontrak setara. Facts/action memory wajib dalam target full-v1 parity; consent/expiry/privacy dan import data tetap perlu keputusan sebelum diaktifkan.

### A3 — Input media `.rhin` lebih sempit dari v1 (**PARTIAL, P1**)

Go gambar image current/quoted: `ai_cmds.go:339-344,504-529`; transkripsi hanya audio/voice quoted: `:536-563`. v1 `aiInput.js:27-43,168-309` juga menyiapkan voice current, PDF/text dokumen, gambar yang dikirim sebagai document, dan sticker/WebP; current voice diproses pada `interactive.js:1657-1661`. Go memiliki helper offline audio di `runtime.go:941-969` tetapi jalur `.rhin` current voice tidak memanggilnya. Command dokumen/media standalone tidak membuktikan inputnya wired ke turn PEL.

**Dampak:** attachment tertentu tidak mencapai model dan media-only bisa dijawab seolah input kosong. Saran minimum: reuse decoder/transcriber yang sudah ada dengan current-vs-quoted selection eksplisit, bounds dan cancellation tetap. Uji per bentuk envelope memastikan payload/text benar-benar mencapai provider fake.

### A4 — Reset history grup tidak memeriksa role dan scope v1 hilang (**PARTIAL, security P1**)

v1 menolak reset grup oleh non-admin/non-owner, reset current sekaligus personal+group identity, dan owner bulk scope `private_all/group_all` (`helpers/Events/ai.js:264-314`). Go mendaftarkan alias reset tanpa `AdminOnly` (`internal/commands/ai_cmds.go:56-58`), lalu menghapus hanya `ChatJID` tanpa memeriksa argumen/role (`:590-598`). Guard dispatcher umum tidak menggantikan otorisasi admin khusus reset.

**Dampak:** anggota grup yang lolos guard umum dapat menghapus shared group history. Saran minimum: group admin/owner fail-closed untuk current, scope valid, bulk owner-only. Tes memastikan non-admin tidak mengubah row, admin/owner current sesuai kontrak, dan bulk owner-only. Ini meminta keputusan perbaikan sebelum implementasi.

### A5 — Identitas speaker hilang dari group history/compaction (**PARTIAL, P1**)

v1 menyimpan speaker tag pada user turn (`services/ai/rhinService.js:186-204`) dan membangun speaker snapshot pada prompt (`promptBuilder.js:31-67,456`). Go membaca history sebagai role+content dan menambahkan `req.Text` saja (`internal/ai/pel/engine.go:138-154`); sender tersimpan di kolom tersendiri tetapi tidak dipakai saat prompt dirakit. Compaction merangkum hanya role+text dan menulis retained rows memakai sender turn saat ini (`engine.go:392-441`). Turn profile/reply memang tetap diberikan (`internal/commands/ai_cmds.go:355-420`), jadi bukan “seluruh identitas hilang”.

**Dampak:** beberapa orang di satu group chat menjadi sulit dibedakan pada follow-up, dan perbaikan system prompt tanpa provenance pada baris/compact belum cukup. Pertahankan PN/LID opacity dan metadata sender tepercaya; jangan derive nomor dari LID.

### A6 — Tool prompt dan tool catalog tidak cocok (**PARTIAL, P1**)

Go mengiklankan `web_crawl`, `time_current_time`, dan `web_fetch(url | urls[])` (`internal/ai/composer/honesty.go:123-128`), sementara catalog live memuat `web_search`, `web_fetch`, `get_time_wib`, `get_user_stats`, `checklist`, `anime_search` (`internal/ai/tools/builtin.go:22-35`). Schema `web_fetch` memakai satu `url` (`builtin.go:240`); registry dengan benar filter dan menolak tool unknown (`internal/ai/tools/registry.go:92-108,132-148`), tetapi mismatch tetap dikirim ke model. `web_crawl` tidak terdaftar meski evidence logic mengenal namanya.

v1 tool loop mencakup web search/fetch/crawl/time, group/user info/stats/leaderboard, anime multi-action, lyrics (`services/ai/webTools.js:1861-2465,3726-3776`; `animeTools.js:686-916`; `lyricsTool.js:1-45`). Go tidak memiliki group-info/group-stats/leaderboard/user-info/search-lyrics/crawl dan anime hanya search. Search memakai model “tavily” hardcoded (`builtin.go:82`); `/web/fetch` mengirim `url/format/max_characters` (`:258-261`), bukan field model. Wiring config role harus mengikuti kontrak endpoint yang terbukti. V1 juga punya person OSINT/search variants, empty retry, multi-URL forcing, per-turn fetch cache dan evidence fallback P2/rewrite; padanan sebagian besar tak ditemukan di Go.

**Saran minimum:** pertama hapus/perbaiki klaim nama dan schema yang salah; tes setiap tool di prompt cocok dengan nama/schema runtime. Penambahan tool lain scope terpisah.

### A7 — Vision model tersedia tetapi image PEL planning tetap memakai Fast (**REGRESSION source-confirmed; runtime risk unverified, P1**)

Provider memetakan `TierVision` ke `VISION_MODEL` (`internal/ai/provider/client.go:59-66`). Jalur direct memilih main/fast (`internal/ai/pel/engine.go:156-188`); `runPEL` selalu Fast pada planning termasuk image input (`:241-246`, gambar ada di history turn `:150`); synthesis memilih Main (`:349-353`). v1 memilih model vision untuk image dan mempertahankan model giliran image dalam tool rounds karena model fast mungkin tidak vision-capable (`services/ai/rhinService.js:256-261`; `webTools.js:3860-3866`).

**Dampak:** frame gambar diberikan ke model Fast dalam putaran planning. Apakah endpoint/model aktual menolak atau menanganinya benar butuh provider evidence; jangan menyatakan runtime error tanpa pengujian. Tes fake provider memastikan pemilihan tier; validasi gateway/device perlu tahap terpisah.

### A8 — Alias image-to-image salah rute/hilang (**REGRESSION, P1**)

Go mendaftarkan `sdimg2img` sebagai alias `.txt2img`; `.imageedit` hanya `edit/i2i` (`internal/commands/ai_cmds.go:59-66`). v1 i2i memakai alias `img2img/i2i/image2image/sdimg2img` (`helpers/Events/ai.js:50-63,350-385`). Cost table punya alias i2i tetapi routing tidak (`internal/credits/costs.go:50-58`). v1 juga mengirim sticker dengan EXIF untuk input sticker pada imageedit (`ai.js:366-385`); output Go untuk kasus itu belum dibuktikan setara.

**Dampak:** `.sdimg2img` memanggil generator teks, sementara beberapa alias i2i lain mungkin tak resolve. Saran: koreksi alias + syarat media, cek harga/output lewat router + focused handler tests.

### A9 — Input sanitizer v1 tidak terlihat di jalur Go `.rhin` (**REGRESSION, P1**)

Go meneruskan `strings.TrimSpace(env.RawArgs)` ke engine (`internal/commands/ai_cmds.go:241-243`); pencarian normalize/bounds di jalur ingest/handler itu tidak menemukan batas karakter atau penghapus mention. v1 `helpers/inputSanitizer.js:1-52` membatasi default 4000 UTF-16 units (env tunable/minimum 500) dan menghapus JID mention (`aiInput.js:240-241`).

**Dampak:** prompt bisa jauh lebih besar, dan token mention literal ikut dikirim ke provider. Batas request upstream atau provider belum diuji; fakta gap source bukan bukti payload live pernah melampaui ukuran.

### A10 — Provider configuration/default behavior berbeda (**PARTIAL, P1/P2**)

v1 memilih model role dan hard default model/API base URL (`services/ai/chatClient.js:17-65`; `toolkit/func/rhinEnv.js:17-18`). Go membaca model/tier dari environment (`internal/ai/provider/client.go:54-86`), meminta base URL, dan gagal jika model kosong (`:234-244`). Komentar `client.go:50-53` tentang model “fallback” hanya menjelaskan chain env model—bukan hard-coded model fallback. `.env.example:55-65` model fields dibiarkan kosong.

**Dampak:** konfigurasi yang dulu mengandalkan default v1 tidak otomatis bootstrap di Go. Apakah live config sekarang mengisinya tidak diperiksa, sesuai larangan membuka config produksi.

### A11 — AI token usage tidak terkumpul lengkap dan tidak dikonsumsi (**PARTIAL/BUG, P2**)

Go mempunyai dispatcher `command_latency` (`internal/dispatch/guards.go:431-448`), jadi observability bukan nol. `TurnResult.Usage` didefinisikan (`pel/engine.go:90-98`) tetapi tidak ditemukan consumer di command/app. Pada PEL, `totals` hanya menerima planning responses (`:241-250`); `synthesize` membuang `resp.Usage` dan hanya mengembalikan teks (`:349-357`); compaction summary juga membuang usage (`:412-423`). Komentar “Synthesis usage is included” (`:308-310`) karena itu tidak sesuai implementasi.

**Dampak:** tidak ada telemetry token/biaya PEL dan sekalipun result dikonsumsi, synthesis/compaction tidak dihitung. Jangan klaim command latency atau credit ledger hilang—keduanya ada. Saran: perbaiki agregasi dulu, lalu satu sink teredaksi/per-turn.

### A12 — `ai_config` bertipe di file config tetapi engine memakai defaults kosong (**PARTIAL, P2**)

Go `AIFileCfg` menampung threshold/max-history/recent/session timeout/max tool rounds/short reply/error text (`internal/config/file.go:148-157`), tetapi engine memanggil `compactHistory(..., compaction.Config{})` dan mendapat default constants (`pel/engine.go:392-402`), sementara tool rounds memakai `e.Config.MaxToolRounds` (`:206-209`). Pencarian consumer di luar definisi config tidak menemukan pembacaan config-file untuk field ini. v1 `pelConfig.js:40-56`, `session.js:26`, `compaction.js:21-113`, `webTools.js:139-152` membaca tuning config.

**Compaction beda:** Go menyimpan 25 recent message versus v1 default 10 (`compaction/compaction.go:19-22` vs v1 `compaction.js:21`), jadi tidak benar menyimpulkan ini sendiri berarti lebih banyak kehilangan context. Gap justru prompt summarizer yang generik Go (`engine.go:415`) vs prompt personal/group v1 (`compaction.js:199-224`), model chain/retry/cooldown v1 (`:108-141,228-253`) vs satu TierFast call Go (`engine.go:412-423`), trigger Go sinkron saat giliran (`engine.go:386-390`) vs v1 post-save async, serta config file tuning yang tidak terbaca.

**Persistensi:** kedua implementasi menggunakan penyimpanan persisten. v1 menggabungkan in-memory cache/session 30 menit + cap sesi dengan appData store (`session.js:10,24-25,44-79,108-116`); jadi “Go persisten sedangkan v1 hanya cache” ditarik. Go membaca semua row tanpa session timeout/limit yang sebanding (`engine.go:138`, `store/conversations.go:44-52`); beda arsitektur, bukan automatic durability win.

### A13 — PEL context dinamis dan response formatting lebih tipis (**PARTIAL, P2**)

v1 membangun blok role/access terverifikasi, admin/mention/chat type, command catalog, bot capabilities, preferred address, group speaker snapshot dan intent (`promptBuilder.js:416-509`; `rhinService.js:216-245`). Go menyediakan persona/mode, time, profile, owner-affinity dan reply (`internal/ai/composer/composer.go:79-111,146-160,223-240`; `blocks.go` profile/affinity/reply), jadi owner hint bukan hilang seluruhnya. Yang belum ditemukan: admin role dan verified access block, mention flag, catalog/capabilities dinamis terikat Router.

v1 formatting juga membersihkan thinking/tool/JSON/LaTeX/HTML/source markup (`responseFormatting.js:165-337`), sementara Go `SanitizeFinalReply` lebih sempit (`pel/engine.go:542-565`). Dampak prompt tergantung isi persona yang tidak dibaca dan keluaran live yang tidak diuji.

### A14 — PEL loop tidak memangkas round history seiring tool call (**REGRESSION, P2**)

v1 memangkas pasangan request/result tool lama (`services/ai/webTools.js:2554-2594,3478-3481`). Go menambahkan assistant tool-call + setiap tool response sepanjang loop tanpa pemangkasan (`internal/ai/pel/engine.go:267-296`); hanya synthesis menerapkan `synthesisTail` (`:339-379`). Dengan beberapa tool round, prompt planning terus membesar sampai max-round/budget.

**Dampak:** biaya/latency/context pressure meningkat pada round panjang; belum diukur live. Saran: port pruning dengan pasangan tool yang tetap valid dan ukur test history bounded.

### A15 — AI multimodal pasif bisa undercharge dibanding v1 (**DIFFERENT billing, scope terbatas; jangan ubah tanpa keputusan**)

v1 passive auto-AI menghitung biaya 5 untuk image/audio dan 1 untuk teks (`helpers/interactive.js:1705-1730`). Go memakai static `rhin=1` untuk seluruh turn (`internal/credits/costs.go:44-47`); dispatcher memakai route `CostSpec`, tidak ada dynamic image override (`internal/dispatch/guards.go:294-305`). Inilah delta; jangan menyebut explicit `.rhin` di v1 juga 5: command `.rhin` adalah route berbeda dan tabelnya 1 (`featureCosts.js:13`), sedangkan handler `ai.js:118-255` merupakan info/toggle, bukan PEL.

Aux prices yang diperiksa match untuk i2i/generation, media AI, voice, transcribe, docask, lyrics, anime, converter, maker (`costs.go:48-85,167-215` vs `featureCosts.js`). Belum semua hundreds of aliases diuji. Niat operator untuk ubah passive multimodal price belum diminta; temuan ini dicatat saja, bukan perubahan tagihan.

## Tool/caller inventory — boundary yang diperiksa

### Koreksi F0 — `.rhin` info/control belum setara

Parent membaca langsung `../rhinzero/helpers/Events/ai.js:118-253`: alias
`rhin/autoai/aichat/ai_interactive` tanpa argumen mengirim kartu info; argumen
yang dikenali adalah `on/off`, `on-group/off-group`, `on-private/off-private`,
`on-all/off-all`, `on-partResponse/off-partResponse`. Argumen lain kembali ke
kartu info. Guard owner/admin mendahului perubahan config/preference.
Go `internal/commands/ai_cmds.go:233-279` memakai argumen sebagai chat text dan
tanpa text/image mengembalikan usage hint. Jadi explicit-text chat Go adalah
kemampuan tambahan, **bukan padanan interface control v1**. Full parity wajib
menutup kartu/toggle tanpa menghapus kemampuan Go yang sudah digunakan; cara
membedakan control dan chat serta scope mutasinya harus teruji. Ini menambah
baris inventory F0, bukan bukti provider/perangkat sudah diverifikasi.

v1 core source ditelusuri dari trigger `helpers/Events/ai.js` → input/command event → `rhinService`/`rhinAI` → chat client/session/compaction → tool registry/permission/exec → response and media delivery/cost. `webTools.js` branches (search, fetch, crawl, stats/group/user, budgets/evidence/recovery/handoff) dan `animeTools.js` actions serta lyrics tool diperiksa lanjut; v1 userFacts/actionMemory traced ke reader/writer callers, bukan hanya deklarasi modul.

v1 catalogs sekitar 30 primary AI-action categories yang ditelusuri ke Go route/boundary: text2img; imageedit/videoenhance; sticker/smeme/soundsticker; converter; voice; transcribe/whatmusic; docask/pdftext/docinfo; textdoc/tourl/ssweb/getchid; remini/enhance/removebg/objectdetection/img2prompt; remind/checklist; lyrics; anime + image-source search; download; menu/stats/profile/afk/group info. Banyak standalone Go commands/providers hadir, tetapi A1 bridge hilang. Padanan helper UX seperti image-source chooser, `memory_save`, send-button/list/download-choice/platform-list/long-answer-delivery/voice-limit tidak ditemukan sebagai AI action interface.

## Perbedaan yang disengaja / keamanan lebih kuat

- SSRF guard + redirect revalidation Go: `internal/ai/tools/ssrf.go`, dipakai web tools; jangan longgarkan saat port web fetch/crawl.
- Image output divalidasi penuh sebelum dikirim: `internal/ai/vision/vision.go:216-266`.
- Group prompt tidak menerima plan/credits/reset privat: `composer/blocks.go:37-98`.
- Usage errors memakai dispatcher full refund/no command count (`ai_cmds.go:26-47`).
- Quote text ditandai untrusted (`composer/blocks.go:156-199`).
- History persist dan compaction update atomik via SQL store (`store/conversations.go:76-108`).
- Checklist Go adalah tool persisted owner-scoped; preset trailing text dipertahankan; `ghibli` edit-only sesuai sumber.
- Expired/unavailable view-once bukan “memory restore” AI: tidak ada alasan menciptakan archive konten.

## Risiko source-level yang belum menjadi gap runtime terkonfirmasi

- **Vision Fast PEL:** Go memberi image ke Fast pada planning; v1 sengaja mempertahankan model image turn (`webTools.js:3860-3866`). Bisa jadi model fast live multimodal; kegagalan aktual belum dibuktikan.
- **Model/bootstrap kosong:** kode gagal tanpa model/base URL, tetapi live config sengaja tak diperiksa.
- **SSE:** kedua client meminta `stream:false`; v1 juga punya parser defensif, tetapi tidak ada bukti gateway mengirim SSE.
- WebP image-edit compatibility dan efek retry/model chain perlu provider response yang diotorisasi.
- Tidak dibaca: isi `persona/**`; implementasi internal setiap command helper aux secara end-to-end; semua cabang model/gateway atau live phone; jumlah bentuk command catalog per alias satu-per-satu.
- Tidak dipanggil: API/model provider, device atau service; tidak dibuka `.env`, cookies, auth/session, live config atau raw payload.

## Minimum follow-up order (butuh scope/keputusan terpisah)

1. A4 reset group permission dan A15 harga multimodal adalah batas privacy/finansial: putuskan kebijakan sebelum implementasi.
2. A1 action dispatch wajib untuk full-v1 parity; harus ada authorization + billing + dedupe/recovery contract, bukan semata prompt. Policy privileged/destructive actions terpisah dari kewajiban kemampuan inti.
3. A3/A5/A9 meliputi media current, speaker provenance, schema/tools dan input bounds.
4. A6/A7/A8/A10/A11/A12/A13/A14 untuk vision tier/alias, config/defaults, token accounting, tuning/compaction, prompt/formatting dan history bounds.

Tidak ada item di daftar ini yang otomatis masuk scope perbaikan `.set`/menu/view-once pada branch yang sedang berjalan.
