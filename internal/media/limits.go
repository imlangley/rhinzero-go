// Package media defines shared outbound media policy.
package media

import "context"

const (
	// MaxDownloadBytes bounds one download or document sent to a chat (200 MB).
	MaxDownloadBytes = 200_000_000
	// MaxInlineVideoBytes routes larger downloads to documents (100 MB).
	MaxInlineVideoBytes = 100_000_000
	// MaxInlineImageAudioBytes preserves the existing 16 MiB inline safety cap.
	MaxInlineImageAudioBytes = 16 << 20
)

// whatsmeow holds plaintext plus ciphertext; only one download payload may
// occupy RAM at a time under the production service's 512 MiB memory limit.
var downloadRAM = make(chan struct{}, 1)

// AcquireDownloadRAM holds the bounded download payload phase until release.
func AcquireDownloadRAM(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case downloadRAM <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-downloadRAM
			return nil, err
		}
		return func() { <-downloadRAM }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
