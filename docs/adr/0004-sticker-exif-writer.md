# ADR-0004 — Sticker EXIF writer: own RIFF writer vs webpexif vs bundling webpmux

- **Status:** ✅ Accepted (own RIFF/WebP chunk writer, pure Go)
- **Date:** 2026-11-11
- **Deciders:** rhinzero-go M0.3 spike
- **Evidence:** `spikes/sticker-exif/RESULTS.md` (all tests passing incl. byte-exact match vs node-webpmux), `spikes/sticker-exif/*.go`

## Context

rhinzero v1 relies on `node-webpmux` to inject WhatsApp's sticker pack metadata
(pack name / author / emoji) as an EXIF chunk into WebP files before sending.
v2 must do this in pure Go (no cgo, no Node subprocess). `nativewebp` v1.3.0 is
pinned for encoding but it is **not a muxer** — it cannot attach EXIF.

## Options considered

### A) `webpexif` (pure-Go EXIF lib on GitHub)
- **Pros:** existing library.
- **Cons:** untagged / very young; recon showed it is a general EXIF manipulator
  (TIFF-aware), heavier than needed. WhatsApp's sticker EXIF is a *fixed*
  22-byte TIFF header that never varies except for the JSON length.
- **Verdict:** rejected for now — overkill and adds supply-chain risk.

### B) Bundle `node-webpmux` (v1 approach, exec Node from Go)
- **Pros:** zero new code.
- **Cons:** drags a Node runtime into a Go binary's deployment story; violates
  v2 blueprint's "single static binary" direction; subprocess overhead per sticker.
- **Verdict:** rejected.

### C) Own RIFF/WebP chunk writer (~80 LOC)
- **Pros:** trivially small; WhatsApp's EXIF layout is internally documented
  now (see RESULTS.md "v1 structure notes"); round-trip testable with golden
  bytes; no new dependency; zero cgo.
- **Cons:** custom code to maintain. Mitigated by:
  - the on-disk layout is *fixed by v1* (byte-exact golden test against
    node-webpmux output catches drift);
  - the writer is opaque to the image bitstream (chunks pass through untouched),
    so an upstream codec change can't silently corrupt it.
- **Verdict:** **accepted**.

## Consequences

- `toolkit/media/sticker` (M1+) will own ~100 LOC of a self-contained RIFF
  chunk reader/writer — no new module pins in `plans/STACK.md`.
- `nativewebp` remains encoder-only; our writer post-processes its output.
- Device-rendering of written stickers (visual WhatsApp behaviour) is still
  **UNTESTED** and deferred to the M8 QA window; this ADR only covers
  byte-level correctness.
