package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"photosorter/internal/media"
	"photosorter/internal/takeout"
	"photosorter/internal/walk"
)

// folderSource reads media from a directory tree, such as an extracted Takeout.
type folderSource struct {
	name     string
	files    []File
	warnings []string
	ignored  ignoredFiles
}

// OpenFolder walks the tree at root, which may be a symlink to a folder. Media accepted
// by filter become its files, every .json file is registered in sidecars, and
// unreadable paths are kept as warnings. Cancelling ctx stops it with ctx's error.
func OpenFolder(ctx context.Context, root string, filter media.Filter, sidecars *takeout.SidecarIndex) (Source, error) {
	if info, err := os.Stat(root); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", root)
	}
	s := &folderSource{name: filepath.Base(root), ignored: ignoredFiles{}}
	unreadable := func(p string, err error) {
		s.warnings = append(s.warnings, fmt.Sprintf("%s: %v", p, err))
	}
	err := walk.Files(ctx, root, func(p, rel string, d fs.DirEntry) {
		switch {
		case takeout.IsSidecar(rel):
			sidecars.Add(filepath.ToSlash(p), func() (io.ReadCloser, error) { return os.Open(p) })
		case filter.Match(rel):
			s.files = append(s.files, &folderFile{path: p, sidecars: sidecars})
		case isFolderLink(p, d):
			unreadable(p, errors.New("a link to a folder, which is not followed"))
		default:
			s.ignored.add(rel)
		}
	}, unreadable)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// isFolderLink reports whether p is a symlink to a folder.
func isFolderLink(p string, d fs.DirEntry) bool {
	if d.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func (s *folderSource) Name() string            { return s.name }
func (s *folderSource) Files() []File           { return s.files }
func (s *folderSource) Warnings() []string      { return s.warnings }
func (s *folderSource) Ignored() map[string]int { return s.ignored }
func (s *folderSource) Close() error            { return nil }

// folderFile is one media file on disk.
type folderFile struct {
	path     string
	sidecars *takeout.SidecarIndex
}

func (f *folderFile) Name() string                 { return f.path }
func (f *folderFile) Open() (io.ReadCloser, error) { return os.Open(f.path) }

func (f *folderFile) Size() int64 {
	if info, err := os.Stat(f.path); err == nil {
		return info.Size()
	}
	return -1
}

func (f *folderFile) OpenSidecar() (io.ReadCloser, bool) {
	return f.sidecars.Find(filepath.ToSlash(f.path))
}
