#!/usr/bin/env bash
# provision-deps.sh — initial/repair install of the pinned external media
# binaries rhinzero-go depends on (Blueprint §8 M8.2, risk R12).
#
# - explicit version pins + sha256 verification (no blind curl|sh)
# - refuses to overwrite an existing binary unless RHIN_PROVISION_FORCE=1, so a
#   re-run can never silently downgrade a newer auto-updated binary
# - the running service refreshes yt-dlp/gallery-dl automatically from
#   checksum-verified releases (YTDLP_AUTO_UPDATE*/GALLERY_DL_AUTO_UPDATE*);
#   this script is for first provisioning and explicit repair only
# - atomic move into the target dir (never a half-written binary)
#
# Usage: sudo ./provision-deps.sh [target-dir]        (default /opt/rhinzero-go/.bin)
#        sudo RHIN_PROVISION_FORCE=1 ./provision-deps.sh   (explicit re-pin/repair)
#        ./provision-deps.sh --selftest               (guard checks only)
set -euo pipefail

# install_allowed <dst> <force>: fresh targets and explicit repairs are allowed;
# an existing binary is otherwise kept, which prevents silent downgrades.
install_allowed() {
  if [ ! -e "$1" ]; then return 0; fi
  if [ "${2:-0}" = "1" ]; then return 0; fi
  return 1
}

# swap_staged <bindir> <space-separated tool names> [mv-cmd]: promote only the
# exact candidates staged by this invocation. The current binary is never
# removed first: a backup is hardlinked (or copied) under .old while current
# stays in place, then the staged file is renamed straight over it (atomic on
# Linux). A stale "$tool.new" from a failed past run is never selected, so it
# cannot overwrite current or be executed; leftover files are ignored.
swap_staged() {
  local bindir="$1" staged="$2" mvc="${3:-mv}" b
  for b in $staged; do
    local dst="$bindir/$b" src="$bindir/$b.new" old="$bindir/$b.old" tmp="$bindir/$b.old.tmp"
    if [ -e "$dst" ]; then
      # Back up without removing current (hardlink; else a durable copy). If no
      # backup can be established, abort and keep the current binary untouched.
      if ! ln "$dst" "$old" 2>/dev/null; then
        if ! cp -p "$dst" "$tmp"; then
          echo "ERROR: cannot copy backup for $b; keeping current" >&2
          return 1
        fi
        if ! "$mvc" -f "$tmp" "$old"; then
          echo "ERROR: cannot establish backup for $b; keeping current" >&2
          return 1
        fi
      fi
    fi
    # Directly rename staged over current. On Linux this is atomic, so a failure
    # leaves current in place; a first install has no existing entry to replace.
    if ! "$mvc" -f "$src" "$dst"; then
      echo "ERROR: cannot promote $b; current left in place" >&2
      return 1
    fi
    rm -f "$old" "$tmp"
    echo "installed $b -> $dst"
  done
}

if [ "${1:-}" = "--selftest" ]; then
  selftest_dir=$(mktemp -d)
  trap 'rm -rf "$selftest_dir"' EXIT
  # Existing current + a stale .new from a past failed run, with no FORCE.
  printf 'CURRENT' > "$selftest_dir/yt-dlp"
  printf 'STALE' > "$selftest_dir/yt-dlp.new"
  if install_allowed "$selftest_dir/yt-dlp" 0; then
    echo "FAIL: allowed overwrite without force" >&2; exit 1
  fi
  swap_staged "$selftest_dir" "" >/dev/null
  if [ "$(cat "$selftest_dir/yt-dlp")" != "CURRENT" ]; then
    echo "FAIL: stale .new promoted over the current binary" >&2; exit 1
  fi
  if [ "$(cat "$selftest_dir/yt-dlp.new")" != "STALE" ]; then
    echo "FAIL: stale .new was modified or removed" >&2; exit 1
  fi
  # A fresh target is installable.
  if ! install_allowed "$selftest_dir/missing" 0; then
    echo "FAIL: refused a fresh install" >&2; exit 1
  fi

  # Backup-creation failure must leave the current binary usable. A pre-existing
  # .old forces the copy fallback; a failing mv for the .old step aborts it.
  bdir="$selftest_dir/backup_fail"
  mkdir "$bdir"
  printf 'CURRENT' > "$bdir/yt-dlp"
  printf 'STALEOLD' > "$bdir/yt-dlp.old"
  printf 'NEW' > "$bdir/yt-dlp.new"
  fail_backup_mv() { case "$3" in *.old) return 1;; esac; command mv "$@"; }
  if swap_staged "$bdir" "yt-dlp" fail_backup_mv >/dev/null; then
    echo "FAIL: swap succeeded without a backup" >&2; exit 1
  fi
  if [ "$(cat "$bdir/yt-dlp")" != "CURRENT" ]; then
    echo "FAIL: backup failure removed/changed current" >&2; exit 1
  fi

  # Staged-promotion failure must leave the current binary usable.
  pdir="$selftest_dir/promote_fail"
  mkdir "$pdir"
  printf 'CURRENT' > "$pdir/yt-dlp"
  printf 'NEW' > "$pdir/yt-dlp.new"
  fail_promote_mv() { case "$2" in *.new) return 1;; esac; command mv "$@"; }
  if swap_staged "$pdir" "yt-dlp" fail_promote_mv >/dev/null; then
    echo "FAIL: swap succeeded despite a failed promotion" >&2; exit 1
  fi
  if [ "$(cat "$pdir/yt-dlp")" != "CURRENT" ]; then
    echo "FAIL: promotion failure removed/changed current" >&2; exit 1
  fi

  # Explicit repair stages its own candidate and does promote it.
  if ! install_allowed "$selftest_dir/yt-dlp" 1; then
    echo "FAIL: force did not allow overwrite" >&2; exit 1
  fi
  printf 'NEW' > "$selftest_dir/yt-dlp.new"
  swap_staged "$selftest_dir" "yt-dlp" >/dev/null
  if [ "$(cat "$selftest_dir/yt-dlp")" != "NEW" ]; then
    echo "FAIL: forced repair did not promote the staged candidate" >&2; exit 1
  fi
  echo "selftest ok"
  exit 0
fi

BIN_DIR="${1:-/opt/rhinzero-go/.bin}"
TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT

# --- version pins: bump deliberately, never automatically -------------------
# ffmpeg: latest upstream stable is 9.1 (2026-11-20), but the legacy
# johnvansickle static-tarball listing returned HTTP 403 on 2026-11-25, so there
# is no primary hash to pin for that fallback; the zero guard below keeps it
# disabled. A system ffmpeg or a separately verified .bin install is required.
YTDLP_VERSION="2026.11.23"
GALLERY_DL_VERSION="1.32.21"

case "$(uname -m)" in
  x86_64)  ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "unsupported arch: $(uname -m)" >&2; exit 1 ;;
esac

# --- sha256 pins per arch (verify EVERY download) ---------------------------
# ffmpeg: static builds from johnvansickle (amd64) / osmc-arch equivalents
# ffmpeg: no primary-published sha256 available for the static tarball (403) —
# zero guard intentionally disables that fallback; do not fabricate a hash.
FFMPEG_SHA256_AMD64="0000000000000000000000000000000000000000000000000000000000000000"
FFMPEG_SHA256_ARM64="0000000000000000000000000000000000000000000000000000000000000000"
# yt-dlp SHA2-256SUMS @ 2026.11.23, entry yt-dlp_linux.
YTDLP_SHA256_AMD64="249ddb058234276bc449b9cd9492aad9f133bda5923c61a9e39983ae114ef17d"
YTDLP_SHA256_ARM64="0000000000000000000000000000000000000000000000000000000000000000"
# gallery-dl SHA256SUMS @ v1.32.21 (Codeberg), entry gallery-dl.bin.
GALLERY_DL_SHA256_AMD64="a0adde5c659a621218ab3d5e41e7b8c5d1578827cc2765436aa2767488a8b180"
GALLERY_DL_SHA256_ARM64="0000000000000000000000000000000000000000000000000000000000000000"

sha_for() { # <var-prefix> <arch>
  local prefix="$1" arch="$2"
  local var="${prefix}_SHA256_${arch^^}"
  echo "${!var}"
}

fetch() { # <url> <out> <expected-sha256>
  local url="$1" out="$2" want="$3"
  if [ -z "$want" ] || [ "$want" = "0000000000000000000000000000000000000000000000000000000000000000" ]; then
    echo "FATAL: no sha256 pin recorded for $out ($ARCH); refusing to install unverified binary" >&2
    exit 1
  fi
  echo "downloading $url"
  curl -fsSL --retry 3 -o "$out" "$url"
  echo "$want  $out" | sha256sum -c -
}

mkdir -p "$BIN_DIR"

# STAGED records the tools this run actually fetched and verified. Only these are
# promoted by swap_staged; any pre-existing "$tool.new" is never considered.
STAGED=""
stage() { # <name> <verified-src>
  install -m 0755 "$2" "$BIN_DIR/$1.new"
  STAGED="$STAGED $1"
}

# --- system ffmpeg via apt when available (else pinned static build) --------
if command -v ffmpeg >/dev/null 2>&1; then
  echo "ffmpeg already present: $(ffmpeg -version | head -1)"
elif command -v apt-get >/dev/null 2>&1; then
  apt-get update -qq && apt-get install -y -qq ffmpeg
elif install_allowed "$BIN_DIR/ffmpeg" "${RHIN_PROVISION_FORCE:-0}"; then
  fetch "https://johnvansickle.com/ffmpeg/releases/ffmpeg-release-${ARCH}-static.tar.xz" \
    "$TMP_DIR/ffmpeg.tar.xz" "$(sha_for FFMPEG "$ARCH")"
  tar -xJf "$TMP_DIR/ffmpeg.tar.xz" -C "$TMP_DIR"
  stage ffmpeg "$TMP_DIR"/ffmpeg-*-static/ffmpeg
else
  echo "keeping existing ffmpeg ($BIN_DIR/ffmpeg); set RHIN_PROVISION_FORCE=1 to reinstall" >&2
fi

# --- yt-dlp (single pinned binary) ------------------------------------------
if install_allowed "$BIN_DIR/yt-dlp" "${RHIN_PROVISION_FORCE:-0}"; then
  if fetch "https://github.com/yt-dlp/yt-dlp/releases/download/${YTDLP_VERSION}/yt-dlp_linux" \
    "$TMP_DIR/yt-dlp" "$(sha_for YTDLP "$ARCH")"; then
    stage yt-dlp "$TMP_DIR/yt-dlp"
  fi
else
  echo "keeping existing yt-dlp ($BIN_DIR/yt-dlp); set RHIN_PROVISION_FORCE=1 to reinstall" >&2
fi

# --- gallery-dl (single pinned binary) --------------------------------------
# gallery-dl: GitHub releases carry 0 assets; binaries are published on Codeberg.
if install_allowed "$BIN_DIR/gallery-dl" "${RHIN_PROVISION_FORCE:-0}"; then
  if fetch "https://codeberg.org/mikf/gallery-dl/releases/download/v${GALLERY_DL_VERSION}/gallery-dl.bin" \
    "$TMP_DIR/gallery-dl" "$(sha_for GALLERY_DL "$ARCH")"; then
    stage gallery-dl "$TMP_DIR/gallery-dl"
  fi
else
  echo "keeping existing gallery-dl ($BIN_DIR/gallery-dl); set RHIN_PROVISION_FORCE=1 to reinstall" >&2
fi

# --- atomic swap: only tools staged (and verified) by this run --------------
swap_staged "$BIN_DIR" "$STAGED"

echo "provisioning complete: $(ls -1 "$BIN_DIR" | tr '\n' ' ')"
