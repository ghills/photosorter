package source

import (
	"archive/zip"
	"io"
	"path/filepath"
	"strings"

	"photosorter/internal/media"
	"photosorter/internal/takeout"
)

// zipSource reads media straight out of a zip archive, without extracting it.
type zipSource struct {
	path    string
	r       *zip.ReadCloser
	files   []File
	ignored ignoredFiles
}

// OpenZip opens the zip at path. Media entries accepted by filter become its files,
// and every .json entry is registered in sidecars.
//
// The zip format separates folders with "/", but some Windows tools write "\\", which
// would otherwise end up in file names.
func OpenZip(path string, filter media.Filter, sidecars *takeout.SidecarIndex) (Source, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	z := &zipSource{path: path, r: r, ignored: ignoredFiles{}}
	for _, f := range r.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		switch {
		case strings.HasSuffix(name, "/") || f.FileInfo().IsDir():
		case takeout.IsSidecar(name):
			sidecars.Add(name, f.Open)
		case filter.Match(name):
			z.files = append(z.files, &zipFile{f: f, name: name, sidecars: sidecars})
		default:
			z.ignored.add(name)
		}
	}
	return z, nil
}

func (z *zipSource) Name() string            { return filepath.Base(z.path) }
func (z *zipSource) Files() []File           { return z.files }
func (z *zipSource) Warnings() []string      { return nil }
func (z *zipSource) Ignored() map[string]int { return z.ignored }
func (z *zipSource) Close() error            { return z.r.Close() }

// zipFile is one media entry in a zip.
type zipFile struct {
	f        *zip.File
	name     string // the entry's path, with forward slashes
	sidecars *takeout.SidecarIndex
}

func (z *zipFile) Name() string                       { return z.name }
func (z *zipFile) Size() int64                        { return int64(z.f.UncompressedSize64) }
func (z *zipFile) Open() (io.ReadCloser, error)       { return z.f.Open() }
func (z *zipFile) OpenSidecar() (io.ReadCloser, bool) { return z.sidecars.Find(z.name) }
