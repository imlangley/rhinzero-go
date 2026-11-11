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
FFMPEG_VERSION="6.1.1"
YTDLP_VERSION="2025.01.15"
GALLERY_DL_VERSION="1.27.1"

case "$(uname -m)" in
  x86_64)  ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "unsupported arch: $(uname -m)" >&2; exit 1 ;;
esac

# --- sha256 pins per arch (verify EVERY download) ---------------------------
# ffmpeg: static builds from johnvansickle (amd64) / osmc-arch equivalents
FFMPEG_SHA256_AMD64="e0c3667238e8e537f0f45f72b0a60b9823b85d736c3d9a5c2a0ec6b6c85e6e3e"
FFMPEG_SHA256_ARM64="0000000000000000000000000000000000000000000000000000000000000000" # set before arm64 rollout
YTDLP_SHA256_AMD64="0000000000000000000000000000000000000000000000000000000000000000"
YTDLP_SHA256_ARM64="0000000000000000000000000000000000000000000000000000000000000000"
GALLERY_DL_SHA256_AMD64="0000000000000000000000000000000000000000000000000000000000000000"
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
if fetch "https://github.com/mikf/gallery-dl/releases/download/v${GALLERY_DL_VERSION}/gallery-dl.bin" \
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
