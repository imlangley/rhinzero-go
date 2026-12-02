// viewonce_cache.go — store-backed retention for inbound view-once media protos.
package app

import (
	"context"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// viewOnceOpTimeout bounds every cache SQL operation; a canceled caller wins.
const viewOnceOpTimeout = 2 * time.Second

func viewOnceCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, viewOnceOpTimeout)
}

type viewOnceCache struct {
	db *store.DB
}

func newViewOnceCache(db *store.DB) *viewOnceCache {
	return &viewOnceCache{db: db}
}

// remember stores one inbound direct view-once leaf as a marshaled proto.
func (c *viewOnceCache) remember(ctx context.Context, chat, id string, leaf *waE2E.Message, now time.Time) error {
	if c == nil || c.db == nil || leaf == nil || chat == "" || id == "" {
		return nil
	}
	// Only a usable direct media leaf may enter the cache; an incomplete
	// metadata-only or mixed frame is no-work and must NOT upsert over a valid
	// earlier row for the same stanza.
	if !directViewOnceLeaf(leaf) {
		return nil
	}
	if size := proto.Size(leaf); size <= 0 || size > store.ViewOnceMaxLeafBytes {
		return nil
	}
	payload, err := proto.Marshal(leaf)
	if err != nil {
		return err
	}
	opCtx, cancel := viewOnceCtx(ctx)
	defer cancel()
	return c.db.RememberViewOnce(opCtx, chat, id, payload, now)
}

// get returns an OWNED view-once wrapper around the validated stored leaf, so
// every replay consumer (broadcast, custom, sticker, .rvo) sees view-once
// provenance instead of a bare direct media message.
func (c *viewOnceCache) get(ctx context.Context, chat, id string) (*waE2E.Message, error) {
	if c == nil || c.db == nil {
		return nil, nil
	}
	opCtx, cancel := viewOnceCtx(ctx)
	defer cancel()
	payload, stampedAt, ok, err := c.db.GetViewOnce(opCtx, chat, id, time.Now())
	if err != nil || !ok {
		return nil, err
	}
	if len(payload) == 0 || len(payload) > store.ViewOnceMaxLeafBytes {
		return nil, c.deleteVersion(opCtx, chat, id, stampedAt, payload)
	}
	leaf := &waE2E.Message{}
	if err := proto.Unmarshal(payload, leaf); err != nil {
		return nil, c.deleteVersion(opCtx, chat, id, stampedAt, payload)
	}
	if !directViewOnceLeaf(leaf) {
		return nil, c.deleteVersion(opCtx, chat, id, stampedAt, payload)
	}
	return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: leaf}}, nil
}

// directViewOnceLeaf accepts only a usable direct media leaf with exactly one
// populated Image/Video/PTV/Audio field; any other content (text, protocol,
// another media field, a view-once wrapper) is rejected before trust.
func directViewOnceLeaf(msg *waE2E.Message) bool {
	if msg == nil {
		return false
	}
	mediaFields := 0
	clean := true
	msg.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch fd.Name() {
		case "imageMessage", "videoMessage", "ptvMessage", "audioMessage":
			mediaFields++
			if mediaFields > 1 {
				clean = false
				return false
			}
		case "messageContextInfo":
			// device-list metadata rides alongside the media leaf
		default:
			clean = false
			return false
		}
		return true
	})
	return clean && mediaFields == 1 && usableMediaLeaf(msg)
}

func (c *viewOnceCache) deleteVersion(ctx context.Context, chat, id string, stampedAt int64, payload []byte) error {
	return c.db.DeleteViewOnceVersion(ctx, chat, id, stampedAt, payload)
}

// prune drops expired rows; called at boot and by the existing janitor.
func (c *viewOnceCache) prune(ctx context.Context) error {
	if c == nil || c.db == nil {
		return nil
	}
	opCtx, cancel := viewOnceCtx(ctx)
	defer cancel()
	return c.db.PruneViewOnce(opCtx, time.Now())
}

// withViewOnceQuoted fills a stanza-only or incomplete view-once quote.
func withViewOnceQuoted(ctx context.Context, env ingest.Envelope, lookup func(context.Context, string, string) (*waE2E.Message, error)) (ingest.Envelope, error) {
	if lookup == nil || env.Quoted == nil || env.Quoted.StanzaID == "" {
		return env, nil
	}
	if env.Quoted.RawQuoted != nil && !incompleteViewOnceQuote(env.Quoted.RawQuoted) {
		return env, nil
	}
	leaf, err := lookup(ctx, env.ChatJID, env.Quoted.StanzaID)
	if err != nil {
		return env, err
	}
	if leaf == nil {
		return env, nil
	}
	quoted := *env.Quoted
	quoted.RawQuoted = leaf
	quoted.Media = ingest.MediaInfoOf(leaf)
	env.Quoted = &quoted
	return env, nil
}

// incompleteViewOnceQuote is a recognized view-once quote that lacks a usable
// direct media leaf (e.g. upstream's {imageMessage:{mimetype,viewOnce:true}}).
func incompleteViewOnceQuote(msg *waE2E.Message) bool {
	inner, _ := ingest.UnwrapMessage(msg)
	if inner == nil {
		return false
	}
	if !ingest.ChainPrivacyFlags(msg).ViewOnce {
		return false
	}
	return !usableMediaLeaf(inner)
}

func usableMediaLeaf(m *waE2E.Message) bool {
	switch {
	case m.GetImageMessage() != nil:
		x := m.GetImageMessage()
		return x.GetDirectPath() != "" && len(x.GetMediaKey()) > 0 && len(x.GetFileEncSHA256()) > 0
	case m.GetVideoMessage() != nil:
		x := m.GetVideoMessage()
		return x.GetDirectPath() != "" && len(x.GetMediaKey()) > 0 && len(x.GetFileEncSHA256()) > 0
	case m.GetPtvMessage() != nil:
		x := m.GetPtvMessage()
		return x.GetDirectPath() != "" && len(x.GetMediaKey()) > 0 && len(x.GetFileEncSHA256()) > 0
	case m.GetAudioMessage() != nil:
		x := m.GetAudioMessage()
		return x.GetDirectPath() != "" && len(x.GetMediaKey()) > 0 && len(x.GetFileEncSHA256()) > 0
	default:
		return false
	}
}

// withViewOnceDownload is the live DownloadMedia wrapper: it hydrates a quote
// from the cache, then hands the envelope to the real downloader.
func withViewOnceDownload(base func(context.Context, ingest.Envelope) ([]byte, string, error), cache *viewOnceCache) func(context.Context, ingest.Envelope) ([]byte, string, error) {
	return func(ctx context.Context, env ingest.Envelope) ([]byte, string, error) {
		if cache != nil {
			var err error
			env, err = withViewOnceQuoted(ctx, env, cache.get)
			if err != nil {
				return nil, "", err
			}
		}
		return base(ctx, env)
	}
}
