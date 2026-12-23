package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// realMenuJPEG builds a decodable JPEG with noisy content so a large side
// exceeds the 64 KiB document-preview cap before normalization.
func realMenuJPEG(t *testing.T, side int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	seed := uint32(0x9e3779b9)
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			seed = seed*1664525 + 1013904223
			img.Set(x, y, color.RGBA{uint8(seed >> 24), uint8(seed >> 16), uint8(seed >> 8), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// useParityThumbnail points the thumbnail resolver at a real decodable JPEG
// and isolates the CWD so repo-level candidates never leak into tests.
func useParityThumbnail(t *testing.T) []byte {
	t.Helper()
	src := realMenuJPEG(t, 64)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", useTempThumbnail(t, src))
	t.Chdir(t.TempDir())
	return src
}

// menuHeaderFake is a media fake with the interactive prepare seam. It records
// the prepared kinds and returns a leaf that carries a marker DirectPath so
// tests can tell the prepared leaf apart from locally built images.
type menuHeaderFake struct {
	menuMediaTestMessenger
	prepared []string
	leafErr  error
}

func (m *menuHeaderFake) PrepareMediaLeaf(_ context.Context, kind string, _ []byte) (*waE2E.Message, error) {
	if m.leafErr != nil {
		return nil, m.leafErr
	}
	m.prepared = append(m.prepared, kind)
	switch kind {
	case "video":
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4"), DirectPath: proto.String("/prepared-video")}}, nil
	default:
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg"), DirectPath: proto.String("/prepared-img")}}, nil
	}
}

// menuDocFake adds the captioned menu-document seam to the media fake.
type menuDocFake struct {
	menuHeaderFake
	docs []sentMenuDoc
	err  error
}

type sentMenuDoc struct {
	fileName, mime, caption, quotedID string
	data, thumbnail                   []byte
}

func (m *menuDocFake) SendMenuDocument(_ context.Context, _, quotedID, fileName, mime, caption string, data, thumbnail []byte) error {
	if m.err != nil {
		return m.err
	}
	m.docs = append(m.docs, sentMenuDoc{fileName: fileName, mime: mime, caption: caption, quotedID: quotedID, data: data, thumbnail: thumbnail})
	return nil
}

func menuInteractiveWithSender(t *testing.T, h *harness) func() []*waE2E.Message {
	t.Helper()
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	t.Cleanup(func() { h.deps.InteractiveSender = nil })
	return func() []*waE2E.Message { return sent }
}

// TestMenuDefaultHeaderThumbnailPrecedence pins the header source contract:
// stored video → video header, stored image → product header from the prepared
// image, nothing stored → resolved thumbnail (local asset, then configured
// remote), nothing at all → text-only header. The product card is bot-owned,
// never the requesting sender.
func TestMenuDefaultHeaderThumbnailPrecedence(t *testing.T) {
	asset := useParityThumbnail(t)
	cases := []struct {
		name        string
		setup       func(t *testing.T, h *harness)
		wantMedia   func(t *testing.T, hdr *waE2E.InteractiveMessage_Header)
		wantPrepare []string
	}{
		{
			name:  "asset without stored media",
			setup: func(t *testing.T, h *harness) {},
			wantMedia: func(t *testing.T, hdr *waE2E.InteractiveMessage_Header) {
				pm := hdr.GetProductMessage()
				if pm == nil {
					t.Fatalf("asset thumbnail must become the product header: %+v", hdr.GetMedia())
				}
				if got := pm.GetProduct().GetProductImage().GetJPEGThumbnail(); string(got) != string(asset) {
					t.Fatalf("product image thumbnail = %d bytes, want the local asset", len(got))
				}
				if pm.GetProduct().GetProductID() != "rhinzero-menu" {
					t.Fatalf("productId = %q", pm.GetProduct().GetProductID())
				}
				if pm.GetBusinessOwnerJID() != "" {
					t.Fatalf("businessOwnerJid must stay empty without a bot identity, got %q", pm.GetBusinessOwnerJID())
				}
			},
			wantPrepare: []string{"image"},
		},
		{
			name: "stored image wins over asset",
			setup: func(t *testing.T, h *harness) {
				h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
				if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
					t.Fatal(err)
				}
			},
			wantMedia: func(t *testing.T, hdr *waE2E.InteractiveMessage_Header) {
				pm := hdr.GetProductMessage()
				if pm == nil {
					t.Fatalf("stored image must become the product header: %+v", hdr.GetMedia())
				}
				if got := pm.GetProduct().GetProductImage().GetDirectPath(); got != "/prepared-img" {
					t.Fatalf("product image = %q, want the prepared stored-media leaf", got)
				}
			},
			wantPrepare: []string{"image"},
		},
		{
			name: "stored video wins",
			setup: func(t *testing.T, h *harness) {
				h.deps.DownloadMedia = mediaDownload(tinyMP4(), "video/mp4")
				if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
					t.Fatal(err)
				}
			},
			wantMedia: func(t *testing.T, hdr *waE2E.InteractiveMessage_Header) {
				if hdr.GetVideoMessage() == nil {
					t.Fatalf("stored video must become the video header: %+v", hdr.GetMedia())
				}
			},
			wantPrepare: []string{"video"},
		},
		{
			name: "bot identity rides the product card",
			setup: func(t *testing.T, h *harness) {
				h.deps.BotJID = "6280000000000@s.whatsapp.net"
			},
			wantMedia: func(t *testing.T, hdr *waE2E.InteractiveMessage_Header) {
				if got := hdr.GetProductMessage().GetBusinessOwnerJID(); got != "6280000000000@s.whatsapp.net" {
					t.Fatalf("businessOwnerJid = %q, want the bot identity", got)
				}
			},
			wantPrepare: []string{"image"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.deps.Env = &config.Env{AuthDir: t.TempDir()}
			media := &menuHeaderFake{}
			h.deps.Media = media
			tc.setup(t, h)
			collect := menuInteractiveWithSender(t, h)
			if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
				t.Fatal(err)
			}
			sent := collect()
			if len(sent) != 1 {
				t.Fatalf("interactive sends = %d, want 1", len(sent))
			}
			hdr := menuInteractive(sent[0]).GetHeader()
			if !hdr.GetHasMediaAttachment() {
				t.Fatalf("header lost hasMediaAttachment: %+v", hdr.GetMedia())
			}
			tc.wantMedia(t, hdr)
			if strings.Join(media.prepared, ",") != strings.Join(tc.wantPrepare, ",") {
				t.Fatalf("prepared kinds = %v, want %v", media.prepared, tc.wantPrepare)
			}
		})
	}

	// Nothing stored and no thumbnail source: honest text-only header.
	h := newHarness(t)
	t.Setenv("RHINZERO_MENU_THUMBNAIL", "")
	t.Chdir(t.TempDir())
	media := &menuHeaderFake{}
	h.deps.Media = media
	collect := menuInteractiveWithSender(t, h)
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	sent := collect()
	hdr := menuInteractive(sent[0]).GetHeader()
	if hdr.GetHasMediaAttachment() || hdr.GetMedia() != nil {
		t.Fatalf("no-source header must stay text-only: %+v", hdr.GetMedia())
	}
	if len(media.prepared) != 0 {
		t.Fatalf("prepare seam called without any source: %v", media.prepared)
	}
}

// TestMenuThumbnailRemoteFallback pins the configured remote fallback: local
// candidates win, the remote URL is fetched only when they are absent, the
// fetched image is normalized to a real JPEG (never a raw PNG thumbnail), and
// failures degrade to no thumbnail.
func TestMenuThumbnailRemoteFallback(t *testing.T) {
	png := tinyMenuPNG(t)
	cases := []struct {
		name      string
		asset     bool
		remoteURL string
		fetch     func(t *testing.T, calls *[]string) func(context.Context, string) ([]byte, bool)
		wantJPEG  bool
		wantCalls int
	}{
		{
			name:      "local asset wins, remote untouched",
			asset:     true,
			remoteURL: "https://cdn.example.invalid/thumb.jpeg",
			wantCalls: 0,
		},
		{
			name:      "remote png normalized to jpeg",
			remoteURL: "https://cdn.example.invalid/thumb.png",
			fetch: func(t *testing.T, calls *[]string) func(context.Context, string) ([]byte, bool) {
				return func(_ context.Context, url string) ([]byte, bool) {
					*calls = append(*calls, url)
					return normalizeThumbnailJPEG(png)
				}
			},
			wantJPEG:  true,
			wantCalls: 1,
		},
		{
			name:      "remote failure degrades",
			remoteURL: "https://cdn.example.invalid/thumb.jpeg",
			fetch: func(t *testing.T, calls *[]string) func(context.Context, string) ([]byte, bool) {
				return func(_ context.Context, url string) ([]byte, bool) {
					*calls = append(*calls, url)
					return nil, false
				}
			},
			wantCalls: 1,
		},
		{
			name:      "non-http config never fetches",
			remoteURL: "ftp://cdn.example.invalid/thumb.jpeg",
			wantCalls: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.asset {
				useParityThumbnail(t)
			} else {
				t.Setenv("RHINZERO_MENU_THUMBNAIL", "")
				t.Chdir(t.TempDir())
			}
			h := newHarness(t)
			if tc.remoteURL != "" {
				if err := h.cfg.Update(func(fc *config.FileConfig) error {
					fc.Cfg.Menu.ThumbnailURL = tc.remoteURL
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			if tc.fetch != nil {
				prev := menuThumbnailFetch
				menuThumbnailFetch = tc.fetch(t, &calls)
				t.Cleanup(func() { menuThumbnailFetch = prev })
			}
			got := h.deps.menuThumbnail(context.Background())
			if len(calls) != tc.wantCalls {
				t.Fatalf("remote fetches = %d, want %d (%v)", len(calls), tc.wantCalls, calls)
			}
			switch {
			case tc.wantJPEG:
				if len(got) < 3 || got[0] != 0xFF || got[1] != 0xD8 {
					t.Fatalf("remote thumbnail is not a JPEG: %x", got[:min(3, len(got))])
				}
			case tc.asset:
				if len(got) == 0 {
					t.Fatal("local asset thumbnail lost")
				}
			default:
				if got != nil {
					t.Fatalf("failed remote must degrade to nil, got %d bytes", len(got))
				}
			}
		})
	}
}

// TestMenuFakeQuoteScoresThroughCommandCaller pins the v1 forwarding contract
// on the real command path and the raw thumbnail bytes (protobufjs decodes
// v1's base64 string; the wire field must carry JPEG bytes, not ASCII).
func TestMenuFakeQuoteScoresThroughCommandCaller(t *testing.T) {
	asset := useParityThumbnail(t)
	cases := []struct {
		variant string
		score   uint32
	}{
		{"interactive-product", 1},
		{"interactive-order", 999},
	}
	for _, tc := range cases {
		t.Run(tc.variant, func(t *testing.T) {
			h := newHarness(t)
			h.deps.Media = &menuHeaderFake{}
			collect := menuInteractiveWithSender(t, h)
			if err := invokeUX(t, h, uxEnvelope("menu", tc.variant), true); err != nil {
				t.Fatal(err)
			}
			sent := collect()
			if len(sent) != 1 {
				t.Fatalf("interactive sends = %d, want 1", len(sent))
			}
			ci := menuInteractive(sent[0]).GetContextInfo()
			if ci == nil {
				t.Fatal("fake quote contextInfo missing")
			}
			if !ci.GetIsForwarded() || ci.GetForwardingScore() != tc.score {
				t.Fatalf("forwarding = %d/%v, want %d/true", ci.GetForwardingScore(), ci.GetIsForwarded(), tc.score)
			}
			switch tc.variant {
			case "interactive-product":
				thumb := ci.GetQuotedMessage().GetProductMessage().GetProduct().GetProductImage().GetJPEGThumbnail()
				if string(thumb) != string(asset) {
					t.Fatalf("product thumbnail = %d bytes, want raw asset bytes", len(thumb))
				}
			case "interactive-order":
				thumb := ci.GetQuotedMessage().GetOrderMessage().GetThumbnail()
				if string(thumb) != string(asset) {
					t.Fatalf("order thumbnail = %q, want raw JPEG bytes (not ASCII base64)", thumb)
				}
			}
		})
	}
}

// TestMenuRealQuoteNotFabricated pins the real-incoming-quote contract for
// default/linkpreview/location: the quote names the actual command leaf, and
// with no resolved leaf no quote (and no fake location card) ships at all.
func TestMenuRealQuoteNotFabricated(t *testing.T) {
	cases := []struct {
		variant string
	}{
		{"default"}, {"linkpreview"}, {"location"},
	}
	for _, tc := range cases {
		for _, withLeaf := range []bool{true, false} {
			name := tc.variant
			if withLeaf {
				name += "/real-leaf"
			} else {
				name += "/no-leaf"
			}
			t.Run(name, func(t *testing.T) {
				h := newHarness(t)
				h.deps.Media = &menuHeaderFake{}
				collect := menuInteractiveWithSender(t, h)
				env := uxEnvelope("menu", tc.variant)
				if withLeaf {
					env.Raw = &waE2E.Message{Conversation: proto.String("!menu")}
				}
				if err := invokeUX(t, h, env, true); err != nil {
					t.Fatal(err)
				}
				sent := collect()
				if len(sent) != 1 {
					t.Fatalf("interactive sends = %d, want 1", len(sent))
				}
				im := menuInteractive(sent[0])
				ci := im.GetContextInfo()
				if tc.variant == "location" && im.GetHeader().GetLocationMessage() == nil {
					t.Fatal("location variant lost its location header")
				}
				if !withLeaf {
					if ci != nil {
						t.Fatalf("no-leaf %s must ship without a fabricated quote: %+v", tc.variant, ci)
					}
					return
				}
				if ci == nil {
					t.Fatalf("%s lost the real quote", tc.variant)
				}
				if ci.GetStanzaID() != env.MessageID || ci.GetParticipant() != env.SenderJID {
					t.Fatalf("quote identity = %q/%q, want the inbound command key", ci.GetStanzaID(), ci.GetParticipant())
				}
				// The quote carries the inbound leaf's content, on a copy whose
				// own ContextInfo is stripped (see wa.replyContextInfo): an
				// alias would let the inbound mention context ride the reply.
				if q := ci.GetQuotedMessage(); q == nil || q.GetConversation() != env.Raw.GetConversation() {
					t.Fatal("quote must carry the actual inbound leaf content")
				}
				if ci.GetQuotedMessage() == env.Raw {
					t.Fatal("quote must not alias the inbound leaf")
				}
				if ci.GetQuotedMessage().GetLocationMessage() != nil {
					t.Fatal("location variant must not fabricate a quoted location card")
				}
			})
		}
	}

	// A leaf without a resolvable sender (group message whose sender JID is
	// empty) must ship without a quote: the chat JID must never be fabricated
	// into the quoted participant.
	h := newHarness(t)
	h.deps.Media = &menuHeaderFake{}
	collect := menuInteractiveWithSender(t, h)
	env := uxEnvelope("menu", "default")
	env.Raw = &waE2E.Message{Conversation: proto.String("!menu")}
	env.SenderJID = ""
	if err := invokeUX(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	sent := collect()
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	if ci := menuInteractive(sent[0]).GetContextInfo(); ci != nil {
		t.Fatalf("no-sender default must ship without a quote: %+v", ci)
	}

	// A LID-addressed group quote must preserve the original sender namespace.
	h = newHarness(t)
	h.deps.Media = &menuHeaderFake{}
	collect = menuInteractiveWithSender(t, h)
	env = uxEnvelope("menu", "default")
	env.Raw = &waE2E.Message{Conversation: proto.String("!menu")}
	env.IsGroup = true
	env.SenderJID = "628111111111@s.whatsapp.net"
	env.SenderAddress = "30168034869324@lid"
	if err := invokeUX(t, h, env, true); err != nil {
		t.Fatal(err)
	}
	sent = collect()
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	if ci := menuInteractive(sent[0]).GetContextInfo(); ci == nil || ci.GetParticipant() != env.SenderAddress {
		t.Fatalf("group quote participant = %+v, want the wire LID", ci)
	}
}

// TestMenuDocumentV1Payload pins the document variant on the v1 wire payload
// (operator decision 2026-11-30): labelled `Rhinzero Menu` bytes, PDF name and
// MIME, caption + JPEG thumbnail + real quote id, only when a thumbnail
// exists, then the picker. A failed document send returns its cause and never
// replays.
func TestMenuDocumentV1Payload(t *testing.T) {
	source := realMenuJPEG(t, 1024) // raw bytes exceed the 64 KiB preview cap
	t.Setenv("RHINZERO_MENU_THUMBNAIL", useTempThumbnail(t, source))
	t.Chdir(t.TempDir())
	newDocHarness := func(t *testing.T) (*harness, *menuDocFake, func() []*waE2E.Message) {
		h := newHarness(t)
		media := &menuDocFake{}
		h.deps.Media = media
		return h, media, menuInteractiveWithSender(t, h)
	}

	t.Run("caption thumbnail and quote with the new seam", func(t *testing.T) {
		h, media, collect := newDocHarness(t)
		if err := invokeUX(t, h, uxEnvelope("menu", "document"), true); err != nil {
			t.Fatal(err)
		}
		sent := collect()
		if len(media.docs) != 1 {
			t.Fatalf("document sends = %d, want 1", len(media.docs))
		}
		doc := media.docs[0]
		if doc.fileName != "Rhinzero Menu.pdf" || doc.mime != "application/pdf" {
			t.Fatalf("document name/mime = %q/%q", doc.fileName, doc.mime)
		}
		if string(doc.data) != "Rhinzero Menu" {
			t.Fatalf("document bytes = %q, want the v1 payload", doc.data)
		}
		if !strings.Contains(doc.caption, menuCategoryHeading) {
			t.Fatalf("document caption lost the summary: %q", doc.caption)
		}
		if !bytes.HasPrefix(doc.thumbnail, []byte{0xFF, 0xD8, 0xFF}) {
			t.Fatalf("document preview is not a real JPEG: %d bytes", len(doc.thumbnail))
		}
		if len(doc.thumbnail) > menuDocumentMaxPreview {
			t.Fatalf("document preview = %d bytes, exceeds the %d transport cap", len(doc.thumbnail), menuDocumentMaxPreview)
		}
		if bytes.Equal(doc.thumbnail, source) {
			t.Fatal("document preview forwarded the raw source; want the bounded re-encode")
		}
		if doc.quotedID != "ux" {
			t.Fatalf("document quote id = %q, want the inbound message id", doc.quotedID)
		}
		if len(sent) != 1 {
			t.Fatalf("picker sends = %d, want 1", len(sent))
		}
		if len(decodeList(t, sent[0]).Sections) == 0 {
			t.Fatal("document variant picker lost the category sheet")
		}
		body := menuInteractive(sent[0]).GetBody().GetText()
		if strings.Contains(body, menuCategoryHeading) {
			t.Fatal("picker body repeats the captioned summary")
		}
		if len(h.msgr.replies) != 0 {
			t.Fatalf("document variant sent text bubbles: %v", h.msgr.replies)
		}
	})

	t.Run("no thumbnail skips the document", func(t *testing.T) {
		h, media, collect := newDocHarness(t)
		t.Setenv("RHINZERO_MENU_THUMBNAIL", "")
		t.Chdir(t.TempDir())
		if err := invokeUX(t, h, uxEnvelope("menu", "document"), true); err != nil {
			t.Fatal(err)
		}
		sent := collect()
		if len(media.docs) != 0 {
			t.Fatalf("document sent without a thumbnail: %d", len(media.docs))
		}
		if len(sent) != 1 {
			t.Fatal("picker must still send one category sheet when no document was sent")
		}
		if len(decodeList(t, sent[0]).Sections) == 0 {
			t.Fatal("picker lost its category sheet when no document was sent")
		}
		body := menuInteractive(sent[0]).GetBody().GetText()
		if !strings.Contains(body, "Pilih kategori") || strings.Contains(body, menuCategoryHeading) {
			t.Fatalf("picker body lost the compact fallback summary or repeated categories: %q", body)
		}
	})

	t.Run("send failure returns the cause without replay", func(t *testing.T) {
		h, media, collect := newDocHarness(t)
		media.err = context.DeadlineExceeded
		err := invokeUX(t, h, uxEnvelope("menu", "document"), true)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("document send error = %v, want the cause", err)
		}
		sent := collect()
		if len(sent) != 0 || len(h.msgr.replies) != 0 {
			t.Fatalf("failed document replayed: interactive=%d text=%v", len(sent), h.msgr.replies)
		}
	})

	t.Run("legacy document seam keeps the v1 bytes", func(t *testing.T) {
		h := newHarness(t)
		media := &docTestMedia{fakeMedia: &fakeMedia{}}
		h.deps.Media = media
		sent := menuInteractiveWithSender(t, h)
		if err := invokeUX(t, h, uxEnvelope("menu", "document"), true); err != nil {
			t.Fatal(err)
		}
		sentMsgs := sent()
		if len(media.docs) != 1 {
			t.Fatalf("legacy document sends = %d, want 1", len(media.docs))
		}
		if string(media.docs[0].data) != "Rhinzero Menu" || media.docs[0].mime != "application/pdf" {
			t.Fatalf("legacy document payload = %q/%q", media.docs[0].data, media.docs[0].mime)
		}
		// The legacy seam cannot carry the caption, so the compact summary rides
		// the picker body while the category rows stay in the native sheet.
		if len(sentMsgs) != 1 {
			t.Fatalf("legacy seam picker sends = %d, want 1 category sheet", len(sentMsgs))
		}
		if len(decodeList(t, sentMsgs[0]).Sections) == 0 {
			t.Fatal("legacy seam picker lost its category sheet")
		}
		if body := menuInteractive(sentMsgs[0]).GetBody().GetText(); !strings.Contains(body, "Pilih kategori") || strings.Contains(body, menuCategoryHeading) {
			t.Fatalf("legacy seam picker body lost compact summary: %q", body)
		}
	})
}

// TestMenuSummaryCarriesRuntimeFacts pins the restored v1 header facts from
// fields the runtime already owns: uptime, access mode, prefix, real command
// and category counts, date and the user role.
func TestMenuSummaryCarriesRuntimeFacts(t *testing.T) {
	h := newHarness(t)
	h.deps.Media = &menuHeaderFake{}
	collect := menuInteractiveWithSender(t, h)
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	sent := collect()
	body := menuInteractive(sent[0]).GetBody().GetText()
	for _, want := range []string{"TestBot", "Lama aktif", "Mode", "Prefix", "Perintah", "Tanggal", "Owner", "Pilih kategori"} {
		if !strings.Contains(body, want) {
			t.Fatalf("menu body lost %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, menuCategoryHeading) {
		t.Fatalf("menu body repeats the category rows:\n%s", body)
	}
	if len(decodeList(t, sent[0]).Sections) == 0 {
		t.Fatal("menu native sheet lost its category rows")
	}
	if !strings.Contains(body, "1 jam 30 menit") {
		t.Fatalf("uptime not rendered from StartedAt:\n%s", body)
	}
	if !strings.Contains(body, "Khusus pemilik bot") {
		t.Fatalf("access mode not rendered from config:\n%s", body)
	}
}
