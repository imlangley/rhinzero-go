package commands

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

// menu mirrors v1 `helpers/Events/others.js`: a cyberBox header
// (`buildMenuHeader`) plus a native-flow single-select list whose rows are the
// commands themselves (`toolkit/func.js` menuFormatter). The text reply is sent
// first so a client that cannot render the list still sees the menu.
func (dp *Deps) menu() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if dp.Router == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "Menu belum tersedia. Coba lagi sebentar ya.")
		}
		prefix := cc.Envelope.Prefix
		if prefix == "" {
			prefix = "."
		}
		botName := botNameOf(dp)
		role := "User"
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

		header := cyberBox(botName,
			fmt.Sprintf("👤 %s · %s", cc.Envelope.PushName, role),
			fmt.Sprintf("📚 %d perintah", dp.Router.Len()))

		var text string
		if filter == "" {
			lines := make([]string, 0, len(categories))
			for _, cat := range categories {
				lines = append(lines, fmt.Sprintf("%s - %d perintah", menuCategoryLabel(cat.Category), len(cat.Commands)))
			}
			text = header + "\n\n" + cyberBox("MENU", lines...)
		} else {
			boxes := make([]string, 0, len(categories))
			for _, cat := range categories {
				rows := make([]string, 0, len(cat.Commands))
				for _, cmd := range cat.Commands {
					row := prefix + cmd.Name
					if cmd.Description != "" {
						row += " — " + cmd.Description
					}
					rows = append(rows, row)
				}
				boxes = append(boxes, cyberBox(strings.ToUpper(menuCategoryLabel(cat.Category)), rows...))
			}
			text = header + "\n\n" + strings.Join(boxes, "\n\n")
			if filter == "all" {
				text += fmt.Sprintf("\n\nUntuk daftar per kategori: %smenu <kategori>", prefix)
			}
		}
		if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
			return err
		}
		if filter != "" || dp.InteractiveSender == nil || len(categories) == 0 {
			return nil
		}
		sections := make([]interactive.ListSection, 0, len(categories))
		for _, cat := range categories {
			rows := make([]interactive.ListRow, 0, len(cat.Commands))
			for _, cmd := range cat.Commands {
				rows = append(rows, interactive.ListRow{
					Title: prefix + cmd.Name, Description: cmd.Description, RowID: prefix + cmd.Name,
				})
			}
			sections = append(sections, interactive.ListSection{Title: strings.ToUpper(menuCategoryLabel(cat.Category)), Rows: rows})
		}
		msg, err := interactive.BuildListMessage(header, "Pilih perintah:", "Menu", botName, sections)
		if err != nil {
			return nil // text menu already delivered; never fail the command on a build shape
		}
		if sendErr := dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); sendErr != nil {
			slog.Warn("menu_interactive_send_failed", "err", sendErr.Error())
		}
		return nil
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
