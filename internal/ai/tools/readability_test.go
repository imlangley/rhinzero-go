package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func fetchTestCatalog(t *testing.T, gatewayBody string) (*Catalog, *fetchGateway) {
	t.Helper()
	return newFetchCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(gatewayBody))
	})
}

func TestFetchBrowserChallengeNotEvidence(t *testing.T) {
	challenge := `{"title":"Just a moment...","url":"https://a.example/","markdown":"Checking your browser before accessing. Enable JavaScript and cookies to continue. Cloudflare Ray ID."}`
	c, _ := fetchTestCatalog(t, challenge)
	c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	})}
	res, err := c.ExecuteCall(t.Context(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/"}`),
	})
	if err == nil && !res.IsError {
		t.Fatalf("browser challenge must fail, got %+v", res)
	}
}

func TestFetchMultiChallengeSkipped(t *testing.T) {
	c, _ := fetchTestCatalog(t, `{"pages":[
		{"title":"Just a moment...","url":"https://a.example/","markdown":"Checking your browser before accessing. Enable JavaScript and cookies to continue."},
		{"title":"Real Article","url":"https://b.example/","markdown":"This is a real article with enough words to be readable. It explains the topic in several paragraphs and gives concrete detail that answers the question."}
	]}`)
	res, err := c.ExecuteCall(t.Context(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"urls":["https://a.example/","https://b.example/"]}`),
	})
	if err != nil {
		t.Fatalf("multi fetch: %v", err)
	}
	if res.IsError || !strings.Contains(res.Content, "[url=https://b.example/]") {
		t.Fatalf("real page lost: %+v", res)
	}
	if strings.Contains(res.Content, "[url=https://a.example/]") || strings.Contains(res.Content, "Checking your browser") {
		t.Fatalf("challenge counted as evidence: %q", res.Content)
	}
	if !strings.Contains(res.Content, "Not read: https://a.example/") {
		t.Fatalf("challenge source not marked unread: %q", res.Content)
	}
}

func TestFetchArticleMentioningCloudflareUsable(t *testing.T) {
	body := strings.Repeat("This paragraph explains the outage and the company response in clear detail. ", 40) +
		" Cloudflare said the incident was caused by a configuration change, and the article continues with analysis and user reports."
	c, _ := fetchTestCatalog(t, `{"title":"Outage analysis","url":"https://a.example/","markdown":"`+body+`"}`)
	res, err := c.ExecuteCall(t.Context(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "Cloudflare said") {
		t.Fatalf("article mentioning Cloudflare rejected: %+v, err %v", res, err)
	}
}

func TestToolCharacterBudgetUTF16(t *testing.T) {
	cjk := strings.Repeat("漢", 20000)
	c, _ := fetchTestCatalog(t, `{"title":"CJK","url":"https://a.example/","markdown":"`+cjk+`"}`)
	res, _ := c.ExecuteCall(t.Context(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/"}`),
	})
	if ai.UTF16Len(res.Content) > webFetchDefaultContext {
		t.Fatalf("CJK budget = %d units, want <= %d", ai.UTF16Len(res.Content), webFetchDefaultContext)
	}
	if ai.UTF16Len(res.Content) < 11000 {
		t.Fatalf("CJK budget kept only %d units, bytes-based cut", ai.UTF16Len(res.Content))
	}

	emoji := strings.Repeat("😀", 10000)
	c2, _ := fetchTestCatalog(t, `{"title":"Emoji","url":"https://a.example/","markdown":"`+emoji+`"}`)
	res2, _ := c2.ExecuteCall(t.Context(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://a.example/"}`),
	})
	if ai.UTF16Len(res2.Content) > webFetchDefaultContext {
		t.Fatalf("emoji budget = %d units", ai.UTF16Len(res2.Content))
	}
	if !strings.Contains(res2.Content, "😀") {
		t.Fatalf("emoji output split: %q", res2.Content[:40])
	}
}

func TestFetchDirectFallbackRejectsBinaryAndShell(t *testing.T) {
	cases := []struct {
		name, contentType, body string
	}{
		{"pdf", "application/pdf", "%PDF-1.7 some words that look like text but this is a binary document stream"},
		{"json", "application/json", `{"title":"not a page","markdown":"body"}`},
		{"js-shell", "text/html", "<html><body>Checking your browser before accessing. Enable JavaScript. Cloudflare.</body></html>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := fetchTestCatalog(t, `{}`)
			gatewayRT := c.opts.HTTPClient.Transport
			c.opts.HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() == "127.0.0.1" {
					return gatewayRT.RoundTrip(r)
				}
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{tc.contentType}},
					Body:       io.NopCloser(strings.NewReader(tc.body)),
					Request:    r,
				}, nil
			})}
			res, _ := c.ExecuteCall(t.Context(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
				Name: "web_fetch", Arguments: json.RawMessage(`{"url":"http://93.184.216.34/doc"}`),
			})
			if !res.IsError {
				t.Fatalf("%s accepted as evidence: %+v", tc.name, res)
			}
		})
	}
}
