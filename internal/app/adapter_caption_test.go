package app

import "github.com/imlangley/rhinzero-go/internal/commands"

// The live adapter must satisfy the caption-capable downloader surfaces;
// otherwise commands silently fall back to caption-less sends.
var (
	_ commands.CaptionedAudioMessenger    = (*waAdapter)(nil)
	_ commands.CaptionedDocumentMessenger = (*waAdapter)(nil)
)
