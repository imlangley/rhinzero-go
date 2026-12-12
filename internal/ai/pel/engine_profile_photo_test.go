package pel

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
)

// profilePhotoPNG is a genuinely decodable image so the tool's shared
// vision.ValidateImage path runs, not a magic-byte stub.
func profilePhotoPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

// TestProfilePhotoToolImageReachesVision proves the avatar a tool fetched is
// really sent to the model (exact bytes), that every post-tool round and the
// final synthesis use the vision tier, and that no image bytes are persisted.
func TestProfilePhotoToolImageReachesVision(t *testing.T) {
	db := testDB(t)
	chat := "628130000003@s.whatsapp.net"
	avatar := profilePhotoPNG(t)
	step := 0
	var reqs []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		reqs = append(reqs, req)
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{
				ID: "p1", Name: "get_profile_photo", Arguments: json.RawMessage(`{}`),
			}}, FinishReason: "tool_calls"}, nil
		case 2:
			return ai.ChatResponse{Text: "pp lu oke kok"}, nil
		default:
			return ai.ChatResponse{Text: "menurut gua foto profil lu oke"}, nil
		}
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		ProfilePhotoBackend: func(context.Context, string) ([]byte, string, bool, error) {
			return avatar, "image/jpeg", true, nil
		},
	})
	engine := testEngine(t, p, catalog, db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "gw cantik ga sih menurut lu",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if result.Text != "menurut gua foto profil lu oke" {
		t.Fatalf("final = %q", result.Text)
	}
	if len(reqs) != 3 {
		t.Fatalf("provider calls = %d, want planning, post-tool, synthesis", len(reqs))
	}
	for _, i := range []int{1, 2} {
		if reqs[i].Tier != ai.TierVision {
			t.Errorf("request %d tier = %v, want vision", i, reqs[i].Tier)
		}
		if n, first := imageParts(reqs[i]); n != 1 || string(first) != string(avatar) {
			t.Errorf("request %d image = %d parts %q, want the exact avatar", i, n, first)
		}
	}
	if len(reqs[2].Tools) != 0 {
		t.Errorf("synthesis offered %d tools, want tool-free", len(reqs[2].Tools))
	}
	rows, err := db.ListAIMessages(context.Background(), chat, 0)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("history rows = %d, want user + assistant", len(rows))
	}
	for _, row := range rows {
		if strings.Contains(row.Content, toolImageCarryMarker) || strings.Contains(row.Content, string(avatar)) {
			t.Fatalf("image carrier leaked into history: %q", row.Content)
		}
	}
}

// TestProfilePhotoBatchKeepsToolRepliesContiguous proves a batch that emits the
// profile-photo call plus another real native tool keeps the assistant
// tool_calls followed by contiguous tool-role results (matching ids, in order),
// then exactly one user-role image carrier, and that the same single image
// reaches the post-tool round and synthesis on the vision tier.
func TestProfilePhotoBatchKeepsToolRepliesContiguous(t *testing.T) {
	db := testDB(t)
	chat := "120363000000000991@g.us"
	sender := "6281300000005@s.whatsapp.net"
	avatar := profilePhotoPNG(t)
	step := 0
	var reqs []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		reqs = append(reqs, req)
		switch step {
		case 1:
			return ai.ChatResponse{FinishReason: "tool_calls", ToolCalls: []ai.ToolCall{
				{ID: "pp-1", Name: "get_profile_photo", Arguments: json.RawMessage(`{}`)},
				{ID: "lb-2", Name: "get_group_leaderboard", Arguments: json.RawMessage(`{"metric":"messages"}`)},
			}}, nil
		case 2:
			return ai.ChatResponse{Text: "oke"}, nil
		default:
			return ai.ChatResponse{Text: "final batch"}, nil
		}
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		DB: db,
		ProfilePhotoBackend: func(context.Context, string) ([]byte, string, bool, error) {
			return avatar, "image/jpeg", true, nil
		},
		GroupInfoBackend: func(context.Context, string, string) (tools.ToolGroupInfo, error) {
			return tools.ToolGroupInfo{JID: chat, Subject: "Batch", MemberCount: 1, Members: []string{sender}}, nil
		},
	})
	engine := testEngine(t, p, catalog, db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: sender, Text: "cek pp gua sama leaderboard grup",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: sender, IsGroup: true},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if result.Text != "final batch" || len(reqs) != 3 {
		t.Fatalf("final=%q calls=%d, want final batch after 3 provider rounds", result.Text, len(reqs))
	}
	msgs := reqs[1].Messages
	assistant := -1
	for i, m := range msgs {
		if m.Role == ai.RoleAssistant && len(m.ToolCalls) == 2 {
			assistant = i
			break
		}
	}
	if assistant < 0 || assistant+3 >= len(msgs) {
		t.Fatalf("batch request shape missing assistant/tool replies: %+v", msgs)
	}
	for k, wantID := range []string{"pp-1", "lb-2"} {
		m := msgs[assistant+1+k]
		if m.Role != ai.RoleTool || m.ToolCallID != wantID {
			t.Fatalf("reply %d = role %v id %q, want contiguous tool %q", k, m.Role, m.ToolCallID, wantID)
		}
	}
	carrier := msgs[assistant+3]
	if carrier.Role != ai.RoleUser || len(carrier.ImageInputs) != 1 ||
		string(carrier.ImageInputs[0].Data) != string(avatar) || !strings.HasPrefix(carrier.Text, toolImageCarryMarker) {
		t.Fatalf("carrier = role %v images %d, want one user image after both tool replies", carrier.Role, len(carrier.ImageInputs))
	}
	for _, i := range []int{1, 2} {
		if reqs[i].Tier != ai.TierVision {
			t.Errorf("request %d tier = %v, want vision", i, reqs[i].Tier)
		}
		if n, first := imageParts(reqs[i]); n != 1 || string(first) != string(avatar) {
			t.Errorf("request %d image = %d parts, want exactly one avatar", i, n)
		}
	}
}

// failingBatchTool is a real catalog tool that fails without image bytes, used
// to prove an unrelated batch failure cannot remove a valid PP image.
type failingBatchTool struct{}

func (failingBatchTool) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "fake_batch_failure", SafeBroadly: true}
}

func (failingBatchTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{Content: "unrelated failure", IsError: true}, nil
}

// failedImageTool simulates a failed result that accidentally carries image
// bytes; the engine must never consume them.
type failedImageTool struct{}

func (failedImageTool) Spec() ai.ToolSpec {
	return ai.ToolSpec{Name: "fake_failed_image", SafeBroadly: true}
}

func (failedImageTool) Execute(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
	return ai.ToolResult{
		Content: "failed with bytes", IsError: true,
		ImageInputs: []ai.MediaPart{{MimeType: "image/png", Data: []byte("accidental")}},
	}, nil
}

// TestProfilePhotoValidImageSurvivesOtherBatchFailure proves a successful PP
// image is still delivered to the model when another call in the same batch
// fails: one carrier after both tool results, vision post-tool and synthesis.
func TestProfilePhotoValidImageSurvivesOtherBatchFailure(t *testing.T) {
	db := testDB(t)
	chat := "6281300000006@s.whatsapp.net"
	avatar := profilePhotoPNG(t)
	step := 0
	var reqs []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		reqs = append(reqs, req)
		switch step {
		case 1:
			return ai.ChatResponse{FinishReason: "tool_calls", ToolCalls: []ai.ToolCall{
				{ID: "pp-1", Name: "get_profile_photo", Arguments: json.RawMessage(`{}`)},
				{ID: "fail-2", Name: "fake_batch_failure", Arguments: json.RawMessage(`{}`)},
			}}, nil
		case 2:
			return ai.ChatResponse{Text: "oke"}, nil
		default:
			return ai.ChatResponse{Text: "final with pp"}, nil
		}
	})
	catalog := tools.NewCatalog([]ai.Tool{failingBatchTool{}}, tools.CatalogOptions{
		ProfilePhotoBackend: func(context.Context, string) ([]byte, string, bool, error) {
			return avatar, "image/jpeg", true, nil
		},
	})
	engine := testEngine(t, p, catalog, db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "cek pp gua sambil cek sesuatu",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if result.Text != "final with pp" || len(reqs) != 3 {
		t.Fatalf("final=%q calls=%d, want the normal final after 3 rounds", result.Text, len(reqs))
	}
	msgs := reqs[1].Messages
	assistant := -1
	for i, m := range msgs {
		if m.Role == ai.RoleAssistant && len(m.ToolCalls) == 2 {
			assistant = i
			break
		}
	}
	if assistant < 0 || assistant+3 >= len(msgs) {
		t.Fatalf("batch request shape missing assistant/tool replies: %+v", msgs)
	}
	for k, wantID := range []string{"pp-1", "fail-2"} {
		if m := msgs[assistant+1+k]; m.Role != ai.RoleTool || m.ToolCallID != wantID {
			t.Fatalf("reply %d = role %v id %q, want contiguous tool %q", k, m.Role, m.ToolCallID, wantID)
		}
	}
	carrier := msgs[assistant+3]
	if carrier.Role != ai.RoleUser || len(carrier.ImageInputs) != 1 || string(carrier.ImageInputs[0].Data) != string(avatar) {
		t.Fatalf("carrier = role %v images %d, want the valid PP image after the failed call", carrier.Role, len(carrier.ImageInputs))
	}
	for _, i := range []int{1, 2} {
		if reqs[i].Tier != ai.TierVision {
			t.Errorf("request %d tier = %v, want vision", i, reqs[i].Tier)
		}
		if n, first := imageParts(reqs[i]); n != 1 || string(first) != string(avatar) {
			t.Errorf("request %d image = %d parts, want exactly one avatar", i, n)
		}
	}
}

// TestProfilePhotoFailedResultBytesNotConsumed proves bytes on a failed result
// never become a carrier or vision input.
func TestProfilePhotoFailedResultBytesNotConsumed(t *testing.T) {
	db := testDB(t)
	chat := "6281300000007@s.whatsapp.net"
	step := 0
	var reqs []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		reqs = append(reqs, req)
		switch step {
		case 1:
			return ai.ChatResponse{FinishReason: "tool_calls", ToolCalls: []ai.ToolCall{{
				ID: "fail-1", Name: "fake_failed_image", Arguments: json.RawMessage(`{}`),
			}}}, nil
		case 2:
			return ai.ChatResponse{Text: "gagal"}, nil
		default:
			return ai.ChatResponse{Text: "gagal, ga ada gambar"}, nil
		}
	})
	catalog := tools.NewCatalog([]ai.Tool{failedImageTool{}}, tools.CatalogOptions{})
	engine := testEngine(t, p, catalog, db)
	if _, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "coba sesuatu",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	}); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	for i, req := range reqs {
		if n, _ := imageParts(req); n != 0 {
			t.Errorf("request %d carried %d images from a failed result", i, n)
		}
	}
	if len(reqs) != 3 || reqs[1].Tier != ai.TierFast || reqs[2].Tier != ai.TierMain {
		t.Fatalf("calls=%d tiers=%v/%v, want 3 text rounds fast/main", len(reqs), reqs[1].Tier, reqs[2].Tier)
	}
}

// TestProfilePhotoCarrierPrunedWithItsExchange pins the round view: the carrier
// belongs to its tool exchange, so an older round loses the bytes while the
// latest exchange keeps them, and the canonical messages are never mutated.
func TestProfilePhotoCarrierPrunedWithItsExchange(t *testing.T) {
	pic := profilePhotoPNG(t)
	messages := []ai.Message{
		{Role: ai.RoleSystem, Text: "sys"},
		{Role: ai.RoleUser, Text: "q"},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "1", Name: "get_profile_photo"}}},
		{Role: ai.RoleTool, ToolCallID: "1", Name: "get_profile_photo", Text: "ok"},
		{Role: ai.RoleUser, Text: toolImageCarryText, ImageInputs: []ai.MediaPart{{MimeType: "image/png", Data: pic}}},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "2", Name: "get_time_wib"}}},
		{Role: ai.RoleTool, ToolCallID: "2", Name: "get_time_wib", Text: "now"},
	}
	view := prunedRoundView(messages)
	if len(view[4].ImageInputs) != 0 {
		t.Fatalf("older carrier image survived pruning: %+v", view[4])
	}
	if len(messages[4].ImageInputs) != 1 {
		t.Fatalf("canonical messages were mutated: %+v", messages[4])
	}
	if view[5].Role != ai.RoleAssistant || len(view[5].ToolCalls) != 1 || view[6].Role != ai.RoleTool {
		t.Fatalf("latest exchange changed: %+v", view[5:])
	}
}

// TestProfilePhotoMissingStaysTextOnly pins the honest empty/private path: the
// tool succeeds with a plain cannot-see note, no image is attached, and the
// turn keeps its normal text tiers.
func TestProfilePhotoMissingStaysTextOnly(t *testing.T) {
	db := testDB(t)
	chat := "628130000004@s.whatsapp.net"
	step := 0
	var reqs []ai.ChatRequest
	p := providerFunc(func(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
		step++
		reqs = append(reqs, req)
		switch step {
		case 1:
			return ai.ChatResponse{ToolCalls: []ai.ToolCall{{
				ID: "p1", Name: "get_profile_photo", Arguments: json.RawMessage(`{}`),
			}}, FinishReason: "tool_calls"}, nil
		case 2:
			return ai.ChatResponse{Text: "pp lu ga keliatan, mungkin privat"}, nil
		default:
			return ai.ChatResponse{Text: "pp lu privat, jadi gua ga bisa liat"}, nil
		}
	})
	catalog := tools.NewCatalog(nil, tools.CatalogOptions{
		ProfilePhotoBackend: func(context.Context, string) ([]byte, string, bool, error) {
			return nil, "", false, nil
		},
	})
	engine := testEngine(t, p, catalog, db)
	result, err := engine.RunTurn(context.Background(), TurnRequest{
		ChatJID: chat, SenderJID: chat, Text: "gw cantik ga sih menurut lu",
		ToolContext: ai.ToolContext{ChatJID: chat, SenderJID: chat},
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if result.Text != "pp lu privat, jadi gua ga bisa liat" {
		t.Fatalf("final = %q", result.Text)
	}
	for i, req := range reqs {
		if n, _ := imageParts(req); n != 0 {
			t.Errorf("request %d carried %d image parts, want none", i, n)
		}
	}
	if reqs[1].Tier != ai.TierFast || reqs[2].Tier != ai.TierMain {
		t.Fatalf("text tiers = %v/%v, want fast/main", reqs[1].Tier, reqs[2].Tier)
	}
}
