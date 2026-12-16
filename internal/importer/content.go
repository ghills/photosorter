package importer

import (
	"bytes"
	"context"
	"io"
	"os"
	"sync"

	"photosorter/internal/ctxio"
	"photosorter/internal/library"
	"photosorter/internal/source"
)

// content is a file whose bytes have been read and hashed. Reading a source is the
// slowest part of an import (for a zip it also means decompressing), so it's done once
// wherever possible, and the embedded File serves the later steps from memory or from
// the temp copy.
type content struct {
	source.File
	hash string

	// temp is the copy waiting in the temp folder to be placed in the library, or "" if
	// it hasn't been made yet.
	temp string

	// buf holds the whole file if it was small enough.
	buf *bytes.Buffer
}

// read reads and hashes f. The caller must pass the result to discard when done.
//
//   - A file up to BufferLimit is kept in memory.
//   - A larger one is copied to the temp folder while it's hashed, so that it's only read
//     once. If it turns out to be a duplicate, that copy was wasted.
//   - So if it is likely to be one (see sizeIndex), or nothing may be written, it's only
//     hashed.
func (im *Importer) read(ctx context.Context, f source.File) (*content, error) {
	limit := im.opts.BufferLimit
	if size := f.Size(); limit > 0 && size >= 0 && size <= limit {
		c, err := im.buffer(ctx, f, size)
		if err != nil || c != nil {
			return c, err
		}
		// Larger than advertised: don't hold it in memory.
	}

	c := &content{File: f}
	if !im.opts.DryRun && !im.sizes.seen(f.Size()) {
		return c, im.stage(ctx, c)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	c.hash, err = library.Hash(ctx, rc)
	return c, err
}

// buffer reads f into memory and hashes it. It returns nil if f turned out to exceed
// BufferLimit (the size hint is untrusted).
func (im *Importer) buffer(ctx context.Context, f source.File, size int64) (*content, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	buf, _ := im.bufPool.Get().(*bytes.Buffer)
	if buf == nil {
		buf = new(bytes.Buffer)
	}
	buf.Reset()
	buf.Grow(int(size) + bytes.MinRead) // ReadFrom wants room to spare to find the end

	limit := im.opts.BufferLimit
	_, err = buf.ReadFrom(io.LimitReader(ctxio.Reader(ctx, rc), limit+1))
	if err != nil || int64(buf.Len()) > limit {
		im.bufPool.Put(buf)
		return nil, err
	}
	return &content{File: bufferedFile{f, buf.Bytes()}, hash: library.HashBytes(buf.Bytes()), buf: buf}, nil
}

// stage makes c's temp copy, unless it has one. The later steps then read that, which
// unlike a zip entry can be read from any position: the headers of most phone videos
// are at the end.
func (im *Importer) stage(ctx context.Context, c *content) error {
	if c.temp != "" {
		return nil
	}
	rc, err := c.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	h := library.NewHasher()
	c.temp, err = im.writeTemp(func(w io.Writer) error {
		_, err := io.Copy(io.MultiWriter(w, h), ctxio.Reader(ctx, rc))
		return err
	})
	if err != nil {
		return err
	}
	// What was copied is what must be recorded, even if the source changed since it was
	// first hashed.
	c.hash = h.Sum()
	if c.buf == nil {
		c.File = stagedFile{c.File, c.temp}
	}
	return nil
}

// discard frees what c holds: its buffer, and its temp copy if that still exists.
func (im *Importer) discard(c *content) {
	if c.buf != nil {
		im.bufPool.Put(c.buf)
	}
	if c.temp != "" {
		os.Remove(c.temp)
	}
}

// bufferedFile serves a file's content from memory.
type bufferedFile struct {
	source.File
	data []byte
}

func (f bufferedFile) Size() int64                  { return int64(len(f.data)) }
func (f bufferedFile) Open() (io.ReadCloser, error) { return memReader{bytes.NewReader(f.data)}, nil }

// memReader is a ReadCloser that keeps bytes.Reader's other methods, so parsers can
// jump to the part they need.
type memReader struct{ *bytes.Reader }

func (memReader) Close() error { return nil }

// stagedFile serves a file's content from its temp copy.
type stagedFile struct {
	source.File
	path string
}

func (f stagedFile) Open() (io.ReadCloser, error) { return os.Open(f.path) }

// sizeIndex holds the sizes of files that are in the library or were seen in this run.
// A large file whose size is new can't be a duplicate, and one whose size isn't almost
// always is. It's only used to choose how to read a file, never to decide that it is a
// duplicate.
type sizeIndex struct {
	load func() map[int64]bool // nil if the library's sizes aren't all known

	mu    sync.Mutex
	sizes map[int64]bool
	ready bool
}

// newSizeIndex returns an index of the sizes in db, read when first needed.
func newSizeIndex(db *library.DB) *sizeIndex {
	return &sizeIndex{load: func() map[int64]bool {
		files, complete, err := db.CompleteFiles()
		if err != nil || !complete {
			return nil
		}
		sizes := make(map[int64]bool, len(files))
		for _, f := range files {
			sizes[f.Size] = true
		}
		return sizes
	}}
}

// seen reports whether a file of this size may have been seen before, and remembers it.
func (s *sizeIndex) seen(size int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ready {
		s.sizes, s.ready = s.load(), true
	}
	if s.sizes == nil || s.sizes[size] {
		return true
	}
	s.sizes[size] = true
	return false
}
