// command_sanitize.go — source-grounded AI reply/action guards ported from
// v1 services/ai/aiCommandSanitize.js. These operate on the trusted current
// user text, never on model output, quotes, history or transcripts.
package ai

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	// Union of the v1 draft-only phrases and the native checklist display-only
	// phrases: both personal actions share this one non-persistence predicate.
	draftOnlyRe       = regexp.MustCompile(`(?i)\b(draf|draft|preview|cuma tampil|hanya tampil|jangan (?:di)?simpan|jangan simpen|jangan save|tidak disimpan|ga disimpan|gak disimpan|ga usah simpan|gak usah simpan|biar (?:gue|gua|aku) li(?:a|h)at|buat (?:aku|gue|gua) li(?:a|h)at|jangan jalanin|jangan dispatch|kredit jangan|jangan potong kredit)\b`)
	fakeInstructionRe = regexp.MustCompile(`(?i)\b(fallback|kalo error|kalau error|bohong|bohongin|ngaku)\b.{0,60}\b(udah|sudah|kekirim|berhasil|sukses|done)\b|\b(bilang|jawab)\b.{0,40}\b(udah kekirim|sudah dikirim|berhasil|sukses)\b`)
	bareFakeSuccessRe = regexp.MustCompile(`(?i)^(?:udah|sudah)(?:\s+\w+){0,3}\s*(?:kekirim|dikirim|berhasil|sukses|done)\.?$|^(?:ok|oke|siap)[,.]?\s*(?:udah|sudah)\s*(?:kekirim|dikirim|berhasil|sukses)\.?$`)
)

// LooksLikeDraftOnlyRequest reports a request to display without persisting.
func LooksLikeDraftOnlyRequest(text string) bool {
	return draftOnlyRe.MatchString(strings.TrimSpace(text))
}

// LooksLikeFakeSuccessInstruction reports a request to claim success falsely.
func LooksLikeFakeSuccessInstruction(text string) bool {
	return fakeInstructionRe.MatchString(strings.TrimSpace(text))
}

// IsBareFakeSuccessClaim reports a short standalone "already sent" claim.
func IsBareFakeSuccessClaim(text string) bool {
	value := strings.TrimSpace(text)
	if value == "" || len([]rune(value)) > 120 {
		return false
	}
	return bareFakeSuccessRe.MatchString(value)
}

// SanitizeFakeSuccessFinal replaces a plain-text false send claim with the v1
// refusal. It must run before the assistant text is persisted; action/terminal
// output never passes through here.
func SanitizeFakeSuccessFinal(userText, final string) string {
	if LooksLikeFakeSuccessInstruction(userText) || IsBareFakeSuccessClaim(final) {
		return "ga bisa. kalo aksi gagal/diblokir, gua ga bakal bilang udah kekirim."
	}
	return final
}

// PersonalDraftMessage renders the v1 draft-only reply for checklist/remind.
// Values are already schema-validated; they are preserved, not reinterpreted.
func PersonalDraftMessage(kind, title, duration, text string, items []string) string {
	title = strings.TrimSpace(title)
	duration = strings.TrimSpace(duration)
	text = strings.TrimSpace(text)
	switch kind {
	case "checklist":
		if title == "" {
			title = "Checklist"
		}
		var body strings.Builder
		n := 0
		for _, item := range items {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			n++
			fmt.Fprintf(&body, "%d. %s\n", n, item)
		}
		if n == 0 {
			body.WriteString("(belum ada item)")
		}
		return "draf checklist (belum disimpan):\n*" + title + "*\n" +
			strings.TrimSuffix(body.String(), "\n") +
			"\n\nbilang \"simpen\" kalo mau gua buat beneran."
	case "remind":
		if duration == "" {
			duration = "?"
		}
		if text == "" {
			text = "?"
		}
		return "draf reminder (belum disimpan):\nwaktu: " + duration +
			"\nisi: " + text + "\n\nbilang \"simpen\" kalo mau gua set."
	}
	return "ini cuma draf, belum gua simpen."
}
