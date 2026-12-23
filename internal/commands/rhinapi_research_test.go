package commands

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

type researchTransport func(*http.Request) (*http.Response, error)

func (f researchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func researchResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}
func researchAPI(t *testing.T, body string, calls *int) *rhinapi.Client {
	t.Helper()
	client := &http.Client{Transport: researchTransport(func(*http.Request) (*http.Response, error) {
		if calls != nil {
			*calls++
		}
		return researchResponse(http.StatusOK, body), nil
	})}
	api, err := rhinapi.New("https://rhinapi.invalid", "synthetic-key", client)
	if err != nil {
		t.Fatal(err)
	}
	return api
}
func researchDeps(api *rhinapi.Client, picker *RhinAPIPicker) *Deps {
	return &Deps{RhinAPI: api, RhinAPIPicker: picker}
}

func researchContext(args ...string) (*dispatch.CommandContext, *pickerTestMessenger) {
	reply := &pickerTestMessenger{}
	cc := pickerCC(userJID, userJID, reply)
	cc.Envelope.Args = args
	return cc, reply
}
func researchAssertUsage(t *testing.T, err error) {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("got %v, want UsageError", err)
	}
}
func TestRhinAPIResearchRegistrationAndFreeMenus(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterRhinAPIResearchCommands(reg, nil); err != nil {
		t.Fatal(err)
	}
	r := reg.Freeze()
	for _, name := range []string{"stalk", "cari", "carivideo", "kbbi"} {
		if _, ok := r.Lookup(name); !ok {
			t.Fatalf("missing %s", name)
		}
	}
	for _, tc := range []struct {
		name  string
		args  []string
		count int
	}{
		{"stalk", nil, 18}, {"cari", nil, 14}, {"carivideo", nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			deps := researchDeps(researchAPI(t, `{"data":{}}`, &calls), NewRhinAPIPicker(&Deps{InteractiveSender: &pickerTestSender{}}))
			cc, _ := researchContext(tc.args...)
			cc.Envelope.Command = tc.name
			var err error
			switch tc.name {
			case "stalk":
				err = rhinapiStalkHandler(deps)(context.Background(), cc)
			case "cari":
				err = rhinapiCariHandler(deps)(context.Background(), cc)
			default:
				err = rhinapiCariVideoHandler(deps)(context.Background(), cc)
			}
			researchAssertUsage(t, err)
			if calls != 0 {
				t.Fatalf("menu called API %d times", calls)
			}
		})
	}
}
func TestRhinAPIResearchCanonicalProfileAndMeta(t *testing.T) {
	body := `{"data":{"platform":"github","username":"user","verified":"no","followers":3},"meta":{"provider":"synthetic-provider"}}`
	api := researchAPI(t, body, nil)
	cc, reply := researchContext("github", "user")
	if err := rhinapiStalkHandler(researchDeps(api, NewRhinAPIPicker(nil)))(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if len(reply.replies) != 1 || strings.Contains(reply.replies[0], "Verifikasi") || !strings.Contains(reply.replies[0], "user") {
		t.Fatalf("result=%v", reply.replies)
	}
	if strings.Contains(strings.ToLower(strings.Join(reply.replies, "\n")), "synthetic-provider") {
		t.Fatalf("profile reply leaked provider attribution: %v", reply.replies)
	}
}
func TestRhinAPIResearchAllSourceEnumsAndCanonicalEnvelope(t *testing.T) {
	if len(rhinapiResearchPlatforms) != 18 || len(rhinapiResearchCatalogSources) != 14 {
		t.Fatal("unexpected source inventory")
	}
	for _, source := range rhinapiResearchCatalogSources {
		t.Run(source, func(t *testing.T) {
			api := researchAPI(t, `{"data":{"source":"synthetic","items":[{"title":"Test","fields":{"license":"CC-BY"}}]}}`, nil)
			cc, reply := researchContext(source, "query")
			if err := rhinapiCariHandler(researchDeps(api, NewRhinAPIPicker(nil)))(context.Background(), cc); err != nil {
				t.Fatal(err)
			}
			if len(reply.replies) != 1 || !strings.Contains(reply.replies[0], "CC-BY") {
				t.Fatalf("result=%v", reply.replies)
			}
		})
	}
}
func TestRhinAPIResearchEmptyAndPrivatePayloadAreErrors(t *testing.T) {
	t.Run("empty catalog", func(t *testing.T) {
		cc, _ := researchContext("npm", "q")
		researchAssertUsage(t, rhinapiCariHandler(researchDeps(researchAPI(t, `{"data":{"items":[]}}`, nil), NewRhinAPIPicker(nil)))(context.Background(), cc))
	})
	t.Run("private avatar", func(t *testing.T) {
		cc, _ := researchContext("github", "user")
		err := rhinapiStalkHandler(researchDeps(researchAPI(t, `{"data":{"name":"synthetic","avatar_url":"http://127.0.0.1/private"}}`, nil), NewRhinAPIPicker(nil)))(context.Background(), cc)
		var usage *dispatch.UsageError
		if err == nil || errors.As(err, &usage) {
			t.Fatalf("private avatar error = %v, want real payload error", err)
		}
	})
}
func TestRhinAPIResearchTypedErrorPreserved(t *testing.T) {
	transport := researchTransport(func(*http.Request) (*http.Response, error) {
		return researchResponse(http.StatusBadGateway, `{"error":{"code":"UPSTREAM","message":"failed"}}`), nil
	})
	api, err := rhinapi.New("https://rhinapi.invalid", "synthetic-key", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	cc, _ := researchContext("word")
	err = rhinapiKBBIHandler(researchDeps(api, NewRhinAPIPicker(nil)))(context.Background(), cc)
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("error=%v", err)
	}
}
func TestRhinAPIResearchTypedScalarRejectsNestedValues(t *testing.T) {
	var value rhinapiResearchScalar
	if err := json.Unmarshal([]byte(`{"unexpected":true}`), &value); err == nil {
		t.Fatal("nested metadata accepted")
	}
}
