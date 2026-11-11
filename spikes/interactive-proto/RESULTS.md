# Results — M0.4 Interactive buttons/list/carousel prototype (whatsmeow)

**Branch:** `spike/m0-3-4-sticker-interactive`
**Pin used:** `go.mau.fi/whatsmeow v0.0.0-20261110152934-c88388f983b4` (from STACK.md)

## What was built

`main.go` constructs three message *values* using whatsmeow's generated proto
types (`waE2E.Message`), then `proto.Marshal`s them and writes binary + hex +
JSON dumps to `fixtures/`. No network, no send, no QR login.

Three constructs:
1. **Native-flow reply buttons (2 buttons)** — `Message.InteractiveMessage`
   with `InteractiveMessage_NativeFlowMessage_` oneof, two `NativeFlowButton`s
   (`name=quick_reply`, `buttonParamsJSON={"display_text":…,"id":…}`).
2. **List message** — `Message.ListMessage` with `Title`, `Description`,
   `ButtonText`, `ListType=SINGLE_SELECT`, one `Section`, two `Row`s.
3. **Carousel message** — `Message.InteractiveMessage` with
   `InteractiveMessage_CarouselMessage_` oneof, `Cards` = 2 × `InteractiveMessage`
   (each card = Header+Body+NativeFlowMessage with one button), `MessageVersion=1`.

## v1 carousel.js → Go mapping

| v1 node in carousel.js | Go construct in main.go |
| --- | --- |
| `interactiveMessage.body.text` | `wa.InteractiveMessage{Body:&wa.InteractiveMessage_Body{Text:…}}` |
| `interactiveMessage.footer.text` | `wa.InteractiveMessage{Footer:&wa.InteractiveMessage_Footer{Text:…}}` |
| `interactiveMessage.carouselMessage.cards[]` | `…_CarouselMessage_{CarouselMessage:&wa.InteractiveMessage_CarouselMessage{Cards:[]*wa.InteractiveMessage{…}}}` |
| `carouselMessage.messageVersion` | `CarouselMessage.MessageVersion *int32` |
| card `header.title` / `header.imageMessage` | `wa.InteractiveMessage_Header{Title:…}` / oneof `Media` (`ImageMessage` etc.) |
| card `nativeFlowMessage.buttons[]` | `wa.InteractiveMessage_NativeFlowMessage{Buttons:[]*…_NativeFlowButton{…}}` |
| `button.name` + `button.buttonParamsJson` | `NativeFlowButton{Name:…, ButtonParamsJSON:…}` |
| **`BIZ_INTERACTIVE_NODE`** (`biz > interactive[type=native_flow,v=1] > native_flow[v=9,name=mixed]`) | **NOT a proto field** — this is a wa-side stanza node, not part of the E2E protobuf. In whatsmeow it must ride along via `SendRequestExtra.AdditionalNodes` (or `client.SendMessage(ctx, jid, msg, whatsmeow.SendRequestExtra{AdditionalNodes: [...]})`) at send time. |
| **`BOT_NODE`** (`bot[biz_bot=1]`, private chats only) | same — stanza node via `SendRequestExtra.AdditionalNodes` for interactive messages in 1:1 JIDs. |

## Commands

```powershell
cd C:\Users\Rhin\Documents\GitHub\rhinzero-go\spikes\interactive-proto
go mod tidy
go vet ./...
go run .      # write fixtures/*.bin, *.hex, *.json
```

Output:
```
buttons serialized
list serialized
carousel serialized
```

## Fixtures (under `fixtures/`)

| File | Content |
| --- | --- |
| `buttons.bin` / `buttons.hex` / `buttons.json` | 2-button native-flow reply |
| `list.bin` / `list.hex` / `list.json` | list message with 1 section, 2 rows |
| `carousel.bin` / `carousel.hex` / `carousel.json` | carousel with 2 cards, one button each |

sizes (bytes, from `go run .` + `ls fixtures`): buttons=117, list=105, carousel=172.

## Verdict

| Construct | Compiles | Serializes via proto.Marshal | Notes |
| --- | --- | --- | --- |
| Reply buttons (native-flow) | ✅ | ✅ | `quick_reply` name + JSON params |
| List | ✅ | ✅ | needs `ListType=SINGLE_SELECT`; enum `ListMessage_LIST` does **not** exist (the task description's assumed name was wrong) |
| Carousel | ✅ | ✅ | inner cards are plain `*InteractiveMessage` |

**Gaps / things not exposed by current whatsmeow that v1 has:**
- No Go-level typed helper equivalent to v1 `carousel.js`'s `BIZ_INTERACTIVE_NODE`
  / `BOT_NODE` stanza injection. These must be re-implemented in v2 glue by
  passing `whatsmeow.SendRequestExtra{AdditionalNodes: […]}` at the call site —
  the proto layer has no surface for them. **This is a v2 port note**, not a
  spike blocker.
- `InteractiveMessage` oneof for carousel is `InteractiveMessage_CarouselMessage_`
  (with trailing underscore) — easy to miss because the wrapper differs from
  the payload type name.

**Device rendering (does WhatsApp actually show buttons/list/carousel on a
phone)** — ⚠️ **UNTESTED, DEFERRED to M8 QA window** (no second WhatsApp
account in this spike). The compile+serialize proof is the only exit criterion
tasked here, and it passes for all three constructs.
