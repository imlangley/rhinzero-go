package composer

// Local-only prompt composition benchmarks. The persona root is a synthetic
// fixture written under TempDir with the real loader filenames/sections; no
// shipped ../../../persona path is read, so isolated cross-compiled binaries
// still compose normally. No model or provider is called.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func localBenchPersona(tb testing.TB) *PersonaCache {
	tb.Helper()
	return writePersonaFiles(tb, map[string]string{
		fileAgents: "# AGENTS\n\n## Runtime Constraints\n- synthetic constraint one\n- synthetic constraint two\n\n## Other\n- synthetic other\n",
		fileIdentity: "# IDENTITY\n\n" + identityCapsuleHeading + "\n- synthetic identity capsule: {{botFullName}} ({{botNickname}})\n- synthetic capsule anchor\n\n" +
			"## Life and formative experiences\n- synthetic expanded anchor\n- synthetic expanded detail\n",
		fileSoul: "# SOUL\n\n" + CoreHeading + "\n- synthetic core rule\n\n## Other\n- synthetic other\n\n" +
			"background (self-lore):\n- synthetic lore one\n- synthetic lore two\nkey: synthetic stop\n\n" +
			"contoh suara:\nhalo ini contoh suara sintetis\ncasual/playful:\n",
		fileCapabilities: "# System Capabilities\nTechnical command JSON formats\n- synthetic capability\n",
		fileMemory:       "# MEMORY\n- synthetic memory\n",
		fileModeDefault:  "synthetic default mode {{botNickname}}\n",
		fileModeOffline:  "synthetic offline mode reason={{offlineReason}} since={{offlineSince}} owner={{ownerName}}\n",
		fileModeGuard:    "synthetic guard mode {{botFullName}}\n",
	})
}

// writePersonaFiles writes a synthetic persona root under TempDir and opens it.
func writePersonaFiles(tb testing.TB, files map[string]string) *PersonaCache {
	tb.Helper()
	dir := tb.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			tb.Fatalf("create persona dir %q: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			tb.Fatalf("write persona file %q: %v", name, err)
		}
	}
	c, err := NewPersonaCache(dir)
	if err != nil {
		tb.Fatalf("NewPersonaCache synthetic fixture: %v", err)
	}
	tb.Cleanup(func() { _ = c.root.Close() })
	return c
}

// TestLocalComposeSyntheticFixture proves the synthetic persona root actually
// reaches composition: every required section loads, every path is nonempty,
// and the direct-default prompt carries the fixture content plus honesty rules.
func TestLocalComposeSyntheticFixture(t *testing.T) {
	cache := localBenchPersona(t)
	for _, name := range []string{
		fileAgents, fileIdentity, fileSoul, fileCapabilities, fileMemory,
		fileModeDefault, fileModeOffline, fileModeGuard,
	} {
		if strings.TrimSpace(cache.Section(name)) == "" {
			t.Fatalf("synthetic persona section %q is empty", name)
		}
	}

	in := localBenchComposeInput()
	in.Cache = cache
	for _, path := range []ai.PromptPath{ai.PathDirectDefault, ai.PathDirectOffline, ai.PathToolPlanning, ai.PathFinalSynthesis} {
		in.Path = path
		msgs, err := Compose(in)
		if err != nil {
			t.Fatalf("Compose(%s): %v", path, err)
		}
		if len(msgs) == 0 || strings.TrimSpace(msgs[0].Text) == "" {
			t.Fatalf("Compose(%s) produced no system prompt", path)
		}
	}

	in.Path = ai.PathDirectDefault
	msgs, err := Compose(in)
	if err != nil {
		t.Fatalf("Compose direct-default: %v", err)
	}
	sys := msgs[0].Text
	for _, want := range []string{
		"synthetic core rule", "synthetic lore", "synthetic capability", "synthetic memory",
		"synthetic identity capsule", "synthetic expanded anchor", "synthetic constraint one",
		"synthetic guard mode", "synthetic default mode", "[SELF PROFILE]", "[HONESTY",
	} {
		if !strings.Contains(sys, want) {
			t.Fatalf("synthetic composition missing %q", want)
		}
	}
}

func localBenchTools() []ai.ToolSpec {
	return []ai.ToolSpec{
		{Name: "web_search", Description: "search the web", Parameters: []byte(`{"type":"object"}`), SafeBroadly: true},
		{Name: "web_fetch", Description: "fetch a page", Parameters: []byte(`{"type":"object"}`), SafeBroadly: true},
		{Name: "time_current_time", Description: "current WIB time", Parameters: []byte(`{"type":"object"}`), SafeBroadly: true},
		{Name: "anime_manga_lookup", Description: "anime lookup", Parameters: []byte(`{"type":"object"}`), SafeBroadly: true, MaxSuccessPerTurn: 2},
		{Name: "action_pinterest", Description: "Pinterest search", Parameters: []byte(`{"type":"object"}`), MaxSuccessPerTurn: 1},
		{Name: "action_send_button", Description: "interactive buttons", Parameters: []byte(`{"type":"object"}`), MaxSuccessPerTurn: 1},
		{Name: "action_checklist", Description: "checklist", Parameters: []byte(`{"type":"object"}`), MaxSuccessPerTurn: 1},
	}
}

func localBenchComposeInput() ComposeInput {
	recent := make([]ChatLineInput, 0, 32)
	for i := 0; i < 32; i++ {
		recent = append(recent, ChatLineInput{
			SenderJID: "628222222222@s.whatsapp.net", Name: "Synthetic", Text: "baris konteks sintetis",
			MediaType: "text", QuotedSender: "", IsBot: i%3 == 0,
		})
	}
	mentioned := make([]MentionedUserInput, 0, 12)
	for i := 0; i < 12; i++ {
		mentioned = append(mentioned, MentionedUserInput{JID: "628333333333@s.whatsapp.net", Name: "Mentioned"})
	}
	facts := make([]UserFactInput, 0, 8)
	for i := 0; i < 8; i++ {
		facts = append(facts, UserFactInput{Key: "fakta", Value: "nilai sintetis"})
	}
	return ComposeInput{
		Path:               ai.PathDirectDefault,
		BotFullName:        "Rhinzero",
		BotNickname:        "rhin",
		OwnerName:          "Owner",
		CurrentSpeakerJID:  "628111111111@s.whatsapp.net",
		CurrentSpeakerName: "Budi",
		Group:              true,
		GroupFacts: &GroupFactsInput{
			ChatJID: "120363000000000001@g.us", Subject: "Bench Group", Description: "synthetic group",
			MemberCount: 3, AdminCount: 1, Announce: true, Locked: false, EphemeralSeconds: 86400,
			BotAdmin: true,
		},
		Mentioned:     mentioned,
		OfflineReason: "synthetic reason", OfflineSince: "2026-12-03 10:00",
		Profile: &ProfileBlockInput{
			Name: "Budi", PushName: "Budi", Plan: "pro", Credits: 100, DailyCredits: 20,
			ResetLabel: "00:00", Affinity: "homie", XP: 120, AIUsageCount: 8, IsGroup: true,
		},
		Affinity: &AffinityBlockInput{Tier: "homie", Label: "Homie", XP: 120, IsOwner: false},
		Reply: &ReplyContextInput{
			SenderName: "Siti", SenderTag: "628222", IsBot: false, IsCurrentSpeaker: false,
			Text: "pesan lama sintetis", MediaType: "image", MediaOrigin: "quoted", Forwarded: true,
			Meta: QuotedMediaMeta{MimeType: "image/png", SizeBytes: 2048, Animated: false, FileName: "bench.png"},
		},
		Actions: []BotActionInput{
			{MessageID: "m1", RequesterJID: "628111111111@s.whatsapp.net", Command: "pin", Kind: "image", Detail: "synthetic", CreatedAt: 1_700_000_000_000},
		},
		Recent: recent,
		Access: &AccessInput{IsOwner: false, AdminKnown: true, IsAdmin: true, IsBotAdmin: true, MentionedBot: true},
		Tools:  localBenchTools(),
		Facts:  facts,
		Now:    func() time.Time { return time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC) },
		Evidence: EvidenceSummary{Runs: []ToolRun{
			{Name: "web_search", OK: true, ResponseChar: 2000},
			{Name: "web_fetch", OK: true, ResponseChar: 8000},
		}},
	}
}

func BenchmarkLocalComposePaths(b *testing.B) {
	cache := localBenchPersona(b)
	base := localBenchComposeInput()
	base.Cache = cache
	paths := map[string]ai.PromptPath{
		"direct_default":  ai.PathDirectDefault,
		"direct_offline":  ai.PathDirectOffline,
		"tool_planning":   ai.PathToolPlanning,
		"final_synthesis": ai.PathFinalSynthesis,
	}
	for name, path := range paths {
		b.Run(name, func(b *testing.B) {
			in := base
			in.Path = path
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				msgs, err := Compose(in)
				if err != nil {
					b.Fatal(err)
				}
				if path == ai.PathFinalSynthesis {
					msgs = append(msgs, FinalEvidenceMessage("[source] synthetic grounded evidence"))
					if last := msgs[len(msgs)-1]; last.Role != ai.RoleUser || !strings.Contains(last.Text, "GROUNDED EVIDENCE FOR FINAL ANSWER") {
						b.Fatalf("synthesis evidence message wrong: %+v", last)
					}
				}
				if len(msgs) == 0 || msgs[0].Role != ai.RoleSystem || strings.TrimSpace(msgs[0].Text) == "" {
					b.Fatal("compose returned no system prompt")
				}
			}
		})
	}
}

func BenchmarkLocalComposeBlockBuilders(b *testing.B) {
	in := localBenchComposeInput()
	b.Run("self_profile", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildSelfProfileBlock(*in.Profile) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("affinity", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildAffinityBlock(in.Affinity.Tier, in.Affinity.Label, in.Affinity.XP, in.Affinity.IsOwner) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("reply_context", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildReplyContextBlock(in.Reply) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("quoted_media", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildQuotedMediaAnchor(in.Reply) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("time", func(b *testing.B) {
		now := in.Now()
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildTimeContextBlock(now) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("bot_actions", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildBotActionsBlock(in.Actions) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("recent_chat", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildRecentChatBlock(in.Recent) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("group_facts", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildGroupFactsBlock(in.GroupFacts) == "" {
				b.Fatal("empty block")
			}
		}
	})
	b.Run("mentioned_users", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if BuildMentionedUsersBlock(in.Mentioned) == "" {
				b.Fatal("empty block")
			}
		}
	})
}

func BenchmarkLocalComposeRenderTokens(b *testing.B) {
	template := strings.Repeat("- Hai {{botNickname}}, owner {{ownerName}}. Jangan sebut {{missing}}.\n", 40)
	tokens := baseTokens("Rhinzero", "rhin", "Owner")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if RenderTokens(template, tokens) == "" {
			b.Fatal("empty render")
		}
	}
}

func BenchmarkLocalComposeExtractCoreSection(b *testing.B) {
	agents := "# AGENTS\n" + CoreHeading + "\n" + strings.Repeat("- Aturan inti sintetis.\n", 200) + "\n## Other\n- other\n"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ExtractCoreSection(agents) == "" {
			b.Fatal("empty core")
		}
	}
}

func BenchmarkLocalComposeEvidenceStatus(b *testing.B) {
	levels := []EvidenceSummary{
		{Level: EvidenceNothingRead},
		{Level: EvidenceSearchSnippetsOnly},
		{Level: EvidencePageRead},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, ev := range levels {
			if BuildEvidenceStatusBlock(ev) == "" || FinalAnswerRules(ev) == "" {
				b.Fatal("empty evidence block")
			}
		}
	}
}

func BenchmarkLocalComposeToolGuide(b *testing.B) {
	specs := localBenchTools()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if buildToolCapabilityGuide(specs) == "" || buildFilteredWebInstruction(specs) == "" {
			b.Fatal("empty guide")
		}
	}
}

func BenchmarkLocalComposeImageQueryPlanner(b *testing.B) {
	specs := localBenchTools()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if buildImageQueryPlannerBlock(specs) == "" {
			b.Fatal("empty planner")
		}
	}
}
