package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// Menu variants follow v1 others.js:295-297 (args > cfg.menu.activeType >
// "default"). v2 ships every listed variant: default, linkpreview, catalog,
// document, the fake-quote variants (interactive-product, interactive-order,
// location) and their quoted submenu. "rich" stays an honest text answer
// (operator scope-out 2026-11-28). v1 also plays a random menu audio after the
// menu (others.js:869-878); that second outgoing send is intentionally not
// ported while the one-deliverable rule stands.
var menuTypes = map[string]bool{
	"default":             true,
	"catalog":             true,
	"location":            true,
	"document":            true,
	"linkpreview":         true,
	"rich":                true,
	"interactive-product": true,
	"interactive-order":   true,
}

// menuMediaTypes are the variants that consume the stored menu media.
var menuMediaTypes = map[string]bool{"default": true, "linkpreview": true, "catalog": true}

func (dp *Deps) menu() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if dp.Router == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "menu-nya belum siap nih, coba lagi bentar ya.")
		}
		prefix := menuPrefix(cc.Envelope.Prefix)
		botName := dp.botDisplayName()
		role := "Pengguna"
		if cc.IsOwner {
			role = "Owner"
		}
		arg := ""
		submenu := false
		if len(cc.Envelope.Args) > 0 {
			// v1 matches the category on the first token; --content may ride the
			// same token ("umum --content") or follow it. Legacy --page tokens
			// are ignored: the category picker is one full list.
			fields := strings.Fields(cc.Envelope.Args[0])
			for _, f := range append(fields, cc.Envelope.Args[1:]...) {
				if f == "--content" {
					submenu = true
					continue
				}
				if strings.HasPrefix(f, "--page=") {
					continue
				}
				if arg == "" {
					arg = strings.ToLower(f)
				}
			}
		}
		categories := visibleMenuCategories(dp.Router, cc.IsOwner, cc.Envelope.IsGroup)

		switch {
		case arg == "all":
			// Same stored-media + full-text path as .allmenu (operator: media in
			// both), plus the route pointer notice.
			return dp.menuAllBody(ctx, cc, prefix, true)
		case arg != "" && menuTypes[arg]:
			// Menu type is a GLOBAL owner decision (.set menu). A non-owner
			// typing `.menu <type>` gets the active type, never a per-user
			// override; the owner keeps the one-shot preview.
			if !cc.IsOwner {
				arg = dp.activeMenuType()
			}
			return dp.sendMenuVariant(ctx, cc, prefix, botName, role, arg, categories)
		case arg == "":
			return dp.sendMenuVariant(ctx, cc, prefix, botName, role, dp.activeMenuType(), categories)
		}

		filtered := make([]dispatch.CatalogEntry, 0, 1)
		category := canonicalMenuCategory(arg)
		for _, cat := range categories {
			if canonicalMenuCategory(cat.Category) == category {
				filtered = append(filtered, cat)
			}
		}
		if len(filtered) == 0 {
			rows := make([]string, 0, len(categories))
			for _, cat := range categories {
				rows = append(rows, uiItem(menuCategoryLabel(cat.Category)))
			}
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				fmt.Sprintf("gua ga nemu kategori %q nih.\n\n%s", arg, uiCard("KATEGORI", rows...)))
		}
		// --content ports v1's submenu: the command list quotes the per-category
		// order card (others.js:341-370).
		if submenu {
			thumbnail := dp.menuThumbnail(ctx)
			ci, err := interactive.BuildOrderMenuQuote(thumbnail)
			if err != nil {
				return fmt.Errorf("menu submenu quote: %w", err)
			}
			label := menuCategoryLabel(category)
			order := ci.QuotedMessage.OrderMessage
			order.Message = proto.String(label + " Menu")
			order.OrderTitle = proto.String(label + " Menu")
			order.TotalCurrencyCode = proto.String(label + " Category")
			ci.MentionedJID = nil
			ci.ForwardingScore = proto.Uint32(1)
			ci.IsForwarded = proto.Bool(true)
			for _, chunk := range chunkMenuText(renderMenuList(prefix, category, filtered) + menuFallbackNotice(prefix)) {
				if err := cc.Reply.Send(ctx, cc.Envelope.ChatJID, &waE2E.Message{
					ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(chunk), ContextInfo: ci},
				}); err != nil {
					return err
				}
			}
			return nil
		}
		return dp.replyMenuText(ctx, cc, renderMenuList(prefix, category, filtered)+menuFallbackNotice(prefix))
	}
}

// menuAllBody is the shared full-menu body of `.menu all`, `.allmenu` and
// `.menuall`. The stored media carries the COMPLETE menu as its caption in the
// one native image/video leaf (the pinned whatsmeow paired-device path adds no
// caption bound — internal/wa/send.go writes Caption verbatim), so media and
// full text never split into two bubbles. Without stored media the text follows
// the app-level chunk cap below.
func (dp *Deps) menuAllBody(ctx context.Context, cc *dispatch.CommandContext, prefix string, withNotice bool) error {
	text := renderMenuList(prefix, "all", visibleMenuCategories(dp.Router, cc.IsOwner, cc.Envelope.IsGroup))
	if withNotice {
		text += menuFallbackNotice(prefix)
	}
	if dp.Media != nil {
		if kind, data, ok := dp.menuMedia(); ok {
			if err := dp.sendMenuMedia(ctx, cc, kind, data, text); err != nil {
				return fmt.Errorf("menu media: %w", err)
			}
			cc.MarkEffect()
			return nil
		}
	}
	return dp.replyMenuText(ctx, cc, text)
}

// menuAll is the plain-text full menu (.allmenu / .menuall): the fallback for
// devices that render no interactive list or buttons. With stored menu media
// the full text rides as the media caption (one deliverable); without it the
// text alone is the deliverable.
func (dp *Deps) menuAll() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if dp.Router == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "menu-nya belum siap nih, coba lagi bentar ya.")
		}
		return dp.menuAllBody(ctx, cc, menuPrefix(cc.Envelope.Prefix), false)
	}
}

// activeMenuType is v1 cfg.menu.activeType, normalised to a shipped variant.
func (dp *Deps) activeMenuType() string {
	if dp.Config != nil {
		if snap := dp.Config.Snapshot(); snap != nil {
			if active := strings.ToLower(strings.TrimSpace(snap.Cfg.Menu.ActiveType)); menuTypes[active] {
				return active
			}
		}
	}
	return "default"
}

// menuWebURL is the only CTA target v2 accepts: the configured public channel
// URL. Empty means no CTA button (never a hardcoded operator page). Only a
// real absolute http(s) URL with a host and no userinfo qualifies.
func (dp *Deps) menuWebURL() string {
	if dp.Config == nil {
		return ""
	}
	snap := dp.Config.Snapshot()
	if snap == nil {
		return ""
	}
	u := strings.TrimSpace(snap.Cfg.Menu.ChID.ChannelURL)
	parsed, err := url.Parse(u)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return u
	}
	return ""
}

// menuFallbackNoticeLead is the stable notice prefix so chunkMenuText can keep
// the fallback notice attached only to the final menu chunk.
const menuFallbackNoticeLead = "- daftar atau tombol ga muncul? ketik "

// menuFallbackNotice is the ASCII escape hatch for devices that do not render
// native lists or buttons. It names both registered text routes.
func menuFallbackNotice(prefix string) string {
	return "\n\n" + menuFallbackNoticeLead + uiCommand(prefix+"allmenu") + " atau " + uiCommand(prefix+"menuall")
}

// menuHeaderPreparer is the optional media seam the WA adapter implements:
// upload + build one image/video leaf without sending, for an interactive
// picker header (v1 others.js menu header media).
type menuHeaderPreparer interface {
	PrepareMediaLeaf(ctx context.Context, kind string, data []byte) (*waE2E.Message, error)
}

// menuTextChunkRunes bounds one text bubble. This is an APPLICATION bound for
// the text-only paths (no stored media): large enough that any realistic full
// registered menu stays in ONE bubble, small enough to stay well under the
// client text envelope. It is not claimed as a transport-enforced hard limit;
// the native media caption path (menuAllBody) does not chunk at all.
const menuTextChunkRunes = 30000

// chunkMenuText splits rendered menu text at line boundaries. Each chunk keeps
// the first-line heading (e.g. `*MENU*`) when present; complete rows survive
// exactly once; the trailing fallback notice rides only the final chunk. A
// single row longer than the cap stays whole in its own chunk.
func chunkMenuText(text string) []string {
	if utf8.RuneCountInString(text) <= menuTextChunkRunes {
		return []string{text}
	}
	body, notice := text, ""
	if idx := strings.LastIndex(text, "\n\n"+menuFallbackNoticeLead); idx >= 0 {
		body, notice = text[:idx], text[idx:]
	}
	lines := strings.Split(body, "\n")
	head := ""
	if len(lines) > 1 && len(lines[0]) > 2 && strings.HasPrefix(lines[0], "*") && strings.HasSuffix(lines[0], "*") {
		head, lines = lines[0], lines[1:]
	}
	headerRunes := 0
	if head != "" {
		headerRunes = utf8.RuneCountInString(head) + 1
	}
	budget := menuTextChunkRunes - headerRunes - utf8.RuneCountInString(notice)
	if budget < 0 {
		budget = 0
	}
	var chunks []string
	var cur []string
	curRunes := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		part := cur
		if head != "" {
			part = append([]string{head}, cur...)
		}
		chunks = append(chunks, strings.Join(part, "\n"))
		cur = nil
		curRunes = 0
	}
	for _, line := range lines {
		n := utf8.RuneCountInString(line)
		add := n
		if len(cur) > 0 {
			add++ // newline before this row
		}
		if len(cur) > 0 && curRunes+add > budget {
			flush()
			add = n
		}
		cur = append(cur, line)
		curRunes += add
	}
	flush()
	if len(chunks) == 0 {
		return []string{text}
	}
	chunks[len(chunks)-1] += notice
	return chunks
}

// replyMenuText sends the rendered menu in bounded chunks.
func (dp *Deps) replyMenuText(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	for _, chunk := range chunkMenuText(text) {
		if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, chunk); err != nil {
			return err
		}
	}
	return nil
}

// replyMenuCatalogText ports v1's catalog summary quote (others.js:635-666): the
// same bounded text chunks, each carrying the synthetic product card. v1
// uploads the thumbnail and embeds the uploaded image as the product image; the
// JPEGThumbnail bytes keep the quote alive when the prepare seam is absent.
// No thumbnail = plain text, matching the v1 fallback; never a hard failure.
func (dp *Deps) replyMenuCatalogText(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	thumbnail := dp.menuThumbnail(ctx)
	if len(thumbnail) == 0 {
		return dp.replyMenuText(ctx, cc, text)
	}
	ci, err := interactive.BuildProductMenuQuote(thumbnail)
	if err != nil {
		slog.Warn("menu_catalog_quote_failed", "err", err.Error())
		return dp.replyMenuText(ctx, cc, text)
	}
	if prep, can := dp.Media.(menuHeaderPreparer); can {
		if leaf, prepErr := prep.PrepareMediaLeaf(ctx, "image", thumbnail); prepErr == nil && leaf.GetImageMessage() != nil {
			if pm := ci.GetQuotedMessage().GetProductMessage(); pm != nil && pm.GetProduct() != nil {
				pm.Product.ProductImage = leaf.GetImageMessage()
			}
		}
	}
	ci.MentionedJID = nil
	ci.ForwardingScore = proto.Uint32(1)
	ci.IsForwarded = proto.Bool(true)
	for _, chunk := range chunkMenuText(text) {
		if err := cc.Reply.Send(ctx, cc.Envelope.ChatJID, &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(chunk), ContextInfo: ci},
		}); err != nil {
			return err
		}
	}
	return nil
}

// unsupportedMenuVariant explains the precise missing seam for a variant that
// cannot be honestly built yet. Never claims the type is supported.
func unsupportedMenuVariant(variant string) string {
	switch variant {
	case "rich":
		// Not ported by operator decision; never claim pending support.
		return "menu rich ga tersedia. pakai tipe menu lain ya."
	default:
		return "menu " + variant + " belum bisa dikirim nih, coba tipe lain ya."
	}
}

// sendMenuVariant renders one menu variant. The normal live menu is ONE
// interactive bubble: stored media is embedded in its header and the summary
// rides its body. Text is sent only when interactive delivery is unavailable,
// construction fails before any send, or the server definitively rejects the
// stanza. An ambiguous send error is returned without replaying the menu.
func (dp *Deps) sendMenuVariant(ctx context.Context, cc *dispatch.CommandContext, prefix, botName, role, variant string, categories []dispatch.CatalogEntry) error {
	summary := uiJoin(dp.menuHeaderCard(botName, cc.Envelope.PushName, role, prefix, categories),
		renderMenuSummary(botName, cc.Envelope.PushName, role, prefix, categories))

	if variant == "location" || variant == "interactive-product" || variant == "interactive-order" {
		sent, err := dp.sendMenuList(ctx, cc, prefix, botName, variant, summary, interactive.ListHeaderMedia{}, categories)
		if err != nil {
			return err
		}
		if sent {
			return nil
		}
		return dp.replyMenuText(ctx, cc, summary)
	}
	if !menuMediaTypes[variant] {
		// document does not consume stored menu media.
		if variant == "document" {
			// v1 (others.js:722-753, operator fidelity 2026-11-30): the labelled
			// document rides caption + thumbnail + quote only when a thumbnail
			// exists, then the picker. The preview is normalized to a real JPEG
			// within the shared 64 KiB document-thumbnail cap so the send never
			// bounces on size/format.
			thumbnail := dp.menuDocumentThumbnail(ctx)
			docSent := false
			if len(thumbnail) > 0 {
				captioned, err := dp.sendMenuDocument(ctx, cc, summary, thumbnail)
				if err != nil {
					return err
				}
				docSent = captioned
			}
			body := summary
			if docSent {
				// The captioned document already carries the summary (v1 picker
				// body is a bare placeholder after it).
				body = ""
			}
			sent, err := dp.sendMenuList(ctx, cc, prefix, botName, variant, body, interactive.ListHeaderMedia{}, categories)
			if err != nil {
				return err
			}
			if sent {
				return nil
			}
			if !docSent {
				return dp.replyMenuText(ctx, cc, summary)
			}
			// Degraded client that renders no picker still received the summary
			// in the document caption; do not duplicate it.
			return nil
		}
		// Honest text with the precise missing seam; still a complete text menu.
		if err := dp.replyMenuText(ctx, cc, uiWarn(unsupportedMenuVariant(variant))+"\n\n"+summary); err != nil {
			return err
		}
		return nil
	}

	if variant == "catalog" {
		// v1 keeps the product-quoted summary as its own bubble; the picker
		// follows only when interactive delivery is available.
		if err := dp.replyMenuCatalogText(ctx, cc, summary); err != nil {
			return err
		}
		_, err := dp.sendMenuList(ctx, cc, prefix, botName, variant, "", interactive.ListHeaderMedia{}, categories)
		return err
	}

	// default / linkpreview: one picker bubble with the v1 product/video header
	// and the complete summary in its body.
	header := dp.menuHeaderMedia(ctx, variant, botName)
	body := summary
	if variant == "linkpreview" {
		if url := dp.menuWebURL(); url != "" {
			body = "Web: " + url + "\n" + body
		}
	}
	sent, err := dp.sendMenuList(ctx, cc, prefix, botName, variant, body, header, categories)
	if err != nil {
		return err
	}
	if sent {
		return nil
	}
	return dp.sendMenuCaptionOrText(ctx, cc, summary)
}

// menuHeaderMedia prepares (uploads without sending) the picker header media
// for the default/linkpreview variants. Header precedence is an engineering
// decision (2026-11-30), not a literal user instruction: an active stored video
// product header; with nothing stored the resolved thumbnail (local asset,
// then configured remote) is uploaded for the product header; no source keeps
// the text-only header. Missing/unsupported seams and preparation errors never
// cause a second standalone media message beside the live interactive menu.
func (dp *Deps) menuHeaderMedia(ctx context.Context, variant, botName string) interactive.ListHeaderMedia {
	var header interactive.ListHeaderMedia
	if dp.Media == nil || (variant != "default" && variant != "linkpreview") {
		return header
	}
	prep, can := dp.Media.(menuHeaderPreparer)
	if !can {
		return header
	}
	if kind, data, ok := dp.menuMedia(); ok {
		leaf, err := prep.PrepareMediaLeaf(ctx, kind, data)
		if err != nil {
			slog.Warn("menu_media_prepare_failed", "err", err.Error())
			return header
		}
		switch {
		case leaf.GetVideoMessage() != nil:
			header.Video = leaf.GetVideoMessage()
		case leaf.GetImageMessage() != nil:
			header.Product = menuProductHeader(leaf.GetImageMessage(), botName, dp.BotJID)
		default:
			slog.Warn("menu_media_prepare_unsupported", "kind", kind)
		}
		return header
	}
	thumbnail := dp.menuThumbnail(ctx)
	if len(thumbnail) == 0 {
		return header
	}
	leaf, err := prep.PrepareMediaLeaf(ctx, "image", thumbnail)
	if err != nil {
		slog.Warn("menu_media_prepare_failed", "err", err.Error())
		return header
	}
	if img := leaf.GetImageMessage(); img != nil {
		// The upload normally supplies its own thumbnail; a seam that returns
		// only a descriptor still gets the local JPEG so the product card has
		// one preview image (never a PNG in the JPEGThumbnail field).
		if len(img.GetJPEGThumbnail()) == 0 && isThumbnailJPEG(thumbnail) {
			img.JPEGThumbnail = append([]byte(nil), thumbnail...)
		}
		header.Product = menuProductHeader(img, botName, dp.BotJID)
	}
	return header
}

// menuProductHeader builds the v1 default header product card
// (others.js:600-613) from an uploaded image leaf. BusinessOwnerJID carries the
// bot's own identity when known — v1 forged the requesting sender there, which
// would let any user appear as the shop.
func menuProductHeader(img *waE2E.ImageMessage, botName, botJID string) *waE2E.ProductMessage {
	product := &waE2E.ProductMessage{
		Product: &waE2E.ProductMessage_ProductSnapshot{
			ProductImage:      img,
			ProductID:         proto.String("rhinzero-menu"),
			Title:             proto.String(botName),
			Description:       proto.String("WhatsApp Bot"),
			CurrencyCode:      proto.String("IDR"),
			PriceAmount1000:   proto.Int64(0),
			ProductImageCount: proto.Uint32(1),
		},
	}
	if jid := strings.TrimSpace(botJID); strings.Contains(jid, "@") {
		product.BusinessOwnerJID = proto.String(jid)
	}
	return product
}

// menuDocumentSender is the optional captioned-document seam the live adapter
// implements (waAdapter.SendMenuDocument): one document leaf carrying the
// v1-labelled bytes with caption, JPEG thumbnail and trusted quote.
type menuDocumentSender interface {
	SendMenuDocument(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, data, thumbnail []byte) error
}

// menuDocumentV1Name and menuDocumentV1Bytes are the exact v1 payload
// (others.js:726-728, operator fidelity 2026-11-30): the labelled bytes are not
// a structurally valid PDF and are sent verbatim, never re-encoded.
const (
	menuDocumentV1Name  = "Rhinzero Menu.pdf"
	menuDocumentV1Mime  = "application/pdf"
	menuDocumentV1Bytes = "Rhinzero Menu"
)

// sendMenuDocument sends the v1 document payload. It reports whether the
// captioned (new) seam delivered the summary. A send error is returned with
// its cause and never followed by a replay; the legacy captionless seam is the
// declared partial fallback while it exists.
func (dp *Deps) sendMenuDocument(ctx context.Context, cc *dispatch.CommandContext, caption string, thumbnail []byte) (bool, error) {
	data := []byte(menuDocumentV1Bytes)
	if sender, ok := dp.Media.(menuDocumentSender); ok {
		if err := sender.SendMenuDocument(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, menuDocumentV1Name, menuDocumentV1Mime, caption, data, thumbnail); err != nil {
			return false, fmt.Errorf("menu document: %w", err)
		}
		return true, nil
	}
	if doc, ok := dp.Media.(DocumentMessenger); ok {
		if err := doc.SendDocument(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, menuDocumentV1Name, menuDocumentV1Mime, data); err != nil {
			return false, fmt.Errorf("menu document: %w", err)
		}
		return false, nil // the legacy seam cannot carry caption or thumbnail
	}
	slog.Warn("menu_document_seam_missing")
	return false, nil
}

// sendMenuCaptionOrText keeps the stored media attached to its summary text in
// ONE native caption leaf; plain text only when no media is stored. A failed
// caption-media send is returned with its cause and is never followed by a
// second, duplicate delivery.
func (dp *Deps) sendMenuCaptionOrText(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if dp.Media != nil {
		if kind, data, ok := dp.menuMedia(); ok {
			if err := dp.sendMenuMedia(ctx, cc, kind, data, text); err != nil {
				return fmt.Errorf("menu media: %w", err)
			}
			cc.MarkEffect()
			return nil
		}
	}
	return dp.replyMenuText(ctx, cc, text)
}

// menuRealQuote builds the contextInfo from the ACTUAL inbound command leaf.
// Missing provenance is not fabricated: without a resolved leaf or a resolvable
// sender (a group message with an empty sender JID) no quote ships — the chat
// JID must never stand in for the participant (v1 default/linkpreview/location
// quote the user's command, others.js:618-623, 783-788, 705-710).
func menuRealQuote(env ingest.Envelope) *waE2E.ContextInfo {
	if env.Raw == nil || env.MessageID == "" || env.ChatJID == "" || strings.TrimSpace(env.SenderJID) == "" {
		return nil
	}
	return wa.QuoteContextInfo(wa.ReplyKey{
		RemoteJID:   env.ChatJID,
		ID:          env.MessageID,
		Participant: quoteParticipant(env),
		FromMe:      env.IsFromMe,
		Quoted:      env.Raw,
	})
}

// quoteParticipant preserves the group's original sender namespace for quote
// attribution; canonical phone identities remain unchanged for DMs.
func quoteParticipant(env ingest.Envelope) string {
	if env.IsGroup && env.SenderAddress != "" {
		return env.SenderAddress
	}
	return env.SenderJID
}

// menuPickerRow builds one category row: native list rows carry title+id only
// (a description field would collapse the row into a divergent two-line entry).
func menuPickerRow(prefix string, cat dispatch.CatalogEntry) interactive.ListRow {
	return interactive.ListRow{
		Title: menuCategoryLabel(cat.Category),
		RowID: prefix + "menu " + cat.Category,
	}
}

// menuPickerSections renders the FULL category picker as one single-row section
// per category. The highlight badge is that row's own visible command count
// ("8 Fitur"), never a section/list total, and there are no navigation rows.
func menuPickerSections(prefix string, categories []dispatch.CatalogEntry) []interactive.ListSection {
	sections := make([]interactive.ListSection, 0, len(categories))
	for _, cat := range categories {
		sections = append(sections, interactive.ListSection{
			Title:          menuCategoryLabel(cat.Category),
			HighlightLabel: fmt.Sprintf("%d Fitur", len(cat.Commands)),
			Rows:           []interactive.ListRow{menuPickerRow(prefix, cat)},
		})
	}
	return sections
}

// menuInteractiveLeaf returns the interactive node whether the builder wrapped
// it in a view-once envelope or not.
func menuInteractiveLeaf(msg *waE2E.Message) *waE2E.InteractiveMessage {
	if im := msg.GetInteractiveMessage(); im != nil {
		return im
	}
	return msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
}

// sendMenuList builds and sends the ONE native category picker: every visible
// category in one scrollable full list, no pages or navigation rows. It reports
// (true, nil) once the picker was accepted, (false, nil) when interactive
// delivery is unavailable or construction failed before any send, and
// (true, err) for an ambiguous send error. A definitive server rejection also
// returns (false, nil): that stanza was not delivered, so text fallback is safe.
func (dp *Deps) sendMenuList(ctx context.Context, cc *dispatch.CommandContext, prefix, botName, variant, body string, header interactive.ListHeaderMedia, categories []dispatch.CatalogEntry) (bool, error) {
	if dp.InteractiveSender == nil || len(categories) == 0 {
		return false, nil
	}
	sections := menuPickerSections(prefix, categories)
	var quickReplies []interactive.QuickReply
	if _, ok := dp.Router.Lookup("owner"); ok {
		quickReplies = append(quickReplies, interactive.QuickReply{Title: "Kontak owner", ID: prefix + "owner"})
	}
	quickReplies = append(quickReplies, interactive.QuickReply{Title: "Semua perintah", ID: prefix + "allmenu"})
	var ctas []interactive.CTA
	if url := dp.menuWebURL(); url != "" {
		ctas = append(ctas, interactive.CTA{Text: "Kanal WhatsApp", URL: url})
	}
	if body == "" {
		body = "Pilih kategori di bawah."
	}
	title := botName
	if variant == "catalog" {
		// v1 catalog sends the standalone summary first and an untitled
		// interactive after it (others.js:669-680).
		title = ""
	}
	msg, err := interactive.BuildListMessageWithHeader(title, body, "Menu", botName, header, sections, quickReplies, ctas, "Pilih kategori")
	if err != nil {
		slog.Warn("menu_build_failed", "variant", variant, "err", err.Error())
		return false, nil
	}
	// Quote wiring per variant (v1 others.js): the fake-quote variants carry
	// the synthetic product/order card on the interactive leaf; the real-quote
	// variants quote the actual inbound command leaf, or ship without any quote
	// when no leaf was resolved — provenance is never fabricated.
	switch variant {
	case "interactive-product":
		thumbnail := dp.menuThumbnail(ctx)
		ci, err := interactive.BuildProductMenuQuote(thumbnail)
		if err != nil {
			slog.Warn("menu_fakequote_build_failed", "variant", variant, "err", err.Error())
			break
		}
		ci.MentionedJID = nil
		ci.ForwardingScore = proto.Uint32(1)
		ci.IsForwarded = proto.Bool(true)
		if err := interactive.SetInteractiveContextInfo(msg, ci); err != nil {
			slog.Warn("menu_fakequote_attach_failed", "variant", variant, "err", err.Error())
		}
	case "interactive-order":
		thumbnail := dp.menuThumbnail(ctx)
		ci, err := interactive.BuildOrderMenuQuote(thumbnail)
		if err != nil {
			slog.Warn("menu_fakequote_build_failed", "variant", variant, "err", err.Error())
			break
		}
		ci.MentionedJID = nil
		ci.ForwardingScore = proto.Uint32(999)
		ci.IsForwarded = proto.Bool(true)
		if err := interactive.SetInteractiveContextInfo(msg, ci); err != nil {
			slog.Warn("menu_fakequote_attach_failed", "variant", variant, "err", err.Error())
		}
	case "default", "linkpreview", "location":
		if ci := menuRealQuote(cc.Envelope); ci != nil {
			if err := interactive.SetInteractiveContextInfo(msg, ci); err != nil {
				slog.Warn("menu_realquote_attach_failed", "variant", variant, "err", err.Error())
			}
		}
	}
	if variant == "location" {
		// v1 also sets the header to a location card (others.js:686-700); the
		// quoted card stays the caller's real message, never a fake location.
		thumbnail := dp.menuThumbnail(ctx)
		if im := menuInteractiveLeaf(msg); im != nil {
			im.Header.HasMediaAttachment = proto.Bool(true)
			im.Header.Media = &waE2E.InteractiveMessage_Header_LocationMessage{LocationMessage: &waE2E.LocationMessage{
				DegreesLatitude:  proto.Float64(-6.2088),
				DegreesLongitude: proto.Float64(106.8456),
				Name:             proto.String(botName),
				Address:          proto.String("WhatsApp Bot"),
				JPEGThumbnail:    thumbnail,
			}}
		}
	}
	if sendErr := dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); sendErr != nil {
		if errors.Is(sendErr, whatsmeow.ErrServerReturnedError) {
			return false, nil
		}
		return true, fmt.Errorf("menu interactive: %w", sendErr)
	}
	cc.MarkEffect()
	return true, nil
}

// menuMediaSender is the optional adapter seam that carries the menu's larger
// video bound (32 MiB) without weakening the generic 16 MiB media cap.
type menuMediaSender interface {
	SendMenuMedia(ctx context.Context, chatJID, caption, kind string, data []byte) error
}

// sendMenuMedia sends the stored menu media with caption. The dedicated seam
// is preferred so a 32 MiB menu video is not rejected by the generic cap.
func (dp *Deps) sendMenuMedia(ctx context.Context, cc *dispatch.CommandContext, kind string, data []byte, caption string) error {
	if sender, ok := dp.Media.(menuMediaSender); ok {
		return sender.SendMenuMedia(ctx, cc.Envelope.ChatJID, caption, kind, data)
	}
	if kind == "video" {
		return dp.Media.SendVideo(ctx, cc.Envelope.ChatJID, "", caption, data)
	}
	return dp.Media.SendImage(ctx, cc.Envelope.ChatJID, "", caption, data)
}

func visibleMenuCategories(router *dispatch.Router, owner, group bool) []dispatch.CatalogEntry {
	cats := router.Categories()
	if !owner || !group {
		visible := make([]dispatch.CatalogEntry, 0, len(cats))
		for _, cat := range cats {
			if strings.EqualFold(cat.Category, "group") && !group {
				continue
			}
			if owner {
				visible = append(visible, cat)
				continue
			}
			entry := dispatch.CatalogEntry{Category: cat.Category}
			for _, cmd := range cat.Commands {
				if cmd.OwnerOnly {
					continue
				}
				entry.Commands = append(entry.Commands, cmd)
			}
			if len(entry.Commands) > 0 {
				visible = append(visible, entry)
			}
		}
		cats = visible
	}
	return mergeMenuCategories(cats)
}

// canonicalMenuCategory collapses the duplicated game/games catalog key into
// one presentation category ("games" is the `game` command alias); other keys
// pass through lower-cased.
func canonicalMenuCategory(category string) string {
	cat := strings.ToLower(strings.TrimSpace(category))
	if cat == "games" {
		return "game"
	}
	return cat
}

// mergeMenuCategories merges the duplicated game/games catalog entries into one
// Permainan presentation carrying BOTH categories' commands (v1 kept one
// catalog; the router's two registration lanes must not become two rows).
// Catalogs without the alias are returned unchanged, preserving the caller's
// slice for the immutable owner+group path.
func mergeMenuCategories(cats []dispatch.CatalogEntry) []dispatch.CatalogEntry {
	seen := make(map[string]struct{}, len(cats))
	duplicate := false
	for _, cat := range cats {
		key := canonicalMenuCategory(cat.Category)
		if _, ok := seen[key]; ok {
			duplicate = true
			break
		}
		seen[key] = struct{}{}
	}
	if !duplicate {
		return cats
	}
	out := make([]dispatch.CatalogEntry, 0, len(cats))
	pos := make(map[string]int, len(cats))
	for _, cat := range cats {
		key := canonicalMenuCategory(cat.Category)
		if i, ok := pos[key]; ok {
			out[i].Commands = append(out[i].Commands, cat.Commands...)
			continue
		}
		pos[key] = len(out)
		out = append(out, cat)
	}
	return out
}

// menuCategoryLabels is immutable: rebuilt once at init instead of on every
// label lookup (menu render, picker rows and category error cards).
var menuCategoryLabels = map[string]string{
	"umum": "Umum", "owner": "Owner", "ai": "AI & gambar", "maker": "Stiker & gambar",
	"download": "Unduhan", "utility": "Alat & utilitas", "group": "Grup", "media": "Media",
	"game": "Permainan", "lainnya": "Lainnya", "profil": "Profil publik",
	"converter": "Konversi", "games": "Permainan", "hiburan": "Hiburan", "info": "Info",
	"personal": "Personal", "religi": "Religi", "rhinapi": "Katalog", "search": "Cari",
}

func menuCategoryLabel(category string) string {
	if label, ok := menuCategoryLabels[strings.ToLower(category)]; ok {
		return label
	}
	if category == "" {
		return "Lainnya"
	}
	return strings.ToUpper(category[:1]) + category[1:]
}

// renderMenuSummary is the text menu card: bot identity, one category line per
// visible category with its command count, and the two action hints. It rides
// the picker body when interactive delivery works, and is the text fallback
// otherwise — never a second standalone bubble beside the picker.
func renderMenuSummary(botName, pushName, role, prefix string, categories []dispatch.CatalogEntry) string {
	rows := []string{botName + " · " + role, "*KATEGORI*"}
	for _, cat := range categories {
		rows = append(rows, uiItem(fmt.Sprintf("%s · %d perintah", menuCategoryLabel(cat.Category), len(cat.Commands))))
	}
	rows = append(rows, "Pilih kategori di bawah.", uiFact("Semua perintah", uiCommand(prefix+"menu all")))
	return uiCard("MENU", rows...) + menuFallbackNotice(prefix)
}

// menuHeaderCard restores the v1 runtime-facts block (messageText.js
// buildMenuHeader): bot uptime, access mode, prefix, command/category totals,
// date and the requesting user. It is a separate card joined to the theme
// summary, which keeps renderMenuSummary pinned to its fixed signature.
func (dp *Deps) menuHeaderCard(botName, pushName, role, prefix string, categories []dispatch.CatalogEntry) string {
	cmdCount := 0
	for _, cat := range categories {
		cmdCount += len(cat.Commands)
	}
	rows := []string{
		uiFact("Bot", botName),
		uiFact("Uptime", menuUptime(dp.StartedAt)),
		uiFact("Mode", menuModeLabel(dp)),
		uiFact("Prefix", prefix),
		uiFact("Perintah", fmt.Sprintf("%d · %d kategori", cmdCount, len(categories))),
		uiFact("Tanggal", menuDate()),
		uiFact("Pengguna", pushName),
		uiFact("Peran", role),
	}
	return uiCard("INFO", rows...)
}

// menuUptime renders since-start uptime; a zero start time renders "-".
func menuUptime(started time.Time) string {
	if started.IsZero() {
		return "-"
	}
	return formatDuration(time.Since(started))
}

// menuDate renders the v1 id-ID long date (weekday, day month year) on the
// operator's WIB clock (media_tools wibZone, fixed +7, no tzdata dependency).
// Go has no id-ID locale, so the Indonesian names are mapped here.
var menuHari = [...]string{"Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"}

var menuBulan = [...]string{"", "Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember"}

func menuDate() string {
	now := time.Now().In(wibZone)
	return fmt.Sprintf("%s, %d %s %d", menuHari[now.Weekday()], now.Day(), menuBulan[now.Month()], now.Year())
}

// menuModeLabel maps the Go tri-state access mode back to the v1 mode label
// (cfg.mode). The v1 default "public" corresponds to Go's "on"; the default
// "off" state is what v1 called "self".
func menuModeLabel(dp *Deps) string {
	if dp.Config == nil {
		return "SELF"
	}
	snap := dp.Config.Snapshot()
	if snap == nil {
		return "SELF"
	}
	switch snap.Cfg.PublicAccessMode() {
	case "on":
		return "PUBLIC"
	case "onlypc":
		return "PRIVATE"
	case "onlygc":
		return "GROUP"
	case "onlyjoingc":
		return "JOIN GROUP"
	default:
		return "SELF"
	}
}

// renderMenuList is the text view: one section heading per visible category,
// commands as monospace rows with their description after a middle dot.
func renderMenuList(prefix, filter string, categories []dispatch.CatalogEntry) string {
	heading := "MENU"
	if filter != "" && filter != "all" {
		heading = "MENU · " + strings.ToUpper(filter)
	}
	// Exact row count: one heading per category, one row per command, plus the
	// optional all-menu hint. Avoids repeated slice growth on the full menu.
	rowCount := 1
	for _, cat := range categories {
		rowCount += 1 + len(cat.Commands)
	}
	if filter == "all" {
		rowCount++
	}
	rows := make([]string, 0, rowCount)
	for _, cat := range categories {
		rows = append(rows, "*"+strings.ToUpper(menuCategoryLabel(cat.Category))+"*")
		for _, cmd := range cat.Commands {
			line := uiCommand(prefix + cmd.Name)
			if cmd.Description != "" {
				line += " · " + clampRunes(cmd.Description, 40)
			}
			rows = append(rows, uiItem(line))
		}
	}
	if filter == "all" {
		rows = append(rows, "ketik "+uiCommand(prefix+"menu <kategori>")+" buat nyaring daftar ya.")
	}
	return uiCard(heading, rows...)
}
