package commands

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

func (dp *Deps) menu() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if dp.Router == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "Menu belum tersedia. Coba lagi sebentar ya.")
		}
		prefix := cc.Envelope.Prefix
		if prefix == "" {
			prefix = "."
		}
		botName := "Rhinzero"
		if dp.Config != nil {
			if name := dp.Config.Snapshot().BotName; name != "" {
				botName = name
			}
		}
		role := "Pengguna"
		if cc.IsOwner {
			role = "Owner"
		}
		filter := ""
		if len(cc.Envelope.Args) > 0 {
			filter = strings.ToLower(strings.TrimSpace(cc.Envelope.Args[0]))
		}
		categories := visibleMenuCategories(dp.Router, cc.IsOwner, cc.Envelope.IsGroup)
		if filter != "" && filter != "all" {
			filtered := categories[:0]
			for _, cat := range categories {
				if strings.EqualFold(cat.Category, filter) {
					filtered = append(filtered, cat)
				}
			}
			categories = filtered
		}
		if filter != "" && filter != "all" && len(categories) == 0 {
			var names []string
			for _, cat := range visibleMenuCategories(dp.Router, cc.IsOwner, cc.Envelope.IsGroup) {
				names = append(names, cat.Category)
			}
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				fmt.Sprintf("Kategori %q tidak ada. Pilihan: %s", filter, strings.Join(names, ", ")))
		}
		if filter == "" {
			text := renderMenuSummary(botName, cc.Envelope.PushName, role, prefix, categories)
			if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
				return err
			}
			if dp.InteractiveSender != nil && len(categories) > 0 {
				section := interactive.ListSection{Title: "Kategori", Rows: make([]interactive.ListRow, 0, len(categories))}
				for _, cat := range categories {
					section.Rows = append(section.Rows, interactive.ListRow{
						Title: menuCategoryLabel(cat.Category), Description: fmt.Sprintf("%d perintah", len(cat.Commands)),
						RowID: prefix + "menu " + cat.Category,
					})
				}
				var quickReplies []interactive.QuickReply
				if _, ok := dp.Router.Lookup("owner"); ok {
					quickReplies = append(quickReplies, interactive.QuickReply{Title: "Kontak owner", ID: prefix + "owner"})
				}
				if msg, err := interactive.BuildNativeFlowMenuWithQuickReplies(botName, "Pilih kategori:", "Rhin", []interactive.ListSection{section}, quickReplies); err == nil {
					if sendErr := dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); sendErr != nil {
						slog.Warn("menu_interactive_send_failed", "err", sendErr.Error())
					}
				}
			}
			return nil
		}

		var b strings.Builder
		fmt.Fprintf(&b, "✦ %s ✦\nDaftar perintah", botName)
		if filter != "all" {
			fmt.Fprintf(&b, " · %s", menuCategoryLabel(filter))
		}
		for _, cat := range categories {
			fmt.Fprintf(&b, "\n\n╭─⬡〔 %s 〕─⬡\n", strings.ToUpper(menuCategoryLabel(cat.Category)))
			for _, cmd := range cat.Commands {
				fmt.Fprintf(&b, "│ ◦ %s%s", prefix, cmd.Name)
				if cmd.Description != "" {
					fmt.Fprintf(&b, " — %s", cmd.Description)
				}
				b.WriteByte('\n')
			}
			b.WriteString("╰────────────────⬡")
		}
		if filter == "all" {
			fmt.Fprintf(&b, "\n\nUntuk daftar per kategori: %smenu <kategori>", prefix)
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, b.String())
	}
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

func renderMenuSummary(botName, pushName, role, prefix string, categories []dispatch.CatalogEntry) string {
	if pushName == "" {
		pushName = "teman"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "✦ %s ✦\nHai %s, peranmu %s.\n\nPilih kategori atau ketik perintah:", botName, pushName, role)
	for _, cat := range categories {
		fmt.Fprintf(&b, "\n• %s — %d perintah", menuCategoryLabel(cat.Category), len(cat.Commands))
	}
	fmt.Fprintf(&b, "\n\nKetik %smenu all untuk semua perintah.", prefix)
	return b.String()
}
