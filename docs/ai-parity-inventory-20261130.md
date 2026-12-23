# AI parity inventory — 2026-11-30 (F0 finite source closure)

> Arsip. Keadaan 30 November 2026; beberapa file yang disebut, misalnya
> `internal/ai/bridge.go`, sudah tidak ada. Daftar alat AI yang berlaku ada di
> `internal/ai/actions/`.

READ-ONLY source inventory. Heads: Go `ae79aaa58cb0310df2a6dadd0d4e4a8ae9936c1b`, v1 `e368ae356a5617e95df90e0504532b4a91b7ea09`.
No percentages, no device claims. Every row is a source citation; unknown stays unknown.

The earlier failing review is retained in Git history at
`d8f82f5:docs/ai-parity-review-20261130.md`. Its group-attribution, thinking/fenced-output,
challenge PAGE READ, UTF-16 budget, finance intent and AI-control defects were
subsequently repaired; it is not the current status. Parent re-review also
repaired output click billing/semantic controls, platform→URL routing, PDF
context cap, fetch receipts/trusted-source forcing, confirmation/reset safety,
and anime recovery. See the newest checkpoint in `plans/PROGRESS.md` for exact
gate results; previous full Windows gates prove only their own tree.

Operator correction: crawl does not exist. `web_crawl`/`/web/crawl` is OUT,
not a pending parity gap; a v1 declaration does not prove provider availability.

Parent correction of this artifact's earlier counts (verified by enumerating the
object keys): `STATIC_TOOLS` has **39** keys, `URL_TOOL_RULES` has **10**
(`yt,tt,ig,fb,x,vm,dm,tw,rd,sc`), and `AI_RUNTIME_TOOLS` has22. The earlier
36/9 numbers were wrong. The old table's audit-status cells are reconciled in
§1 and the December1 per-source tables; they are not current missing-code claims.

## 0. Enumerator boundaries (reproduce with)

### Current implementation checkpoint (not full closure)

The historical rows below describe the audit baseline, not the newest dirty
tree. New executable source manifest: `internal/ai/actions/manifest.go`, with
schema/type validation in `catalog.go` and regression in `catalog_test.go`.
It contains 76 **declarations** (URL10 + runtime22 + static39 + special3 +
interactive2). `NotOffered` explicitly distinguishes declarations absent from
the common v1 offered union. A descriptor is not execution/delivery evidence.

Parent independently read v1 `services/ai/aiToolRegistry.js:114-583,670-794`
and `services/ai/aiRuntimeCommands.js:1-94` for this batch. Current Go has real
facts store v10, native consent-gated `memory_save`, DM facts prompt reader,
`.memory` inspect/forget controls, bot action store v9/success-send capture,
group/user info+stats callbacks, typed action tools and guarded inline nested
dispatcher. Parent runtime checklist end-to-end test passed: normalized
natural-language message -> model tool -> real checklist handler -> accepted
reply, one provider request, two distinct committed leases, redelivery no replay.
Output choices (buttons/list/chooser/download/long-answer) are registered as
free `ai_choice` or paid semantic `ai_continue` and wired; representatives are proven in
`internal/app/ai_bridge_family_test.go` (see §1 reconciliation below). Group
mutations now require a trusted user confirmation (D2) instead of model consent.

The older §5 recommendation to call `DispatchAdmitted` for a child is **unsafe
and superseded**: the child must not overwrite the parent's dedupe journal.
Actual `dispatch.ExecuteNested` reuses guard/lease handling without child
Acquire/Mark, preserves the real source message ID/quote/private media flags,
and marks the parent non-retryable after a child attempt. It does not enqueue
the same chat FIFO recursively.

Operator D6 now resolved: passive supported image/audio5, text1; explicit
`.rhin`1; outer AI + actual action trigger additive once per lease. No historic
ledger rewrite or release permission. Parent spot-check current passive pricing
tests PASS (including group/image, invalid input refund, explicit1, owner noop).

### F7 exact field/consumer map read by parent

All rows use `{cmd,msg,cfg}` in v1. Go exposes one structured `action_<key>`
function with the validated cfg fields flattened alongside optional `msg`; model
JSON never selects a sender/chat/role/cost or arbitrary route.

| Registry family | Exact cfg fields | Consumer / Go adaptation |
| --- | --- | --- |
| runtime general `text2img`, `textdoc` | `args`; image also `gen` | Fixed generation/text-document routes; gen must reach actual provider, not be silently ignored |
| image/audio/doc runtime | optional `args`; `pdftext` page range | Fixed route; trusted media gates from original current/quoted leaf |
| `imageedit` | `intent`, `confidence`, `prompt`, `gen` | `aiToolRegistry.js:163-173`; actual editor with image/sticker |
| `videoenhance` | empty | `:175-185`; existing video enhancement route |
| `docask` | `question`, `pages` | `:187-197`; range + question route, ForceDirect history-aware engine |
| `sticker`, `smeme`, `soundsticker` | `text` (plain sticker empty), `text`, empty | `:434-458`; exact media/sticker output, no model caption masquerade |
| `convert_media` | `to`, `from` | `:459-467`; destination enum maps allowlisted converter route |
| URL10 / `ytdlp` / `pinterestdl` | `url`, optional `type` | `:11-112,345-353,468-476`; parent requires exact URL in current/quoted source; download format chosen by actual Go command, not unused trailing argument |
| `remind` | `action:"add"`, `duration`, `text` | `:265-273`; `remind add duration|text`, owner-scoped DM reminder |
| `checklist` | `action:"add"`, `title`, `items[]` | `:274-282`; `checklist add title|items`, no duplicate native+bridge creation |
| `memory_save` | `facts:[{key,value}]` | `:283-291`; native consent gate, empty value removes, private exact owner only |
| image search sources | `query`; `image_source_chooser` adds `footer` | `:312-433`; fixed source route/query, model cannot add `--confirm` |
| `send_button` | `footer`, `buttons:[{displayText,id}]` | `:114-130`; max3 opaque, actor/chat-scoped choices; model id is semantic data, not an executable command |
| `send_list` | `buttonText`, `footer`, `title`, `sections:[{title,rows:[{title,description,id}]}]` | `:131-159`; same scoped click rules |
| `download_choice` / `download_platform_list` | same buttons/list fields with stable `download_mp4/download_mp3/cancel`, `platform_*` IDs | `:199-248`; runtime prepares actual source choices, never claims download before selection/delivery |
| `voice` / `voice_limit` | no cfg; spoken `msg` / fallback text | `:249-264`; `interactive.js:2315-2367` PTT, configured `ai_voice` default bella; actual sender breaker `toolkit/voiceCircuitBreaker.js:1-57` TTL5min, not a model-invented character limit |
| `long_answer_delivery` | `delivery:{offer,reason,title,offerText,fileName,files:[{path,content}]}` | `:292-311`; complete answer retained, Chat/File/ZIP path-safe bounded delivery, no silent truncation |
| `opengroup/closegroup/grouplink/resetlink` | empty | `:491-500,531-535,575-582`; fixed `group` subcommands |
| `kick/promote/demote/add` | `target`, kick optional `confirm` | `:501-530,554-562`; target hint only, resolve against actual mentions/quote, no LID digits inference, model cannot approve confirmation |
| `setname/setdesc` | `value` | `:536-545`; new guarded current-group routes+transport, no arbitrary group target |
| `hidetag` | no cfg, `msg` is content | `:546-553`; existing guarded mention sender |
| `toggle` | `feature`, `enabled` | `:563-574`; allowlisted group feature + live authorization |

Source common registry has runtime names only from `AI_TOOL_CONTEXT_REGISTRY`
(`:670-695`) and context assembly (`:738-794`); all22 declarations are **not**
automatically offered. `pinsticker/getchid/hextorgba/rgbatohex/profile/stats/
reactionmenu/infogc/afk` remain inventory-only in the current manifest. Static
`lyrics` is not picked by common v1 assembly; native `search_lyrics` is its
offered path, while Go `action_lyrics` is an existing-route superset. Do not use
declaration counts as parity percentages.

Remaining evidence closure: per-family live media/provider/device scenarios and
the final gate receipts. Choices, confirmations, AniList origin-filtered top,
and trusted web recovery/cache now have source, runtime and regression evidence;
historical missing rows must be read with the current reconciliation below.

```powershell
rg -n 'const (STATIC_TOOLS|URL_TOOL_RULES|INTERACTIVE_BUTTON_RULES|IMAGE_EDIT_TOOLS|VIDEO_EDIT_TOOLS|DOCUMENT_TOOLS|AI_TOOL_CONTEXT_REGISTRY)' services/ai/aiToolRegistry.js
rg -n 'output: \{ cmd:' services/ai/aiToolRegistry.js services/ai/aiRuntimeCommands.js
rg -n 'case "' helpers/interactive.js
rg -n 'export const .*TOOL|toolName === ' services/ai/webTools.js services/ai/animeTools.js services/ai/lyricsTool.js
rg -n 'Name: "' internal/commands
```

Denominator = keys actually returned by `buildAiAgentCommands` (`aiToolRegistry.js:738-794`) + native tool schemas + consumer switch branches. NOT a runtime execution count.

## 1. Effective offered union (v1 → Go)

Context registry `aiToolRegistry.js:670-695` (verbatim): general runtime `[text2img,textdoc]` static `[remind,checklist,memory_save]`; image runtime `[removebg,tourl,objectdetection,img2prompt,remini,animesearch]` static `[sticker]`; audio runtime `[transcribe,whatmusic,tourl]`; video runtime `[tourl]` static `[sticker,soundsticker]`; document runtime `[docinfo,pdftext,tourl]`; url runtime `[ssweb]` static `[download_choice,ytdlp,pinterestdl]`. Eligibility `getEligibleToolCategories:717-725`; `pdftext` dropped unless PDF present (`731-734`). Assembly `buildAiAgentCommands:738-794`: imageedit family iff image-edit media ctx (`739`), videoenhance iff video ctx (`740`), url tools iff url ctx (`741`), bot-admin group tools iff group+botAdmin+manager (`742-744`), document tools iff PDF (`745`), image-search family (`754`), interactive buttons (`114-159`).

| # | v1 key(s) (exact `output.cmd`) | gate | consumer | output effect | v1 cost | Go route | Go status |
|---|---|---|---|---|---|---|---|
| 1 | `imageedit` | image-edit ctx | interactive.js:2207 → aiResponseDispatch.js:496 | edited image send | 20 | ai_cmds.go:64 | route only, no bridge |
| 2 | `videoenhance`,`vhd`,`videohd`,`enhancevideo` | video ctx | :2232 | video send | 20 | media_tools_cmds.go:145 | route only |
| 3 | `docask` | PDF ctx | :2261 nested | text reply | 5 | document_cmds.go:56 | route only (see §4) |
| 4 | `text2img` | always (general) | :2579 → aiResponseDispatch.js:252 | image send | 35 | ai_cmds.go:60 | route only |
| 5 | `textdoc` | always | :2579 → Events/converter.js:236-... | PDF document (corrected from stale .txt claim) | 0 | converter_cmds.go:98 | route only |
| 6 | `remind`,`checklist` | always | :2259-2273 | ack text | 1 | personal_cmds.go:51-53 | route only |
| 7 | `memory_save` | always | :2274-2287 upsertUserFacts | silent + ack | 0 | — | **missing entirely** |
| 8 | `sticker` (+`s`,`stc`,… sticker ctx) | image ctx | :2150 → aiResponseDispatch.js:197-211 (rebinds `cht.cmd="s"`, recovers quoted media) | sticker send | 1 | maker_cmds.go:31-45 | route only |
| 9 | `smeme`,`stickermeme`,`stikermeme` | image ctx | :2154-2183 nested | sticker send | 1 | maker_cmds.go:45 | route only |
| 10 | `soundsticker` | video ctx | :2137-2149 nested | sound sticker | 1 | maker_cmds.go:36 | route only |
| 11 | `convert_media` | any media | :2184-2206 (innerCmd toimg/tomp4/tomp3/tovn/togif…) | converted media | 1-3 | converter_cmds.go to* | route only |
| 12 | `removebg`,`remini`,`enhance/hd`,`objectdetection`,`img2prompt` | image ctx | :2579 | image/text | 8/8/8/5/5 | media_tools_cmds.go:141-155 | route only |
| 13 | `transcribe`,`whatmusic` | audio ctx | :2579 | text | 5/5 | media_tools_cmds.go:155,153 | route only |
| 14 | `tourl` | media ctx | :2579 | link text | 2 | util_cmds.go:64-76 | route only |
| 15 | `ssweb` | url ctx | :2579 | screenshot image | 5 | operator_extra_cmds.go:222 | route only |
| 16 | `docinfo`,`pdftext` | doc ctx (pdftext PDF-only) | :2579 | text | 0/1 | document_cmds.go:52-54 | route only |
| 17 | `getchid` | always | :2579 | text | 0 | operator_extra_cmds.go:222 | route only |
| 18 | URL rules `yt,tt,ig,fb,x,vm,dm,tw,rd,sc` (reg:11-112, 10 keys) | matching domain in text | :2369-2394 dispatchAiDownloaderCommand | media send | table | downloader_cmds.go:179 | route only |
| 19 | `download_choice`,`download_platform_list` | url ctx / pending download | :2093-2135 → send_button/send_list | interactive list | 0 | — | **missing** |
| 20 | image search `image_source_chooser,pinterest,pinterestvideo,pinterestdl,googleimage,safebooru,danbooru,waifu,neko,openimg,pixiv_safe,pixiv_nsfw` (754) | image-intent | :2395 chooser / :2474-2543 | image/list | 1-5 | search_cmds.go:88-121 (no chooser) | route only; **chooser missing** |
| 21 | `lyrics` | always | :2484 | text | 1 | util_cmds.go:76 | route only |
| 22 | `ytdlp` | url ctx | :2579 | media | 4 | downloader_cmds.go:179 | route only |
| 23 | `voice` (+operator voice names), `voice_limit` | always | :2315-2367 | voice note (ptt) + failure fallback | 8 | tts_cmds.go:80-85 | route only; **voice_limit missing** |
| 24 | `long_answer_delivery` | long/code reply | :2601-2631 offer → Chat/File/ZIP | text or document/zip | 0 | — | **missing** |
| 25 | `menu` | always | :2252-2258 | menu send | 0 | builtin.go:254 | route only |
| 26 | `afk` | always | :2288-2293 | ack | 0 | group_cmds.go:100 | route only |
| 27 | `profile`,`stats`,`reactionmenu`,`infogc` | always | :2579 | text/menu | 0 | builtin.go:266, operator_extra_cmds.go:198 | route only |
| 28 | group admin `opengroup,closegroup,kick,promote,demote,setdesc,setname,confirm_kick,hidetag,add,toggle,resetlink,grouplink` (491-582) | group+botAdmin+manager (742-744) | :2544-2578 dispatchAiGroupAdminCommand (aiGroupAdminDispatch.js:23) | group mutation | 0 | group_cmds.go exists | route only, **no AI bridge** |
| 29 | `send_button`,`send_list` | model-driven | :2070-2135 | interactive | 0 | — | **missing** |
| 30 | `text` (plain reply) | always | :2601-2631 | chat text (partResponse split) | — | ai_cmds.go:312-331 | **ported** (split only) |

### §1 reconciliation against the current tree (updated2026-12-01)

The "route only / missing" cells above are the **audit baseline**, not the
current dirty tree. Current state, with the evidence that exists:

| §1# | Current state | Evidence / limit |
|---|---|---|
| 1,2,8,9,10,11,12,14,15,17,21,22 | Typed action catalog → validated request → guarded nested dispatcher wired. App family and full converter matrices plus command media/voice alias matrices prove actual effects/leases, not route presence alone. | `ai_bridge_family_test.go`, `ai_converter_action_matrix_test.go`, commands `ai_media_alias_matrix_test.go`; see boundary distinctions below, not every alias has an app-level model test. |
| 3,16 `docask`/`docinfo`/`pdftext` | Input now app-testable through per-instance Poppler Run seam; direct canonical/aliases and AI-child paths prove range/body/question/history/ForceDirect/outcomes. Production still fails closed if native dependency absent. | `TestAIParityDocumentActionMatrix`; native Poppler unverified, not hidden by the seam. |
| 4 `text2img` | Typed `gen` (size incl. 4K, seed, negative, prompt_extend, watermark, mode, thinking_mode) validated before HTTP and forwarded per request. | action catalog tests + bridge generation test. |
| 6 `remind`,`checklist` | Nested route tested; one effect, additive leases. | `internal/app/ai_bridge_family_test.go`, PEL terminal tests. |
| 7 `memory_save` | Implemented: native consent-gated write, DM-only facts prompt reader, `.memory` inspect/forget controls, zero-cost. | `internal/commands/memory_cmds.go` + app memory-consent tests. |
| 18 `ytdlp`/URL10 | Trusted current/quote source → real queue/plan/runner → fake CLI with valid encoded bytes → actual captured send and typed leases; cancellation/no-work/duplicate covered. | `TestAIParityDownloadActionMatrix`; native/live downloader success unverified, but app success is no longer no-work-only. |
| 19,20,23,24,29 output interfaces | Implemented in `internal/commands/ai_output.go`: buttons/list, source chooser, download/platform→next matching URL, voice + `voice_limit` breaker (5 min, chat+sender), long-answer Chat/File/ZIP. `ai_choice`0 and semantic `ai_continue`1, opaque scoped TTL/cap, single-use/siblings. Semantic `off` cannot toggle config. | commands tests + app native button/list round-trip, platform real downloader no-work/refund, replay/namespace boundaries PASS. Native downloader success and HP render unverified. |
| 25,26,27 | Existing routes; native info/stats/leaderboard privacy tests cover owner-not-member redaction. | earlier F8 lane + `internal/commands` tests. |
| 28 group admin | All AI group mutations offer Ya/Batal, never model self-consent. Click rechecks guards and kick/promote/demote membership against current trusted metadata; add retains immutable source-verified target. Opaque chat+actor tokens/cap, ambiguous send no retry. | Parent read final lane artifacts; app confirm/cancel/replay/admin downgrade/target no longer member and ambiguous-offer regressions. Full gate status in PROGRESS; device-unverified. |
| 30 plain text | Ported (split + honest terminal). | existing AI parity tests. |

What this reconciliation does **not** prove: WhatsApp-client rendering, live
provider responses, per-device voice/PTT, or that every one of the 76 manifest
declarations has its own runtime test. Declaration count is not a parity
percentage.

### Per-source/alias continuation (2026-12-01; full Windows gate PASS)

| Source / aliases | Actual path exercised | Evidence / boundary |
|---|---|---|
| `convert_media`: `mp4,video,gif,image,img,jpg,jpeg,png,audio,mp3,vn` | normalized inbound → offered model action → fixed actual converter trigger → source bytes → local codec/FFmpeg → captured output → SQL leases → duplicate redelivery | `TestAIParityConverterActionMatrix` PASS10.764s; image decode, MP4/GIF-play, MP3 MIME, OGG/Opus, quote/chat, output count and additive costs. WA send is fake; this is not HP rendering. |
| Consumer aliases `video,img,jpeg,vn`, `audio` | v1 `aiResponseDispatch.js:235-249` → Go schema + mapper | RED schema rejects4aliases and wrong `audio` trigger, now fixed; `TestAIParityConversionConsumerAliases` PASS. No new route or dependency. |
| Media aliases: `remini/hd`, `removebg/rbg/rmbg`, `objectdetection`, five `img2prompt` names, three transcription names, five music-identification names, four video-enhancement names | registered alias → real dispatcher/handler → fake lowest HTTP boundary → response parser → send evidence → committed typed-trigger lease → redelivery no replay | `TestAIParityMediaAliasDispatchMatrix` PASS; 23 aliases. This is dispatcher integration, not app model-path or live provider proof. |
| Voice default18 names + `voice/tts/vn/elevenlabs` | registered dynamic/meta alias → handler → fake relay fetch → ordinary audio (`ptt=false`) → one cost8 lease → no replay | `TestAIParityVoiceAliasDispatchMatrix` PASS; provider casing/text preserved. AI `action_voice` PTT is a different context, not proven by this ordinary-command matrix. |
| Converter typed aliases and `textdoc/todoc` | actual existing handler → local codec/FFmpeg or structural PDF writer | existing converter tests now execute `mp4/toaudio/mp3/todoc`, not registration alone. v1 textdoc actual handler writes PDF; no code change to substitute .txt. |

Doc/download and group matrices were read after terminal handoffs; parent
corrections went to the same sessions, not replacement writers. Current proof:

| Source | Actual path exercised | Evidence / boundary |
|---|---|---|
| `docinfo/fileinfo`, `pdftext/readpdf`, `docask/askpdf` and three AI actions | source PDF buffer → per-instance Poppler subprocess seam → real extractor/range logic → registered direct/AI-child route → output → ledger/history | `TestAIParityDocumentActionMatrix`: range2-3 excludes page1, exact staged bytes/question/body, ForceDirect no tools, persisted user/assistant, docask redelivery no work; no-text and real caller cancellation refund. Native Poppler is not installed. |
| URL10 + `ytdlp video/audio/mp3/vn`, `pinterestdl` | real queue → `PlanForURL` classification → real runner argv → fake CLI writes real FFmpeg media → real send shape → typed SQL leases | `TestAIParityDownloadActionMatrix`: Instagram `/p/` actually gallery/image, other cases match their selected CLI; exact bytes/quote/chat/MIME/PTT/ledger statuses/replay/caller cancellation. No live downloader or network. |
| group11mutations + read-only `grouplink` | offered tool → exactly one scoped offer → trusted click → guard+target recheck → actual fake transport/DB effect → child lease | `TestAIParityGroupActionMatrix`, `TestAIParityGroupNoWork*`; parent focused PASS17.751s. Nil transport/unknown sub previously false-success+counter, fixed shared UsageError. Native group API/device unverified. |

Parent combined document/download+URL runtime focused gate PASS29.704s;
commands/ingest seam+URL gate PASS0.158s/0.018s. Final reconciled Windows gate
PASS: build, vet, all-package shuffled suite (app235.743s/commands31.363s/
PEL5.421s/provider35.561s/tools0.761s/store5.718s/ingest3.138s), lint0issues,
gofmt525tracked+newGo files empty and diff-check clean. Exact receipt is in
the December1 PROGRESS checkpoint; this proves the offline test tree, not live
provider/native Poppler/downloader/device compatibility.

First combined full suite found an actual ingest performance regression
(5446ns/op35allocs >5000ns budget), with every other package PASS and build/vet/
lint green. Parent optimized streaming token iteration + skip non-domain words;
three unchanged-budget runs PASS2435/1772/2318ns with12allocs. Full rerun PASS.

### Source guard and URL reconciliation

- v1 `aiCommandSanitize.js:3-73` distinguishes draft-only personal commands and
  plain fake-success replies. Bridge now renders checklist/reminder drafts for
  explicit current-user draft text or `action:preview`, never mutates/takes child
  lease/re-enters synthesis. Native checklist uses runtime-authoritative typed
  text, even empty, not document/transcript context. Parent found that the first
  implementation applied this before the Context callback; real matched-frame
  RED→GREEN fixed the order. Plain refusal is sanitized before assistant history
  persistence, not only at send. Real terminal action output is untouched.
  `TestAIParityPersonalDraft*`, `TestAIParityFakeSuccess*` parent PASS14.830s;
  relevant PEL/actions/tools PASS0.049s/0.014s/0.060s.
- Source URL provenance `aiResponseDispatch.js:65-77` dropped **all** query fields,
  so the same `/watch` path could authorize a different `?v=` resource. Go now
  normalizes host case, query ordering and trailing slash/fragment, ignoring only
  YouTube `si/utm_*` share metadata; resource query/path case, scheme, port and
  `www` remain distinct. Regression RED4cases→PASS; real queue/ledger source
  acceptance and changed-video refusal proven. Fetch receipt/cache keys are
  unchanged and still retain case/query/www.
- Shared bounded `ingest.ExtractURLs` recognizes v1 fallback public TLD tokens,
  plus known `youtu.be/twitch.tv/dai.ly` exceptions absent from the v1 fallback
  TLD regex. Mixed explicit+bare URLs now work; this closes a proved v1 scanner
  inconsistency rather than claiming v1 regex supports every `.be/.tv/.ly` host.
  Current+quote tools, downloader, reaction, trusted-source forcing and output
  picker use the shared scanner. Bare pseudo-host/email/IP/credentials/FTP
  tokens are refused; absolute URLs still undergo the existing downstream SSRF
  validation. More bare domains can trigger bounded fetching: no live fetch test.
- `lyrics` exists in static declarations/policy but is not picked by v1 common
  assembly; native `search_lyrics` is its actual offered path. Go `action_lyrics`
  is a safe existing-route superset, not proof of v1 offered parity. `ytdlp` without
  URL is intentionally hidden in Go (v1 consumer would only ask for a URL).
- v1 group direct API callers add no command lease; only open/close emit
  cost0 `group`. Source-name cost lookup was a false comparison. Go D6 actual
  nested trigger adds1 for `hidetag` and `toggle`, other matrix child triggers0;
  no historical billing change. Common v1 offering requires manager+botAdmin,
  so consumer-only non-admin grouplink/self-kick is not a proved offered gap.

Policy sets `aiCommandPolicy.js:1-115`: MODEL_DRIVEN_SAFE (29 names), PUBLIC_AI (44), GROUP_MANAGER (2), GROUP_ADMIN (6), GROUP_ADMIN_ONLY (4), GROUP_MUTATION = union; permission check `isAiCommandAllowed` (aiToolRegistry.js:851-908) + offered-set gate (`interactive.js:620-624`).

## 2. Native tools (schema → executor → Go)

Allowlist `webTools.js:3706-3712`; caps search 5 / fetch 6 / anime 2 / lyrics 2 (:3697-3751, consts :71-72); executor `executeOneToolCall:1872-1910`.

| v1 tool | def | args/actions | Go |
|---|---|---|---|
| web_search | :173 | query + search_type/country/language/max_results/domains/time_range; person-OSINT :1976-2143; country heal :1924-1959 | `web_search.go` + `web_search_strategy.go` — option fields/model wiring, intent defaults, variants, public-person scoring, country heal and empty-retry implemented; provider-live-unverified |
| web_fetch | :253 | url **or urls[]** (1-8), format, max_characters, extract_depth, query (:1378-1430,:2204-2287); model WEB_FETCH_MODEL :2156 | `web_fetch.go` + per-turn cache/read receipts, case-sensitive path/query keys (fix v1 bug), one forced missing-source batch within budget. App current+quote trusted context actually wired; no model/history/document-derived sources. Fake gateway/runtime tests; Jikan semantic bridge outside page cache. |
| web_crawl | :296 | source declaration only; provider unavailable per operator | **OUT**, never offer/call/advertise |
| time_current_time | :366 | timezone/format | `time_tool.go` — IANA zones + v1 formats; `get_time_wib` kept as compat alias |
| get_group_info / get_user_info | :381/:393 | group ctx, wired interactive.js:1785-1892 | `group_context_tools.go` + app metadata callbacks; current requester's verified stanza PN/LID pair normalizes their own roster/admin entry without appending a second member. Foreign/missing frame and unverified targets remain denied; no digit inference. Device-discovered correction has real inbound regressions, not yet a device retest. |
| get_user_stats / get_group_stats / get_group_leaderboard | :408/:427/:440 | user_tag/metric/limit | Self reads the requester's profile (group: no credits), following actual `interactive.js:1736-1751`/`getSelfStats`, not the misleading declaration alone. Other targets expose bounded group-local counters only. `FlushGroupMemberStats` has no live caller, so group activity rows can be imported/stale; no complete/current group archive claim. |
| anime_manga_lookup | animeTools.js:869 | search/info/top/seasonal/characters/recommendations + origin/media_type/limit/filter :878-913; Jikan URL bridge :839-867; breaker :651-684 | AniList-primary actions/origin, action-preserving bounded Jikan fallback, cancellation intact, breaker3fail/90s and 429 Retry-After single retry clamp15s/default6s. Usage/adult declines do not trip breaker. Known adult flags and child target checked; Jikan recommendations without adult metadata are not claimed verified-safe. Parent focused PASS; no live schema proof. |
| search_lyrics | lyricsTool.js:7-24 | title; NOT FOUND → web fallback | `lyrics.go` — registered only with a real backend; app wires it to the existing `.lyrics` Termai lookup |

## 3. Billing trace (source-determined, feeds D6)

Outer AI reservation: `interactive.js:1705-1730` (passive 1, image/audio 5; commit :1694-1703, refund :2018/:2029). Nested command: `dispatchAiNestedCommand` :627-638 sets `cht.cmd=cmd; cht.aiCommand=true` then `ev.emit(cmd)` — the nested emit re-enters eventHub which reserves the nested command's own table cost (`eventHub/dispatcher.js:298,336`; cost `featureCosts.js:193-199`); outer reservation committed after emit (:632). **Both are charged additively**; owner pays 0 on both (`dispatcher.js:68-69`). `aiCommand` flag only suppresses the AI preamble (utils.js:72-81), not credit. Explicit `.rhin` is a toggle/info command (`ai.js:157-253`), never a chat turn.

## 4. Facts / actions / docask (full-region reads)

- `aiInput.js:1-10` imports; `:334-342` returns `recentBotActions` (scope `getActionMemoryScope`) + `userFacts` per sender. Consumed `promptBuilder.js:418,452-454`; blocks `[USER FACTS]` :189-197, `[RECENT BOT ACTIONS]` + usage rules :181-187.
- `userFacts.js:1-119`: MAX 10 facts / 20 incoming, key 24 / value 120 chars, prompt-marker strip :13, sensitive-key + phone + address rejection :29-75 (delete always allowed :101-104). Write: `memory_save` interactive.js:2274-2287.
- `actionMemory.js:1-85`: TTL default 1h (clamp 60s-24h), limit 8, field caps; read prunes expired + persists :44-49. Append sites (success-gated, read in-region): interactive.js:557-563; eventHub/dispatcher.js:354-368 (media_sent after commit); maker.js:231-241 (sticker_sent); pack.js:66-75; search.js:337-338.
- Go current seams: migration9 `bot_actions` stores successful chat-scoped bot-send metadata; migration10 `user_facts` stores explicit DM-self opt-in facts. `.memory` inspect/forget is registered. `user_profiles.extra_json` remains AI-interactive preferences, not the facts store. No implicit group facts capture or PN/LID inference.
- docask: v1 `tools.js:151-206` calls full `ai()` orchestrator (history id/groupId/chatId, `enableWebSearch:false`, `promptMode:"persona_runtime_guard"`) → model chain + history save apply; reply is chat text (:204). Current Go routes through `Engine.RunTurn` with `ForceDirect:true`: real history/summary, model routing and persistence, still no web tools; output is chat text ≤8000 runes (`.txt` only for longer answers). Deviation to note: the document prompt is persisted as the user history row like v1's `ai()`, so a large PDF adds that context to history.

## 5. Historical bridge proposal (superseded; no generic executor)

Model action contract (what arrives): `{ cmd, msg, cfg? }` JSON — normalize `normalizeAiCommand` interactive.js:2016-2019; sanitize per-command `aiCommandSanitize.js:33-43` (remind draft, checklist/remind cfg); validate against offered set (:620-624) + policy (:851-908); NSFW deny `shouldDenyNsfwAiImageDispatch` :640-642; admin hard-deny set :2024-2031.

The following proposed seam/child-journal advice is retained only as audit
history. The actual `actions.Request` + `ExecuteNested` implementation in §0/§1
supersedes it; never implement the proposed child `DispatchAdmitted` path.

Original proposed fields/signatures:

```go
// internal/ai/bridge.go
type ActionRequest struct { Cmd, Msg string; Cfg json.RawMessage }
type ActionDecision struct { Allowed bool; DenyMsg string; CommitOuter bool }
func (d *Deps) ExecuteAIAction(ctx context.Context, cc *dispatch.CommandContext,
    req ActionRequest, offered map[string]bool) (delivered bool, err error)
```

- Reuses existing `dispatch.Registry` lookup + `RouteSpec` guards; constructs a child `ingest.Envelope{Command: req.Cmd, RawArgs: argsFromCfg(req)}` and calls the same `DispatchAdmitted` path the runtime uses, with a `aiCommand`-equivalent context marker (v1 `cht.aiCommand`) for preamble suppression.
- Historical lease proposal: superseded by resolved D6, outer AI + actual
  nested trigger leases, once each; never use this old single-lease alternative.
- Smallest safe batch (nonprivileged, output-complete): `text2img, sticker, transcribe, whatmusic, lyrics, remind, checklist, tourl, docask, pdftext, convert_media, voice` — each already has a Go route + bounded media send; bridge only adds normalize→validate→dispatch→commit/refund.
- Privileged batch (needs confirmation policy, D2): group admin set + `memory_save` + downloader NSFW set.
- Historical scope: `.menu rich` remains OUT (operator decision 2026-11-28).
  Image-source chooser/interactive buttons were subsequently implemented under
  D5; they are not deferred or removed from the current target.

## 6. D-mapping (corrected)

D1 reset scope/guard · D2 command policy/bridge enable · D3 facts/action-memory consent+scope · D4 models/defaults (operator fixed: `ai-chat-combo`/`fast-combo`/`chat-fallback-combo`, all vision-capable; `IMAGE_EDIT_MODEL=ag/gemini-3.1-flash-image` for generate/edit only — never send image analysis there; v1 vision role is optional override `VISION_MODEL||AI_MODEL`, chatClient.js:24-36; Go `TierVision` label proves nothing without wire test) · D5 delivery/output interfaces · D6 passive multimodal + nested-lease billing (source answer exists: additive §3; rate choice = operator) · D7 retention/compaction · D8 usage telemetry.

## 7. Latest handoff reconciliation

- Commands/input/i2i, model/provider, history/compaction, memory/action provenance,
  output choices and web/anime lanes have been read and regression-tested by the
  parent. Findings from the last review were sent back to the same terminal
  sessions, then reconciled again; completion events alone were not accepted.
- The final shuffled repo gate initially exposed a race in the stopped-scheduler
  regression: it released the worker before observing shutdown. The test now
  observes scheduler cancellation first, and passed 20 focused iterations. Four
  lint findings were also repaired. See `plans/PROGRESS.md` for final rerun receipts.
- This records tested artifacts, not proof of every provider/alias/client behavior.
- December1 continuation: all three new lanes and same-session corrections were
  read and reconciled; full Windows rerun PASS after fixing ingest allocations.
  Parent also caught and fixed runtime Context ordering via an actual matched
  source regression. Final optimized Linux cross-build is ELF64LE/x86-64 without
  PT_INTERP/PT_DYNAMIC; it was not executed. No release or production mutation.

## 8. Unverified scope

December1 corrective batch: a device report proved the prior group self-stats
membership check wrong for a PN sender with a LID roster. Self/profile and the
current viewer's info/group callbacks now have actual inbound/PEL/store
regressions with the trusted stanza pair. Opposite-namespace identities for
other members remain unverified without a trusted mapping; group-local
aggregation is still not wired, so existing counters are not a current census.
These are explicit implementation limits, not evidence that every tool works.

Runtime tests here use synthetic envelopes/temp DBs/fake providers and transport,
not production. No live config/.env access, provider calls or WA device execution.
Per-alias/provider/device completeness remains unverified; declaration counts,
proto serialization, fake gateway multi-URL and decoder tests do not prove it.
Linux runtime/race are blocked locally; cross-build format/linkage is checked
separately and the resulting binary is not run.
