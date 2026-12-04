# Stack version audit — 2026-12-04

Read-only version audit of the Go bot source, the running Linux artifact,
effective host tools, downloader Python packages, and development/release tools.
The audit itself performed no upgrade, compatibility test, vulnerability scan,
or claim of feature parity.

> **Update status (2026-12-04, later the same day):** the follow-up batch was
> applied. All 34 Go requirements match `@latest`; FFmpeg/ffprobe 9.1,
> Node 26.14.0, private Python 3.15.2 + gallery-dl 1.32.21, cwebp 1.6.0,
> GoReleaser 2.20.4 and the five CI action pins are committed/deployed.
> Runtime `7031d20` passed readiness/WA/SQLite and native media gates.
> Poppler stays on the Ubuntu 24.04 security branch (no official Linux binary
> for 26.12; source build deferred). System Python/Node and the legacy Node v1
> installation were not replaced. See `plans/PROGRESS.md` for evidence.

## Result

**Not everything is current.** Of 34 modules listed in `go.mod`, 26 match the Go
proxy's `@latest`, and 8 have a newer version. Of the 30 dependencies embedded
in the deployed artifact, 6 have a newer version. Two additional outdated module
pins are not linked into that executable.

The most important deployment discrepancy is **gallery-dl**: the PATH binary
reports 1.32.21, but the service's explicit `GALLERY_DL_BINARY` resolves to a
legacy wrapper reporting **1.32.18**. This was reproduced under the service user
and working directory. Installing a new binary does not override that setting.

### Runtime tools and build toolchain

| Component | Effective production / build version | Latest checked | Assessment |
| --- | --- | --- | --- |
| Go | 1.27.4, embedded in running artifact | 1.27.4 stable | Current; no Go installation is required on VPS |
| Whatsmeow | `494ae5d707ac`, 2026-11-24 | `f9f3b1a41006`, 2026-12-02 | New upstream commit; no tagged release, protocol regression checks required |
| SQLite Go driver | modernc.org/sqlite 1.63.0 | 1.64.0 | New version; check store/WA SQL compatibility before adopting |
| cwebp | 1.6.0 on service PATH | 1.6.0 official prebuilt | Installed/current; Go integration not yet deployed |
| FFmpeg + ffprobe | 6.1.1-3ubuntu5 | 9.1 stable | Behind upstream; local Windows 9.1 and isolated benchmark 9.1 are not production upgrades |
| yt-dlp | 2026.11.23 | 2026.11.23 stable | Current |
| gallery-dl | **1.32.18 through explicit override** | 1.32.21 stable | Behind; PATH binary and Go app-local Python copy already contain 1.32.21, but are not the selected wrapper |
| Poppler (`pdftotext`, `pdfinfo`) | 24.02.0-1ubuntu9.11 | 26.12.0 upstream | Behind upstream, equal to cached Ubuntu candidate; distro security backports must be considered |
| Node, conditional yt-dlp JS runtime | 22.23.5 | 26.14.0 LTS | Current patch of supported v22 branch, not newest LTS; not the Go bot engine |
| Python, deploy engine/gallery wrapper | 3.12.3; Ubuntu package 3.12.3-0ubuntu2.1 | 3.15.2 upstream | Supported distro branch, not latest upstream; do not replace system Python just to match upstream |

The host `sqlite3` CLI is 3.45.1, but **it is not the Go bot's SQLite driver**.
The bot embeds `modernc.org/sqlite`; this audit did not query its SQLite engine
version. Likewise the distro WebP tools 1.3.2 and standalone cwebp 1.6.0 can
coexist. A newer cwebp does not upgrade FFmpeg's linked codec libraries; their
complete library versions were not inventoried here.

## All Go module pins

Compared directly with `https://proxy.golang.org/<escaped-module>/@latest`.
`@latest` for untagged projects is a pseudo-version, not a stable-release claim.
Actual Whatsmeow upstream HEAD was independently checked and matches the proxy.

| Module | Current | Latest | Linked in deployed artifact? |
| --- | --- | --- | --- |
| **go.mau.fi/whatsmeow** | `v0.0.0-20261124172153-494ae5d707ac` | `v0.0.0-20261202155347-f9f3b1a41006` | Yes |
| **modernc.org/sqlite** | v1.63.0 | v1.64.0 | Yes |
| **github.com/petermattis/goid** | `v0.0.0-20261124144452-466dc414edf5` | `v0.0.0-20261202000921-637b57f4e54c` | Yes |
| **golang.org/x/exp** | `v0.0.0-20261124000051-d6646c509b6d` | `v0.0.0-20261201173642-769317750722` | Yes |
| **modernc.org/libc** | v1.82.13 | v1.82.14 | Yes |
| **modernc.org/memory** | v1.13.0 | v1.13.1 | Yes |
| **github.com/google/pprof** | `v0.0.0-20261118010117-084b33a85f63` | `v0.0.0-20261202234627-4b15199a2382` | No |
| **github.com/ncruces/go-strftime** | v1.1.0 | v1.2.0 | No |

The other 26 pins match `@latest`:

| Module | Current = latest |
| --- | --- |
| github.com/HugoSmits86/nativewebp | v1.3.0 |
| github.com/disintegration/imaging | v1.6.2 |
| github.com/skip2/go-qrcode | `v0.0.0-20200617195104-da1b6568686e` |
| golang.org/x/image | v0.48.0 |
| golang.org/x/net | v0.63.0 |
| google.golang.org/protobuf | v1.36.12 |
| filippo.io/edwards25519 | v1.2.0 |
| github.com/beeper/argo-go | v1.1.2 |
| github.com/coder/websocket | v1.8.15 |
| github.com/dustin/go-humanize | v1.1.0 |
| github.com/elliotchance/orderedmap/v3 | v3.2.0 |
| github.com/google/uuid | v1.6.0 |
| github.com/mattn/go-colorable | v0.1.16 |
| github.com/mattn/go-isatty | v0.0.24 |
| github.com/remyoudompheng/bigfft | `v0.0.0-20230129092748-24d4a6f8daec` |
| github.com/rs/zerolog | v1.35.1 |
| github.com/vektah/gqlparser/v2 | v2.5.64 |
| go.mau.fi/libsignal | v0.2.3 |
| go.mau.fi/util | v0.11.1 |
| go.yaml.in/yaml/v3 | v3.0.6 |
| golang.org/x/crypto | v0.59.0 |
| golang.org/x/sync | v0.25.0 |
| golang.org/x/sys | v0.50.0 |
| golang.org/x/text | v0.44.0 |
| modernc.org/gc/v3 | v3.2.1 |
| modernc.org/mathutil | v1.7.1 |

`go.yaml.in/yaml/v3` and `modernc.org/gc/v3` are also not linked in the inspected
production executable. A manifest dependency is not necessarily a runtime one.
The latest Whatsmeow and SQLite manifests both accept the pinned Go toolchain;
that is not proof that upgrading compiles or preserves behavior.

## Downloader Python packages and routing

| Package | Selected legacy wrapper environment | Unselected Go app-local copy | Latest PyPI |
| --- | --- | --- | --- |
| gallery_dl | **1.32.18** | 1.32.21 | 1.32.21 |
| requests | 2.34.2 | 2.34.2 | 2.34.2 |
| urllib3 | 2.8.0 | 2.8.0 | 2.8.0 |
| idna | 3.20 | 3.20 | **3.21** |
| charset-normalizer | 3.5.2 | 3.5.2 | **3.5.3** |
| certifi | 2026.10.23 | 2026.10.23 | **2026.11.20** |
| PySocks | No distribution metadata found in this directory | 1.7.1 | 1.7.1 |

The selected script sets a script-relative `PYTHONPATH` and executes
`python3 -m gallery_dl`. Its resolved path is outside the Go managed `.bin`
directory. The auto-updater therefore cannot be assumed to update it: source
`internal/toolsupdate/toolsupdate.go:399-406,638-664` explicitly skips paths
outside its managed directory. No live updater logs were inspected, so no
specific update attempt or failure is claimed.

The installed Go app-local PySocks wheel does not prove that the selected legacy
wrapper can import it. A system-Python metadata lookup also found no PySocks;
actual SOCKS functionality was not exercised. Preserve proxy/cookie behavior
when switching the wrapper; do not edit the Node v1 installation as a shortcut.

## Development, release and CI

| Tool/action | Installed or configured | Latest checked | Role |
| --- | --- | --- | --- |
| golangci-lint | 2.15.0 | 2.15.0 | Current local executable + CI pin |
| GoReleaser | 2.20.3 | **2.20.4** | Local executable + release workflow pin |
| actions/checkout | v4 | **v7.0.1** | CI/release action major behind |
| actions/setup-go | v5 | **v7.1.0** | CI/release action major behind |
| golangci/golangci-lint-action | v7 | **v9.3.0** | Wrapper action behind; linter itself current |
| googleapis/release-please-action | v4 | **v5.0.0** | Release automation action behind |
| goreleaser/goreleaser-action | v6 | **v7.3.0** | Wrapper action behind |
| PowerShell, local | 7.6.2 | **7.7.0** | Deployment operator tool, not bot runtime |
| Git for Windows, local | 2.53.0.windows.1 | **2.56.1.windows.2** | Development/deployment operator tool |
| FFmpeg/ffprobe, local `.bin` | 9.1 | 9.1 | Current local copies, unlike VPS |
| yt-dlp / gallery-dl, local `.bin` | 2026.11.23 / 1.32.21 | Same | Current local copies |
| Node, local | 26.13.1 | **26.14.0 LTS** | Local helper/benchmark runtime |

GitHub Actions majors require their own migration/runner checks, not blind
search-and-replace. The Windows `python` command resolves to a Store alias and
could not run; no Python installation was performed. No local cwebp or Poppler
executable was found on PATH. Linux native checks remain distinct from that.

Sharp 0.35.6 / libvips 8.18.8 / Node 26.14.0 in the isolated benchmark stage are
**not the Go bot's production image stack**. The Go source does not run a Sharp
worker. Node is relevant to production only as the conditional yt-dlp JS
runtime (`internal/download/runners.go:129-141,197-204`); v1 service is inactive.

## Host packages: supported branch versus newest upstream

Host Ubuntu is 24.04.5 LTS. `apt-cache policy` found installed = candidate for
FFmpeg, Poppler, Python, OpenSSL, libc6, systemd and Node in the existing package
indexes. Index files were last updated 2026-12-03; **no `apt update` was run**.
This does not prove there are no pending repository/security updates today.

Recorded packages include OpenSSL 3.0.13-0ubuntu3.18, libc6 2.39-0ubuntu8.12,
systemd 255.4-1ubuntu8.19 and CA certificates 20261130ubuntu0.24.04.1. Ubuntu
backports fixes without matching latest upstream majors. Do not label those
packages vulnerable from their upstream-looking version strings alone, and do
not replace core OS packages as part of a bot dependency bump.

## Source and execution evidence

- Source base: main `d5baad325fe0f1addf91db83aa1421fdf8eeac23`, with the separate
  cwebp writer's uncommitted files preserved. `go.mod` was not changed.
- Running executable SHA256 matched the existing local Linux artifact:
  `65007e32b8ae7bc72341fd9cef0c7ba8c8dc5e2c40bf3f9683581523e6087c98`.
  `go version -m dist/rhinzero-linux-amd64` reports Go1.27.4, CGO0, Linux/amd64,
  revision `abf44249cbb8911ddf4c1f14c10920f65527c52a` and 30 embedded modules.
- VPS inspection ran bounded `--version` / `-version` probes, `dpkg-query`,
  cached `apt-cache policy`, selected non-secret process-environment lookups,
  package METADATA reads and executable hash reads. No `.env`, cookie, session,
  database or private key contents were read. Node app source/config was not
  edited; only its selected dependency wrapper/metadata was inspected read-only.
- Service was active/running, NRestarts0; v1 Node service inactive. State matched
  before/after inventory and Go PID matched after identity probes. No audit
  restart, installation, upgrade or deployment was performed.
- Source anchors: `go.mod`; `.github/workflows/ci.yml:21-24,68-70`;
  `.github/workflows/release.yml:19,39-42`;
  `internal/commands/downloader_cmds.go:474-486`;
  `internal/config/env.go:277,282-288`;
  `internal/app/autoupdate.go:29-55`;
  `internal/media/document/extract.go:36-74`;
  `deploy/provision-deps.sh:128-151,181-211`.
- Private, public-safe evidence files are under approved temp
  `stack-audit-20261204/`: module/latest JSON, artifact build info, VPS inventory,
  effective tool probes, service-identity probe, wrapper/package metadata,
  PyPI latest and GitHub Action latest JSON. No benchmark was rerun.

Latest-version sources: [Go](https://go.dev/dl/),
[Go module proxy](https://proxy.golang.org/),
[Whatsmeow HEAD](https://github.com/tulir/whatsmeow/commit/f9f3b1a41006e943fb35f90a72958c2415ec9a9c),
[WebP](https://developers.google.com/speed/webp/docs/precompiled),
[FFmpeg](https://ffmpeg.org/download.html),
[yt-dlp](https://github.com/yt-dlp/yt-dlp/releases/tag/2026.11.23),
[gallery-dl](https://codeberg.org/mikf/gallery-dl/releases/tag/v1.32.21),
[Poppler](https://poppler.freedesktop.org/),
[Node](https://nodejs.org/en/about/previous-releases),
[Python](https://www.python.org/downloads/source/),
[PyPI](https://pypi.org/), and each tool/action repository's latest release API.

## Recommended order, not executed

1. Finish and verify the already authorized cwebp change; leave audio/video
   behavior alone in that batch.
2. Separately authorize correction of effective gallery wrapper selection and
   Python package pins; validate direct/SOCKS downloader paths without losing
   operator configuration.
3. Upgrade FFmpeg + ffprobe together, with existing media regression checks and
   a rollback copy. The benchmark alone does not validate all audio/video paths.
4. Refresh Go modules in a bounded batch, checking WA/store/SQLite behavior,
   CGO0 build, focused regressions and final repo gates before delivery.
5. Refresh release/CI action pins separately; treat OS/Python major changes as
   host maintenance, not bot upgrades.

Limits: no provider/model backend version audit, CVE audit, full transitive OS
shared-library inventory, fresh apt index, functional downloads/media tests,
race, device QA or update compatibility proof. `plans/STACK.md` contains older
historical pins (including Whatsmeow and SQLite); this audit does not silently
rewrite those pins or imply they were upgraded.
