// album.go — native multi-item album send for verified image/video leaves.
//
// The pinned whatsmeow exposes AlbumMessage (waE2E field 83) and
// MessageAssociation.MEDIA_ALBUM, but no SendAlbum helper. This file builds the
// parent/child contract directly on SendProto so hooks and the upload seam stay
// common to every other outbound path.
package wa

import (
	"context"
	"crypto/rand"
	"fmt"

	"go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const albumMessageSecretBytes = 32

// AlbumSource prepares one child leaf. It should upload and release payload
// bytes before returning: SendAlbum holds only the small protobuf leaves until
// the parent stanza is acknowledged.
type AlbumSource func(ctx context.Context) (MediaSpec, error)

// AlbumResult records stanzas actually acknowledged. SendAttempted is set
// immediately before the parent send, so a false value proves nothing went
// out; an empty ParentID after an attempt is ambiguous, not proof of no send.
// Sent counts acknowledged children in order. A partial result is returned
// alongside its error so callers never replay items that were already
// delivered.
type AlbumResult struct {
	SendAttempted bool
	ParentID      types.MessageID
	Sent          int
	IDs           []types.MessageID
}

// SendAlbum uploads every child, sends one album parent, then sends the
// associated children in source order. A failure while preparing children is
// pre-send and may be retried sequentially; once the parent send is attempted
// the result is ambiguous even with an empty ParentID, so the caller must not
// fall back. After the parent is sent the caller gets a partial result.
//
// shortcut: messageIndex is zero-based; the pinned proto defines the field but
// not its base, and device rendering is unverified.
func (s *Sender) SendAlbum(ctx context.Context, to types.JID, sources []AlbumSource) (AlbumResult, error) {
	var result AlbumResult
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if len(sources) < 2 {
		return result, fmt.Errorf("wa: album requires at least two items")
	}

	leaves := make([]*waE2E.Message, 0, len(sources))
	secrets := make([][]byte, 0, len(sources))
	var images, videos uint32
	for i, source := range sources {
		if source == nil {
			return result, fmt.Errorf("wa: album source %d is nil", i)
		}
		spec, err := source(ctx)
		if err != nil {
			return result, fmt.Errorf("wa: prepare album item %d: %w", i, err)
		}
		switch spec.Kind {
		case MediaKindImage:
			images++
		case MediaKindVideo:
			videos++
		default:
			return result, fmt.Errorf("wa: album item %d has unsupported kind %q", i, spec.Kind)
		}
		leaf, err := s.PrepareMedia(ctx, spec)
		if err != nil {
			return result, fmt.Errorf("wa: prepare album media %d: %w", i, err)
		}
		// Release the payload held by this spec before the next source runs.
		spec.Data = nil
		secret := make([]byte, albumMessageSecretBytes)
		if _, err := rand.Read(secret); err != nil {
			return result, fmt.Errorf("wa: album message secret %d: %w", i, err)
		}
		leaves = append(leaves, leaf)
		secrets = append(secrets, secret)
	}

	parent := &waE2E.Message{AlbumMessage: &waE2E.AlbumMessage{
		ExpectedImageCount: proto.Uint32(images),
		ExpectedVideoCount: proto.Uint32(videos),
	}}
	result.SendAttempted = true
	resp, err := s.SendProto(ctx, to, parent, nil)
	if err != nil {
		return result, fmt.Errorf("wa: send album parent: %w", err)
	}
	result.ParentID = resp.ID
	parentKey := &waCommon.MessageKey{
		FromMe:    proto.Bool(true),
		ID:        proto.String(string(resp.ID)),
		RemoteJID: proto.String(to.ToNonAD().String()),
	}

	for i, leaf := range leaves {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if leaf.MessageContextInfo == nil {
			leaf.MessageContextInfo = &waE2E.MessageContextInfo{}
		}
		leaf.MessageContextInfo.MessageSecret = secrets[i]
		leaf.MessageContextInfo.MessageAssociation = &waE2E.MessageAssociation{
			AssociationType:  waE2E.MessageAssociation_MEDIA_ALBUM.Enum(),
			ParentMessageKey: parentKey,
			MessageIndex:     proto.Int32(int32(i)),
		}
		child, err := s.SendProto(ctx, to, leaf, nil)
		if err != nil {
			return result, fmt.Errorf("wa: send album item %d: %w", i, err)
		}
		result.IDs = append(result.IDs, child.ID)
		result.Sent++
	}
	return result, nil
}
