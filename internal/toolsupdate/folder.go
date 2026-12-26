package toolsupdate

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Limits for one unpacked release; yt-dlp 2026.12.12 is 94 MB in 148 files.
const (
	maxFolderBytes int64 = 256 << 20
	maxFolderFiles       = 2000
)

// installFolder unpacks a verified zip beside link and points link at its
// program. link always names a working program: it only moves, in one rename,
// after the new one has run. The folder it leaves stays until the next install,
// because a download may still be running from it.
func (u *Updater) installFolder(ctx context.Context, tool Tool, link string, archive *os.File, version string) error {
	inUse := ""
	if real, err := filepath.EvalSymlinks(link); err == nil {
		inUse = filepath.Base(filepath.Dir(real))
	}
	old, _ := filepath.Glob(link + ".d-*")
	for _, dir := range old {
		if filepath.Base(dir) != inUse {
			_ = os.RemoveAll(dir)
		}
	}
	dir, err := os.MkdirTemp(filepath.Dir(link), filepath.Base(link)+".d-*")
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDownload, err)
	}
	staged := dir + ".link"
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(staged)
			_ = os.RemoveAll(dir)
		}
	}()
	if err := unzip(ctx, archive, dir, tool.Entry); err != nil {
		return fmt.Errorf("%w: %v", ErrDownload, err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { // MkdirTemp makes it private
		return fmt.Errorf("%w: chmod: %v", ErrRotation, err)
	}
	got, err := u.version(ctx, filepath.Join(dir, tool.Entry))
	if err != nil || got != version {
		return fmt.Errorf("%w: staged printed %q, want %q", ErrSmokeTest, got, version)
	}
	if err := os.Symlink(filepath.Join(filepath.Base(dir), tool.Entry), staged); err != nil {
		return fmt.Errorf("%w: link: %v", ErrRotation, err)
	}
	if err := u.rename(staged, link); err != nil {
		return fmt.Errorf("%w: replace: %v", ErrRotation, err)
	}
	installed = true
	if err := syncDir(filepath.Dir(link)); err != nil {
		return fmt.Errorf("%w: dir sync: %v", ErrRotation, err)
	}
	return nil
}

// unzip writes the archive's regular files into dir and refuses anything else:
// a path leaving dir, a link, or more than the folder limits.
func unzip(ctx context.Context, archive *os.File, dir, entry string) error {
	info, err := archive.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(archive, info.Size())
	if err != nil {
		return fmt.Errorf("zip: %w", err)
	}
	if len(zr.File) > maxFolderFiles {
		return errors.New("zip: too many files")
	}
	left := maxFolderBytes
	for _, zf := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !filepath.IsLocal(zf.Name) {
			return fmt.Errorf("zip: unsafe path %q", zf.Name)
		}
		dst := filepath.Join(dir, zf.Name)
		if zf.Mode().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}
		if !zf.Mode().IsRegular() {
			return fmt.Errorf("zip: %q is not a regular file", zf.Name)
		}
		perm := os.FileMode(0o644)
		if zf.Name == entry {
			perm = 0o755
		}
		n, err := unzipFile(zf, dst, perm, left)
		if err != nil {
			return fmt.Errorf("zip: %q: %w", zf.Name, err)
		}
		left -= n
	}
	return nil
}

func unzipFile(zf *zip.File, dst string, perm os.FileMode, limit int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	in, err := zf.Open()
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(in, limit+1))
	if err == nil && n > limit {
		err = errors.New("unpacked size exceeds the cap")
	}
	if err == nil {
		err = out.Chmod(perm) // the umask may have tightened it
	}
	if err == nil {
		err = out.Sync() // on disk before the link can point here
	}
	return n, errors.Join(err, out.Close())
}
