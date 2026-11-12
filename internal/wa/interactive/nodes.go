// nodes.go — v1 carousel.js resolveInteractiveNodes parity.
//
// whatsmeow's native-flow and list sends handle the <biz> interactive/node
// stanza internally for some message types, but carouselMessage only payloads
// need the BIZ_INTERACTIVE_NODE attached manually via
// SendRequestExtra.AdditionalNodes. The bot node is added for private chats.
//
// getButtonTypeFromMessage in whatsmeow's send.go recurses through the
// viewOnce/ephemeral wrappers but has NO interactiveMessage case, so a wrapped
// interactive yields neither library biz node nor a correct outer check here.
// All classification therefore runs on the unwrapped leaf, exactly like v1
// unwrapProto (connection/carousel.js:32-45).
package interactive

import (
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// BIZ_INTERACTIVE_NODE carries the WhatsApp-native interactive namespace
// for carousel and some other interactive payloads (v1 BIZ_INTERACTIVE_NODE).
var BIZ_INTERACTIVE_NODE = binary.Node{
	Tag:   "biz",
	Attrs: binary.Attrs{},
	Content: []binary.Node{{
		Tag:   "interactive",
		Attrs: binary.Attrs{"type": "native_flow", "v": "1"},
		Content: []binary.Node{{
			Tag:   "native_flow",
			Attrs: binary.Attrs{"v": "9", "name": "mixed"},
		}},
	}},
}

// BOT_NODE marks an interactive message as a bot in private 1:1 chats.
// v1: BOT_NODE = {tag:"bot", attrs:{biz_bot:"1"}}.
var BOT_NODE = binary.Node{
	Tag:   "bot",
	Attrs: binary.Attrs{"biz_bot": "1"},
}

// zapoAttachesBizNode reports whether whatsmeow natively attaches a biz node
// for this message kind. listMessage and buttonsMessage get it automatically;
// an interactive native_flow does NOT (send.go getButtonTypeFromMessage has no
// interactive case). Classification unwraps first (v1 unwrapProto).
func zapoAttachesBizNode(msg *waE2E.Message) bool {
	inner := unwrapLeaf(msg)
	if inner == nil {
		return false
	}
	return inner.ListMessage != nil || inner.ButtonsMessage != nil
}

// needsBizNode reports whether this message kind needs the biz node injected.
func needsBizNode(msg *waE2E.Message) bool {
	inner := unwrapLeaf(msg)
	if inner == nil {
		return false
	}
	return inner.InteractiveMessage != nil || inner.ListMessage != nil ||
		inner.ButtonsMessage != nil
}

// unwrapLeaf peels WhatsApp wrapper frames (ephemeral/view-once/document-with-
// caption/edited/device-sent) to the innermost payload, so node classification
// never misses an interactive hidden one level down (v1 unwrapProto). A nil
// message unwraps to nil.
func unwrapLeaf(msg *waE2E.Message) *waE2E.Message {
	if msg == nil {
		return nil
	}
	inner, _ := ingest.UnwrapMessage(msg)
	return inner
}

// isPrivateChat reports whether jid is a 1:1 DM (not a group/broadcast).
func isPrivateChat(jid types.JID) bool {
	server := jid.Server
	return server != types.GroupServer && server != types.BroadcastServer
}

// InteractiveAdditionalNodes returns the extra stanza nodes that must ride
// along with interactive sends (v1 resolveInteractiveNodes).
//
//   - <biz interactive[native_flow,v=1] native_flow[v=9,name=mixed]>: needed for
//     carousel-only interactive messages; whatsmeow attaches it for list/buttons.
//   - <bot biz_bot=1>: needed in private 1:1 chats (not groups) for the phone
//     to render interactive content.
//
// Callers pass these via:
//
//	SendProto(ctx, to, msg, &whatsmeow.SendRequestExtra{AdditionalNodes: nodes})
func InteractiveAdditionalNodes(jid types.JID, msg *waE2E.Message, callerNodes []binary.Node) []binary.Node {
	callerFiltered := make([]binary.Node, 0, len(callerNodes))
	for _, n := range callerNodes {
		// Drop caller-supplied biz nodes when whatsmeow already handles it.
		if n.Tag == "biz" && zapoAttachesBizNode(msg) {
			continue
		}
		callerFiltered = append(callerFiltered, n)
	}
	var result []binary.Node
	result = append(result, callerFiltered...)

	// If the caller didn't supply a biz node and whatsmeow won't attach one,
	// inject our own.
	if needsBizNode(msg) && !zapoAttachesBizNode(msg) && !hasNodeOfTag(result, "biz") {
		result = append(result, BIZ_INTERACTIVE_NODE)
	}

	// bot node for interactive in private chats (1:1 DMs).
	if needsBizNode(msg) && isPrivateChat(jid) && !hasNodeOfTag(result, "bot") {
		result = append(result, BOT_NODE)
	}

	return result
}

func hasNodeOfTag(nodes []binary.Node, tag string) bool {
	for _, n := range nodes {
		if n.Tag == tag {
			return true
		}
	}
	return false
}

// SendRequestExtraOf builds a SendRequestExtra with the correct AdditionalNodes.
func SendRequestExtraOf(jid types.JID, msg *waE2E.Message) whatsmeow.SendRequestExtra {
	nodes := InteractiveAdditionalNodes(jid, msg, nil)
	if len(nodes) == 0 {
		return whatsmeow.SendRequestExtra{}
	}
	return whatsmeow.SendRequestExtra{AdditionalNodes: &nodes}
}
