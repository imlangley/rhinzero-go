# Downloader and media audit — 2026-12-05

Read-only research plus the fixes that evidence supported. Deployment and
device checks are recorded in `plans/PROGRESS.md`.

## Approved replacement policy — 2026-12-06 (implemented, deployed, device QA pending)

This section supersedes the historical 64/95/512 MiB policy below. These are
operator-selected safety/routing limits, not newly measured WhatsApp limits.

- Each downloaded file/document: **200,000,000 bytes (200 MB)** maximum.
  A 255,220,084-byte source remains rejected; no implicit 300 MB exception.
- Video: inline only up to **100,000,000 bytes (100 MB)** when the actual
  H.264/8-bit 4:2:0 video can be preserved. Larger files or unsupported codecs
  (including the operator's HEVC source) go as the original document.
- No full-video transcode, resolution reduction, or frame-rate reduction in
  the downloader. A compatible stream in another container can be remuxed;
  incompatible/malformed audio can be repaired without encoding video.
- Images/audio: preserve the existing **16 MiB (16,777,216 bytes)** inline
  safety cap. PNG stays PNG, including transparency; larger PNG is the original
  document, never JPEG. Bounded JPEG compression may fit a larger JPEG; failed
  or unavailable preparation sends the original document. Larger audio is a
  document, not a mislabeled voice note.
- Choose inline versus document **before sending**. A failed/ambiguous upload
  or send is not permission to replay the file as a document.
- Operator superseded streamed sending with **RAM payload sending**. Final
  video/documents use `Data`/whatsmeow `Upload`; CLI/FFmpeg temporary files and
  API staging may still exist. Batch galleries determine document eligibility
  before attempting an image/video carousel or album. The shared RAM admission
  bounds concurrent payloads; a 200 MB upload also has an encrypted copy.
- Fresh service readback before this change: MemoryMax 512 MiB, MemoryHigh
  400 MiB, MemoryCurrent 92,946,432 bytes; host MemAvailable 479,600 KiB.
  These are point-in-time values, not an RSS benchmark or a delivery guarantee.
  Service memory limits remain unchanged. RAM-vs-disk speed is unmeasured.
- MB is decimal for the new 200/100 MB limits; the unchanged image/audio limit
  is explicitly MiB. Exact byte limits are passed to downloader CLIs.

Baseline distinction: v1 `e368ae356a56` uses the default 150 MB in
`toolkit/downloaders/ytDlp.js:29` and
`helpers/Events/downloader/formatting.js:19-22`; its
`helpers/Events/downloader.js:393-430` dispatches the resolver's kind/document
choice. Go `7c78588` used a 95 MiB video cap and converted incompatible video
to H.264 before send. The replacement is a newly approved routing policy,
not a claim that every v1 feature or WhatsApp codec has been verified.

## WhatsApp media limits (points 3 and 6)

- The FAQ `453914586839706` numbers (video 100 MB/720p on fast connections,
  64 MB/480p on slow connections, documents 2 GB) are **app composer defaults**,
  not a protocol ceiling. The 16 MB image figure belongs to the iOS share
  extension FAQ `425247423114725`, not to every E2E image send.
- Meta Cloud API limits (image 5 MB, video 16 MB, document 100 MB) are a
  different product and do not govern a linked-device E2E bot.
- whatsmeow has no client-side byte cap. `Upload` sets `FileLength`, encrypts,
  and POSTs to `/mms/<type>/<token>`; the server is the only rejector. The
  proto has `FileLength`, `StreamingSidecar`, `Width`, `Height` and
  `ProcessedVideos`, but no "HD" boolean or size-bypass field.
- Dropping `StreamingSidecar` is known-bad: whatsmeow PR #1303 documents
  "Couldn't download" on iOS/Android for encrypted videos without it.
- **No legitimate inline-video/image bypass was found.** The delivery-preserving
  route for oversized files is `DocumentMessage` (2 GB, shows as a file). That
  is a product decision, not implemented as an automatic fallback.
- Local policy after this audit: video 64 MB, image download 64 MB and send
  16 MB after compression, audio/voice 16 MB, document/audio export **64 MB**
  (operator choice, down from v1's 150 MB). `maxFileMBFor` passes the same cap
  to yt-dlp/gallery-dl, so an oversized document is rejected before download.

## YouTube (point 4)

- On the VPS, yt-dlp `2026.11.23` extracts a control video with every tested
  client list, including the bot's `android,web,web_safari`; node solves the JS
  challenges (`[jsc:node] Solving JS challenges using node`). `ejs:github` made
  no difference because the installed build already has what it needs.
- The old `Sign in to confirm you're not a bot` failures are therefore not
  explained by a missing EJS component or a broken client list. They match
  per-video/IP flagging (yt-dlp issue #10128); the control works while specific
  links are challenged.
- Added the v1 parity override `YTDLP_YOUTUBE_CLIENT` (full extractor-args
  value, default `youtube:player_client=android,web,web_safari`). No default
  client change was made without a reproduced failing link.
- Not fixed locally: YouTube-side IP/account bans, PO-token generation,
  per-video age/membership gates, cookie rotation in the operator's browser.

## Facebook (point 11)

- `share/v` and `share/r` succeed; `share/p` and bare `share/<token>` failed.
- Root causes found on the VPS:
  - A bare `/share/<token>` was not expanded at all; gallery-dl reports
    `Unsupported URL` for the raw share URL.
  - `share/p` answers **200** (not a redirect) from the VPS. The page carries
    `<link rel="canonical">` pointing at the real group/post URL.
  - Facebook starts anonymous by policy, so gallery-dl hit
    `AuthRequired: You must be logged in`; that was classified as a generic
    subprocess failure, so the cookie-jar recovery never ran.
- Fixes:
  - expand every Facebook `/share/` path;
  - on a Facebook share page that answers 200, read at most 256 KiB, extract
    `rel=canonical`/`og:url`, require a Facebook host, re-validate the URL
    through the existing public-URL guard, then classify that canonical URL;
  - classify gallery-dl `AuthRequired`, `must be logged in` and
    `blocked by network security` as `ErrAccessChallenge` (and
    `No extractor` as `ErrUnsupportedURL`);
  - treat canonical `/groups/.../posts/...`, `/<id>/posts/...` and
    `/groups/.../permalink/...` URLs as gallery-primary, so the first local
    attempt is gallery-dl and the existing one-step challenge recovery can
    attach `facebook-cookies.txt`. Before this, the chain started on yt-dlp,
    switched to anonymous gallery-dl, and never evaluated the jar recovery for
    that second resolver.
- VPS evidence: gallery-dl with `facebook-cookies.txt` lists the media for
  both `/groups/.../posts/...` and `/groups/.../permalink/...`; without the jar
  it returns `AuthRequired`. The engine now retries gallery-dl once with that
  jar after the challenge.
- Content-gated posts still need valid cookies; a login wall cannot be fixed by
  URL handling alone.

## Reddit (point 11)

- `/r/<sub>/s/<token>` was not expanded. yt-dlp does not support that form
  (`unsupported`), and gallery-dl's redirect extractor is the only local
  handler; when Reddit answers `403 Blocked`, gallery-dl reports
  `You've been blocked by network security`.
- One observed failure burned the full **180 s** yt-dlp timeout, then skipped
  local recovery because `ErrTimeout` is deliberately non-recoverable.
- Fixes: expand `/r/<sub>/s/<token>` to its canonical `/comments/` URL when the
  HEAD succeeds, and classify the network-security block as a challenge so the
  proxy/jar recovery can run once.
- Not fixed locally: Reddit IP/network blocks. When the HEAD itself is 403,
  the canonical URL is unavailable and both resolvers still fail.

## X (point 5)

- The three supplied links all succeeded. Log detail: the two photo tweets
  spend one yt-dlp attempt first (`unsupported`/`no_media`) and then succeed
  with gallery-dl; the video tweet succeeds with yt-dlp at `240x320`.
- Locally, gallery-dl handles both the photo and video tweets and offers the
  video as MP4. Reordering X to gallery-first could remove the wasted attempt
  and improve video quality, but it changes caption metadata and has not been
  proven end-to-end; no reorder was made.

## SoundCloud and generic-brand M4A (follow-up)

- A SoundCloud HLS download produced a valid audio-only MP4/AAC with the
  generic `isom` brand. `sniffAudioType` treated every generic-brand `ftyp` as
  `video/mp4`, so the audio send was rejected with
  `wa: audio payload is "video/mp4", not audio`.
- `sniffAudioType` now walks `moov/trak/mdia/hdlr`: a file with an audio
  handler and no video handler is `audio/mp4`; a real `vide` track stays
  `video/mp4`; an unparseable file stays conservative. The real downloaded file
  has `moov/trak/mdia/hdlr:soun` and no `vide`, and a synthetic regression test
  covers both shapes.
- This is a container-label fix only: no re-encode, no quality loss.

## Sound stickers (point 8)

- 24 h logs: `.ss` 3/3 success, `.sa` 1/1 success, `.s` 1/1 success. No defect
  reproduced. The 180 s sound-transcode budget remains; the new stall watchdog
  only cuts a conversion that stops reporting progress.

## FFmpeg timeout (point 2)

- `runConvert` no longer applies `Runner.Timeout` as a 60 s wall clock. It
  parses `-progress pipe:1`; the watchdog cancels only after
  `convertNoProgressTimeout` (60 s) without `out_time`. A 30 min hard cap still
  stops a pathological runaway. `proctree.Configure` tree-kills the process and
  bounds `Wait` so inherited pipes cannot hold shutdown.
- Linux test binary on the VPS: stall canceled at **0.30 s**; a fake encoder
  that emitted progress for 0.52 s (longer than the 0.30 s test timeout)
  finished successfully. Source files that are already H.264/AAC still pass
  through without decoding.

## AI provider failures (point 10)

- Added `dispatch.FailureNote`: a handler can replace the generic
  `command X gagal diproses` prefix with one persona line while the dispatcher
  still appends the truthful refund sentence. The wrapped provider cause stays
  in `errors.Is/As` and the failure log, never in the user text.
- The `.rhin` provider path uses
  `otak gua lagi ga nyambung ke provider, coba lagi bentar ya.`
  Config errors keep the existing "API belum di set" usage hint.

## Large-video streaming (follow-up)

- The operator supplied a 4K TikTok (`@izuru.01/video/7678554244458368277`):
  2160×3840, H.264/AAC, ~255 MB. The old 64 MiB download cap and the
  `[]byte` send path could not handle it.
- One cap now applies from yt-dlp to send: **512 MiB** for video
  (`maxDownloadVideoBytes`, `app.maxSendVideoBytes`, `MaxConvertFileBytes`,
  `wa.maxStreamMediaBytes`). Documents stay at 64 MiB.
- Files above 64 MiB stay on disk. The send path probes the file, passes
  H.264/yuv420p/AAC through, converts only an incompatible codec file-to-file,
  repairs malformed audio by copying the video stream, then streams the result
  through `whatsmeow.Client.UploadReader`. `MediaSpec.FilePath` carries the
  path; `wa` validates regular file/size/MP4 header without reading the payload.
  `UploadReader` encrypts to a temp file and generates the video streaming
  sidecar; no 255 MB byte slice is held in RAM.
- Live harness against the exact URL as the service user: **255,220,084 bytes**,
  H.264/yuv420p 2160×3840 120 fps + AAC, pipeline **19.8 s**, pass-through (no
  transcode), first 5 s full decode PASS. The 512 MiB cap accepted it.
- Real `.tt` on the deployed bot: yt-dlp downloaded in 31.6 s, then WhatsApp
  rejected the upload with **HTTP 413** (`upload failed with status code 413`).
  The server ceiling is therefore below 255 MB; the FAQ's 100 MB figure is the
  likely bound but the exact threshold is still unmeasured.
- A second 90 MB 1080p link reached the large-file path but failed in the audio
  repair: `Input channel layout '2 channels (LFE+LFE2)' is not supported`. The
  file repair now uses the same
  `channelmap=map=0|1:channel_layout=stereo` filter as the in-memory repair.
  The operator retried it: **success**, 93.7 MiB (98,224,977 bytes),
  1440×1080 60 fps, 48.2 s command.
- The 80 MB 4K link is HEVC 10-bit 2160×3840 60 fps. The old CRF23 file
  conversion was already 108 MB and growing, so it would also have hit 413.
  File conversion now derives a bitrate cap from the duration with a 5% mux/
  audio reserve and targets **95 MiB**. Live harness on that link:
  **97,659,625 bytes (93.1 MiB)**, H.264/yuv420p 2160×3840 60 fps + AAC,
  pipeline **94.1 s**, streamed PASS.
- The 95 MiB cap is now the one value from yt-dlp (`--max-filesize 95M`) to
  send (`ffmpeg.MaxWhatsAppVideoBytes`, `commands.maxDownloadVideoBytes`,
  `app.maxSendVideoBytes`, `wa.maxStreamMediaBytes`). The 255 MB source is
  rejected before download instead of after a 30 s fetch and 413.
- `.ss` follow-up: the same period showed
  `320016 bytes exceeds the 320000 byte cap` — Opus pre-skip/padding decoded
  16 bytes past the 10 s window. The PCM is now clamped to exactly 320,000
  bytes after a small decode tolerance; no re-encode.

## Remaining, unverified

- Device playback of the source-resolution H.264 TikTok rendition.
- Reddit/Facebook success from the deployed service against the operator's
  exact links; the fixes are unit-tested but not yet exercised through WhatsApp.
- Large inline video/image above the app limits has no protocol bypass; only
  the document route preserves the bytes.
- YouTube per-link challenges remain external.
