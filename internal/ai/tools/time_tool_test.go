package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func fixedTimeCatalog(now time.Time) *Catalog {
	return NewCatalog(nil, CatalogOptions{Now: func() time.Time { return now }})
}

func runTimeTool(t *testing.T, c *Catalog, args string) (string, error) {
	t.Helper()
	return runWeb(t, c, "time_current_time", args)
}

func runWeb(t *testing.T, c *Catalog, name, args string) (string, error) {
	t.Helper()
	tool, ok := c.Get(name)
	if !ok {
		t.Fatalf("%s missing", name)
	}
	res, _ := tool.Execute(context.Background(), ai.ToolContext{}, json.RawMessage(args))
	return res.Content, nil
}

func TestTimeCurrentTimeDefaultWIB(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 5, 6, 0, time.UTC)
	c := fixedTimeCatalog(now)
	got, err := runTimeTool(t, c, `{}`)
	if err != nil {
		t.Fatalf("time: %v", err)
	}
	if got != "2026-11-30 17:05:06 (Senin, Asia/Jakarta)" {
		t.Fatalf("WIB output = %q", got)
	}
}

func TestTimeCurrentTimeZoneAndFormats(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 5, 6, 0, time.UTC)
	c := fixedTimeCatalog(now)
	cases := []struct {
		args string
		want string
	}{
		{`{"timezone":"Asia/Tokyo"}`, "2026-11-30 19:05:06 (Senin, Asia/Tokyo)"},
		{`{"format":"YYYY-MM-DD HH:mm:ss"}`, "2026-11-30 17:05:06"},
		{`{"format":"YYYY-MM-DD"}`, "2026-11-30"},
		{`{"format":"h:mm A"}`, "5:05 PM"},
		{`{"timezone":"Asia/Jayapura","format":"h:mm A"}`, "7:05 PM"},
		{`{"timezone":"Asia/Tokyo","format":"YYYY-MM-DD HH:mm:ss"}`, "2026-11-30 19:05:06"},
	}
	for _, tc := range cases {
		got, _ := runTimeTool(t, c, tc.args)
		if got != tc.want {
			t.Errorf("%s = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestTimeCurrentTimeInvalidZoneFails(t *testing.T) {
	c := fixedTimeCatalog(time.Now())
	got, _ := runTimeTool(t, c, `{"timezone":"Mars/Olympus"}`)
	if !strings.Contains(got, "invalid timezone") {
		t.Fatalf("invalid zone must be an explicit error, got %q", got)
	}
}

func TestTimeWIBBackwardCompatible(t *testing.T) {
	c := fixedTimeCatalog(time.Date(2026, 11, 30, 10, 5, 6, 0, time.UTC))
	got, _ := runWeb(t, c, "get_time_wib", `{}`)
	// The alias keeps the English weekday contract and the Jakarta zone, and
	// now reads the same clock seam as time_current_time.
	if !strings.Contains(got, "WIB / Asia/Jakarta") || !strings.Contains(got, "2026-11-30 17:05:06 Monday") {
		t.Fatalf("get_time_wib alias changed: %q", got)
	}
}

// TestTimeAliasNotOfferedButStillCallable proves the compatibility alias stays
// registered and executable while only the canonical time tool is offered, so
// the model receives one time schema instead of two.
func TestTimeAliasNotOfferedButStillCallable(t *testing.T) {
	c := fixedTimeCatalog(time.Date(2026, 11, 30, 10, 5, 6, 0, time.UTC))
	offered := make(map[string]bool)
	for _, s := range c.AvailableTools(ai.ToolContext{}) {
		offered[s.Name] = true
	}
	if !offered["time_current_time"] {
		t.Fatal("canonical time_current_time must stay offered")
	}
	if offered["get_time_wib"] {
		t.Fatal("get_time_wib alias must not be offered")
	}

	if _, ok := c.Get("get_time_wib"); !ok {
		t.Fatal("get_time_wib alias must stay registered for compatibility")
	}
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "get_time_wib", Arguments: json.RawMessage(`{}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("alias call = %+v err=%v", res, err)
	}
	if !strings.Contains(res.Content, "2026-11-30 17:05:06 Monday") || !strings.Contains(res.Content, "WIB / Asia/Jakarta") {
		t.Fatalf("alias output shape changed: %q", res.Content)
	}
}

func TestTimeCurrentTimeRejectsWrongArgTypes(t *testing.T) {
	c := fixedTimeCatalog(time.Date(2026, 11, 30, 10, 5, 6, 0, time.UTC))
	for _, args := range []string{`{"timezone":123}`, `{"timezone":["Asia/Jakarta"]}`, `{"format":42}`} {
		res, _ := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
			Name: "time_current_time", Arguments: json.RawMessage(args),
		})
		if !res.IsError || !strings.Contains(res.Content, "invalid arguments") {
			t.Fatalf("%s must be invalid arguments, got %+v", args, res)
		}
	}
}

func TestTimeCurrentTimeCanceled(t *testing.T) {
	c := fixedTimeCatalog(time.Date(2026, 11, 30, 10, 5, 6, 0, time.UTC))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tool, _ := c.Get("time_current_time")
	res, _ := tool.Execute(ctx, ai.ToolContext{}, json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(res.Content, "context canceled") {
		t.Fatalf("cancel must win, got %+v", res)
	}
}
