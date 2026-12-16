package importer

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"photosorter/internal/library"
	"photosorter/internal/xmp"
)

// tempDirName is the folder, at the library root, that holds in-progress copies. A
// copy left there by a crash is removed when the next import starts. The database's lock
// keeps two imports from sharing it (see [library.Open]).
const tempDirName = ".photosorter-tmp"

// tempDir is where in-progress copies go.
func (im *Importer) tempDir() string { return filepath.Join(im.opts.Library, tempDirName) }

// cleanTempDir removes copies left by an interrupted earlier run and recreates the
// folder.
func (im *Importer) cleanTempDir() error {
	if err := os.RemoveAll(im.tempDir()); err != nil {
		return err
	}
	return os.MkdirAll(im.tempDir(), 0755)
}

// writeTemp creates a file in the temp folder with the content write gives it, and
// returns its path. If anything fails, no file is left.
//
// The content is flushed to the drive before writeTemp returns. Otherwise a power cut or
// an unplugged drive could lose it after its hash was recorded, and the next run would
// skip a file the library doesn't have.
func (im *Importer) writeTemp(write func(io.Writer) error) (path string, err error) {
	// The .tmp extension keeps in-progress copies from being mistaken for media.
	path = filepath.Join(im.tempDir(), fmt.Sprintf("copy-%d.tmp", im.tempCount.Add(1)))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
	if err != nil {
		return "", err
	}
	err = write(f)
	if err == nil {
		err = flush(f)
		// Some network and user-space filesystems can't flush a single file.
		if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) {
			err = nil
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

// writeSidecar writes fields as the XMP sidecar of the media file at path and returns the
// sidecar's path. An existing sidecar is never replaced: that is an error.
func (im *Importer) writeSidecar(path string, fields xmp.Fields) (string, error) {
	temp, err := im.writeTemp(func(w io.Writer) error {
		_, err := w.Write(xmp.Encode(fields))
		return err
	})
	if err != nil {
		return "", err
	}
	defer os.Remove(temp)
	sidecar := xmp.SidecarPath(path)
	return sidecar, library.PlaceExact(temp, sidecar)
}
