# Complete local benchmark coverage

Status: **WIP — inventory identified; new measurements not yet executed.**

This is a coverage denominator, not a claim that all commands are optimized.
The source inventory at Go `5c0d62b` has 153 canonical command routes. Aliases
share a handler but keep their typed-trigger credit rules. The frozen-router
inventory produced by the harness must reconcile this list before completion.

## Measurement boundaries

- **Local component:** real parser, policy, rendering, serialization or other
  in-process function; output checked against synthetic fixtures.
- **Isolated local IO:** real SQLite/files/config operations in fresh synthetic
  state; never operator data. Setup and operation are identified separately.
- **Native host tool:** actual local subprocess such as Poppler; versions and
  fixture sizes recorded. This is not provider/site/WhatsApp latency.
- **Mixed:** local preparation and response handling can be measured with a
  fake outbound boundary, explicitly labeled. This is not a live command run.
- **External boundary:** paid/provider requests, remote downloads, WhatsApp
  upload/group mutations and device interaction are not silently substituted
  with zero-cost mocks and called complete end-to-end benchmarks.

Registry lookup alone covers routing, **not the work of the handler**. A
successful test alone does not establish performance. Missing measurement is
an evidence gap, not proof that a feature is broken.

## Canonical command denominator

Each row groups commands sharing local components. New benchmark identities and
result references will be attached after implementation/readback. Registration
anchors are relative to `internal/commands/` unless otherwise stated.

| Registrar | Canonical commands | Local work and boundaries |
|---|---|---|
| `builtin.go` | menu, allmenu, menuall, setthumb, owner, about, profile, pricing, affinity, set, d | Menu/settings/identity/status formatting; config/profile/credits reads and writes; thumbnail download and WA revoke are external boundaries. |
| `ai_cmds.go` | rhin, resetaichat, txt2img, imageedit, aipreset, aiedit | Input/preset routing, prompt/context preparation, history/reset coordination; model/image-provider inference is external. |
| `maker_cmds.go` | s, soundsticker, swm, burik, smeme, qc, triggered | Real rendering, EXIF, image transforms, sound waveform and native encoding. Reuse old media measurements where code/input remain valid; measure new meme paths separately. |
| `downloader_cmds.go` | ytdlp, ytmp4, ytmp3, ytm4a, playvn, tiktok, facebookdl, instagramdl, pinterestdl | URL/platform/format planning, metadata and caption formatting, queue/process preparation; site fetch and WA delivery are external. |
| `download_extra_cmds.go` | mediafire, spotify, gitclone, ytdl, ytdlpstatus | URL/HTML/metadata parsing, archive/format planning and queue/status; remote fetch/subprocess site operations are separate boundaries. |
| `util_cmds.go` | ssweb, tourl, catbox, tmpfile, emojimix, gtts, lyrics, getviewonce | Payload/multipart/URL validation, lyrics normalization and wrapper selection; screenshot/upload/TTS/image providers and WA fetch/delivery are external. |
| `group_cmds.go` | group, setppgc, setname, setdesc, kick, promote, on, antilink, antibot, antitoxic, bancmd, unbancmd, setwelcome, tagall, listgc, infogc, closetime, leave, schedule, afk | Permissions, moderation policy, settings, target/schedule parsing and formatting; trusted metadata/WA mutations use explicit transport boundaries. |
| `group_extra_cmds.go` | getpp, getppgc, inviteinfo | Target/invite validation and formatting; profile/invite metadata retrieval is external. |
| `group_status_cmds.go` | upswgc | Status audience/payload preparation; WA delivery is external. |
| `game_cmds.go` | game | Catalog resolution, all embedded HTML assets and rich-HTML payload build; device gameplay/delivery is separate. |
| `personal_cmds.go` | remind, checklist | Parse/format, owner-scoped SQLite state, reminder/checklist jobs with captured fake send; WA delivery separate. |
| `memory_cmds.go` | memory | Owner-scoped facts and action-memory formatting/SQL operations. |
| `converter_cmds.go` | toimage, tomp4, webp2jpg, tomp3, textdoc | Input/format planning, text PDF builder and native conversion; existing valid converter data reused. |
| `document_cmds.go` | docinfo, pdftext, docask | PDF validation, ranges, page attribution, real Poppler extraction; docask model inference is external. |
| `custom_cmds.go` | setrespon, delrespon, listrespon, setcmd, delcmd | Quoted-proto validation, scoped response/media mappings and SQL; replay/send is a captured outbound boundary. |
| `audio_data_cmds.go` | setdata, getdata, deldata | Local data validation/persistence and payload preparation; WA download/send boundary. |
| `media_tools_cmds.go` | remini, enhance, vhd, removebg, objectdetection, img2prompt, whatmusic, transcribe, iqc, ngl, brat, bratv, pinkgreen | Input/response parsers and bounded media/payload preparation; provider work separate. iqc shared local quote pipeline reuses valid evidence. |
| `broadcast_cmds.go` | broadcast | Plan/target filtering, payload validation and bounded dispatch preparation; never broadcast to real chats in a benchmark. |
| `operator_extra_cmds.go` | cekapikey, update, reloadevents, getcmd, setpp, addowner, delowner, statistic, offline, online, addlinkgc, listlinkgc, masuk, reaction, hextorgba, getchid, rch | Local permissions, settings/catalog/statistic/color/channel parsing and formatting; no real credential check, update/restart/join or remote channel action. |
| `tts_cmds.go` | voice, elevenlabs | Voice aliases, text/argument/payload preparation; real TTS inference excluded from local timings. |
| `owner_cmds.go` | setplan, addcredit, setaffinity, affinitylist, resetcredit, listuser, banned, unbanned | Real isolated profile/credit/ban SQL and guarded formatting; no changes to operator balances. |
| `search_cmds.go` | pin, pinstik, gis, pinvid, animesearch, safebooru, danbooru, waifu, neko, openimg, pixiv, pixiv_nsfw | Result parsing/dedupe/captions, pagination/cache and delivery planning; search/download/provider/WA boundaries explicit. |
| `pack_cmds.go` | pack, packmeta | Per-chat cache, metadata, WebP validation and real native ZIP bundle construction; upload/native pack device rendering separate. |
| `badword_cmds.go` | blacklist, unblacklist, badword | Local policy and config persistence, guard matching. |
| `ai_output.go` | ai_choice, ai_continue | Token/choice validation, bounded output/pagination and preparation; provider continuation/send boundary. |
| `ai_confirm.go` | ai_confirm | Same-chat/sender-bound one-shot approval validation and guards; no real group mutation. |
| `payload_relay_cmds.go` | colong, colongplay | Bounded sender-scoped payload storage, validation and replay preparation; WA send boundary. |

Registration/wiring denominator: `internal/app/runtime.go:228-302`, including
owner/search/pack/moderation/AI outputs/confirmation/relay registrars outside
`RegisterAll`. Dynamic voice aliases use synthetic defaults, not live config.
Custom responses/media maps are database rows, not extra frozen-router routes.

## AI tool denominator

Source `internal/ai/actions/manifest.go` defines 76 action descriptors. The
production bridge offers 66 (`command_bridge_test.go` checks this), excludes
nine inventory-only actions and leaves `memory_save` to the native tool.

- URL action tools: `action_yt`, `action_tt`, `action_ig`, `action_fb`,
  `action_x`, `action_vm`, `action_dm`, `action_tw`, `action_rd`, `action_sc`.
- Other bridge tools: `action_text2img`, `action_removebg`, `action_tourl`,
  `action_transcribe`, `action_whatmusic`, `action_ssweb`,
  `action_objectdetection`, `action_docinfo`, `action_pdftext`,
  `action_img2prompt`, `action_remini`, `action_animesearch`, `action_textdoc`,
  `action_imageedit`, `action_videoenhance`, `action_docask`,
  `action_download_choice`, `action_download_platform_list`,
  `action_send_button`, `action_send_list`, `action_voice`, `action_voice_limit`,
  `action_remind`, `action_checklist`, `action_long_answer_delivery`,
  `action_image_source_chooser`, `action_pinterest`, `action_pinterestvideo`,
  `action_pinterestdl`, `action_googleimage`, `action_safebooru`,
  `action_danbooru`, `action_waifu`, `action_neko`, `action_openimg`,
  `action_pixiv_safe`, `action_pixiv_nsfw`, `action_sticker`,
  `action_soundsticker`, `action_smeme`, `action_convert_media`, `action_ytdlp`,
  `action_lyrics`, `action_menu`, `action_opengroup`, `action_closegroup`,
  `action_kick`, `action_promote`, `action_demote`, `action_grouplink`,
  `action_setdesc`, `action_setname`, `action_hidetag`, `action_add`,
  `action_toggle`, `action_resetlink`.
- Native tools: `web_search`, `web_fetch`, `time_current_time`, `get_time_wib`,
  `anime_manga_lookup`, `get_user_stats`, `get_group_info`, `get_user_info`,
  `get_group_stats`, `get_group_leaderboard`, `get_group_members`, `memory_save`,
  `anime_search`, plus `search_lyrics` when its backend exists.

Expected catalog with production-style backend wiring: **80** tools. The native
`checklist` is suppressed when `action_checklist` is offered. Eligibility reduces
the per-turn model-visible subset; the harness must distinguish catalog count
from that subset. Arguments/eligibility/local processing are measurable; the
bridged command's work maps to its command component, not a zero-cost backend.

## Shared runtime work

Outside command names: ingress normalization/unwrap/quote/reaction/URL parsing,
frozen routing, authorization/dedupe/credit finalization, scheduler FIFO/barriers,
config snapshots/atomic writes, SQL repositories, jobs, health serialization,
log redaction, AI input/context composition and provider request serialization.
These require their own result identities and checked state transitions.

## Existing evidence and outstanding gates

- Reused media dataset: `results/vps-20261203T131611Z/`, including
  `ladder-choice.log` for the newer animated ladder. Preserve original rows;
  do not mix earlier and later algorithms into one timing aggregate.
- New component measurements:
  `results/vps-local-20261203T175615Z-e6698a6d/accepted/`. This is a reconciled
  dataset, not a successful replay of the original driver: 22 package passes
  from the original run plus the focused PEL recovery; 237 retained Node rows
  plus 27 corrected mutation rows (88 scenarios × 3). Original failures and
  metadata remain alongside it; `reconciliation.json` records exclusions and
  hashes. Single-operation mutation timings are noisy, not microsecond rankings.
- The later requested QC crop changes its layout and glass geometry. Existing
  QC media timings describe the previous framing, not the new renderer. Other
  unchanged media/nonmedia evidence remains reusable. Device rendering and
  provider/WhatsApp latency are not established by these component measurements.
- The subsequent `.burik` v1 port supersedes historical `burik-level` and
  full-res `burik-512` components. Their raw rows are preserved as old behavior,
  not current command coverage/performance; new native functional tests cover
  the corrected FFmpeg routing/filter/output contract without timing claims.
- The 2026-12-04 static-encoder comparison (`ENCODER-COMPARE.md`) measures
  Sharp/libvips, cwebp, FFmpeg/libwebp and nativewebp on five stills. It is a
  component comparison, not a `.burik`, WhatsApp, or end-to-end command result.
- Node v1 VPS snapshot has no usable Git HEAD. Record hashes of the modules
  imported from that snapshot; local sibling HEAD is not its provenance.
- Complete means every inventory row has an actual local result reference or
  an explicit outside-local/blocked reason. It does **not** mean every command
  is faster than v1, globally optimal, or verified on a WhatsApp device.
- Final four local gaps measured in `owner-admin-final/`: `owner` contact-card,
  `banned`/`unbanned` SQL mutation handlers, and `setthumb`'s JPEG persistence
  (fake download). Accepted aggregate now has 331 Go cases × 3 samples.
  AI confirmation/continuation and one-shot relay handlers still have component
  seams, not end-to-end timing.
- `.menu rich` and `crawl` are operator exclusions, not pending features.
