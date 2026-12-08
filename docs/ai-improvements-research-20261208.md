# Riset improvement AI — 2026-12-08

Status: enam wave locally verified dan rilis code `8c6529f61c9d` pushed/main serta
deployed in-place2026-12-08. Local evidence direkonsiliasi dari failedfullrun
dan rerun seluruhpackage yang diperbaiki; bukan klaim fullrun pertamaPASS atau
seluruhclient/providerdevice-verified. VPS schema14, ready/WAconnected.
Baseline Go `ee8411851ebea32b9e5c95543a47c978398d4543` (main), V1
read-only `e368ae356a5617e95df90e0504532b4a91b7ea09`. Rincian bukti aktual,
scope delivery dan batas verifikasi terbaru berada di `plans/PROGRESS.md`.

## Mandat dan batas

- Update bot yang sudah ada, bukan rewrite. Cakup seluruh tool AI yang didukung,
  bukan cabang khusus removebg → sticker. Bedakan tools yang tumpang tindih dari
  komposisi beberapa aksi yang input/output-nya kompatibel.
- Harga existing dan owner bypass dipertahankan. Setiap entry command, alias,
  tombol, AI action, follow-up, dan tahap pipeline harus melewati kontrak biaya
  yang sesuai. Saldo, reservation/lease, ledger, jumlah provider call dan efek
  nyata menjadi bukti, bukan `nil` saja. Unit tagihan perilaku baru tidak dipilih
  model atau agen tanpa keputusan operator.
- No-work memakai shared UsageError; cancellation tetap sampai network/process;
  send ambigu tidak memberi izin replay. Konfirmasi grup/NSFW berasal dari user,
  bukan argument model. PN/LID/chat/requester tetap namespace tepercaya berbeda.
- Tidak mengubah persona, dependency, batas media/memori service, menu rich,
  atau menambah crawl. Provider-compatible API bukan bukti dukungan fitur vendor.
- Subagent hanya membaca/edit sesuai scope, tanpa proses berat. Parent pemilik
  eksekusi. Local Go1.27.4 terpasang, GOMAXPROCS=8, test -p4 -parallel4; satu
  full suite pada satu waktu. Full gate setelah writer direkonsiliasi.

## Inventory yang bisa direproduksi

Source: `internal/ai/actions/manifest.go:16-218`,
`internal/ai/tools/command_bridge.go:25-40`, `builtin.go:24-52`,
`registry.go:173-235`, `internal/app/runtime.go:165-193`.

- 73 descriptor sumber, 63 wrapper, 13 built-in dasar dan 1 built-in lyrics:
  total catalog production-style **77**, bukan 77 selalu offered per turn.
- 9 deklarasi inventory-only tidak ditawarkan; native `action_memory_save`
  dikerjakan built-in `memory_save`; native checklist tidak digandakan saat
  `action_checklist` bridge ada.
- Artifact JSON fixture: approved OpenCode temp
  `ai-improvements-baseline-20261208/tool-inventory.json`, dibuat oleh
  `TestBenchToolInventory` dengan BENCH_LOCAL=1 dan BENCH_OUT di temp. Callback
  synthetic; ini bukan inspeksi catalog service produksi atau live provider.
- Probe awal gagal karena assertion opt-in lama masih mengharapkan 80/66,
  sedangkan `command_bridge_test.go:33-40` dan manifest sudah 63 wrapper.
  Perbaikan fixture mengunci 77/63/13/1; tidak menghapus assertion atau tool.

### Semua wrapper yang didukung (prefix `action_`)

| Keluarga | Sources | Routing dan batas utama |
| --- | --- | --- |
| URL (7) | yt, tt, ig, fb, x, rd, sc | URL dari current/quote tepercaya; command downloader masing-masing |
| Runtime (13) | text2img, removebg, tourl, transcribe, whatmusic, ssweb, objectdetection, docinfo, pdftext, img2prompt, remini, animesearch, textdoc | Media-kind atau URL diverifikasi; schema bukan izin model menyediakan path lokal |
| Khusus (3) | imageedit, videoenhance, docask | Image-edit terpisah dari vision chat; PDF range/budget dan video guard existing |
| Output (7) | download_choice, download_platform_list, send_button, send_list, voice_limit, long_answer_delivery, image_source_chooser | Voice_limit adalah keluaran teks, bukan provider call |
| Personal/voice (3) | voice, remind, checklist | Voice quota tepercaya; personal add/preview berbeda efek/biaya |
| Search gambar/download (11) | pinterest, pinterestvideo, pinterestdl, googleimage, safebooru, danbooru, waifu, neko, openimg, pixiv_safe, pixiv_nsfw | Termasuk downloader pinterestdl; NSFW konfirmasi; pilihan provider jangan disatukan sembarangan |
| Media/converter (5) | sticker, soundsticker, smeme, convert_media, ytdlp | Converter dan ytdlp memilih command aktual; output type/cost berbeda |
| Utility (2) | lyrics, menu | Lyrics terminal delivery berbeda dari lookup nonterminal |
| Grup (12) | opengroup, closegroup, kick, promote, demote, grouplink, setdesc, setname, hidetag, add, toggle, resetlink | Trusted role/target, confirm untuk mutation dan recheck saat eksekusi |

Jumlah sumber pada tabel cocok dengan 63 wrapper pada artifact/test.
Inventory-only: pinsticker,
getchid, hextorgba, rgbatohex, profile, stats, reactionmenu, infogc, afk.

Built-in: web_search, web_fetch, time_current_time, get_time_wib,
anime_manga_lookup, get_user_stats, get_group_info, get_user_info,
get_group_stats, get_group_leaderboard, get_group_members, memory_save,
anime_search, search_lyrics. `search_lyrics` hanya ada dengan backend; memory
hanya ditawarkan dengan consent privat. Set ditawarkan terfilter role/media/
URL/consent; execution memeriksa ulang guard.

### Tumpang tindih bukan identik

- Waktu: compatibility alias get_time_wib berbagi clock dengan time_current_time;
  jangan hapus registration hanya karena namanya mirip.
- Anime: anime_manga_lookup memakai AniList/Jikan dengan banyak mode;
  anime_search AniList/Kitsu search; action_animesearch mencari sumber screenshot.
  Ketiganya bukan operasi yang sama.
- Lyrics: search_lyrics mengembalikan data ke model dan memungkinkan research
  lanjutan; action_lyrics mengeksekusi command berbayar dan terminal delivery.
  Usulan lane untuk menekan lookup **belum diterima parent**: perlu pembuktian
  fungsi dan billing, bukan menganggap keduanya alias.
- Image providers, downloader platform, sticker vs smeme, serta output chooser
  tetap berbeda kontrak walau transport/shared backend mirip.

## Chaining — batas aktual sebelum update

`command_bridge.go:67-72` membuat seluruh wrapper terminal. PEL berhenti pada
terminal pertama (`internal/ai/pel/engine.go:488-509`), bukan workflow media
multi-tahap. Nonterminal built-ins sudah dapat melakukan beberapa round dengan
hasil tool sebagai input round berikutnya. Dedupe/cap/cache hanya per-turn.

`internal/app/ai_command_bridge.go` memeriksa admitted frame, URL current/quote,
target tepercaya, draft-only dan konfirmasi. `internal/dispatch/nested.go`
memakai guard/credit handler aktual tanpa menyentuh dedupe journal parent;
child attempted menandai parent no-retry, child effect menjadi parent effect.
Hanya menghapus Terminal akan memutus kontrak delivery dan billing.

Target Wave 5 tetap semua keluarga yang didukung. Inventory setiap output
text/URL/selection/image/video/audio/sticker/document dan konsumennya; jangan
membatasi ke whitelist dua contoh saja, membuat coercion tersembunyi, atau
mengklaim pasangan yang belum tersambung. Confirmation adalah batas tunggu;
model tidak boleh menyetujui tahap sensitif sendiri. Workflows generik/framework
baru belum dibutuhkan.

## Hasil source research per wave

### Checkpoint implementasi W3–W6 (2026-12-08)

Rincian riset di bawah menyebut perilaku **sebelum** masing-masing wave; bukan
status terbaru atau daftar gap yang masih aktif. Ledger terbaru adalah
`plans/PROGRESS.md`.

- W3 gateway recovery mempertahankan SSRF/deadline/byte cap dan tidak mengulang
  401/403/429. PDF automatic question scan maksimal50halaman, ranking lexical
  sesudah50k text budget, context30k dan nomor halaman asli. Focused tests serta
  actual `.docask` fake-provider/ledger lulus; bukan bukti provider/Poppler live.
- W4 menyimpan maksimal8referensi per chat+requester,1jam logical TTL, ringkasan
  dari output existing dan sumber yang ada; tidak menyimpan bytes media lama.
  Janitor existing membersihkan row expired pada sweep sukses berikutnya
  (normal1menit; shutdown/errorDB dapat menunda cleanup fisik). Bot_actions tetap
  metadata minimal. `.memory forget-results` own-scope tersedia diDM/grup,
  fakta pribadi tetapDM-only dan reset history tidak menghapus referensi.
- Jenis referensi downloader mengikuti content yang benar-benar dikirim, bukan
  requested plan; caption bukan hasil terpisah. Gallery mempertahankan ordinal
  peritem untuk carousel/album/sequential/document, tetapi postURL bersama
  **bukan** exactfile item2. API video+audio menyimpan referensi tiap content ACK.
  Persistence/capture tests masih menunggu final dependent gates.
- W5 memakai `ref` runtime-scoped dan strict boolean `continue` untuk dependent
  round, tidak sekadar menghapus terminal. In-turn `artifact:<nonce>`/`prev`
  berasal dari output tool/ACK; `input:N` memilih original burst, `item:N`/quote
  membaca summary/source yang masih scoped. Mapper actual command tetap
  memvalidasi input hasilref; sourcepage tidak diklaim bytes. Maks8handles/
  aggregate16MiB, Close padaakhirturn, bukan arsip media. Konsumen dibuka hanya
  dari artifactkind nyata di atas roles/config frozen; mutation/chooser/NSFW
  tetap terminal menunggu user. No-work/childinsufficient tidak menagih childwork,
  genuinefailedstage refund sesuai outcome existing tanpa merefund childprior
  yang sukses atau mengulangnya. Actual ACK2stage+confirmation focused lulus;
  connectedpackage/full reconciliation masih menunggu hasil.
- W6 media coalescing memakai original inputordinal/caption, current-first
  image/PDF dan sharedquote sekali. Maks5frames/800mswindow; metadata-known
  aggregate12MiB split menjadi burst terpisah; actualunknownoversize atau context
  doc/voice>30k memberi UsageError penuh sebelum provider, bukan silentcut.
  Perbubble1/5, guard/rate masing-masing, actionchild sekali dan FIFO reset/join
  tetap. Mixedmedia ambiguity tidak menebak anchor; explicit inputref diperlukan.
  Focused realinbound/provider/ledger/cancel/panic cases sudah lulus; bukan
  proofWhatsAppdevice/providerlive atau performancelatency produksi.
- Empat tuning existing dapat diatur owner lewat native `.set ai`; env/model/
  persona tidak menjadi hot. Parent memperbaiki shared compaction planner agar
  max_history lebih kecil dari threshold tetap memicu hard-cap compaction;
  package compaction lulus, seluruh writer terminal dan parent finalgate berjalan.

Delivery:8c6529f61c9d Linux/amd64 CGO0 deployed setelah gate, rehearsal schema11→14
dan backup konsisten; live schema14, ready/WAconnected/hashverified. History/
ledger/topup preserved, noDBrestore/pairing/Node start. CIblocked accountbilling;
Linuxrace dan liveprovider/deviceQA tidak diklaim. Lihat PROGRESS untuk bukti.

### Credit — dua defect dan desain yang ditolak

- D1 terkonfirmasi runtime regression: `statusFromProfile` sebelumnya memakai
  `daily_credits` tanpa memeriksa window. User baru tampil0sisa/40terpakai dan
  window stale memakai saldo lama. Source V1 `creditCore.js:78-112` memproyeksikan
  window baru sebagai usage0. Patch pure projection di `credits/service.go`
  sekarang GREEN; tidak mereset row, membuat ledger, atau mengubah top-up.
  Bukti RED/GREEN: `ai-wave1-credit-window-{red,green}-20261208.log` di temp.
- D2 source-confirmed pada baseline: status memakai XP tier, tetapi store
  allowance memakai `affinity_override` saja; status mengabaikan override dan
  XP bonus tidak dipakai reservasi. V1 `appDataStore.js:702-711` mempromosikan
  stored affinity upward dan `creditCore.js:88-113` menghitung remaining dari
  jumlah daily credit **terpakai**, bukan dari remainder yang sudah di-clamp.
- Usulan awal oracle delta+clamp remainder **ditolak parent sebelum implementasi**.
  Counterexample: limit60, used55, remaining5; demote ke40→remaining0; restore60
  melalui delta→20padahal seharusnya5. Itu mint15allowance pada desain usulan,
  **bukan** eksploit yang diklaim ada pada kode produksi saat ini. Probe algebra
  tersimpan di `ai-wave1-affinity-design-counterexample-20261208.json`.
- Implementasi worktree (locally verified, belum deployed): kolom usage canonical, migrasi additive setelahv11
  dengan old-basis backfill; remaining turunan dari limit−used sehingga debt
  tetap ada saat limit turun. Semua writer wajib konsisten: reserve, refund,
  expiry kedua jalur, resetDailyWindow, owner reset, SetDailyCredits, XP tier,
  importer/export dan pure status. Tidak sekadar membetulkan angka tampilan.
- Tarif, split daily/topup, actual-trigger alias, lease commit/refund, owner
  bypass dan batas replay tetap. Custom affinity thresholds yang dibaca boot
  harus sama di status dan reserve; bukan default-only shortcut.
- Basis historis override yang diubah di tengah window tidak tercatat lengkap;
  jangan mengarang pemakaian atau refund historis. Backfill konservatif dan
  keterbatasannya harus dibuktikan fixture upgrade dan dicatat sebelum delivery.
- Gate batas finansial mengonfirmasi enam runtime RED, bukan sekadar kurang tes:
  sparse custom ladder memberi tier sebelum threshold; setter menerima mirror
  di atas allowance; state partialv12 menimpa debt; expiry global memakai mirror
  aditif sesudah demotion; import usage invalid menjadi nol; Next/progress tidak
  mengikuti stored tier. Log `ai-wave1-credit-boundaries-red-20261208.log`.
  Koreksi same-lane sekarang parent-focused GREEN pada store/migrate/credits
  (`ai-wave1-credit-boundaries-green-20261208.log`); belum full suite. Review
  source berikutnya menemukan lenient skip belum memfilter import/digest list
  dan XP promotion belum menyegarkan mirror. Keduanya sudah diperbaiki dan
  parent-focused PASS di `ai-wave1-credit-final-focused-20261208.log`, termasuk
  realv11 upgrade/reopen/rollback. First full gate build/vet/format/lint PASS,
  shuffledtests exit1 karena5connectedfixture/inventory failures (3packages),
  bukan PASS seluruhsuite. Perbaikan test-only same-lane sudah dibaca parent dan
  seluruh3package terdampak diulang PASS. Bukti43package unchanged+3rerun diterima,
  bukan mengubah exit1 lama menjadi0. Fail-closed schema dan price tables tetap.
  Tidak menyebut handoff-only sebagai bukti eksekusi.

### Diagnostik owner — implementasi terarah

- Gap wiring terbukti: runtime sebelumnya tidak mengisi `CatalogOptions.Logger`,
  sehingga `ai_tool_call` tidak dipancarkan meski defer logging ada. Sekarang
  wiring disambungkan; unknown model-supplied name menjadi label `unknown`
  baik di ring maupun log, bukan teks arbitrer.
- `.aidiag` baru owner-only/DM-only, **bukan AI tool** atau perluasan `.stats`
  public. Snapshot membaca aggregate queue, versi/uptime, cached readiness dan
  recent16tool outcomes (tampil8). Tidak membaca log, DB, provider atau history
  saat command. Readiness memiliki timestamp sampel; uptime dihitung current.
- Batas: tidak ada provider rate-limit observer, jadi tertulis belum diamati;
  ring bukan arsip failure; dropped sejakboot. Cache tidak berisi raw check
  Details/error. Nil/readinesscold tidak dianggap healthy.
- Parent focused TestAIDiag, TestToolDiag, TestToolCallDiagnostics,
  TestSchedulerStatus, TestRuntimeDiagnostics dan TestHealthCachedSnapshot PASS.
  Log `ai-wave1-diagnostics-green-20261208.log`. Health package dalam command
  terakhir tidak punya match regex (bukan klaim tes package penuh). Wiring
  headless memakai fixture SkipWhatsApp: HTTPloopback sementara, expected
  preflightfail/personamissing pada fixture, clean shutdown; bukan liveWA.
- Follow-up panic/alias sudah terarah GREEN: panic tercataterror lalu panic
  value identik tetap diteruskan, tidak tersimpan di ring/log; clock canonical
  saja offered, get_time_wib tetap registered/callable/schema-compatible.
  Tool truth assertions kini membedakan offered dengan forbidden-name list.
  Log `ai-wave1-diag-alias-green-20261208.log` mencakup tools/composer dan app
  actual alias execution. Catalog tetap77; offered clock berkurang satu.

### Rekonsiliasi review plan

- Review oracle menyebut lima blocker, tetapi menomori enam. Parent memakai
  keenam substansinya: gate W1 hanya membuktikan entry existing, bukan fitur
  masa depan; rollback transaksi migrasi berbeda dari rollback old binary;
  cakupan PDF harus eksplisit; konfirmasi perlu ledger assertion; asal/biaya
  summary dan storage references harus jelas; inventory-only bukan live tool.
- Plan di Project Knowledge sudah diperjelas: automatic PDF question scan
  maksimal50halaman dengan byte/text/context bounds existing dan coverage
  aktual; test halaman26/50 plus budget habis. Tidak meranking unseen pages
  atau mengklaim fullPDF bila baru sebagian diekstrak.
- W4 memakai ringkasan dari analisis/output existing yang sudah dihasilkan,
  bukan metadata yang diklaim melihat gambar atau callvision tersembunyi.
  Retensi mengikuti keputusan operator di bawah. Referensi disimpan terpisah dari catatan
  minimal bot_actions dengan migrasi berikutnya setelah writer reconcile.
- W5 confirmation: tahap sebelumnya difinalisasi menurut outcome sendiri;
  unconfirmed action belum punya childlease; tap sah satu childlease, duplicate
  tidak menambah; batal/expired tidak merefund kerja sukses atau replay.
- Old binary terhadap DB canonicalusage baru **tidak didukung**. Backup restore
  membutuhkan izin/reconciliation transaksi setelahbackup; additive schema dan
  mirror bukan bukti old-writer compatibility. No production migration saat ini.
- Seluruh12poin tetap ada; perbaikan plan ini bukan izin memperluas sembilan
  descriptor inventory-only atau mengklaim phase berikutnya telah selesai.

### Keputusan operator untuk W4/W6

- Coalescing tetap menagih tiap bubble pasif asli dengan klasifikasi harga
  existing, bukan satu trigger gabungan. Identitas/message ID, dedupe,
  reservation/finalization dan outcome tiap bubble harus bisa direkonsiliasi;
  satu eksekusi tool hanya satu biaya trigger aksi. Ini keputusan untuk perilaku
  baru, bukan perubahan historis atau tarif baru.
- Follow-up menyimpan ringkasan/referensi maksimal1jam/8hasil per chat+requester,
  tanpa arsip/salinan sementara bytes media lama. Ringkasan memakai output
  analisis yang sudah tersedia, bukan panggilan vision/OCR tersembunyi. Reprocess
  perlu sumber yang benar-benar masih tersedia; ringkasan bukan gambar asli.
- Dicatat di root AGENTS.md dan plan. Belum ada runtime retensi/coalescing yang
  diklaim selesai dari keputusan ini; expiry/forget, privacy dan ledger masih
  perlu dibuktikan pada wave masing-masing.

### Fetch dan PDF

- Go `internal/ai/tools/web_fetch.go`, `readability.go`, `ssrf.go` memiliki gateway
  extractor, readability gate, direct HTML fallback untuk konten tidak terbaca,
  turn cache/receipt terbatasi, IP pin saat dial dan redirect revalidation.
  V1 `services/ai/webTools.js:2146-2287` juga tidak direct-fallback pada gateway
  non-2xx. Recovery HTTP-error adalah improvement atas V1, bukan parity rusak.
- Tidak ada bukti browser fallback wajib untuk seluruh URL. Pertahankan SSRF,
  deadline, response bounds, cancel, private-address denial di semua fallback;
  jangan menambah browser/dependency/service tanpa kebutuhan teramati.
- PDF Go `internal/media/document/{pdf,extract}.go`,
  `internal/commands/document_cmds.go:208-299`: input15MiB, default25 halaman,
  explicit max50, ekstraksi50k karakter dan context30k. Page.Num asli tidak
  bergeser saat halaman kosong dilewati. Docask5, pdftext1 menurut biaya existing.
- V1 `services/document/pdfTools.js` juga belum retrieval. Pemilihan halaman
  berbasis pertanyaan adalah improvement; explicit range tetap authoritative,
  sitasi harus memakai halaman asli. Lexical ranking lokal lebih kecil daripada
  embedding service baru. Plan memilih automatic scan maksimal50halaman dengan
  budget ekstraksi/context existing dan coverage parsial eksplisit; belum
  diimplementasikan sebagai fitur pada checkpoint ini.

### Visual dan action-result context

- `internal/store/bot_actions.go` menyimpan chat,message,requester,command,kind,
  timestamp; detail sengaja kosong, TTL1jam dan max8 per chat+requester.
  `internal/app/bot_actions.go` hanya mencatat send sukses, bukan ambiguous.
- Current/quoted images bisa dianalisis, tetapi SQL conversation berisi teks;
  bytes gambar lama tidak diarsipkan. V1 `toolkit/ai/actionMemory.js` menyimpan
  lebih banyak query/title/URL; Go mengurangi content demi privacy, tercatat di
  `docs/ai-parity-inventory-20261130.md:266-270`.
- Perubahan retensi bukan menutup fitur dengan kalimat 'quote ulang': scope baru
  memang referensi hasil untuk follow-up dan konteks visual terbatas. Keputusan
  operator: ringkasan/referensi1jam/8hasil per chat+requester, tanpa bytes replay;
  field/forget dan availability tetap harus diwujudkan/dibuktikan pada W4.
  Jangan menebak nomor migrasi: baseline **v11**, W1 usage memakai v12 yang
  belum dioperasikan pada data produksi.
- Ringkasan tidak setara gambar asli. Tidak ada izin biaya provider tersembunyi,
  global media replay/cache, atau membocorkan hasil user lain.

### Personal, runtime dan config

- Go `personal_cmds.go` dan V1 `services/personal/{reminders,checklists}.js`
  one-shot relative reminders; absolute/recurrence/snooze adalah improvement.
  Absolute dapat memakai due_at existing; recurrence membutuhkan migrasi
  versioned serta occurrence idempotency, bukan parser-only.
- Kartu operator W2 memilih maksimal30kejadian/90hari; recovery paling banyak
  satu kejadian terlewat terbaru, Tunda15menit hanya occurrence itu. Tarif
  berulang diminta dibahas dahulu, bukan menyetujui notifikasi gratis atau biaya
  baru. Recurrence billing/runtime belum diimplementasikan; absolute/checklist
  tetap dapat dikerjakan dengan tarif existing.
- `personal_repo.go` owner-scoped, caps100 reminder/50 checklist, batch25,
  retry5, stale claim5menit. Jobs tick memakai janitor1menit. Jangan invent
  akurasi detik atau exactly-once delivery dari SQL claim saja.
- Tap pager sudah dirutekan sebagai command; item done/delete perlu inbound ID
  sampai efek/store dan credit, bukan test builder saja. Personal detail grup
  tetap dikirim DM, bukan bocor di grup.
- Scope debounce adalah **inbound bubble coalescing**, bukan output pacing.
  Lane menyarankan pacing sebagai interim, tetapi itu tidak memenuhi #7 dan
  tidak diterima sebagai pengganti. Per-chat FIFO/reset barrier dan setiap
  frame dedupe/identity/quote harus tetap benar; unit tagihan kini diputuskan
  per bubble pasif asli, bukan satu lease gabungan (lihat keputusan W4/W6).
- Snapshot/Update config sudah ada; AI tuning dan sejumlah setting dibaca live.
  Model/provider/env boot-captured tidak otomatis hot. Persona tidak diedit.
- Stats public sudah memory/uptime, ytdlpstatus owner queue/tool status dan
  health HTTP tersedia. #12 memerlukan owner-visible WA diagnostic yang bounded,
  redacted, read-only; numeric log saja bukan completion fitur.

## Referensi internet dan penerapannya

Diakses lewat search/fetch tools OpenChamber; bukan bukti gateway operator atau
perangkat mendukung semua fitur vendor.

1. [OpenAI function calling](https://developers.openai.com/api/docs/guides/function-calling):
   name/description/parameters adalah definisi fungsi di payload; hasil call
   dikaitkan call_id dan dikirim balik sebelum dependent step. Ini mendasari
   penghapusan deskripsi berulang di prompt, **bukan** izin mengaktifkan strict,
   tool_search atau parallel flags tanpa wire evidence gateway.
2. [AWS retries/idempotency](https://aws.amazon.com/builders-library/making-retries-safe-with-idempotent-APIs/):
   timeout bisa menyembunyikan side effect yang sudah terjadi; stable intent ID
   dan rekonsiliasi dibutuhkan. Tidak mengklaim external effect exactly-once
   hanya dari reservation idempotency.
3. [OWASP SSRF](https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html):
   connect hanya ke IP tervalidasi; destination policy berlaku juga retries dan
   fallback. Redirect harus ditolak atau divalidasi ulang tiap hop.
4. [Go net/http](https://pkg.go.dev/net/http#Client.CheckRedirect):
   CheckRedirect sebelum redirect dan deadline mencakup response/body.
5. [Poppler pdftotext](https://manpages.debian.org/trixie/poppler-utils/pdftotext.1.en.html):
   -f/-l memilih halaman dan form-feed memisahkan page; font rusak mungkin perlu
   OCR. Empty extraction bukan bukti OCR telah dilakukan.
6. [OpenAI vision](https://developers.openai.com/api/docs/guides/images-vision):
   image input berbiaya dan berbatas; angka vendor bukan harga credit operator.
7. [RFC5545 recurrence](https://datatracker.ietf.org/doc/html/rfc5545#section-3.3.10):
   timezone, interval, UNTIL/COUNT, tanggal invalid dan DST memerlukan semantik
   eksplisit. Tidak perlu menerapkan seluruh RRULE untuk bot ini.
8. [Kubernetes CronJobs](https://kubernetes.io/docs/concepts/workloads/controllers/cron-jobs/):
   missed-run deadline, overlap policy dan idempotency harus eksplisit; bukan
   alasan menyalin controller atau kebijakannya.
9. [Go context](https://pkg.go.dev/context): AfterFunc.stop tidak menunggu callback
   yang sudah mulai. Timer debounce harus join/cancel nyata sebelum shutdown.
10. [MDN Cache-Control](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Cache-Control):
    no-cache berbeda dari no-store; HTTP cache policy bukan consent retensi app.

## Bukti eksekusi parent (isolated)

Pinned executable `golang.org/toolchain@v0.0.1-go1.27.4.windows-amd64/bin/go.exe`,
GOTOOLCHAIN=local, GOMAXPROCS=8, -p4 -parallel4. Tests app memakai boot headless
terisolasi/HTTPloopback sementara; tidak ada boot service live atau socket WA.

- `go test -count=1 -p 4 -parallel 4 -timeout 3m -run
  'TestAIParityNested|TestAIParityCommandBridgeOwnerBypass|TestUsageError|TestLease|TestRefundReservation|TestReserveAndRefundFlow|TestCreditReserveCommitFlow|TestCreditRefundPartialAndFullIdempotent|TestInsufficientCreditsRejected'
  ./internal/credits ./internal/dispatch ./internal/store` — PASS tiga package.
  Log temp `ai-improvements-credit-baseline-20261208.log`. Bukan bukti seluruh
  jalur credit atau kondisi crash/recovery produksi.
- Tools/composer/PEL baseline focused PASS kecuali opt-in inventory80/66 stale.
  Log temp `ai-improvements-tools-baseline-20261208.log`.
- Test compact prompt awal **invalid RED**: helper memilih inline mention,
  bukan standalone heading (227byte, tiga missing-name failures). Diperbaiki di
  sesi fixer sama; tidak dipakai sebagai bukti defect production.
- RED sah: `TestToolCapabilitiesBlockOmitsProviderDescriptions`, real block370byte,
  tiga repeated-description failures, tidak ada missing-name failure.
  Log `ai-wave1-prompt-red-corrected-20261208.log`.
- GREEN sesudah satu baris composer berubah: test sama PASS, block266byte untuk
  tiga synthetic specs; seluruh nama tetap ada. Provider schema tidak diubah.
  Tool manifest/eligibility/strict args/terminal action, lyrics, diagnostics,
  honesty/guide, PEL planning-only focused PASS. Inventory JSON77 generated.
  Log `ai-wave1-prompt-green-20261208.log`.

Tidak mengklaim104byte fixture ini sebagai token/latency/performance produksi.
Full build/vet/format dan lint PASS. First shuffled fulltest exit1 karena5tes
fixture/inventory pada3package; sesudah test-only corrections parent reran semua
tes3package PASS dan memakai bukti43package unchanged. Reconciled46packages PASS,
2withouttests,4798test/subtest PASS,0remainingfailures,29SKIP; BUKAN second fullrun.
Log `ai-wave1-corrected-packages-20261208.jsonl`, summary+skip reasons
`ai-wave1-reconciled-evidence-20261208.json`. Finalformat/lint0issues/diffcheck PASS.
Opt-in command/tool inventory juga PASS terpisah dengan temp outputs154routes/
77tools (`ai-wave1-final-inventory-20261208.log`). Native media opt-ins, Poppler,
symlink/POSIX/helperonly skips bukan bukti native/live.
Linux/amd64 CGO0 crossbuild PASS, artifact ELF64 x86-64 no PT_INTERP/PT_DYNAMIC,
SHA256 `65a1cc43aab6c937ed032db2965bae6ded1b4b39771cd338e15c740e5e2a5913`;
`ai-wave1-linux-crossbuild-20261208.json`. No GCC/Clang/WSLdistro; Linux execution,
race, liveprovider/device dan productioncrash/recovery tetap blocked/unrun.
Seluruh lanes terminal; tidak ada commit/push/deploy/live migration. First D2
focusedfixture old-windowrefund gagal karena belumcommit dan expired oleh
nextreserve; diperbaiki untuk menguji committedrefund yang dimaksud, bukan
mengubah expiry production agar fixture hijau.

## Wave2 — scope berjalan setelah Wave1

V1 HEAD tetap `e368ae356a5617e95df90e0504532b4a91b7ea09` saat diperiksa ulang.
`services/personal/reminders.js:20-43` hanya menjumlahkan durasi relatif ke waktu
sekarang. Go sebelum perubahan (`internal/commands/personal_cmds.go:281-323`)
juga begitu. Waktu absolut WIB adalah improvement baru, bukan regresi port.
Input akan diselesaikan menjadi `due_at` existing dan memakai batas 30 detik–
365 hari serta target DM/lease yang sama, tanpa schema atau provider baru.

V1 `services/personal/checklists.js:93-127` mendukung nomor item untuk done dan
archive seluruh checklist, bukan picker item atau penghapusan satu item. Go
sebelum perubahan menyimpan posisi item dan memakai perintah teks serupa.
Picker native baru harus mempertahankan nomor posisi setelah delete, supaya
tombol lama tidak mengubah item lain. Item/list tetap owner-scoped, tanpa
pencocokan digit PN/LID. Get satu checklist harus owner-scoped langsung dan
menolak archived; completed boleh dibaca agar receipt tidak kehilangan detail.

Bukti yang disiapkan: parser dengan clock deterministik; store transaction +
reopen/stable IDs/no-change; ID dari payload outbound diproses ingest lalu
dispatcher dengan saldo, canonical usage dan ledger aktual. Satu send interaktif
berisi body dan navigasi; fallback teks hanya sebelum send, bukan sesudah outcome
ambigu. DM grup memakai acknowledgement generik tanpa judul/isi pribadi.
Seluruhnya masih implementasi berjalan, belum PASS. Seri/snooze dan penagihan
berulang menunggu keputusan operator; batas 30 kejadian/90 hari tetap berlaku.

### Checkpoint parsial W2

- Store checklist `GetChecklist`, `DeleteChecklistItem` dan no-change done
  tersimpan dari lane yang dua kali terhenti oleh penolakan akun provider.
  Sesudah terminal kedua, parent mengambil alih bagian itu, bukan membuat writer
  pengganti. Implementasi diperiksa sebelum dipakai; janji handoff bukan bukti.
- Delete satu item mempertahankan `position` asli; menghapus item terakhir
  mengarsipkan daftar, menghapus seluruh item yang belum done bisa menyelesaikan
  daftar dari item sisanya. Error/transaksi batal tidak menghilangkan item;
  no-change done tidak memperbarui done_at/updated_at. V1 service93-113 semula
  menulis ulang doneAt pada item yang sama; koreksi no-work menjaga tarif tetap
  tanpa membebankan sukses palsu. Tabel/schema/cap tidak berubah.
- Parent focused7test PASS0.102s, kemudian full `./internal/store ./internal/jobs`
  PASS2.799s/0.306s (Go1.27.4, GOMAXPROCS8, -p4/-parallel4). Evidence
  `ai-wave2-checklist-store-focused-20261208.log`, `ai-wave2-store-jobs-20261208.log`.
  Getter memakai read terpisah header/items seperti pola existing, bukan snapshot
  transaction tunggal; mutasi SQL tetap atomic. Tidak mengklaim concurrent view
  konsisten pada timestamp yang sama.
- Schema action reminder memakai field `duration` required64 existing untuk
  ekspresi relative/absolute WIB. Mapper existing sudah pass-through, tidak
  perlu API baru. Focused actions tests parent PASS0.016s, log
  `ai-wave2-action-schema-focused-20261208.log`.
- Parser awal belum meliputi contoh operator `besok jam 8 pagi`; ini kekurangan
  brief parent, bukan input baru operator. Same lane diperbaiki sebelum gate
  parser/end-to-end. Case-fold WIB/Besok/Jumat juga ditutup setelah source review.
  Bukan parser bahasa natural universal; grammar terikat ditulis di help/test.

### Keputusan lanjutan dan desain seri W2

Kartu tarif lanjutan disetujui: satu credit membuat seri (notifikasi dalam batas
seri termasuk, tanpa lease otomatis); Tunda/Selesai/Batal memakai harga remind1
untuk actual change, duplicate/no-change/invalid0. Trigger AI tetap terpisah dan
owner bypass sama. Ini menggantikan hold pembahasan tarif, bukan mengubah saldo
atau ledger historis. Root AGENTS dan plan diperbarui; todo pembahasan ditutup.

Oracle read-only menemukan satu produksi caller `SendFunc` lama dan fixture
retry/stale legacy yang harus tetap kompatibel. Parent memilih membuat semua
kejadian terbatas dalam satu transaksi saat create, lewat baris reminder existing
dan tabel seri/link version additivev13. Tidak perlu queue/timer/framework baru
atau pembentukan kejadian berikutnya setelah network call. Cap100pending/sending
mencakup seluruh kejadian yang dibuat, bukan hanya seri induk. Biaya create tetap
satu invocation, bukan satu biaya per baris.

Notifikasi baru membutuhkan data occurrence terstruktur untuk membuat tombol;
teks tidak diparse menjadi ID. Satu shared dispatcher pass melayani adapter legacy
dan sender terstruktur produksi. Version tap dan transport message ID berubah
saat snooze agar ID lama tidak menunda ulang/menyelesaikan generasi baru. Seri
tidak mengulang otomatis hasil kirim ambigu atau crash-inflight yang belum
terbukti; status unknown berbeda dari sent. Perilaku legacy retry tetap diuji
terpisah, bukan dianggap exactly-once karena message ID stabil.

Parser seri baru menerima `tiap/setiap hari jam 8 pagi` atau weekday seperti
`tiap jumat 19:30 3 kali`, batas akhir opsional `sampai YYYY-MM-DD` inklusif WIB.
Daftar waktu actual adalah sumber jumlah, maksimal30kejadian/90hari; waktu
pertama minimal30detik ke depan. Hanya daily/weekly fixed+7, bukan RRULE umum.
V1 services/personal/reminders.js20-43 tidak punya seri; ini improvement yang
diotorisasi, bukan klaim parity hilang. Implementasi dan gates masih berjalan.
