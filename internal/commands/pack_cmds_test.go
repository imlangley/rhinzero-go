// pack_cmds_test.go — the `.pack` family: info/list/send routing, the
// usage-vs-failure contract, and the empty-cache / missing-transport outcomes.
// All offline: a real per-chat content-addressed store plus a fake transport,
// no WhatsApp socket.
package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// fakePackTransport records which packs were requested.
type fakePackTransport struct {
	sent []int
	err  error
}

func (f *fakePackTransport) SendStickerPack(_ context.Context, _ string, b *pack.Bundle) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, b.PackNumber)
	return nil
}

// packMessenger wraps captureMessenger and additionally records reactions.
type packMessenger struct {
	captureMessenger
	reactions []string
}

func (m *packMessenger) React(_ context.Context, _, _, emoji string) error {
	m.reactions = append(m.reactions, emoji)
	return nil
}

// packHarness registers only the pack family against a real temp store.
type packHarness struct {
	router *dispatch.Router
	msgr   *packMessenger
	store  *pack.Store
	dir    string
}

func newPackHarness(t *testing.T, transport PackTransport) *packHarness {
	t.Helper()
	dir := t.TempDir()
	st, err := pack.Open(filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("pack open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := dispatch.NewRegistry()
	if err := RegisterPackCommands(reg, &PackDeps{Store: st, Transport: transport}); err != nil {
		t.Fatalf("register pack: %v", err)
	}
	return &packHarness{router: reg.Freeze(), msgr: &packMessenger{}, store: st, dir: dir}
}

// seed captures n distinct valid stickers into the harness chat's scope.
func (h *packHarness) seed(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		side := 16 + i
		img := image.NewNRGBA(image.Rect(0, 0, side, side))
		for y := 0; y < side; y++ {
			for x := 0; x < side; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: uint8(x ^ i), G: uint8(y ^ i), B: uint8(i), A: 255})
			}
		}
		var buf bytes.Buffer
		if err := nativewebp.Encode(&buf, img, nil); err != nil {
			t.Fatalf("encode %d: %v", i, err)
		}
		if err := h.store.Capture(context.Background(), userJID, buf.Bytes()); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
}

// invoke runs the pack route handler directly and returns its error.
func (h *packHarness) invoke(t *testing.T, args ...string) error {
	t.Helper()
	route, ok := h.router.Lookup("pack")
	if !ok {
		t.Fatal("pack route not registered")
	}
	env := ingest.Envelope{
		MessageID: "pk1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "pack", RawArgs: strings.Join(args, " "), Args: args,
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming("pack", observability.ChatDM),
		Reply:    h.msgr,
	}
	return route.Spec.Handler(context.Background(), cc)
}

// invokeOK runs the handler expecting success (no error).
func (h *packHarness) invokeOK(t *testing.T, args ...string) {
	t.Helper()
	if err := h.invoke(t, args...); err != nil {
		t.Fatalf("pack %v: %v", args, err)
	}
}

// usageMessage returns the UsageError message when err is one, else "".
func usageMessage(err error) string {
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		return usage.Message
	}
	return ""
}

func (h *packHarness) lastReply(t *testing.T) string {
	t.Helper()
	if len(h.msgr.replies) == 0 {
		t.Fatal("no reply produced")
	}
	return h.msgr.replies[len(h.msgr.replies)-1]
}

func TestPackAliasesRegistered(t *testing.T) {
	h := newPackHarness(t, &fakePackTransport{})
	for _, alias := range []string{"pack", "spack", "stikerpack", "stickerpack", "packstiker", "packsticker", "paketstiker", "paketsticker"} {
		if _, ok := h.router.Lookup(alias); !ok {
			t.Errorf("alias %q missing", alias)
		}
	}
}

// TestPackEmptyCacheIsUsage proves the empty cache is a usage outcome (the
// dispatcher refunds in full and sends this one hint), never a hint+nil mirror.
func TestPackEmptyCacheIsUsage(t *testing.T) {
	h := newPackHarness(t, &fakePackTransport{})
	for _, args := range [][]string{{}, {"list"}, {"info"}} {
		h.msgr.replies = nil
		msg := usageMessage(h.invoke(t, args...))
		if !strings.Contains(msg, "paket stiker masih kosong") {
			t.Errorf("args %v usage = %q, want the empty hint", args, msg)
		}
		if len(h.msgr.replies) != 0 {
			t.Errorf("args %v sent a reply itself: %v", args, h.msgr.replies)
		}
	}
}

// TestPackNilStoreIsUsage proves a missing store is a usage outcome with no
// direct reply.
func TestPackNilStoreIsUsage(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterPackCommands(reg, &PackDeps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	route, _ := router.Lookup("pack")
	msgr := &captureMessenger{}
	env := ingest.Envelope{MessageID: "x", ChatJID: userJID, SenderJID: userJID, Command: "pack"}
	err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: env, Reply: msgr})
	if got := usageMessage(err); !strings.Contains(got, "belum aktif") {
		t.Fatalf("nil-store usage = %q (err=%v)", got, err)
	}
	if len(msgr.replies) != 0 {
		t.Errorf("nil-store sent a reply itself: %v", msgr.replies)
	}
}

func TestPackInfoAndListRender(t *testing.T) {
	h := newPackHarness(t, &fakePackTransport{})
	h.seed(t, 3)

	h.msgr.replies = nil
	h.invokeOK(t, "info")
	info := h.lastReply(t)
	for _, want := range []string{pack.PackName, "3 stiker", "1 paket"} {
		if !strings.Contains(info, want) {
			t.Errorf("info missing %q:\n%s", want, info)
		}
	}

	h.msgr.replies = nil
	h.invokeOK(t, "list")
	list := h.lastReply(t)
	if !strings.Contains(list, ".pack send 1") {
		t.Errorf("list missing send row:\n%s", list)
	}
}

func TestPackSendInvokesTransport(t *testing.T) {
	tr := &fakePackTransport{}
	h := newPackHarness(t, tr)
	h.seed(t, 2)
	h.invokeOK(t, "send", "1")
	if len(tr.sent) != 1 || tr.sent[0] != 1 {
		t.Fatalf("transport sent = %v, want [1]", tr.sent)
	}
	if len(h.msgr.reactions) == 0 || h.msgr.reactions[len(h.msgr.reactions)-1] != "✅" {
		t.Errorf("success reaction missing: %v", h.msgr.reactions)
	}
}

func TestPackSendBuildsBundleForTransport(t *testing.T) {
	var got *pack.Bundle
	capture := &bundleCapture{onSend: func(b *pack.Bundle) { got = b }}
	h := newPackHarness(t, capture)
	h.seed(t, 2)
	h.invokeOK(t, "send", "1")
	if got == nil {
		t.Fatal("transport never received a bundle")
	}
	if got.PackNumber != 1 || len(got.Stickers) != 2 {
		t.Errorf("bundle = pack %d, %d stickers", got.PackNumber, len(got.Stickers))
	}
	if got.FileLength == 0 || len(got.FileSHA256) != 32 {
		t.Error("bundle lacks ZIP length/SHA")
	}
	if len(got.CoverThumbnail) == 0 || len(got.TrayIcon) == 0 {
		t.Error("bundle lacks cover/tray images")
	}
}

// bundleCapture records the bundle it was handed.
type bundleCapture struct {
	onSend func(*pack.Bundle)
}

func (c *bundleCapture) SendStickerPack(_ context.Context, _ string, b *pack.Bundle) error {
	c.onSend(b)
	return nil
}

// TestPackSendMissingNumberIsUsage proves `.pack send` without a number is a
// usage outcome carrying the list as its single hint: no own reply+nil (which
// would burn the cost), no transport call, no reactions.
func TestPackSendMissingNumberIsUsage(t *testing.T) {
	tr := &fakePackTransport{}
	h := newPackHarness(t, tr)
	h.seed(t, 1)
	msg := usageMessage(h.invoke(t, "send"))
	if !strings.Contains(msg, ".pack send 1") {
		t.Errorf("missing-number usage = %q, want the list hint", msg)
	}
	if len(tr.sent) != 0 {
		t.Errorf("transport called without a number: %v", tr.sent)
	}
	if len(h.msgr.replies) != 0 {
		t.Errorf("missing-number path sent its own reply: %v", h.msgr.replies)
	}
}

// TestPackSendNonNumericIsUsage proves a non-numeric pack number is a usage
// outcome carrying the list, not an own-reply+nil.
func TestPackSendNonNumericIsUsage(t *testing.T) {
	tr := &fakePackTransport{}
	h := newPackHarness(t, tr)
	h.seed(t, 1)
	msg := usageMessage(h.invoke(t, "send", "abc"))
	if !strings.Contains(msg, ".pack send 1") {
		t.Errorf("non-numeric usage = %q, want the list hint", msg)
	}
	if len(tr.sent) != 0 {
		t.Errorf("transport called for non-numeric number: %v", tr.sent)
	}
}

// TestPackSendOutOfRangeIsUsage proves an out-of-range pack number is a usage
// outcome, not a failed send: no transport call, no ⏳/❌ reaction, no refund
// beyond the full usage refund.
func TestPackSendOutOfRangeIsUsage(t *testing.T) {
	tr := &fakePackTransport{}
	h := newPackHarness(t, tr)
	h.seed(t, 1)
	msg := usageMessage(h.invoke(t, "send", "9"))
	if !strings.Contains(msg, "ga ada") {
		t.Errorf("out-of-range usage = %q, want a not-found hint", msg)
	}
	if len(tr.sent) != 0 {
		t.Errorf("transport called for out-of-range pack: %v", tr.sent)
	}
	if len(h.msgr.reactions) != 0 {
		t.Errorf("usage path reacted: %v", h.msgr.reactions)
	}
}

// TestPackSendTransportFailureIsRealError proves a transport failure is a plain
// error with MarkMediaFailed (the media refund), not a usage outcome.
func TestPackSendTransportFailureIsRealError(t *testing.T) {
	tr := &fakePackTransport{err: errors.New("boom")}
	h := newPackHarness(t, tr)
	h.seed(t, 1)
	route, _ := h.router.Lookup("pack")
	env := ingest.Envelope{
		MessageID: "pk1", ChatJID: userJID, SenderJID: userJID,
		Kind: ingest.KindMessage, Prefix: ".", Command: "pack", RawArgs: "send 1", Args: []string{"send", "1"},
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	err := route.Spec.Handler(context.Background(), cc)
	if err == nil {
		t.Fatal("transport failure returned nil error")
	}
	if usageMessage(err) != "" {
		t.Errorf("transport failure reported as usage: %v", err)
	}
	if !cc.MediaFailed() {
		t.Error("transport failure did not mark media failed")
	}
	if len(h.msgr.reactions) == 0 || h.msgr.reactions[len(h.msgr.reactions)-1] != "❌" {
		t.Errorf("failure reaction missing: %v", h.msgr.reactions)
	}
}

func TestRegisterPackCommandsRejectsReRegister(t *testing.T) {
	reg := dispatch.NewRegistry()
	pd := &PackDeps{}
	if err := RegisterPackCommands(reg, pd); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if err := RegisterPackCommands(reg, pd); err == nil {
		t.Error("duplicate pack registration accepted")
	}
}

func TestPackMetaOwnerRouteSetsGlobalIdentity(t *testing.T) {
	h := newPackHarness(t, &fakePackTransport{})
	route, ok := h.router.Lookup("packmeta")
	if !ok || !route.Spec.OwnerOnly || route.Spec.Category != "owner" {
		t.Fatalf("packmeta route ok=%v ownerOnly=%v category=%q", ok, ok && route.Spec.OwnerOnly, route.Spec.Category)
	}
	invoke := func(args ...string) error {
		env := ingest.Envelope{
			MessageID: "pm1", ChatJID: userJID, SenderJID: userJID,
			Timestamp: time.Now(), Kind: ingest.KindMessage,
			Prefix: ".", Command: "packmeta", RawArgs: strings.Join(args, " "), Args: args,
		}
		return route.Spec.Handler(context.Background(),
			&dispatch.CommandContext{Envelope: env, Reply: h.msgr, IsOwner: true})
	}

	if meta, _ := h.store.Meta(context.Background()); meta.Name != pack.PackName {
		t.Fatalf("default name = %q", meta.Name)
	}
	if err := invoke("name", "Tim", "Goreng"); err != nil {
		t.Fatalf("set name: %v", err)
	}
	if meta, _ := h.store.Meta(context.Background()); meta.Name != "Tim Goreng" {
		t.Fatalf("name = %q, want Tim Goreng", meta.Name)
	}
	if err := invoke("name"); usageMessage(err) == "" {
		t.Fatalf("empty value err = %v, want usage outcome", err)
	}
	if err := invoke("reset"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if meta, _ := h.store.Meta(context.Background()); meta.Name != pack.PackName {
		t.Fatalf("after reset name = %q", meta.Name)
	}
}

func TestPackCopyUsesInvokingPrefixAndExplicitCounts(t *testing.T) {
	all := []pack.PackInfo{{Number: 1, Name: "Tim", Total: 3, Animated: 1}}
	msg := buildPackPicker("!", all, packListBody(all, "!"))
	if msg == nil {
		t.Fatal("picker built nothing")
	}
	_, rows := packPickerRows(t, msg)
	if len(rows) != 1 || rows[0].ID != "!pack send 1" {
		t.Fatalf("rows = %+v, want id !pack send 1", rows)
	}
	if rows[0].Title != "Tim" || rows[0].Badge != "✦ 3 Stiker" || rows[0].Description != "" || rows[0].Section != "1 animasi dan 2 diam" {
		t.Errorf("misplaced count or state: %+v", rows[0])
	}
	if strings.ContainsAny(rows[0].Title, "◀▶") {
		t.Errorf("row title %q still carries a decorative arrow", rows[0].Title)
	}

	list := renderPackList(all, "!")
	if !strings.Contains(list, "!pack send 1") || strings.Contains(list, ".pack send") {
		t.Errorf("text list prefix wrong:\n%s", list)
	}
	hint := packEmptyHint("!")
	for _, want := range []string{"!s", "!smeme", "!pinstik"} {
		if !strings.Contains(hint, want) {
			t.Errorf("empty hint %q missing %q", hint, want)
		}
	}
}

func TestPackPickerNavigationHasNoArrows(t *testing.T) {
	all := make([]pack.PackInfo, 0, 10)
	for i := 1; i <= 10; i++ {
		all = append(all, pack.PackInfo{Number: i, Name: "pack", Total: i, Animated: 0})
	}
	msg := buildPackPicker("!", all, packListBody(all, "!"))
	_, rows := packPickerRows(t, msg)
	if len(rows) != len(all) {
		t.Fatalf("rows = %d, want the full list of %d packs", len(rows), len(all))
	}
	for _, row := range rows {
		if strings.ContainsAny(row.Title, "◀▶") {
			t.Errorf("row title %q still carries a decorative arrow", row.Title)
		}
		if strings.Contains(row.ID, "pack list") {
			t.Errorf("picker still emits a page navigation row %q", row.ID)
		}
	}
}

func TestPackMetaHelpUsesInvokingPrefix(t *testing.T) {
	h := newPackHarness(t, &fakePackTransport{})
	route, _ := h.router.Lookup("packmeta")
	env := ingest.Envelope{
		MessageID: "pm1", ChatJID: userJID, SenderJID: userJID,
		Prefix: "!", Command: "packmeta",
	}
	if err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{
		Envelope: env, Reply: h.msgr, IsOwner: true,
	}); err != nil {
		t.Fatalf("packmeta help: %v", err)
	}
	reply := h.lastReply(t)
	if !strings.Contains(reply, "!packmeta name") || strings.Contains(reply, ".packmeta") {
		t.Fatalf("packmeta help prefix wrong:\n%s", reply)
	}
}
