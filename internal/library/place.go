package library

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"photosorter/internal/xmp"
)

// PlaceFile gives the file src the name path, or path with a _N suffix if that name
// is taken, and returns the name used. It never replaces an existing file. src must
// be on the same filesystem as path; it may or may not still exist afterwards, so the
// caller removes it.
//
// A name whose XMP sidecar is still there (its file was deleted) counts as taken, so
// that sidecar never ends up describing a different file.
func PlaceFile(src, path string) (string, error) {
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	candidate := path
	for n := 1; ; n++ {
		if !hasSidecar(candidate) {
			err := PlaceExact(src, candidate)
			if err == nil {
				return candidate, nil
			}
			if !errors.Is(err, fs.ErrExist) {
				return "", err
			}
		}
		candidate = fmt.Sprintf("%s_%d%s", stem, n, ext)
	}
}

// PlaceExact is [PlaceFile] without the suffix: if path is taken, it fails with an
// error matching [fs.ErrExist].
//
// The file is hard-linked into place, which fails rather than overwriting if the name
// is taken, so concurrent callers never overwrite each other. Where there are no hard
// links (exFAT, some network shares), the name is reserved with an empty file and src
// renamed over it. Only there, a crash between the two leaves the empty file behind.
func PlaceExact(src, path string) error {
	err := os.Link(src, path)
	if err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	err = f.Close()
	if err == nil {
		err = os.Rename(src, path)
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// hasSidecar reports whether something already exists at the XMP sidecar path of the
// file at path.
func hasSidecar(path string) bool {
	_, err := os.Lstat(xmp.SidecarPath(path))
	return err == nil
}
