// nodes.go — v1 carousel.js resolveInteractiveNodes parity.
//
// whatsmeow attaches the <biz> interactive/node stanza itself only for legacy
// listMessage/buttons. Native-flow interactiveMessage (wrapped in a view-once
// frame, and carousel-only payloads) need BIZ_INTERACTIVE_NODE attached
// manually via SendRequestExtra.AdditionalNodes. The bot node is added for
// private chats.
package interactive

import (
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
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
// for this message kind. listMessage gets it automatically, wrapped or not.
func zapoAttachesBizNode(msg *waE2E.Message) bool {
	if msg == nil {
		return false
	}
	if leaf, _ := ingest.UnwrapMessage(msg); leaf != nil {
		msg = leaf
	}
	return msg.ListMessage != nil
}

// needsBizNode reports whether this message kind needs the biz node injected.
func needsBizNode(msg *waE2E.Message) bool {
	if msg == nil {
		return false
	}
	if leaf, _ := ingest.UnwrapMessage(msg); leaf != nil {
		msg = leaf
	}
	return msg.InteractiveMessage != nil || msg.ListMessage != nil ||
		msg.ButtonsMessage != nil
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
//     native-flow interactiveMessage and carousel-only payloads; whatsmeow
//     attaches it itself only for legacy list/buttons.
//   - <bot biz_bot=1>: needed in private 1:1 chats (not groups) for the phone
//     to render interactive content.
//
// Callers pass these via:
//
//	SendProto(ctx, to, msg, &whatsmeow.SendRequestExtra{AdditionalNodes: nodes})
func InteractiveAdditionalNodes(jid types.JID, msg *waE2E.Message, callerNodes []binary.Node) []binary.Node {
	// Classify the wrapped leaf; whatsmeow adds no biz node for native-flow.
	leaf, _ := ingest.UnwrapMessage(msg)
	callerFiltered := make([]binary.Node, 0, len(callerNodes))
	for _, n := range callerNodes {
		// Drop caller-supplied biz nodes when whatsmeow already handles it.
		if n.Tag == "biz" && zapoAttachesBizNode(leaf) {
			continue
		}
		callerFiltered = append(callerFiltered, n)
	}
	var result []binary.Node
	result = append(result, callerFiltered...)

	// If the caller didn't supply a biz node and whatsmeow won't attach one,
	// inject our own.
	if needsBizNode(leaf) && !zapoAttachesBizNode(leaf) && !hasNodeOfTag(result, "biz") {
		result = append(result, BIZ_INTERACTIVE_NODE)
	}

	// bot node for interactive in private chats (1:1 DMs).
	if needsBizNode(leaf) && isPrivateChat(jid) && !hasNodeOfTag(result, "bot") {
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
