# TikTok MP4 forensic check — 5 December 2026

## Scope and conclusion

Latest policy/evidence update: see **7 December: original-document policy and
high-specificity detection** below. Earlier production choices in
this document are dated history, not a universal HEVC compatibility verdict.

Operator URL: `https://vt.tiktok.com/ZSsbd431Q/`.
Source checkout `main` at `94b683d`; production was not changed in this pass.
The operator confirmed the deployed H.264 fallback plays. That demonstrates a
working fallback, **not** that HEVC is inherently unsupported by WhatsApp.

The exact downloaded file has demonstrable AAC configuration anomalies and
inconsistent video timing declarations. It does **not** have the supplied Haze
example's duplicate audio tracks, appended silent frames, timescale or mdat
layout. Attribution to an intentional upload trick is not established.

## Acquisition and evidence

- Downloaded through the installed VPS yt-dlp, service user, same format selector
  as the bot: `b[height<=720]/bv*[height<=720]+ba/best[height<=720]/best`.
  Direct transport, private copy of the scoped TikTok jar, no retry/playlist.
  A fallback selector can exceed 720px; actual source is 1080×1080.
- Cookie master SHA-256 equal before/after; private copy removed. No cookie,
  signed URL, chat ID, message body, or credentials in this report.
- Source: **7,737,727 bytes**, SHA-256
  `a2ca081c6f0a379b7d8c61874bbfbe8971985045a33acfab0b718a3ffdd2bcb4`.
- ffprobe packet SHA-256, MP4 box/sample tables, HEVC trace_headers, AAC bit
  parsing, strict per-stream FFmpeg decode (`-xerror`) and controlled remuxes.
  Parser self-checks: valid free box, truncated extent rejection, AAC ASC1190.
- Linux/VPS and local Windows FFmpeg both decode source video, both fail source
  audio with `Input channel layout '2 channels (LFE+LFE2)' is not supported`.
  Both decode audio-repaired HEVC and the timing-clean HEVC controls.
- VPS FFmpeg: `n9.1-7-gb19b76de55-20261203`; local Windows FFmpeg9.1 essentials.
  Eight source/control MP4s were copied locally and SHA-256 verified; nine
  reports/script files archived to `reports.tar.gz` with matching remote/local
  SHA-256. The invocation-owned VPS forensic directory was then removed.
- Local retained media:
  `C:\Users\Rhin\AppData\Local\Temp\opencode\tiktok-forensics-20261205\`.
  Structured reports/script are under the approved OpenCode temp directory as
  `tt-mp4-*-result.json` and `tiktok_mp4_forensics.py`. No WA test sends.

## Actual MP4 and elementary streams

Top-level boxes (offset/size in bytes):

| Box | Offset | Size |
| --- | ---: | ---: |
| ftyp | 0 | 24 |
| free | 24 | 7,280 |
| mdat | 7,304 | 7,723,043 |
| moov | 7,730,347 | 7,380 |

- Brands `isom`/`mp41`; active movie timescale **57,600**, duration766080/57600
  = **13.3 s**. No active edit lists (`elst`).
- Video: HEVC Main, `hvc1`, level_idc123 (Level4.1), 8-bit yuv420p,
  **1080×1080**, **798 packets**, 7 keyframes, MP4 timestamps **60fps**.
  `stts`: 798 ×960 ticks with track timescale57600.
- Audio: AAC-LC, 48kHz, **623 packets** ×1024 samples = **13.290667 s**.
  MP4 sample description and ASC `11 90` declare stereo/channel_configuration2.
- No packet outside mdat, no overlapping packet ranges within either track, no
  decreasing DTS or zero-duration packets. All HEVC packet NAL extents valid.
- Video NALs: 798 prefix-SEI (type39), 7 IDR (type19), 791 TRAIL_R (type1).
  SEI contains buffering period (7) and picture timing (798), not a Haze/x264
  user-data marker. All 798 VCL frame hashes are distinct, not duplicate pairs.
- Handler/encoder tags: `MediabunnyVideoHandler`, `MediabunnySoundHandler`,
  video encoder `Mediabunny`. A tag does not establish who edited the file.

The `free` payload contains an inactive old movie header and two track boxes.
Its sample tables (`stsd/stts/stsz/stsc/stco/stss` where present) are byte-identical
to the active moov tables. These are ignored bytes, **not two additional active
audio tracks**. This suggests container rewriting, but neither intent nor the
program responsible is proven.

## Defect 1 — AAC changes layout in the final four packets

Audio packet ordinals **619–622 zero-based** (620–623 one-based), at
**13.205333–13.269333 s**, begin with an in-band Program Config Element (PCE).
The first619 packets instead begin with a Channel Pair Element.

Repeated PCE prefix: `a0 98 00 40 01 28 00`:

- AAC-LC / 48kHz;
- num_front=0, num_side=0, num_back=0;
- **num_lfe=2**, tags2 and5;
- zero comment bytes; next element ID3 (LFE).

Thus the stream changes from stereo to two LFE channels at its tail, contradicting
the MP4/ASC stereo declaration. FFmpeg's layout error is reproducible and is not
a HEVC video decode failure. More precisely, FFmpeg fails its automatic audio
layout conversion/filter setup; this is not proof the AAC compressed samples
cannot decode. Explicit index-based stereo channel mapping decodes the entire
audio track. Whether the unusual PCE was intentional is unknown.

Diagnostic-only control replaced **only** those four AAC payloads with the
known six-byte stereo silence `21 10 04 60 8c 1c` and remuxed HEVC unchanged:
**798/798 video packets and first619/623 audio packets remained identical**;
both tracks decode. No new audio packets were appended. This is a controlled
proof of the failing AAC tail, not a production fix (it discards ~85ms of tail
audio), and no WhatsApp playback claim is made for it.

## Anomaly 2 — container vs HEVC timing declarations

MP4 assigns 798 distinct frames over13.3s (**60fps**). HEVC VPS and SPS/VUI
instead contain num_units_in_tick=1, time_scale=30; HRD fixed_pic_rate_general=1,
elemental_duration_in_tc_minus1=0. These headers describe a different timing
cadence from the MP4. FFmpeg follows the container and decodes successfully.
This is a concrete metadata inconsistency and a candidate for stricter decoder
problems, **not proof of the remaining WhatsApp playback cause**.

## Controlled comparisons — no video re-encode

| Control | Bytes | Packet evidence | Decode |
| --- | ---: | --- | --- |
| Source | 7,737,727 | 798 video /623 audio | Video PASS; audio FAIL |
| Faststart remux/copy | 7,739,543 | 798/798 video +623/623 audio hashes/timing identical | Same audio FAIL |
| Existing audio repair | 7,633,395 | 798/798 video identical; AAC re-encoded to624 packets | Both PASS |
| Repair + timing-only | 7,633,395 | 798/798 video packet payloads +624/624 repaired audio identical; VPS/SPS extradata rewritten | Both PASS |
| Repair + clean timing/SEI/container | 7,620,380 | **798/798 VCL pictures identical**, repaired AAC identical | Both PASS |

The last control sets VPS/VUI tick_rate60, num_ticks_poc_diff_one1, removes SEI39/40,
sets movie timescale1000 and faststart. HEVC remains HEVC: no picture encoding.
It changes several metadata variables, so a successful future device test would
not by itself distinguish them. Separate timing-only/SEI-only controls retained.

Retained `hevc-timing-clean.mp4` SHA-256:
`20f10a8591097ce0a013ea34131bc578e392f6f64c5f9b8b8bd161d6ed65ba51`.

## Supplied Haze example vs this download

The example described a ~63MB, ~21s file with385 video packets, duplicated audio
track and17 appended silent AAC packets. This download is7.74MB/13.3s with798
video and623 audio packets, one active audio track, no six-byte silence packets,
no second110-byte mdat, no Haze tag, and movie timescale57600 rather than1000.
It is **not that same structural signature**. TikTok/CDN may serve a processed
rendition; without the pre-upload original, its upload history remains unknown.

## Device result and final production choice

The operator tested the HEVC metadata-repair build on the actual phone:
WhatsApp still reported “Video ini tidak tersedia karena file video bermasalah.”
That rejects that repaired rendition as a working path for this client. It
does not establish that the client rejects HEVC generally; the two successful
HEVC controls confirmed on 6 December below disprove that broader conclusion.
The metadata anomalies remain real, but those changes were not sufficient.

No H.264 rendition is available upstream for this URL: yt-dlp exposes only
`play mp4 1080x1080` labelled h264 while the actual bytes are HEVC; no-cookie
extraction fails10231; gallery-dl also returns HEVC. The 5 December workaround
changed only the codec, preserving the **source 1080×1080 60fps** and the
original AAC audio when it is already valid. Benchmark with the repaired source:
**ultrafast 1080p60 = 7.1s / 14.8MB**, versus the old veryfast 1080p60 ~19.2s.
The live harness captured H.264 1080×1080 60fps + AAC, full decode PASS,
pipeline18.1s including ~8–9s download. No downscale or fps cap is applied;
only odd dimensions are rounded to even for libx264. Device playback of this
rendition still needs the operator's retry.

## Boundary and remaining proof

The Go sender uploads the supplied bytes and sets video/mp4 plus media hashes;
it does not set a codec field (`internal/wa/send.go:773-786`). Missing video
dimensions/duration/thumbnail is a separate implementation observation, not
proven responsible here. H.264 worked through the same outbound path.

No app source, dependencies, config, DB/session, service state or deployment
changed. No media sent to WhatsApp. Next evidence needed: operator-approved
same-device HEVC control playback, ideally timing-only and/or SEI-only versus
existing repaired HEVC. That H.264 fallback was the production choice at the
time. The 6 December no-video-transcode policy and HEVC-inline update supersede
it; see `plans/PROGRESS.md` and the comparison below for current evidence.

### Evidence quality self-check

Accuracy4/5: exact hashes, packet counts and dual-host decodes support the file
claims; hardware/WhatsApp decoder cause is still unknown. Completeness4/5: all
supplied structural markers checked, but no pre-upload63MB original exists for
comparison. Clarity4/5: summary separates proven AAC error from timing hypothesis;
full packet/bit details retained here rather than in chat. Actionability4/5:
HEVC controls retained, but same-device/raw-bot playback needs approval.
Conciseness4/5: detailed tables necessary for reproducibility; chat can stay short.
Overall4.0/5; next highest-value evidence is a same-device test, not more
unrelated format research. No production fix is claimed from static decoding.

## 6 December: two working HEVC controls versus the failing URL

The operator confirmed playback in WhatsApp for `ZSs7ksVJT` and `ZSsvj6X8x`
at 20:51-20:52, then reported `ZSsbd431Q` failing at 22:16. Runtime logs for
the corresponding three requests show the same deployed code `5470ac5`,
yt-dlp/direct/scoped-cookie route and successful sends. Logs do not retain
outbound payload hashes, codecs or preparation decisions, so an ACK is not
independent evidence of phone playback or the exact uploaded bytes.

All three URLs were downloaded again using the caption's exact format IDs,
direct transport and a temporary private copy of the scoped cookie jar (removed
afterwards). Installed yt-dlp reported `2026.12.06`; no tool was installed or
updated. Only media files were copied locally, with matching SHA-256:

| Case | Source bytes | Actual video | Audio | Container/header timing |
| --- | ---: | --- | --- | --- |
| `ZSs7ksVJT`, `bytevc1_1080p_500723-1` | 959,761 | HEVC Main `hvc1`, 1080x1920, 8-bit 4:2:0, Level5, 460 frames | HE-AACv2 44.1kHz; decode PASS | MP4 30fps; HEVC VUI30, VPS timing absent |
| `ZSsvj6X8x`, `bytevc1_720p_506255-1` | 797,352 | HEVC Main `hvc1`, 720x1280, 8-bit 4:2:0, Level4, 378 frames | HE-AACv2 44.1kHz; decode PASS | MP4 30fps; HEVC VUI30, VPS timing absent |
| `ZSsbd431Q`, `play` | 7,737,727 | HEVC Main `hvc1`, 1080x1080, 8-bit 4:2:0, Level4.1, 798 frames | AAC-LC 48kHz; automatic layout decode FAIL | MP4 60fps; HEVC VPS/VUI30 with fixed-rate HRD |

The extractor calls `play` H.264, but probing the bytes proves HEVC. The failing
source hash is unchanged from the 5 December investigation, so its previously
measured four-packet AAC PCE tail and other structural observations still apply.
Working-source hashes:

- 1080p: `573d5eb3067a6f107de9af14e0f758ff62fd561fa6b91590d2f8335ff99d51ba`.
- 720p: `b5d162193954c3d5948cad3092238fe0c1fc748b5b66183f2a64ac9068bc1d35`.
- Failing source: `a2ca081c6f0a379b7d8c61874bbfbe8971985045a33acfab0b718a3ffdd2bcb4`.

Both working sources have `moov` before `mdat`, movie timescale1000, normal
edit lists and Lavf58.76.100 metadata. The failing source has `moov` at the end,
timescale57600, a 7,280-byte `free` box containing inactive old headers, no edit
lists and Mediabunny track tags. These differences establish different muxing;
they do not prove that any one difference causes the phone failure. A higher
HEVC level is not an obvious universal blocker: the working 1080p clip is
Level5 while the failing one is Level4.1.

### Replaying the actual current preparation function

A temporary assert-based Go harness called `PrepareDownloadVideoFile` from the
current checkout with pinned local FFmpeg/ffprobe, without a WhatsApp connection:

- Both working inputs return inline=true and the original byte-identical path.
- The failing input triggers the existing audio repair. The resulting
  7,633,415-byte HEVC MP4 retains **798/798 video packet payload hashes**, has
  624 valid stereo AAC packets, and full video+audio strict decode exits0.
- The repaired file still declares MP4 60fps versus VPS/VUI30. Source video
  decode alone also exits0, so FFmpeg accepts timing that a phone may treat
  differently. This mismatch is a concrete candidate, not a proven root cause.
- The source audio fails both strict decode and the bot-style non-`-xerror`
  decode with the same `LFE+LFE2` layout error. Thus omission of `-xerror` did
  not hide this defect in the tested toolchain.

The original caption's 7.4MiB is the source size, not a hash/size receipt for the
prepared upload. Production's historical outbound file was not retained; the
harness proves current preparation behavior, not byte identity with that send.
Audio alone therefore cannot honestly explain the remaining WhatsApp failure.
The earlier combined timing/SEI/container repair also failed the operator's
device test; do not promise that reapplying it will fix playback. No video
transcode, policy change, production restart or test message was performed.

Evidence retained under
`C:\Users\Rhin\AppData\Local\Temp\opencode\tiktok-compare-20261206\`:
three source MP4s, repaired MP4, source/prepared packet reports, decode logs,
header traces, structure summary and preparation receipt. MP4 parser checks
accepted a valid box and rejected a truncated extent. Additional sanitized
download/probe/runtime summaries are in the parent approved temp directory.

### Haze upload patch vs playback repair

The operator's `haze-patch/patch2.js` is an upload-side trick: it remuxes with
two mapped audio tracks, appends a separate `mdat` containing 17 six-byte silent
AAC frames, rebuilds `ftyp + free + mdat + haze-mdat + moov`, and rescales the
movie timescale to 1000. The failing source carries a related but not identical
layout: one audio track, a 7,280-byte `free` box containing an inactive old
movie header, `moov` after `mdat`, and a malformed AAC tail. It is not the exact
Haze signature, so the source's upload history is still unknown.

> Superseded 2026-12-07: the timing rewrite below (`hevc_metadata=tick_rate`)
> was removed from the code; the current path re-encodes anomalous HEVC. The
> metadata experiments and the remaining discriminating test are described in
> "Parameter-set forensics" at the end of this document.

The download path then cleaned both signatures without touching pictures:

- A Haze-style top-level layout is remuxed with `-c copy` and faststart when it
  has a large `free`/`skip` box, more than one `mdat`, a duplicate `moov`, or
  `moov` after `mdat` with a non-trivial free box. A normal faststart file and a
  plain moov-at-end file with only a tiny free box pass through unchanged.
- HEVC whose VPS/VUI timing disagrees with the container is rewritten with
  `hevc_metadata=tick_rate=<container fps>`. This is parameter-set metadata only;
  every VCL picture packet is copied. VFR sources and files without timing
  declarations are skipped.
- Non-AAC and non-decodable AAC keep the existing audio-only repair. HEVC 8-bit
  4:2:0 remains inline; no video transcode, resolution change or fps change.

On the three fresh downloads, the two working controls still pass through
byte-identically. The failing source becomes 7,633,415 bytes, SHA-256
`1e1cb96b97ae9a13c332936d2b84317fa607158245af9909a57e52e85caf7e08`;
798/798 video packet payloads are identical, VPS/VUI report 60fps, audio has
624 valid AAC packets, and strict video+audio decode exits0. This is a repaired
candidate, not a device-proven fix: the exact historical upload bytes were not
retained. Later clean HEVC 60fps playback supersedes the initial 60fps
hypothesis; it does not identify the original file's exact playback cause.

## 7 December: selective re-encode and limits of the metadata experiments

- The operator confirmed that clean HEVC 30fps, clean HEVC 60fps and H.264
  60fps controls play. HEVC or 60fps alone is not a sufficient explanation.
- `bad1080-patched-v6.mp4` (reorder/buffering, tier, HRD and timing edits,
  AMP retained) failed the phone test. Timestamp-normalized v7 and SEI-free
  v9 were created but not tested on the phone. The earlier claim that v7
  failed or every metadata repair had been exhausted was not supported.
- The AMP-disabled v3 experiment logged 208 QP-delta and 31 CABAC errors even
  though FFmpeg exited zero. Disabling a coding tool that the slices use
  corrupts decoding; it is not a safe metadata compatibility repair.
- The original's PTS=DTS is consistent with low-delay coding. The presence
  of B-slices alone does not prove `max_num_reorder_pics=0` is invalid.
  Annex-B remux introduced negative timestamps/edit-list cropping; a
  five-frame hash alignment does not establish complete picture preservation.
- The operator chose selective re-encoding as a pragmatic workaround:
  inline-eligible HEVC matching the measured timing inconsistency or the
  existing suspicious-layout checker uses libx265 ultrafast CRF23, without
  resizing or an fps cap. Other files retain copy/pass-through/audio-only
  repair. This shared downloader decision is platform-independent.
- These signals are heuristics: a benign file may match, and a failing file
  may lack either signal. This is not a universal damaged-file detector or
  proof that an upload trick or VCL defect caused the original failure.
- A diagnostic ultrafast CRF23 file is byte-identical to the phone-tested
  clean HEVC60 control (`b12c4f6baa6f...`). Production-function output and
  final bounded-thread output are different artifacts; their exact playback
  was subsequently confirmed playable inline by the operator after deployment
  of `be3d88cdb8a1`. The operator later rejected the extra wait and chose the
  original-document policy below. Delivery evidence is in `plans/PROGRESS.md`.

## Parameter-set forensics and a discriminating candidate (7 December)

Bounded, read-only probes (`mp4_forensics_20261207.py`, and FFmpeg
`trace_headers`) parsed the full box tree, the `hvcC` decoder configuration,
and the raw VPS/SPS/PPS syntax of the failing source against the working clean
HEVC 60fps control. The source video stream metadata reads
`title: CompressBase MAX QUALITY + FPS` / `comment: Patched by Compressbase`
(handler `Mediabunny`). These are editable strings, not reliable proof of the
tool used, who patched it, or why playback fails; they are not detector inputs.

Findings (source vs the phone-playable clean HEVC60 control):

| Field | Source (fails) | Clean control (plays) |
| --- | --- | --- |
| MP4 layout | `free`(7280) + `mdat` + `moov` (moov last) | faststart `moov` first |
| `hvcC` general_tier_flag | **0 (Main)** | 0 (Main) |
| VPS/SPS PTL `general_tier_flag` | **1 (High)** — disagrees with `hvcC` | 0 (Main) |
| VUI `time_scale` (VPS and SPS) | **30** (container is 60fps) | 60 |
| `amp_enabled` / `sao_enabled` | 1 / 1 | 0 / 0 |
| `max_num_reorder_pics` | 0 (PTS=DTS, no `ctts`) | 2 |
| `max_dec_pic_buffering_minus1` | 2 | 4 |
| `log2_max_pic_order_cnt_lsb_minus4` | 1 | 4 |
| SEI (nal 39) in `hvcC` arrays | absent | present |

The source underreports tier: the `hvcC` header declares Main tier while its
VPS/SPS declare High tier. The requirement is **equal or higher capability**,
not exact equality for every profile/tier/level field. A High-tier header over
Main-tier parameter sets is not itself invalid. See FFmpeg's `hvcc_update_ptl`
in <https://github.com/FFmpeg/FFmpeg/blob/master/libavformat/hevc.c>.
The bitstream also declares 30fps in VPS/SPS timing while the container runs
60fps. Neither observation alone establishes the cause of WhatsApp rejection.

Candidates built from an untranscoded faststart baseline (`B0` = source
remuxed `-c copy`, parameter sets preserved). They have 798 video packets and
1080x1080@60 yuv420p video. **Evidence correction:** the manual framemd5 script
read field index 6, but the digest is field 5; empty hashes compared equal.
Its claim of packet/VCL byte identity is invalid and not relied on here.
Earlier verified ffprobe data_hash tests are separate evidence, not retroactive
proof for this manual candidate run.

- `C1-hvcc-tier.mp4` — flips only the `hvcC` PTL tier bit 0→1 so the `hvcC`
  matches the in-stream VPS/SPS. Tests the tier-consistency hypothesis.
- `C2-vui60.mp4` — `hevc_metadata=tick_rate=60`, which sets the VPS VUI and SPS
  VUI to 60fps and (as a side effect) aligns the `hvcC` PTL with the VPS. Keeps
  `amp`, `sao`, `max_num_reorder_pics` and buffering exactly as source. Tests
  the 30/60 declaration-mismatch hypothesis.

Both candidates use `-c:v copy` for video and the production malformed-audio
repair (`channelmap` + AAC) for audio, 623→624 AAC packets, 0 audio decode
errors. `trace_headers` confirms C1 keeps `vui_time_scale=30` (only the `hvcC`
tier changed) and C2 sets `vui_time_scale=60`; reorder/buffering/amp/sao match
the source in both, so C1→C2 isolates the timing declaration alone.

**Result (operator, 7 December): both candidates still failed in WhatsApp.**
Those attempted edits were insufficient. They do **not** rule out every
container/metadata/audio cause or prove AMP/SAO/VCL is the root cause; the
earlier exhaustive conclusion was unsupported. Re-encoding produced a working
alternative, not a proven codec diagnosis. The candidate files
(`%LOCALAPPDATA%\Temp\opencode\hevc-candidates-20261207\`) remain on disk for
re-testing; SHA-256:

- `C1-hvcc-tier.mp4` `cb8a6d60a1498ffd4cc463876f2f572f2360dff3be84ad29b14283b5a8417a92`
- `C2-vui60.mp4` `1e1cb96b97ae9a13c332936d2b84317fa607158245af9909a57e52e85caf7e08`
- baseline `B0-faststart.mp4` `6ff59d059ab1290f9eac47e95be629dbc2184e7f1b0e3f13d525ff5f54d1d20a`

## 7 December: high-specificity detection, then H.264 for the exceptions

The operator first superseded selective re-encoding after seeing the added
wait, asking for detected anomalies to ship as the original document. That was
implemented and deployed, then **device-tested**: WhatsApp refused the document
with its "unusual format" warning. Follow-up candidates that changed nothing in
the video (faststart copy, audio repair, hvcC tier alignment, VUI 60) were all
blocked as documents too. Only a re-encode played. So no no-decode delivery
shape exists for this specimen.

Final policy: a confirmed hvcC defect **or** a codec/pixel format WhatsApp
cannot take inline is re-encoded to H.264 (ultrafast CRF23, yuv420p, fps
preserved). Everything else is copy/remux/audio-only. H.264 was chosen over
HEVC because it is ~5.6x faster to encode on the same clip (1.4s vs 8.3s
locally), at ~3.4x the file size.

The detector is deliberately narrow: inspect the first video track's hvcC via a
bounded `ffprobe -nofind_stream_info -show_data` metadata-only call, then
recognize underreported Main-tier hvcC with compatible-profile/level High-tier
VPS **and** SPS. Padding, multiple `mdat` boxes, `moov` position and nominal
VUI differences never trigger anything. The operator's six real files (four
10-bit HEVC, two H.264) all pass through with zero detections; 10-bit HEVC
4:2:0 is explicitly supported because the operator confirmed it plays in
WhatsApp.

This checks one concrete configuration defect, **not** WhatsApp playability.
The tier-aligned C1/C2 candidates can still fail playback without this defect;
therefore false negatives are possible and no universal accuracy percentage
is claimed. Avoiding broad false positives intentionally narrows coverage.
The final tests/artifact replay and deployment status are in `plans/PROGRESS.md`.
