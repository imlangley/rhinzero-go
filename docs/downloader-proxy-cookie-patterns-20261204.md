# Downloader proxy/cookie patterns — 4 December 2026

Started as research and existing-evidence review; later updated with the bounded
engine implementation and its live validation (see “Bounded engine live
validation”). A combination that worked on one URL/date is not a platform-wide
rule.

## Corrections to earlier conclusions

- A healthy SOCKS listener proves connectivity, not that every platform should
  use it. Enabling the proxy globally on 4 December was not supported by a
  per-platform controlled matrix; an older bot benchmark already showed a
  TikTok request succeeding **only without that proxy**.
- Cookie files existing does not establish which request needs them, whether
  they are accepted, or which resolver eventually succeeds.
- A profile/feed is not the same test as a single post, photo carousel, reel or
  video. The 4 December profile/subreddit probes cannot establish that WhatsApp
  `.tt`/`.reddit` commands fail.
- YouTube/Facebook cookies are not universally forbidden or universally
  IP-bound. Automatic cookie suppression is a **local V1-derived policy**,
  not an upstream guarantee. Explicit configured cookies still win in Go.
- The earlier claim that Facebook posts are categorically unsupported by
  gallery-dl was too broad. The deployed **1.32.21** support list includes
  Facebook photos, albums, profiles and videos. The tested share/post routes
  failed; this does not remove support for every Facebook URL.

## What is frequently used in this bot

From retained `command_latency` records, **27 November–4 December**:

| Family, grouping registered aliases | Completions | `ok` / `failed` |
| --- | ---: | ---: |
| TikTok (`tt`, `ttdl`, `tiktok`, etc.) | 68 | 63 / 5 |
| Instagram (`ig`, `instagramdl`, etc.) | 13 | 11 / 2 |
| YouTube-labelled (`yt`, `ytmp3`, `ytmp4`, `ytm4a`, `playvn`, etc.) | 10 | 8 / 2 |
| Facebook (`fb`, `facebookdl`, etc.) | 5 | 5 / 0 |
| X (`x`, etc.) | 1 | 0 / 1 |
| Pinterest downloader (`pinterestdl`, `pindl`) | 1 | 1 / 0 |
| Reddit (`reddit`, `rd`) | 0 | — |

These count **command spellings**, not validated target domains, unique users or
successful downloads. No-argument/help requests can be `ok`; AI-triggered and
generic downloader paths cannot reliably be attributed to a platform. `.pin`
image search is not counted as URL downloading. This prioritizes TikTok,
Instagram, YouTube, then Facebook/X, but establishes no production success rate.

## The four modes: existing bot evidence

**D0** direct/no operator cookie jar; **DC** direct+jar; **P0** proxy/no jar;
**PC** proxy+jar. No jar does not mean the tool cannot acquire anonymous cookies.

| Sample and date | D0 | DC | P0 | PC | Meaning |
| --- | --- | --- | --- | --- | --- |
| Same TikTok link, 29 Nov | Error `10231` | Real download ~4.3s | HTTP 403 | HTTP 403 | Cookie-only won for this URL/time/route; proxy made it worse |
| YouTube test, 29 Nov | Real download; 44 formats/~21MB | Only storyboards/no playable formats | Not established for this comparison | Not established | That cookie session made public extraction worse |
| YouTube normal control, 4 Dec, bot JS/client args, metadata only | Not run in this matrix | ID extracted | ID extracted | ID extracted | Three modes worked; none proved necessary; no media downloaded |
| X profile, gallery-dl simulate, 4 Dec | Not run | Media URLs resolved | Not run | Media URLs resolved | Proxy unnecessary in this sample; no cookie-free comparison |
| Instagram profile, gallery-dl simulate, 4 Dec | Not run | Media URL resolved | Not run | Media URL resolved | Same limit; not proof of every post/CDN download |
| Reddit subreddit, gallery-dl simulate, 4 Dec | Not run | Network-security block | Not run | Network-security block | Neither tested mode worked; individual submissions/OAuth untested |
| Two Facebook video/reel URLs, yt-dlp, 29 Nov | Real downloads succeeded | Not needed in successful runs | Not established | Not established | Public videos and photo/album/login-wall URLs are separate |

Additional evidence and limits:

- TikTok photo posts in the 29 Nov benchmark used gallery-dl. A short URL failed
  while its canonical photo URL succeeded: URL/extractor choice matters too.
- X actual gallery download on 29 Nov succeeded with cookies direct and SOCKS
  (~2.2s, one image). This does not prove every X post or current `.x` send works.
- Two latest `.tt` requests are operator-confirmed and log `ok`; their resolver,
  media type and proxy/cookie combination remain **unknown**.
- One 4 Dec YouTube control returned "No video formats". Its cause was not
  diagnosed; blaming a PO token, age gate or expired cookie would be speculation.

Evidence: `plans/PROGRESS.md`, 29 Nov headings **Downloader: cookies TikTok +
temuan YouTube/proxy** and **Benchmark link asli VPS + fallback resolver lokal**;
approved temp `proxy-cookie-check-20261204/{matrix.json,gallery-direct.json,
youtube-matrix.json}`; `rhinzero-log-reconciled-20261204.json` for command counts.
Ignore the three missing-URL yt-dlp invocations in `matrix.json`; only the
corrected `youtube-matrix.json` is valid YouTube matrix evidence.

## Operator-supplied live cases, 4 December 2026

Nine real URLs were tested serially as the service user on the VPS, with a
private cookie copy per case and `ffprobe` validation. No result was sent to
WhatsApp. The four TikTok cases used **direct + scoped cookie**; the YouTube
cases had no active YouTube jar; X used direct + scoped cookie. Master cookie
files were byte-identical after the batch.

| Case | Path | Result | Time |
| --- | --- | --- | ---: |
| TikTok shortlink 1 | yt-dlp, DC | Real MP4, HEVC/AAC, 720×1280, 38.7s, 3.14MB | 2.98s |
| TikTok shortlink 2 | yt-dlp, DC | Real MP4, HEVC/AAC, 1080×1920, 33.9s, 10.25MB | 3.72s |
| TikTok shortlink 3 | yt-dlp, DC | Real MP4, HEVC/AAC, 720×1280, 14.9s, 1.33MB | 4.18s |
| TikTok shortlink 4 | yt-dlp, DC | `unsupported` | 3.93s |
| TikTok shortlink 4 | gallery-dl, DC, canonical photo URL | Real JPEG + MP3 soundtrack; photo is the gallery output | 3.68s |
| YouTube links 1–4 | yt-dlp, D0 | “Sign in to confirm you're not a bot” | 3.3–3.7s each |
| YouTube link 1 | yt-dlp, P0 (WARP SOCKS) | Same challenge | 3.33s |
| YouTube link 1 | yt-dlp, disabled jar | Failed (stale session/no formats) | 7.21s |
| YouTube link 1 | yt-dlp, `tv,web_embedded` clients | Same challenge | 3.04s |
| X status | gallery-dl, DC | Real JPEG | 2.92s |

YouTube’s public oEmbed metadata resolved for link 1, so the video exists; the
failure is playback/extraction access on this host, not a dead URL. A Python
`urllib` probe of the Termai YouTube endpoint returned **HTTP 403 (Cloudflare
1010)**, but that probe is not the production client: the Go `APIClient` sets
its own User-Agent and later succeeded on all four YouTube links through the
real engine (table below). The earlier “API is not a working rescue” conclusion
was wrong and is retracted.

TikTok video outputs are HEVC in these samples. A successful download and probe
does not prove WhatsApp device playback; the existing gallery normalizer handles
non-H.264 gallery videos, while the single yt-dlp video path still ships bytes
as-is. This is a separate device/codec limitation, not evidence that the engine
chose the wrong resolver.

## Bounded engine live validation

The compiled command engine (`downloadAndSend` → at most two local CLI attempts
→ at most one Termai resolve → one send) was built for linux/amd64 with a
`livedl` test tag, run as the service user on the VPS with the production
environment, and captured by a fake media adapter (no WhatsApp send). All nine
operator URLs succeeded; `ffprobe` validated every payload. Cookie masters were
byte-identical afterwards.

| Case | Engine path | Attempts | Engine time | Media |
| --- | --- | ---: | ---: | --- |
| TikTok 1 | yt-dlp, direct+jar | 1 | 3.21s | 3.14MB HEVC/AAC 720×1280, 38.7s |
| TikTok 2 | yt-dlp, direct+jar | 1 | 3.59s | 10.25MB HEVC/AAC 1080×1920, 33.9s |
| TikTok 3 | yt-dlp, direct+jar | 1 | 3.37s | 1.33MB HEVC/AAC 720×1280, 14.9s |
| TikTok 4 | gallery-dl, direct+jar (canonical photo URL chosen before any CLI) | 1 | 3.85s | 268KB JPEG 1436×2556 |
| YouTube 1 | yt-dlp direct challenge → yt-dlp proxy challenge → Termai | 3 | 22.3s | 3.88MB H.264/AAC 720p, 25.8s |
| YouTube 2 | same | 3 | 39.0s | 24.45MB H.264/AAC 540p, 170.7s |
| YouTube 3 | same | 3 | 33.0s | 23.15MB H.264/AAC 720p, 300.0s |
| YouTube 4 | same | 3 | 35.1s | 27.38MB H.264/AAC 720p, 123.8s |
| X status | yt-dlp direct `unsupported` → gallery-dl direct+jar | 2 | 5.71s | 80.6KB JPEG 1200×753 |

Notes:

- The engine never exceeded two local attempts. YouTube’s third entry is the
  single Termai resolve, not a local retry.
- TikTok 4 was classified as a photo URL after shortlink canonicalization, so
  the engine skipped the yt-dlp attempt that the manual baseline had spent
  discovering `unsupported`.
- X status URLs are classified `mixed/false` (video-first); a photo post pays
  one yt-dlp `unsupported` attempt before gallery-dl. The adaptive cache only
  remembers same-resolver recovery, so this fallback is not cached.
- Termai latency dominates YouTube (15–31s). Local extraction is blocked by the
  “not a bot” challenge on this host in every tested mode.
- The run used `NoRetry` (no internal yt-dlp retries), the five-minute chain
  budget, private per-attempt cookie copies and the isolated attempt dirs.

## Patterns supported by upstream sources

| Platform/tool | Starting hypothesis, not a fixed rule | Why alternatives may be needed |
| --- | --- | --- |
| TikTok / yt-dlp + gallery-dl | On this host, direct+TikTok cookie has stronger measured support than proxy+cookie | IP/range restrictions can require login for public posts; photo/video and shortlink/canonical extractors differ |
| Instagram / gallery-dl or yt-dlp | Prefer the measured direct route; scoped cookies if legitimately needed or proven helpful | Login walls, private/stories visibility, REST/GraphQL differences, IP reputation; profiles are a different workload |
| YouTube / yt-dlp | No account cookies for ordinary public content; keep JS/client support current | Account-only content may need cookies; some clients do not support account cookies; PO-token requirements are separate |
| X / gallery-dl + yt-dlp | Direct+scoped cookies is measured working for specific samples; anonymous access varies by endpoint | Protected/account-visible content, API/login behavior and IP challenges; proxy grants no account permission |
| Facebook / yt-dlp or gallery-dl | Public video may work without cookies; test photos/albums/login walls separately | Cookies can be needed; a parse error may mean login wall rather than unsupported/removed media |
| Reddit / gallery-dl or yt-dlp | Test an individual submission and appropriate API/auth mode, not just a subreddit | gallery-dl distinguishes REST+cookies from OAuth+refresh-token; datacenter/VPN blocks may affect either route |

1. **IP/session/fingerprint coupling is conditional.** Some challenge cookies
   and signed CDN URLs require the extraction IP/cookies/headers. Not every
   account cookie is tied to the original export IP.
2. **Stable SOCKS address need not mean stable exit.** The listener is a WARP
   load balancer. Whether it pins an entire extraction+media job to one exit was
   not inspected here; exit instability is a risk, not a confirmed cause.
3. **Metadata is not download.** Auth/geo/CDN can fail on actual bytes; even a
   verified download does not prove WhatsApp rendering.
4. **YouTube PO tokens are not cookies.** Requirements depend on client/context
   and session/video binding. Cookies carry account-ban risk; use only as needed.
5. **CLI may update cookie jars.** gallery-dl `cookies-update` defaults true.
   Controlled comparisons need protected per-case copies, not a mutable master.

## Current code is not a four-mode selector

- `internal/download/runners.go:212-216,272-276`: includes the selected existing
  cookie jar plus configured proxy. No per-attempt no-cookie selection exists.
- `runners.go:294-341`: explicit `CookieFile` wins. Automatic YouTube/Facebook
  candidates are suppressed for yt-dlp, not gallery-dl. This is not a general
  per-content authentication policy.
- `internal/download/retry.go:124-139`: configured proxy first; direct fallback
  only after the selected transport-class error. Typed challenge/no-media/timeout
  do not get a direct chain (`retry_test.go:108-136`). A proxy-specific 403
  classified as challenge can therefore repeat without trying direct.
- Switching off proxy does **not** switch off cookies. Resolver/API fallback in
  `internal/commands/downloader_cmds.go:440-609` also records no winning mode.

V1 sibling HEAD `e368ae3` is not four-mode adaptive either:
`toolkit/downloaders/cookieRegistry.js:17,53-77` has the same automatic
YouTube/Facebook suppression (explicit override wins), and `galleryDl.js:126-129`
opts out. `resolverChain.js:113-130` retries the whole chain without proxy after
a proxy failure. Go intentionally narrowed this in the 28 Nov performance work.
No behavior was changed in this research pass.

## Recommended bounded policy — not implemented

- Select by **platform + content/URL class + resolver**, not a global always-
  proxy/always-cookie rule. Prefer a recently proven mode; otherwise start with
  the least privilege needed. The measured TikTok cookie-only case is a useful
  starting preference, not a permanent universal rule.
- Change **one variable at a time**, driven by the failed stage. Missing login
  suggests scoped cookies; a proxy-only challenge suggests direct; a direct
  network failure suggests one stable proxy route. Do not run all four modes
  blindly on every request or retry identical challenges three times first.
- Stop on success, cancellation, explicit rate limit/cooldown, limits or
  inaccessible content. After delivery starts or send outcome is ambiguous,
  never re-download/re-send via another mode.
- Keep one total request/time budget across modes/resolvers. No rapid IP
  rotation or multiplied retry chains after 429s.
- Controlled comparisons use the **same exact URL**, tool/version/options and
  output shape, with known egress. Record extraction vs actual download
  separately. Small repeated authorized samples are needed before a default.
- Log safe fields only: platform, URL class, resolver, proxy/cookie on/off,
  coarse error, elapsed time, item count and pre-send/delivery state. No URL,
  cookie value, account names or raw stderr.

## Sources checked 4 December 2026

1. [yt-dlp FAQ](https://github.com/yt-dlp/yt-dlp/wiki/FAQ): same IP/cookie/header
   media requests, cookies for login, 429 and Cloudflare guidance.
2. [YouTube extractor guidance](https://github.com/yt-dlp/yt-dlp/wiki/Extractors):
   targeted cookies, account risk and client/PO-token context.
3. [PO Token Guide](https://github.com/yt-dlp/yt-dlp/wiki/PO-Token-Guide):
   client-specific requirements and session/video binding.
4. [gallery-dl 1.32.21 configuration](https://github.com/mikf/gallery-dl/blob/v1.32.21/docs/configuration.rst):
   cookies-update, per-extractor proxy/proxy environment, Reddit REST/OAuth.
5. [gallery-dl 1.32.21 supported sites](https://github.com/mikf/gallery-dl/blob/v1.32.21/docs/supportedsites.md):
   URL families/authentication; support does not guarantee success.
6. [TikTok maintainer PR #10124](https://github.com/yt-dlp/yt-dlp/pull/10124):
   2024 mechanism evidence (updated 2026), login for some IP ranges.
7. [Reddit maintainer comment](https://github.com/yt-dlp/yt-dlp/issues/10107#issuecomment-2148325151):
   2024 datacenter/VPN-block observation, not a universal current rule.
8. [Facebook login-wall issue #18016](https://github.com/yt-dlp/yt-dlp/issues/18016):
   Nov 2026 parse/login ambiguity; weaker evidence than a controlled local test.

One completed Exa run `agent_run_51bde44685304148886bc1b3cd9b3908` supplied
cross-source research; parent checked primary docs, including the deployed
gallery-dl version. No external pass rates inferred from issue reports, and no
new live matrix benchmark was run.
