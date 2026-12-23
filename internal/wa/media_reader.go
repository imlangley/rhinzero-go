// media_reader.go — streamed document upload (io.Reader up to the 2 GB
// document ceiling). The buffered path in send.go stays for []byte payloads;
// this one never holds the payload in RAM: whatsmeow encrypts it into a
// temporary file it creates and deletes itself.
package wa

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/media"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// uploadReaderFunc is the streaming upload seam of *whatsmeow.Client.UploadReader.
type uploadReaderFunc func(ctx context.Context, plaintext io.Reader, tempFile io.ReadWriteSeeker, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)

// maxStreamDocumentBytes is the streamed document ceiling (2 GB).
const maxStreamDocumentBytes = int64(media.MaxDocumentBytes)

// errDocumentSizeMismatch reports a source that does not yield exactly the
// declared size, so an under- or over-read fails before any send.
var errDocumentSizeMismatch = errors.New("wa: document reader size mismatch")

// PrepareDocumentReader prepares one document bubble from src without buffering
// it. size is the caller's declared payload length: the stream is bounded to
// exactly that many bytes, so a short or overlong source fails during upload
// and no message is built. The returned leaf goes out through SendProto, which
// keeps hooks, ACK and ambiguity handling.
func (s *Sender) PrepareDocumentReader(ctx context.Context, spec MediaSpec, src io.Reader, size int64) (*waE2E.Message, error) {
	msg, err := s.prepareDocumentReader(ctx, spec, src, size)
	if err != nil {
		// One prepare observation, mirroring PrepareMedia; a successful
		// prepare is followed by exactly one SendProto send observation.
		meta := mediaMeta(spec)
		if size > 0 {
			meta.Size = int(size) // the streamed payload has no Data buffer
		}
		s.observeSend(SendObservation{
			Context: ctx,
			To:      sendDestination(ctx),
			Phase:   SendPhasePrepare,
			Err:     err,
			Media:   meta,
		})
	}
	return msg, err
}

func (s *Sender) prepareDocumentReader(ctx context.Context, spec MediaSpec, src io.Reader, size int64) (*waE2E.Message, error) {
	if spec.Kind != MediaKindDocument {
		return nil, fmt.Errorf("wa: document reader requires document kind, got %q", spec.Kind)
	}
	if src == nil {
		return nil, fmt.Errorf("wa: document reader requires a source")
	}
	if size <= 0 {
		return nil, fmt.Errorf("wa: document payload size %d is unknown", size)
	}
	if size > maxStreamDocumentBytes {
		return nil, media.TooLarge(uint64(size), maxStreamDocumentBytes)
	}
	if strings.TrimSpace(spec.FileName) == "" {
		return nil, fmt.Errorf("wa: document requires a file name")
	}
	if err := validateJPEGThumbnail(spec.Kind, spec.JPEGThumbnail); err != nil {
		return nil, err
	}
	if spec.MimeType == "" {
		spec.MimeType = "application/octet-stream"
	} else if _, _, err := mime.ParseMediaType(spec.MimeType); err != nil {
		return nil, fmt.Errorf("wa: invalid document mime %q: %w", spec.MimeType, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("wa: prepare document: %w", err)
	}
	upload := s.uploadReader
	if upload == nil {
		client := s.activeClient()
		if client == nil {
			return nil, whatsmeow.ErrNotConnected
		}
		upload = client.UploadReader
	}
	ctx, cancel := context.WithTimeout(ctx, uploadTimeout(size))
	defer cancel()
	bounded := &boundedSizeReader{ctx: ctx, r: src, size: size, remaining: size}
	resp, err := upload(ctx, bounded, nil, whatsmeow.MediaDocument)
	if err != nil {
		return nil, fmt.Errorf("wa: upload document: %w", err)
	}
	// The seam/upload reports what it actually encrypted; a mismatch means the
	// leaf would advertise bytes nobody sent.
	if resp.FileLength != uint64(size) {
		return nil, fmt.Errorf("wa: document upload length %d != declared %d", resp.FileLength, size)
	}
	return buildMediaMessage(spec, resp), nil
}

// boundedSizeReader fails a stream that is shorter or longer than its declared
// size, so the document cap is enforced on the real bytes rather than only on
// caller metadata.
type boundedSizeReader struct {
	ctx       context.Context
	r         io.Reader
	size      int64
	remaining int64
}

func (b *boundedSizeReader) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining == 0 {
		var probe [1]byte
		n, err := b.r.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("%w: source exceeds the declared size: %w", errDocumentSizeMismatch, media.AtLeast(uint64(b.size+1), b.size))
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	if err == io.EOF && b.remaining > 0 {
		return n, fmt.Errorf("%w: source is shorter than the declared size (%d of %d bytes)", errDocumentSizeMismatch, b.size-b.remaining, b.size)
	}
	return n, err
}
