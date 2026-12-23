package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

// A single read-only record is already the result, never a redundant tap.
func resultPages(title string, choices []RhinAPIChoice) []RhinAPIPage {
	if len(choices) == 0 {
		return nil
	}
	if d := choices[0].Detail; len(choices) == 1 && d != nil {
		return []RhinAPIPage{{Title: title, Body: d.Body, Choices: d.Choices, CTAs: d.CTAs}}
	}
	return []RhinAPIPage{{Title: title, Body: fmt.Sprintf("%d hasil tersedia. Pilih satu untuk melihat rincian.", len(choices)), Choices: choices, Kind: "Hasil"}}
}

func (d *Deps) resultURLs(ctx context.Context, cc *dispatch.CommandContext, title, body, label string, urls ...string) error {
	var choices []RhinAPIChoice
	for i, raw := range urls {
		links := catalogCTAs(raw, label)
		if len(links) == 0 {
			return &dispatch.UsageError{Message: "tautannya belum bisa gua buka dengan aman. coba minta tautan baru ya."}
		}
		name := fmt.Sprintf("%s %d", label, i+1)
		choices = append(choices, RhinAPIChoice{Title: name, Detail: &RhinAPIDetail{Body: body, CTAs: links}})
	}
	if len(choices) == 0 {
		return replyText(ctx, cc, body)
	}
	if len(choices) == 1 || d.RhinAPIPicker == nil || d.InteractiveSender == nil {
		var actions []interactive.CTA
		for _, c := range choices {
			a := c.Detail.CTAs[0]
			if len(choices) > 1 {
				a.Text = c.Title
			}
			actions = append(actions, a)
		}
		return d.replyResultLinks(ctx, cc, title, body, actions)
	}
	return d.replyResultChoices(ctx, cc, title, uiJoin(fmt.Sprintf("Pilih satu dari %d tautan.", len(choices)), body), choices)
}

// Present usage only. Opening an example does not execute or charge an action.
func (d *Deps) exampleChoices(ctx context.Context, cc *dispatch.CommandContext, title, kind, cmd string, labels map[string]choiceLabel, names []string, help string) error {
	if d == nil || d.RhinAPIPicker == nil || d.InteractiveSender == nil || len(names) == 0 {
		return &dispatch.UsageError{Message: help}
	}
	var rows []RhinAPIChoice
	for _, name := range names {
		invocation := menuPrefix(cc.Envelope.Prefix) + cmd + " " + strings.ToLower(name)
		detail := mediaUsage("gambar", invocation)
		if cmd == "voice" {
			detail = uiFact("Contoh", uiCommand(invocation+" halo"))
		}
		label := labelFor(labels, name)
		rows = append(rows, RhinAPIChoice{Title: label.title, Description: label.purpose, Detail: &RhinAPIDetail{Body: detail}})
	}
	if err := d.RhinAPIPicker.Show(ctx, cc, title, []RhinAPIPage{{Body: "Pilih untuk melihat cara pakai.", Choices: rows, Kind: kind}}); err != nil {
		return err
	}
	return &dispatch.UsageError{}
}
