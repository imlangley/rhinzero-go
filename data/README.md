# data/ — runtime data (git-ignored)

Runtime-only files live here. Nothing in this directory is committed except
this README.

- `impact.ttf` — Microsoft-licensed Impact font for `.smeme`/meme rendering.
  Never commit it (license); it is installed on the host at
  `/opt/rhinzero/data/impact.ttf` and loaded at runtime by
  `internal/commands/render.go` (`RHINZERO_MEME_FONT` env overrides).
  Fallback when missing: embedded GoBold (BSD).
- `SF-Pro.ttf` — copied from the user's local `whatsapp_ss_ios` renderer source
  for the offline iOS `.qc`/`.iqc` canvas (`internal/media/quote`). Runtime
  asset only; do not commit or redistribute until the font license is verified.
  The renderer degrades safely (GoBold fallback) when the file is absent.
