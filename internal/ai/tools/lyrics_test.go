package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestSearchLyricsRequiresRealBackend(t *testing.T) {
	bare := NewCatalog(nil, CatalogOptions{})
	if _, ok := bare.Get("search_lyrics"); ok {
		t.Fatal("search_lyrics must not be offered without a backend")
	}

	backendErr := errors.New("provider down")
	cases := []struct {
		name  string
		reply func(context.Context, string) (string, error)
		args  string
		want  string
		isErr bool
	}{
		{"found", func(context.Context, string) (string, error) { return "Judul: X\nLyrics:\nla la", nil }, `{"title":"X"}`, "Lyrics:", false},
		{"not found is honest", func(context.Context, string) (string, error) { return "", nil }, `{"title":"X"}`, "NOT FOUND", false},
		{"backend error", func(context.Context, string) (string, error) { return "", backendErr }, `{"title":"X"}`, "provider down", true},
		{"missing title", func(context.Context, string) (string, error) { return "x", nil }, `{}`, "missing required title", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewCatalog(nil, CatalogOptions{LyricsBackend: tc.reply})
			if _, ok := c.Get("search_lyrics"); !ok {
				t.Fatal("search_lyrics missing with backend")
			}
			res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
				Name: "search_lyrics", Arguments: json.RawMessage(tc.args),
			})
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			if res.IsError != tc.isErr || !strings.Contains(res.Content, tc.want) {
				t.Fatalf("result = %+v, want error=%v contains %q", res, tc.isErr, tc.want)
			}
		})
	}
}

func TestSearchLyricsCapAndNoFakeNotFound(t *testing.T) {
	c := NewCatalog(nil, CatalogOptions{LyricsBackend: func(context.Context, string) (string, error) {
		return strings.Repeat("a", 9000), nil
	}})
	state := NewTurnState()
	res, _ := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, ai.ToolCall{Name: "search_lyrics", Arguments: json.RawMessage(`{"title":"x"}`)})
	if res.IsError || len(res.Content) > lyricsOutputMax {
		t.Fatalf("lyrics output not bounded: len=%d err=%v", len(res.Content), res.IsError)
	}
	if _, ok := c.Get("search_lyrics"); !ok {
		t.Fatal("tool not registered")
	}
	spec, _ := c.Get("search_lyrics")
	if spec.Spec().MaxSuccessPerTurn != 2 {
		t.Fatalf("MaxSuccessPerTurn = %d", spec.Spec().MaxSuccessPerTurn)
	}
}

func TestSearchLyricsNilBackendUnknown(t *testing.T) {
	c := NewCatalog(nil, CatalogOptions{})
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "search_lyrics", Arguments: json.RawMessage(`{"title":"x"}`),
	})
	if !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("unconfigured lyrics error = %v", err)
	}
}

func TestSearchLyricsUTF16Budget(t *testing.T) {
	c := NewCatalog(nil, CatalogOptions{LyricsBackend: func(context.Context, string) (string, error) {
		return strings.Repeat("漢", 9000), nil
	}})
	res, _ := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "search_lyrics", Arguments: json.RawMessage(`{"title":"x"}`)})
	if res.IsError || ai.UTF16Len(res.Content) > lyricsOutputMax {
		t.Fatalf("lyrics CJK budget = %d units (err=%v)", ai.UTF16Len(res.Content), res.IsError)
	}
	if ai.UTF16Len(res.Content) < lyricsOutputMax-10 {
		t.Fatalf("lyrics CJK cut by bytes: %d units", ai.UTF16Len(res.Content))
	}
}
