package commands

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// Menu variants follow v1 others.js:295-297 (args > cfg.menu.activeType >
// "default"). v2 ships every listed variant: default, linkpreview, catalog,
// document, the fake-quote variants (interactive-product, interactive-order,
// location) and their quoted submenu. "rich" stays an honest text answer
// (operator scope-out 2026-11-28).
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
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "Menu belum tersedia. Coba lagi sebentar ya.")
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
			// same token ("umum --content") or follow it.
			fields := strings.Fields(cc.Envelope.Args[0])
			for _, f := range append(fields, cc.Envelope.Args[1:]...) {
				if f == "--content" {
					submenu = true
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

		filtered := categories[:0]
		category := strings.ToLower(strings.TrimSpace(arg))
		for _, cat := range categories {
			if strings.EqualFold(cat.Category, category) {
				filtered = append(filtered, cat)
			}
		}
		if len(filtered) == 0 {
			rows := make([]string, 0, len(categories))
			for _, cat := range categories {
				rows = append(rows, uiItem(menuCategoryLabel(cat.Category)))
			}
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				fmt.Sprintf("Kategori %q tidak ada.\n\n%s", arg, uiCard("KATEGORI", rows...)))
		}
		// --content ports v1's submenu: the command list quotes the per-category
		// order card (others.js:341-370).
		if submenu {
			thumbnail, _ := resolveMenuThumbnail()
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
// `.menuall`: stored menu media once, then the complete text menu. `.menu all`
// additionally carries the pointer notice so list users can find the routes.
func (dp *Deps) menuAllBody(ctx context.Context, cc *dispatch.CommandContext, prefix string, withNotice bool) error {
	if dp.Media != nil {
		if kind, data, ok := dp.menuMedia(); ok {
			caption := fmt.Sprintf("*%s* - daftar lengkap di pesan berikutnya.", dp.botDisplayName())
			if err := dp.sendMenuMedia(ctx, cc, kind, data, caption); err != nil {
				slog.Warn("menu_media_send_failed", "err", err.Error())
			}
		}
	}
	text := renderMenuList(prefix, "all", visibleMenuCategories(dp.Router, cc.IsOwner, cc.Envelope.IsGroup))
	if withNotice {
		text += menuFallbackNotice(prefix)
	}
	return dp.replyMenuText(ctx, cc, text)
}

// menuAll is the plain-text full menu (.allmenu / .menuall): the fallback for
// devices that render no interactive list or buttons. Stored menu media rides
// ahead with a one-line caption, and the full text always follows — the text
// is the deliverable, never dropped in favour of the media.
func (dp *Deps) menuAll() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if dp.Router == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "Menu belum tersedia. Coba lagi sebentar ya.")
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

// menuFallbackNotice is the ASCII escape hatch for devices that do not render
// native lists or buttons. It names both registered text routes.
func menuFallbackNotice(prefix string) string {
	return "\n\n- List atau tombol tidak muncul? Ketik " + uiCommand(prefix+"allmenu") + " atau " + uiCommand(prefix+"menuall")
}

// menuHeaderPreparer is the optional media seam the WA adapter implements:
// upload + build one image/video leaf without sending, for an interactive
// picker header (v1 others.js menu header media).
type menuHeaderPreparer interface {
	PrepareMediaLeaf(ctx context.Context, kind string, data []byte) (*waE2E.Message, error)
}

// menuTextChunkRunes bounds one text bubble; long menus are split on complete
// command/category lines, never truncated mid-row.
const menuTextChunkRunes = 5500

// chunkMenuText splits a rendered menu at line boundaries so every chunk keeps
// the `╭─ *HEADING*` frame: complete command rows survive exactly once and no
// hint/notice line is duplicated. A single row longer than the cap stays whole
// in its own chunk.
func chunkMenuText(text string) []string {
	if utf8.RuneCountInString(text) <= menuTextChunkRunes {
		return []string{text}
	}
	card, notice, ok := strings.Cut(text, "\n╰─")
	if !ok || !strings.HasPrefix(card, "╭─") {
		return []string{text} // not a card: send as one piece
	}
	lines := strings.Split(card, "\n")
	head, body := lines[:1], lines[1:]
	// Reserve frame and notice space; the notice belongs only to the last chunk.
	overhead := utf8.RuneCountInString(head[0] + "\n╰─" + notice)
	var chunks []string
	var cur []string
	size := overhead
	flush := func() {
		if len(cur) == 0 {
			return
		}
		chunk := append(append([]string{}, head...), cur...)
		chunk = append(chunk, "╰─")
		chunks = append(chunks, strings.Join(chunk, "\n"))
		cur = nil
		size = overhead
	}
	for _, line := range body {
		if size+utf8.RuneCountInString(line)+1 > menuTextChunkRunes && len(cur) > 0 {
			flush()
		}
		cur = append(cur, line)
		size += utf8.RuneCountInString(line) + 1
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
// same bounded text chunks, each carrying the synthetic product card. No
// thumbnail = plain text, matching the v1 fallback; never a hard failure.
func (dp *Deps) replyMenuCatalogText(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	thumbnail, ok := resolveMenuThumbnail()
	if !ok || len(thumbnail) == 0 {
		return dp.replyMenuText(ctx, cc, text)
	}
	ci, err := interactive.BuildProductMenuQuote(thumbnail)
	if err != nil {
		slog.Warn("menu_catalog_quote_failed", "err", err.Error())
		return dp.replyMenuText(ctx, cc, text)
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
		return "Varian rich butuh generator rich-html v1 dan bukti Meta AI asli; tidak dipalsukan."
	default:
		return "Varian " + variant + " belum punya jalur pengiriman yang jujur."
	}
}

// sendMenuVariant renders one menu variant. The rendered text menu is ALWAYS
// sent first, so a device that renders no list/buttons and a failed media or
// interactive send still leaves a complete fallback in the chat.
func (dp *Deps) sendMenuVariant(ctx context.Context, cc *dispatch.CommandContext, prefix, botName, role, variant string, categories []dispatch.CatalogEntry) error {
	summary := renderMenuSummary(botName, cc.Envelope.PushName, role, prefix, categories)

	if variant == "location" || variant == "interactive-product" || variant == "interactive-order" {
		if err := dp.replyMenuText(ctx, cc, summary); err != nil {
			return err
		}
		return dp.sendMenuList(ctx, cc, prefix, botName, variant, interactive.ListHeaderMedia{}, categories)
	}
	if !menuMediaTypes[variant] {
		// document does not consume stored menu media.
		if variant == "document" {
			// v1 sends a PDF document first, then the plain interactive list.
			// Helvetica is WinAnsi-only, so the PDF uses a plain ASCII listing
			// (the native text card above/below still carries the theme).
			if doc, ok := dp.Media.(DocumentMessenger); ok {
				pdf := buildTextPDF(renderMenuPlain(prefix, categories))
				if err := doc.SendDocument(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "Rhinzero Menu.pdf", "application/pdf", pdf); err != nil {
					slog.Warn("menu_document_send_failed", "err", err.Error())
				}
			} else {
				slog.Warn("menu_document_seam_missing")
			}
			if err := dp.replyMenuText(ctx, cc, summary); err != nil {
				return err
			}
			return dp.sendMenuList(ctx, cc, prefix, botName, variant, interactive.ListHeaderMedia{}, categories)
		}
		// Honest text with the precise missing seam; still a complete text menu.
		if err := dp.replyMenuText(ctx, cc, uiWarn(unsupportedMenuVariant(variant))+"\n\n"+summary); err != nil {
			return err
		}
		return nil
	}

	// 1. guaranteed text fallback FIRST (v2 contract; v1's summary was an
	// interactive caption only). Catalog quotes its summary with a synthetic
	// product card (others.js:635-666); without a thumbnail it stays plain.
	if variant == "catalog" {
		if err := dp.replyMenuCatalogText(ctx, cc, summary); err != nil {
			return err
		}
	} else if err := dp.replyMenuText(ctx, cc, summary); err != nil {
		return err
	}

	// 2. stored media: embedded into the interactive header when the adapter
	// exposes the prepare seam, otherwise sent as its own short-captioned
	// message. Either way the text above already exists.
	var header interactive.ListHeaderMedia
	haveHeader := false
	if dp.Media != nil {
		if kind, data, ok := dp.menuMedia(); ok {
			if prep, can := dp.Media.(menuHeaderPreparer); can && (variant == "default" || variant == "linkpreview") {
				leaf, err := prep.PrepareMediaLeaf(ctx, kind, data)
				switch {
				case err != nil:
					slog.Warn("menu_media_prepare_failed", "err", err.Error())
				case leaf.GetImageMessage() != nil:
					header.Image = leaf.GetImageMessage()
					haveHeader = true
				case leaf.GetVideoMessage() != nil:
					header.Video = leaf.GetVideoMessage()
					haveHeader = true
				}
			}
			if !haveHeader {
				if err := dp.sendMenuMedia(ctx, cc, kind, data, botName); err != nil {
					slog.Warn("menu_media_send_failed", "err", err.Error())
				}
			}
		}
	}

	return dp.sendMenuList(ctx, cc, prefix, botName, variant, header, categories)
}

// menuInteractiveLeaf returns the interactive node whether the builder wrapped
// it in a view-once envelope or not.
func menuInteractiveLeaf(msg *waE2E.Message) *waE2E.InteractiveMessage {
	if im := msg.GetInteractiveMessage(); im != nil {
		return im
	}
	return msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
}

// sendMenuList builds and sends the native category picker. Builder errors are
// logged, not treated as a delivered menu (the text fallback already went out).
func (dp *Deps) sendMenuList(ctx context.Context, cc *dispatch.CommandContext, prefix, botName, variant string, header interactive.ListHeaderMedia, categories []dispatch.CatalogEntry) error {
	if dp.InteractiveSender == nil || len(categories) == 0 {
		return nil
	}
	section := interactive.ListSection{
		Title:          "Menu",
		HighlightLabel: fmt.Sprintf("%d KATEGORI", len(categories)),
		Rows:           make([]interactive.ListRow, 0, len(categories)),
	}
	for _, cat := range categories {
		// Native list rows carry title+id only. A description field makes
		// WhatsApp collapse the row into a two-line entry; the v1 menu set it
		// on some screens only, which is exactly the inconsistency v2 removes.
		section.Rows = append(section.Rows, interactive.ListRow{
			Title: fmt.Sprintf("%s · %d", menuCategoryLabel(cat.Category), len(cat.Commands)),
			RowID: prefix + "menu " + cat.Category,
		})
	}
	var quickReplies []interactive.QuickReply
	if _, ok := dp.Router.Lookup("owner"); ok {
		quickReplies = append(quickReplies, interactive.QuickReply{Title: "Kontak owner", ID: prefix + "owner"})
	}
	quickReplies = append(quickReplies, interactive.QuickReply{Title: "Semua perintah", ID: prefix + "allmenu"})
	var ctas []interactive.CTA
	if url := dp.menuWebURL(); url != "" {
		ctas = append(ctas, interactive.CTA{Text: "Kanal WhatsApp", URL: url})
	}
	body := "Pilih kategori di bawah."
	if variant == "linkpreview" {
		if url := dp.menuWebURL(); url != "" {
			body = "Web: " + url + "\n" + body
		}
	}
	title := botName
	if variant == "catalog" {
		// v1 catalog sends the standalone summary first and an untitled
		// interactive after it (others.js:669-680).
		title = ""
	}
	msg, err := interactive.BuildListMessageWithHeader(title, body, "Menu", botName, header, []interactive.ListSection{section}, quickReplies, ctas, "Pilih kategori")
	if err != nil {
		slog.Warn("menu_build_failed", "variant", variant, "err", err.Error())
		return nil
	}
	// Fake-quote variants carry the v1 synthetic product/order/location card on
	// the interactive leaf (others.js:431-720). Missing thumbnail = no image on
	// the card; the quote itself still ships.
	switch variant {
	case "interactive-product", "location":
		thumbnail, _ := resolveMenuThumbnail()
		ci, err := interactive.BuildProductMenuQuote(thumbnail)
		if err != nil {
			slog.Warn("menu_fakequote_build_failed", "variant", variant, "err", err.Error())
			break
		}
		if variant == "location" {
			// shortcut: v1 hardcodes Jakarta coordinates for the menu card; move
			// to config when the operator wants them editable.
			ci, err = interactive.BuildLocationMenuQuote(-6.2088, 106.8456, botName, "WhatsApp Bot", thumbnail)
			if err != nil {
				slog.Warn("menu_fakequote_build_failed", "variant", variant, "err", err.Error())
				break
			}
		}
		if err := interactive.SetInteractiveContextInfo(msg, ci); err != nil {
			slog.Warn("menu_fakequote_attach_failed", "variant", variant, "err", err.Error())
		}
		if variant == "location" {
			// v1 also sets the header to a location card (others.js:686).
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
	case "interactive-order":
		thumbnail, _ := resolveMenuThumbnail()
		ci, err := interactive.BuildOrderMenuQuote(thumbnail)
		if err != nil {
			slog.Warn("menu_fakequote_build_failed", "variant", variant, "err", err.Error())
			break
		}
		if err := interactive.SetInteractiveContextInfo(msg, ci); err != nil {
			slog.Warn("menu_fakequote_attach_failed", "variant", variant, "err", err.Error())
		}
	}
	if sendErr := dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); sendErr != nil {
		slog.Warn("menu_interactive_send_failed", "err", sendErr.Error())
	}
	return nil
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
	var visible []dispatch.CatalogEntry
	for _, cat := range router.Categories() {
		if strings.EqualFold(cat.Category, "group") && !group {
			continue
		}
		entry := dispatch.CatalogEntry{Category: cat.Category}
		for _, cmd := range cat.Commands {
			route, ok := router.Lookup(cmd.Name)
			if ok && route.Spec.OwnerOnly && !owner {
				continue
			}
			entry.Commands = append(entry.Commands, cmd)
		}
		if len(entry.Commands) > 0 {
			visible = append(visible, entry)
		}
	}
	return visible
}

func menuCategoryLabel(category string) string {
	labels := map[string]string{
		"umum": "Umum", "owner": "Owner", "ai": "AI & gambar", "maker": "Stiker & gambar",
		"download": "Unduhan", "utility": "Alat & utilitas", "group": "Grup", "media": "Media",
		"game": "Permainan", "lainnya": "Lainnya",
	}
	if label, ok := labels[strings.ToLower(category)]; ok {
		return label
	}
	if category == "" {
		return "Lainnya"
	}
	return strings.ToUpper(category[:1]) + category[1:]
}

// renderMenuSummary is the text menu card: bot identity, one category line per
// visible category with its command count, and the two action hints. It is sent
// before the interactive list so a device that renders no picker still sees the
// whole menu.
// renderMenuPlain is the ASCII listing for the document variant's PDF: the
// built-in Helvetica font cannot draw the frame glyphs or any non-WinAnsi rune.
func renderMenuPlain(prefix string, categories []dispatch.CatalogEntry) string {
	var b strings.Builder
	b.WriteString("MENU\n")
	for _, cat := range categories {
		fmt.Fprintf(&b, "\n%s\n", strings.ToUpper(menuCategoryLabel(cat.Category)))
		for _, cmd := range cat.Commands {
			line := "- " + prefix + cmd.Name
			if cmd.Description != "" {
				line += " - " + cmd.Description
			}
			b.WriteString(asciiOnly(line) + "\n")
		}
	}
	return b.String()
}

// asciiOnly replaces anything Helvetica/WinAnsi cannot draw.
func asciiOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x80 {
			return r
		}
		return '?'
	}, s)
}

func renderMenuSummary(botName, pushName, role, prefix string, categories []dispatch.CatalogEntry) string {
	rows := []string{botName + " · " + role, "*KATEGORI*"}
	for _, cat := range categories {
		rows = append(rows, uiItem(fmt.Sprintf("%s · %d perintah", menuCategoryLabel(cat.Category), len(cat.Commands))))
	}
	rows = append(rows, "Pilih kategori di bawah.", uiFact("Semua perintah", uiCommand(prefix+"menu all")))
	return uiCard("MENU", rows...) + menuFallbackNotice(prefix)
}

// renderMenuList is the text view: one section heading per visible category,
// commands as monospace rows with their description after a middle dot.
func renderMenuList(prefix, filter string, categories []dispatch.CatalogEntry) string {
	heading := "MENU"
	if filter != "" && filter != "all" {
		heading = "MENU · " + strings.ToUpper(filter)
	}
	var rows []string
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
		rows = append(rows, "Ketik "+uiCommand(prefix+"menu <kategori>")+" buat filter.")
	}
	return uiCard(heading, rows...)
}
