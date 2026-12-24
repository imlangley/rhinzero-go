package wa

import (
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
)

func TestAboutPayload(t *testing.T) {
	for text, want := range map[string]string{
		"halo": `{"variables":{"input":{"ephemeral_duration_sec":-1,"text":"halo"}}}`,
		"":     `{"variables":{"input":{"ephemeral_duration_sec":0,"text":null}}}`,
	} {
		if got, err := aboutPayload(text); err != nil || string(got) != want {
			t.Errorf("aboutPayload(%q) = %s, %v", text, got, err)
		}
	}
}

func TestAboutReplyNeedsExplicitSuccess(t *testing.T) {
	reply := func(attrs waBinary.Attrs, body string) *waBinary.Node {
		return &waBinary.Node{Tag: "iq", Content: []waBinary.Node{{Tag: "result", Attrs: attrs, Content: []byte(body)}}}
	}
	if argo, err := aboutReply(reply(nil, `{"data":{"xwa2_update_text_status":{"result":"SUCCESS"}}}`)); argo || err != nil {
		t.Fatalf("success = %v, %v", argo, err)
	}
	if argo, err := aboutReply(reply(waBinary.Attrs{"format": "argo"}, "\x00\x01")); !argo || err != nil {
		t.Fatalf("argo = %v, %v", argo, err)
	}
	for _, bad := range []*waBinary.Node{
		{Tag: "iq"},
		reply(nil, `{}`),
		reply(nil, `not json`),
		reply(nil, `{"data":{"xwa2_update_text_status":{"result":"FAIL"}}}`),
		reply(nil, `{"errors":[{"message":"denied","extensions":{"error_code":403}}]}`),
	} {
		if _, err := aboutReply(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}
