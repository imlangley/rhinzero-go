# Re-review hasil AI parity — 2026-11-30

## Kesimpulan

**Belum sesuai dan belum layak dinyatakan full parity/release-ready.** Review ini
read-only terhadap runtime code; parent hanya membuat probe di approved temp dan
memperbarui dokumen. Ini pemeriksaan terarah, bukan klaim seluruh AI/v1 sudah
dibaca atau semua input/alias telah dieksekusi.

- Go HEAD: `ae79aaa58cb0310df2a6dadd0d4e4a8ae9936c1b`, branch
  `fix/settings-menu-viewonce-20261130`; perubahan runtime masih dirty.
- v1 read-only HEAD: `e368ae356a5617e95df90e0504532b4a91b7ea09`.
- Saat review dimulai, lane command AI
  `ses_dd5e0b2a0ffe01BhHgyF9swtOY` masih running. Hasil reset/`.rhin`/input/i2i
  belum diterima; parent tidak mengubah atau menguji package commands/app di
  bawah writer aktif. Build error lama bukan bukti kondisi build terbaru.
- Lane kemudian terminal; parent membaca `ai_cmds.go` dan `ai_parity_test.go`,
  mengulang focused commands/docask, lalu menjalankan full Windows gate. Build
  sudah pulih, tetapi handoff belum diterima sebagai closure seluruh scope:
  dua bug control baru terbukti dan coverage media/output masih terbatas.
- Crawl OUT dan menu rich OUT tetap keputusan operator, bukan gap pending.

## Temuan yang diverifikasi parent

### 1. P1 — Atribusi speaker grup hilang dari request provider

- Go `internal/ai/pel/engine.go:161-170` membangun history/current user message
  sebagai text mentah. `runDirect:208-212`, `runPEL:253-278` dan
  `synthesize:419` mengirim view itu tanpa atribusi. `attributedText:555-562`
  hanya dipakai saat compaction (`:507`).
- v1 `services/ai/rhinService.js:178-199` memberi sender name/tag pada user
  message grup; prompt juga memakai speaker snapshot (`:202-224`).
- Dampak: provider tidak bisa membedakan siapa menulis history grup; facts dan
  keputusan berpotensi dikaitkan kepada orang yang salah.
- Bukti: existing `TestAIParityGroupHistorySummaryAndCompactionProvenance`
  FAIL pada kedua subtest, `engine_parity_test.go:139`:
  `summary or speaker attribution absent from provider context`.
- Koreksi minimum: atribusi di request view berdasarkan SenderJID tepercaya,
  untuk current dan replay pada direct/planning/synthesis. SQL rows harus tetap
  raw dan retained sender/timestamp tidak berubah. Jangan melemahkan test.
- Ini regresi edit parent terakhir, bukan kesalahan lane command yang running.

### 2. P1/P2 — Sanitizer meloloskan thinking dan fenced tool protocol

- Go `internal/ai/pel/engine.go:676-707` memisahkan code spans sebelum membuang
  thinking. Jika `<think>...</think>` melintasi code fence, regex tidak lagi
  melihat satu envelope utuh; seluruh thinking lolos.
- Guard fenced handoff `:688` bergantung pada allowlist `knownToolRe:671` yang
  hanya berisi keluarga web/time/anime/lyrics. Fenced `tool_calls` untuk tool
  nyata `checklist` tetap dikirim sebagai text.
- v1 `services/ai/responseFormatting.js:274-298` membuang delimited thinking
  sebelum formatting; tool artifact stripping berada di `:216-234`.
- Bukti probe `TestReviewThinkingBlockSpansCode` FAIL (thinking envelope utuh
  tetap keluar); `TestReviewFencedToolCallOtherAdvertisedTool` FAIL (fenced
  `tool_calls` untuk `checklist` tetap keluar). Keduanya memakai data sintetis.
- Koreksi minimum: buang envelope thinking sebelum melindungi code yang sah;
  deteksi structured tool protocol tidak boleh bergantung hanya pada daftar
  nama web. Tetap preserve contoh code normal, jangan meniru filter v1 yang
  menghapus semua JSON hanya karena memiliki key `name`.

### 3. P1 — Halaman blokir dihitung sebagai PAGE READ

- Go `internal/ai/tools/web_fetch.go:330-337,399-443` hanya mengecek content
  non-empty. Fallback `:539-549` menerima hasil extract non-empty. Status
  success + content >=80 masuk PAGE READ di
  `internal/ai/composer/honesty.go:56-65`.
- v1 `services/ai/webTools.js:1768-1779,2184-2189` menolak browser challenge,
  captcha/login wall/shell/navigation junk dan mencoba fallback. Direct
  fallback juga mengecek response type dan main-content readability
  (`:1781-1798,1813-1824`).
- Bukti probe `TestReviewFetchBlockedPageIsNotEvidence` FAIL untuk single dan
  multi: content browser challenge/Cloudflare menjadi PAGE READ. Gateway dan
  direct-response seam seluruhnya lokal/sintetis; tidak mengakses situs live.
- Koreksi minimum: gate readability sebelum menandai gateway/fallback content
  usable; block page bukan evidence. Gunakan regresi negatif dan satu halaman
  artikel positif agar artikel yang membahas Cloudflare tidak salah ditolak.

### 4. P2 — Budget karakter tools sebenarnya budget bytes

- Go `internal/ai/tools/registry.go:265-274` bernama `truncateRunes` tetapi
  memakai `len(s)` dan byte offset. `web_fetch.go:485-504,623-633` serta
  `lyrics.go:59` memakai jalur itu. Cut rune-safe, tetapi unit limit salah.
- v1 budget memakai JS character/UTF-16 slicing; antara lain
  `services/lyrics.js:28` dan `services/ai/webTools.js:1608`.
- Bukti probe `TestReviewToolCharacterBudgetCJK` FAIL: limit12000 hanya
  mempertahankan **4000** karakter `界`.
- Koreksi minimum: sepakati unit yang cocok kontrak v1 (UTF-16 untuk parity),
  lalu gunakan unit yang sama untuk cap, reserve, excerpts, dan marker. Tetap
  pertahankan batas transport bytes secara terpisah. Tambahkan CJK/emoji test.

### 5. P2 — Search options ada, tetapi strategi/default intent v1 belum ada

- Go `internal/ai/tools/web_search.go:156-170` default ke `web` kecuali model
  mengisi search_type; `:262-301` satu request dan langsung error saat empty.
- v1 `services/ai/webTools.js:1567-1605` infer news/finance/locale dari intent;
  `:1976-2143` punya variants/retry/ranking/candidate hints.
- Bukti probe `TestReviewSearchFinanceDefaults` FAIL: `harga emas hari ini`
  default ke `web`, bukan `finance`. Targeted grep `internal/ai/**/*.go` tidak
  menemukan OSINT, country-heal/empty-retry atau candidate-pages implementation.
- Inventory lama mengatakan OSINT scoring/empty-retry sudah PEL-side. Itu
  salah: belum diimplementasikan, bukan cukup diserahkan ke prompt.
- Koreksi minimum: port intent defaults serta strategi bounded retry/candidate
  yang benar-benar ada di source; cancellation dan budget tidak dipotong.

### 6. P2 — Known `.rhin` control berubah menjadi chat bila ada quote/media

- Go `internal/commands/ai_cmds.go:256` hanya memanggil control handler bila
  `!aiHasMediaContext(env)`. `.rhin off` saat reply pesan menjadi AI text turn,
  bukan mematikan AI. Ini bukan hanya deviasi bare media-only `.rhin`.
- v1 `helpers/Events/ai.js:157-253` mencocokkan control token tanpa syarat
  tidak ada quoted/media context.
- Probe `TestReviewKnownControlWithQuoteNeverChats` FAIL: provider dipanggil1,
  override tidak tersimpan. Test existing known-controls hanya text-only.
- Koreksi minimum: known non-empty control selalu masuk control handler;
  pisahkan keputusan no-arg info/media-only Go sehingga tidak mengubah toggle.

### 7. P2 — `off-all` tidak mematikan chat yang memiliki override ON

- Go `internal/commands/ai_cmds.go:875-885` hanya menulis default config.
  Runtime `internal/app/runtime.go:1891-1899,1922` mendahulukan per-chat override.
- v1 `helpers/Events/ai.js:225-246` memperbarui default DAN existing
  preferences yang cocok scope group/private/all.
- Probe `TestReviewOffAllUpdatesExistingChatOverrides` FAIL: sesudah off-all,
  existing private override tetap true. Perilaku on-group/private/all sama-sama
  belum full v1 karena existing override tidak direkonsiliasi.
- Handoff designer sengaja menunda scan existing preferences, tetapi tidak ada
  bug v1 yang dibuktikan untuk membenarkan pengurangan ini. Label balasan
  `default` menghindari klaim palsu, bukan menutup parity gap.
- Koreksi minimum: implementasikan perubahan scope override yang diminta
  operator melalui store/config yang aman dan regression consumer nyata;
  jangan wipe data lain, jangan mengubah model/billing/retention/memory policy.

## Klaim reviewer yang tidak diterima

Finding awal bahwa empty XTERM env membuat lyrics backend tidak terkonfigurasi
ditarik dari laporan parent: reviewer berhenti di caller. Parent membaca
`internal/xterm/xterm.go:8-30`: resolver memakai public defaults bila env/config
kosong. Jadi jalur key-kosong yang diklaim tidak terbukti. Runtime memang memasang
callback non-nil, tetapi callback nyata itu memakai resolver existing; bukan
alasan menghapus `search_lyrics`. Tidak ada secret/operator config yang dibaca.

## Bukti yang masih valid dan batasnya

Parent menjalankan:

```powershell
go test ./internal/ai/pel -run 'TestAIParity|TestModelRouting|TestPELSearch|TestEmpty|TestTurnContext' -count=1
# FAIL 3.300s: group attribution regression; selected other tests did not fail
go test ./internal/ai/compaction -count=1
# PASS 0.012s
go test ./internal/ai/composer -run 'TestAdvertised|TestWebToolInstructionInvariants|TestEvidenceLevel' -count=1
# PASS 0.014s
go test ./internal/config -run 'TestAIParityInputEnvironment' -count=1
# PASS 0.009s
go test ./internal/ai/provider -run 'TestChatModel|TestTierRouting|TestFailover|TestNonFailable|TestVision|TestCompletion|TestProviderFailure|TestEditImageRoundTrip' -count=1
# PASS 35.267s: local model-chain/image payload/retry/cancellation wire checks
go test ./internal/ai/tools -run 'TestAnime|TestLyrics|TestTime|TestWebCrawlNotOffered|TestWebFetch|TestWebSearch|TestAvailableTools' -count=1
# PASS 0.038s; these existing tests did not cover the new negative probes
git diff --check
# clean
```

Parent probes live outside the repository; reproducible commands:

```powershell
go test -overlay '<local-evidence-dir>\ai-review-20261130-e37d34-overlay.json' ./internal/ai/pel -run '^TestReview' -count=1
# FAIL 0.014s: thinking-with-code and non-web fenced tool protocol
go test -overlay '<local-evidence-dir>\ai-review-20261130-e37d34-overlay.json' ./internal/ai/tools -run '^TestReview' -count=1
# FAIL 0.017s: single/multi browser challenge PAGE READ, CJK budget, finance default
```

`.docask` source sekarang memang memakai `Engine.RunTurn(ForceDirect:true)`
dengan chat-scoped history, summary, persistence dan tanpa tools. Tests baru
menutup arah itu dan diulang parent setelah lane command terminal. Long output
`.txt` >8000 rune adalah existing Go
deviation terhadap v1 `cht.reply` text; jangan menyebutnya v1 exact parity.

### Gate akhir setelah handoff command terminal

```powershell
go build ./internal/commands
# PASS
go test ./internal/commands -run 'TestResetAI|TestRhin|TestAI|TestDocAsk|TestDocument|TestPdfText|TestDocInfo' -count=1
# PASS 1.449s
go build ./...
# PASS (rerun explicit exit-code check)
go vet ./...
# PASS (rerun explicit exit-code check)
go test -count=1 -shuffle=on ./...
# FAIL: PEL group attribution; all other packages PASS
# PEL5.128s, app105.395s, commands28.861s, provider35.565s, tools0.501s
golangci-lint run
# FAIL 4 issues:
# engine_parity_test.go:168 gocritic ifElseChain
# anime_lookup.go:172 gocritic ifElseChain
# engine.go:688 staticcheck QF1001
# ai_cmds.go:446 unused imagePresent
go test -overlay '<local-evidence-dir>\ai-review-20261130-e37d34-overlay.json' ./internal/commands -run '^TestReview' -count=1
# FAIL 0.062s: known control with quote chats; off-all leaves existing ON override
```

All tracked+new Go files checked with `gofmt -l` (no formatting differences);
no broad-format edit. Commands probe pertama memakai nama type quote yang salah
oleh parent (`QuotedInfo`), diperbaiki menjadi existing `QuotedMessage` sebelum
rerun di atas; compile error probe bukan defect runtime.

## Full parity yang masih belum selesai

AI-to-command bridge, facts/action memory, buttons/list/source chooser/
long-answer/voice interfaces, native info/group stats/leaderboard, AniList
primary dan sebagian strategi/cache web masih open. Billing, memory consent,
retention, serta privileged/bulk delete policies belum dipilih otomatis.
Command lane terminal memberi hasil partial yang focused/full-tested, bukan
full parity. New sticker-input regression hanya mengecek provider dipanggil dan
messages tidak kosong; belum membuktikan actual ImageInputs. Current audio/PDF/
image-document dan sticker-edit EXIF/send-shape perlu focused coverage tersendiri
sebelum klaim seluruh input/output lane selesai.

Full build/vet/shuffled suite/lint terbaru dijalankan setelah seluruh writer
terminal; build/vet PASS tetapi tests/lint FAIL. Green Windows gate batch lama
tidak menutup regresi ini. Provider live, WhatsApp device, Linux runtime/race, commit/main/
push/deploy tidak diverifikasi/dijalankan pada review ini.

**Langkah berikut:** perbaiki P1 attribution/sanitizer/evidence, kemudian known
controls/scope overrides dan coverage lane command; bukan deploy dulu.
