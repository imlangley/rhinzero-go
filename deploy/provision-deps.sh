#!/usr/bin/env bash
# provision-deps.sh — pinned, checksum-verified install of the external media
# binaries rhinzero-go depends on (Blueprint §8 M8.2, risk R12).
#
# - explicit version pins + sha256 verification (no blind curl|sh)
# - atomic move into /opt/rhinzero-go/.bin (never a half-written binary)
# - NO background auto-update; re-run this script manually to upgrade.
#
# Usage: sudo ./provision-deps.sh [target-dir]   (default /opt/rhinzero-go/.bin)
set -euo pipefail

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

# --- system ffmpeg via apt when available (else pinned static build) --------
if command -v ffmpeg >/dev/null 2>&1; then
  echo "ffmpeg already present: $(ffmpeg -version | head -1)"
elif command -v apt-get >/dev/null 2>&1; then
  apt-get update -qq && apt-get install -y -qq ffmpeg
else
  fetch "https://johnvansickle.com/ffmpeg/releases/ffmpeg-release-${ARCH}-static.tar.xz" \
    "$TMP_DIR/ffmpeg.tar.xz" "$(sha_for FFMPEG "$ARCH")"
  tar -xJf "$TMP_DIR/ffmpeg.tar.xz" -C "$TMP_DIR"
  install -m 0755 "$TMP_DIR"/ffmpeg-*-static/ffmpeg "$BIN_DIR/ffmpeg.new"
fi

# --- yt-dlp (single pinned binary) ------------------------------------------
if fetch "https://github.com/yt-dlp/yt-dlp/releases/download/${YTDLP_VERSION}/yt-dlp_linux" \
  "$TMP_DIR/yt-dlp" "$(sha_for YTDLP "$ARCH")"; then
  install -m 0755 "$TMP_DIR/yt-dlp" "$BIN_DIR/yt-dlp.new"
fi

# --- gallery-dl (single pinned binary) --------------------------------------
# gallery-dl: GitHub releases carry 0 assets; binaries are published on Codeberg.
if fetch "https://codeberg.org/mikf/gallery-dl/releases/download/v${GALLERY_DL_VERSION}/gallery-dl.bin" \
  "$TMP_DIR/gallery-dl" "$(sha_for GALLERY_DL "$ARCH")"; then
  install -m 0755 "$TMP_DIR/gallery-dl" "$BIN_DIR/gallery-dl.new"
fi

# --- atomic swap -------------------------------------------------------------
for b in ffmpeg yt-dlp gallery-dl; do
  if [ -f "$BIN_DIR/$b.new" ]; then
    mv -f "$BIN_DIR/$b" "$BIN_DIR/$b.old" 2>/dev/null || true
    mv "$BIN_DIR/$b.new" "$BIN_DIR/$b"
    rm -f "$BIN_DIR/$b.old"
    echo "installed $b -> $BIN_DIR/$b"
  fi
done

echo "provisioning complete: $(ls -1 "$BIN_DIR" | tr '\n' ' ')"
