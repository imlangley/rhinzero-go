# Kontrak port v1 → Go setelah pembacaan source

Baseline v1 `e368ae356a5617e95df90e0504532b4a91b7ea09`; target Go dirty
`5164dbf550d6bff6eb6f72db7361f876ca26d15d`. Ini spesifikasi/trace, **bukan izin
implementasi**, bukan all-parity claim, dan bukan deploy/start/migrasi DB.
Coverage file read dihitung ledger; acceptance berikut observable end-to-end.
Scope update 2026-11-26: operator mengecualikan `.upswownergc` dan semua AM dari
porting. Bagian AM dan referensi fitur tersebut di dokumen ini bersifat historis,
bukan backlog aktif; jangan lakukan riset atau implementasi lanjutan untuknya.

## Gerbang penyelesaian pemahaman

1. Seluruh tracked runtime source, tests/fixtures, template baseline dan docs
   relevan ber-hash mempunyai actual full reads + catatan. Biner font/image dan
   generated lockfile diinspeksi/klasifikasi terpisah, tidak punya fake ranges.
2. Handoff setiap lane terminal direkonsiliasi parent, terutama caller/guard/
   emit/output/refund/persistence/cleanup; inventory/hash saja bukan pemahaman.
3. Pisahkan intentional feature, source defect, dugaan incident, gap Go terbukti
   dan area Go belum dibandingkan. Dirty Go/recovery tidak ditimpa untuk parity.
4. Presentasikan kontrak+prioritas lalu **minta konfirmasi sebelum kode Go baru**.
   QA provider/device dan produksi memerlukan gerbang sendiri, tidak otomatis.

**Status final: gerbang pemahaman source COMPLETE, menunggu konfirmasi penerapan.**
Infra6generic+ZIP, locale, media39strict reread dan seluruh lane diterima parent;
oracle readiness terminal PASS. Ledger556fully-read/3inventoried adalah source
reading dengan3exception inspected;285tests/128948text lines,0partial/stale.
Tidak ada kode Go baru diterapkan; bukan Go parity/runtime/provider/device QA.

## Peta fitur dan acceptance

### A. Boot / transport / intake / normalisasi

Sources: index.js, connection17files, helpers/{client,utils,initialize,events},
eventHub/{registration,loader,media,dispatcher}, runtime/instancePaths/config.
Notes runtime-notes + runtime-tests-notes; strict received→guard→handler→send→
delivery outcome→credit/counter→dedupe, satu normalized message per event.

- Preserve session/account isolation, current PN/LID mapping, owner check live,
  wrapper unwrap, quoted identity fallback, manual prefix vs group mention,
  public/private/onlypc/onlygc/onlyjoingc, register/ban/cooldown/mute/bancmd.
- Tests must enter live runtime handler seam with actual initialization order,
  not preseed group=true; forged/expired/superseded action IDs rejected with
  existing member/owner/bot-admin permissions, cross-chat ID fallback scoped.
- Missing output/nil sender/provider/no-op handler isn't successful serving.
  ACK/store/readiness only intermediate evidence; fail visible/refund as contract.
- SQLite commit dan WhatsApp send bukan satu transaksi; crash-after-send bisa
  outcome unknown. Simpan correlation/message ID dan state pending/accepted/
  failed/unknown yang jujur, hindari blind resend/debit ulang. Jangan janji
  exactly-once delivery atau visible-on-device hanya dari SendMessage return.
- Outcome dibedakan media/text delivery dan effectful operation (misalnya
  group kick/IQ success). V1 kick sukses bisa tanpa teks; jangan refund/resend
  mutasi hanya karena no reply. Manual action beri receipt yang jujur, failure
  receipt setelah mutasi tidak membatalkan operasi yang sudah berhasil.
- One command registration per intended alias; immutable Go Router pattern
  reused (not port Node per-dispatch import/rebinding). Keep source hot-reload
  behavior requirement as equivalent explicit reload capability only if needed,
  not needless Go plugin system. Alias completeness checks use real registrars.
  `.reloadevents` tetap memberi hasil jujur: reload supported runtime settings/
  config, compiled command change needs rebuild/restart; don't toast code reload
  success without replacement. Source/global prototype conveniences use stdlib.

### B. Credits / profile / affinity / persistence

Sources toolkit/credit3, db2/usr/ownerIdentity, Events profile/affinity;
notes finance+features+reconciliation. WIB reset00:00/12:00, finite plans/
topup, reservation→commit/refund, lifetime counters distinct from quota.

- Owner provenance isn't digits across namespaces; unmapped LID fail closed.
  Nonowner status self-only; group AI must not expose plan/balance other users.
- Refund committed allowed; repeated full refund idempotent, commit refunded
  false; stale-window plan refund must not release new-window usage. Boolean
  write failure isn't success; reserve/commit/refund concurrency+DB failure tests.
- UI empty/wrong input→usage+full refund/no cmd count; provider/process failures
  carry cause and declared refund policy; partial delivery counts, no accidental
  second reservation during chained voice/download/AI commands.
- Read ledger requires durable SQLite transaction, rollback/invariants, merge
  Node-only collections/history/grants, no destructive schema reset. Migrators
  dry-run+isolated tests before named confirmed production apply.

### C. AI / PEL / tools / persona / multimodal

Sources services/ai/**, toolkit/ai/web, persona/**, interactive helpers;
notes ai/ai-deep/interactive/runtime-tests; jumlah/path persis ada di inventory.

- Current/quoted text/image/document/audio/video metadata ownership+bot quote
  attribution, chat+sender flow scope, group-local history/speakers, DM defaults.
- Preserve tools/format/role policy with actual offered+registered/provider gates,
  runtime owner eval/exec permanently closed. Unknown/malformed output doesn't
  dispatch privileged alias or falsely report done; model confidence not auth.
- Structured JSON+SSE, provider usage not chars estimate, empty/malformed reply
  visible fallback, cause/retry/backoff+model fallback, per-tool and **total**
  context deadline including fallback/P2, cancel propagates and joins.
- Evidence origin/status (nothing/search snippets/page read), bounded sources/
  result schemas, tool dedupe/budget, time WIB, AniList/Jikan/rate/breaker,
  group stats scopes. Prompt blocks guide model but don't prove truth; test
  controlled outputs plus authorized live answer QA separately.
- History before outbound, expired history resurrection, nontransactional
  compaction rewrite and finalize-before-write are defects not parity targets.
  Keep intentional persistent history with explicit session/compaction boundary.
- Locale en/id memiliki keyset sama, tetapi copy premium/lora/.set berbeda.
  Pertahankan fitur live dari registrasi+consumer, bukan katalog lama. Template
  soulbound999999 tidak dinormalisasi Infinity: Infinity hanya default ketika
  seluruh affinity_tiers absent; auto XP resolver selalu melewati soulbound.

### D. Interactive / reactions / delivery choice

Sources helpers/{interactive,reaction,inputSanitizer}, interactive helpers,
toolkit/ui/actionIds+nativeSelectList, answer delivery/ZIP/R2; notes interactive
and25interactive-tests, ui-deep. Reaction→target context→same normal guards/
credits→command, with failure reaction for inaccessible target not fake media.

- Preserve canonical emoji routes, quote sender/media provenance, current
  supported download URLs, source chooser/cancel/retry, arbitrary safe topic
  buttons/lists and followups. Cross-sender flow can't borrow pending action.
- AI long/code answer chat/file/cancel, structured files ZIP<=40/512KiB and
  safe relative paths, expiry/caller scope, signed private R2 or buffer fallback.
- Send state transitions after actual send outcome; no consume/deletion-before-
  deliver, no plaintext credentials in logs/action state beyond intended scope.
- Native list/buttons/carousel/rich payload require actual click/render QA;
  regex/source-string/proto roundtrip are not proof they appear in WhatsApp.

### E. Downloaders / platform classification / search

Sources Events/downloader, services format/media/player, toolkit/downloaders,
providers+Events/search; notes downloader+media/infra. Resolver contract URL/
query→platform+format→CLI/API→finished verified files→sequential/native output.

- `.tt` video vs photos/images/gallery, IG post/reel, Pinterest, yt audio/video/
  VN/both, Spotify/MediaFire/etc aliases, proxy/provider fallback and errors.
  No `gallery-dl --print` (disables download, official docs previously verified).
- Cookie explicit/env/registry/default existing paths; excluded session cookies
  by platform policy, fallback absence not proof all download failures cause.
- Bounds queue/time/bytes/stdout/dimensions/files/extensions/cleanup, no .part/
  zero body accepted; cancel process tree+wait, ownership temp, signed URL safe.
- Correct formats and **real codecs** for H264/Opus/device, not mime relabeling;
  carousel supported v1 path with per-item fallback avoiding duplicate slides
  after successful carousel then audio failure. Partial output reported/refund.
- Query sanitize/translate/provenance/paging preserving actual named subject,
  Pixiv referrer/OAuth/R18 filtering, local Pinterest vs remote API. Catalog
  availability isn't provider ready; missing key/error visible not empty success.

### F. Maker / converters / sound stickers / native packs

Sources Events maker/converter/ai/tools/tts/pack, toolkit/media+providers/R2;
notes media/ui/ai. Preserve plain+meme/watermark/quote/brat/emojimix/burik/
triggered, image edits/presets and document/voice aliases actual inventory.

- `.hd`/`.remini` gambar→enhancement image, tanpa input→usage tanpa debit;
  provider kosong/error→failed+refund, bukan nil success. V1 `.hd` cost1default
  vs `.remini`8 adalah alias defect; target harus satu biaya canonical8 dengan
  konfigurasi/kebijakan yang sama, bukan mempertahankan diskon alias tak sengaja.
- WebP dimension/animation/byte ladder+EXIF+video-first stream calibration,
  bounded retries/FFmpeg cleanup, exact source duration<=10s not always10s.
- Individual sound sticker audio Opus+waveform+duration, persisted WebP+audio,
  correct hash identity includes audio (v1 hashes onlyWebP, can overwrite audio).
  Restart/index-loss recovery must not silently erase sound state.
  Pinned Go proto already exposes StickerMessage_AudioMessage field26; use it,
  not new unknown-field wrapper or dependency. Sticker/audio own upload keys.
- Pack60/order/cover/tray/native sticker-pack, enabled/disabled not delete,
  history restore R2, partial unreadable members. **Native packs silent even
  for sound members** by v1 current contract; don't promise audio pack.
- V1 pool process-global; current Go per-chat pool is privacy divergence, not
  established parity. Preserve operator/user data and decide scope intentionally
  before data migration, not expose one chat's outputs without reviewed policy.
  Proposed default: retain Go per-chat for member packs, owner gallery may read
  all authorized buckets. Legacy entries missing trusted chat provenance stay
  preserved owner-only/unscoped, not guessed into chats or deleted. This scope
  is declared in implementation confirmation, production migration still gated.
- gtTS chunk timeout/status/cleanup and Elevenlabs voice list/cause/breaker;
  PDF limited ranges/text/context, parsed real PDF not fake MIME bytes; image
  sources and sticker-edit output correct kind+cleanup. Actual hardware QA.
- Voice nested emit memakai satu logical reservation/outcome; v1 `.voice`/
  direct voice2×8 vs `.tts`/`.vn`2×1default pada successful nested flow,
  provider-error normal reply bisa commit dua kali. Fix shared dispatch policy,
  jangan sekadar menambah alias biaya atau membuat billing wrapper baru.
- PDF explicit50-page count (not absolute page50), default first25; installed
  pdf-parse2.4.5 first+last inclusive verified. Giant first-page+separator text
  cap bug not parity; clamp exact label+text output with truthful truncation.
- Native pack ZIP+cover use SAME mediaKey but separate crypto domains; zapo1.12
  published source verified. Reuse existing byte/hash/crypto/upload machinery
  only after reading pinned transport seams; separate Go Upload calls generate
  different media keys, not automatically correct pack thumbnail encryption.

### G. Groups / schedules / owner config / custom automation

Sources Events group/owner/others, utils/stub/detector and config/UI;
notes features/runtime. All intended aliases traced (see per-handler notes).

- Admin+bot-admin/owner guards with modern participant shape PN/LID, role/
  invite/subject/photo/blacklist/tag/anti-moderation/welcome/leave, AFK, status.
- Once/weekly+daily zones WIB/WIT/WITA schedule consumers and durable state;
  string-hour arithmetic, dedupe-before-action, failed metadata cleanup are
  defects. Await group operations, report actual IQ outcomes; no nil success.
- Live config selective merge preserves operator edits+secrets, typed safe panel
  leaf edits, custom responses/media bindings/template storage, online/offline
  observer/rate states. Owner only data/backup/session/response mutations guards.
- Eval/exec and remote update remain closed; template help entries aren't
  permission to resurrect removed features. Manual deploy separate authorization.
- Shared user-target resolver bisa menerima group remoteJid; profile DB menolak
  group sebelum write. Ini bukan bukti saldo grup rusak. Reset caller saat ini
  tetap mengirim success setelah helper no-op/error; target invalid harus usage/
  failed jelas, tanpa kebocoran profile atau false reset receipt.

### H. Personal reminders / checklists / games

Sources services/personal/games and Events personal/games, features notes.
Reminder scoped owner, originated group but delivery DM, time30s..365d text500,
quota100active,5attempt; checklist50active/items50, item200/title120, all owner.
"Owner-scoped" here means requester's data, not bot-owner-only commands.
V1 dispatcher default1 applies personal aliases despite no local credit calls;
retain declared canonical success policy, usage/invalid input must not consume.

- Deltae368ae3: checklist create reply ID/count/title+first30items+remaining
  count, stored max50 unchanged. AI checklist only persistent/checkable request;
  display-only list plain text without DB row. Narrowed prompt not runtime
  intent enforcement; controlled model no-persistence case +formatter31item
  regression required. Existing draft-only sanitizer remains, no new framework.

- Durable pending→claim→sent with cancel/done races respected, stale sending
  recovery+failure no duplicate completed sends, worker stop join. Existing
  unguarded mark/release overwrites cancellation: don't copy.
- Six client-local game HTML aliases/inputs/play mechanics; no network
  multiplayer or score ledger in v1. Correct richHTML envelope+fallback and
  actual device interaction; don't invent server games architecture.

### I. Broadcast / AM / external inbox

Sources services/broadcast4 + AM10, infra Worker, Events wiring/owner;
notes features/infra/reconciliation. Separate stock AM from bot credits.

- Owner bc mode→target multipick→preview/dry-run→confirm(extra>50)→per-target
  outcomes/rate/delay/retry. Shared status link preview from quote without private
  context leakage; real group status verification; batch cap atomic globally.
- AM public/quota14d/stock/reservation15m, built-in vs own email, verified live
  license, grant ownership for login, owner overrides explicitly scoped. Keep
  prior grants on quota reset (waive, not delete), failed flow refund idempotent.
- CF DO strong per-email read/claim vs KV eventual mirror, secret header only,
  expiry/OOB/message identity; single-use relay consumes **after** successful
  authorized delivery, explicit path currently premature. Local mutex not
  global transaction, stock/finalize race tests required.
- AM providers contractual behavior only, provision/verify purchase not executed
  in understanding phase. Port legitimate integration with real provider
  authorization, not assume source hardcoded purchase defaults valid for user.

### J. Owner panel / observability / infra

Sources panel src6/public3/runtime adapters2/actions keys, observability3,
runbooks/scripts/templates; notes panel/infra/assets/ui/runtime.

- Owner network socket CIDR+token/cookie, HMAC scoped refs, validation/rate/
  confirmations, redaction, binary limits/static allowlist; actual implemented
  endpoints not mockup menus. Secondary session one saved/live+RAM gate/
  isolation/IPC/stop/restore; service doesn't auto revive Go because Node fails.
- UI bugs query hash/mask previews/user-ref thread/canCreate stale/stop success
  wording and modern admin field need root fix, accessibility focus trap/
  labels/reduced motion. Readiness isn't WA connected or completed delivery.
- Logs bounded/schema/no bodies/key/cookie/URL secret/PN-LID; correlation
  command/turn/queue/cleanup and actual boolean statuses. Timer/DB/background
  jobs joined before close. Backup consistency/private content explicit.
- Generated dependency lock parsed key pins, binary2 retained by use-site;
  setup scripts known destructive operations not run. Pin new Go protocol API
  verified against installed source/docs when implementation approved.

## Target-Go evidence recorded without edits

Parent read targeted current files: builtin1–85/160–234; registration test26;
runtime1–80; pack_cmds1–80; pack_transport1–85; pack_transport test1–75;
go.mod40. Grep internal exact soundsticker/AM/panel patterns and directory list.

- RegisterAll current includes missing threefamilies fixed earlier; targeted
  registration test confirms listed aliases when run (not rerun now). Real
  app wiring must be tested, not only registry helper existence.
- pack_transport explicitly sequential ordinary stickers not native pack;
  per-chat scope differs v1global. Installed+upstream pinned whatsmeowc88388f
  source checked: supported Upload MMS mapping lacks native pack thumbnail;
  custom MediaType alone insufficient. Lower-level integration needs reviewed
  implementation, not claim native impossible or automatic dependency upgrade.
- No soundsticker/AM/panel implementation located by targeted search; absence
  search not whole-Go audit, classify pending comparison not guaranteed all gap.
- Existing earlier build/test/lint reports remain historical; no Go gates run
  during v1 reading and no applied Go changes. Broader parity gap list requires
  read callers/tests/export/config of target before writing (next approved stage).

## Minimal staged implementation proposal (not started)

1. Shared delivery/credits/dedupe/cancellation/identity root fixes +4reported
   failures; reuse current Go services/adapters and focused ingress tests.
2. Existing command family parity (media/download/search/AI/group/personal/
   custom) plus true sound/native pack/carousel gaps proven target source.
3. Missing AM/panel/lifecycle surfaces and data-compatible migration; no extra
   mockup-only features. Per-surface tests+fake providers; repair caller chains.
4. Full headless gates; race detector when real compiler available; explicit
   authorized provider/device QA checklist before launch/cutover.
5. Production maintenance: name+confirm stop/backup/isolation/reconciliation/
   apply/start; preserve Node-only data/recovery work/rollback snapshots.

No deployment or production data edits are implied by implementation approval.

## First four symptom acceptance cases

1. **Tidak muncul:** registered alias→live intake→actual handler; menu/list/
   carousel/native pack payload roundtrip+fake transport first, lalu device
   visible/clickable separately. Rich render comment/proto alone insufficient.
2. **Tidak balas:** failed text sender/empty provider/invalid registry dispatch
   gets failed or usage outcome, full usage refund/no counters; successful fake
   transport records exactly intended text, ingress duplicates don't rerun work.
3. **Bug kosong:** `.hd` empty/current/quoted image cases; zero-byte image/audio/
   FFmpeg result and whitespace-only AI checked at shared output boundary;
   success contains nonempty verified kind, failure keeps useful cause+refund.
4. **Download selalu gagal:** cookies absent/expired, CLI missing, queue full,
   redirect blocked, timeout/partial files and TikTok video/photo/multi-image
   controlled resolver cases; no --print, no false success from metadata-only.
   Live upstream success/playback tested separately with operator-provided URLs.

Acceptance values/refund ratios follow existing Go credit policy and corrected
source contracts; no unilateral production balance/price/config migration.

## Confirmation scope

Operator diminta menyetujui **penerapan lokal staged1–3+headless gate4**;
langkah5produksi tidak ikut izin. Baca target callers/tests/config/exports
sebelum diff, preserve dirty/recovery, focused regressions untuk nontrivial logic.
Harga canonical hd/remini8 dan voice/tts/alias8 sekali, personal-success1;
usage/invalid full-refund/no-counter. Nilai current Go dibandingkan sebelum
perubahan agar selisih policy tidak silent; tidak ada saldo retroaktif diubah.
Member pool per-chat; legacy unscoped assets preserved owner-only, bukan delete
atau expose lintas-chat. AM entitlement/provider authorization tetap gate nyata,
full live-license validation tidak diganti success stub. Grants/history/stock
retention dan strict typed identity dipertahankan.

Tidak termasuk production migration, start/koneksi WA, deploy, commit atau push.
Provider/device QA dibuat checklist saja sampai operator mengizinkan eksekusi.
