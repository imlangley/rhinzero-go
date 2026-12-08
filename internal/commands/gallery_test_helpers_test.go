package commands

import (
	"context"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
)

// sendGalleryDownload is the test-only entry for gallery tests: it downloads
// into dir, then hands the files to the same prepared-gallery delivery path the
// live downloader uses. It mirrors the removed production wrapper without
// exposing it to the runtime.
func (d *Deps) sendGalleryDownload(ctx context.Context, runner download.ExecRunner, chatJID, quotedID, url, dir string, opts download.GalleryDLOptions) error {
	paths, meta, runErr := d.downloadGallery(ctx, runner, url, dir, opts)
	if len(paths) == 0 {
		if runErr == nil {
			return fmt.Errorf("download: no gallery media found")
		}
		return runErr
	}
	release, err := media.AcquireDownloadRAM(ctx)
	if err != nil {
		return err
	}
	defer release()
	return d.sendPreparedGallery(ctx, chatJID, quotedID, paths, runErr, meta, download.PlatformUnknown, "")
}
