package library

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/cespare/xxhash/v2"

	"photosorter/internal/ctxio"
	"photosorter/internal/media"
	"photosorter/internal/parallel"
	"photosorter/internal/walk"
)

// Hash returns the content hash used to recognise duplicate media. It stops with ctx's
// error if ctx is cancelled.
func Hash(ctx context.Context, r io.Reader) (string, error) {
	h := NewHasher()
	if _, err := io.Copy(h, ctxio.Reader(ctx, r)); err != nil {
		return "", err
	}
	return h.Sum(), nil
}

// Hasher computes [Hash] of what is written to it, for hashing content on its way
// somewhere else.
type Hasher struct{ d *xxhash.Digest }

// NewHasher returns an empty Hasher.
func NewHasher() Hasher { return Hasher{xxhash.New()} }

// Write adds b to the hash. It never fails.
func (h Hasher) Write(b []byte) (int, error) { return h.d.Write(b) }

// Sum returns the hash of everything written so far.
func (h Hasher) Sum() string { return hex.EncodeToString(h.d.Sum(nil)) }

// HashBytes is [Hash] for content already in memory.
func HashBytes(b []byte) string {
	return hex.EncodeToString(binary.BigEndian.AppendUint64(nil, xxhash.Sum64(b)))
}

// Media lists the media files found under a library folder by [Scan].
type Media struct {
	// Root is the folder that was scanned.
	Root string
	// Paths are the media files.
	Paths []string
	// Unreadable lists paths the walk could not read ("path: error").
	Unreadable []string
}

// Scan lists the media files under dir. Unreadable paths are reported rather than
// stopping the walk; a missing dir has no files. It returns early with
// ctx's error if ctx is cancelled.
func Scan(ctx context.Context, dir string, filter media.Filter) (Media, error) {
	m := Media{Root: dir}
	err := walk.Files(ctx, dir, func(p, rel string, _ fs.DirEntry) {
		if filter.Match(rel) {
			m.Paths = append(m.Paths, p)
		}
	}, func(p string, err error) {
		// A library that doesn't exist yet is simply empty.
		if filepath.Clean(p) != filepath.Clean(dir) || !errors.Is(err, fs.ErrNotExist) {
			m.Unreadable = append(m.Unreadable, fmt.Sprintf("%s: %v", p, err))
		}
	})
	return m, err
}

// Unrecorded returns how many of the files in m db has never seen at their path, so a
// file added by hand is noticed even if another was deleted. ok is false if db can't
// tell (see [DB.CompleteFiles]).
func Unrecorded(m Media, db *DB) (n int, ok bool, err error) {
	stored, ok, err := db.CompleteFiles()
	if err != nil || !ok {
		return 0, false, err
	}
	for _, p := range m.Paths {
		if _, seen := stored[m.rel(p)]; !seen {
			n++
		}
	}
	return n, true, nil
}

// rel returns path relative to the library root, slash-separated, as the database
// stores it.
func (m Media) rel(path string) string {
	rel, err := filepath.Rel(m.Root, path)
	if err != nil {
		rel = path
	}
	return filepath.ToSlash(rel)
}

// SyncOptions configures [Sync].
type SyncOptions struct {
	Workers  int
	Progress io.Writer // progress bar destination; nil for none

	// Prune also forgets recorded hashes whose content is no longer in the library
	// (see [DB.Prune]), so it can be imported again. It is skipped if the library looks
	// incomplete: no media found, or any path that could not be read or hashed.
	Prune bool

	// Rehash hashes every file, even those whose size and modification time match
	// what the database recorded for their path.
	Rehash bool
}

// SyncResult describes what [Sync] did.
type SyncResult struct {
	// Hashed is the number of files hashed and recorded.
	Hashed int
	// Unchanged is the number of files skipped because their path, size and
	// modification time match what the database recorded.
	Unchanged int
	// Failed lists files that could not be hashed ("path: error").
	Failed []string
	// Pruned lists the file names of the records removed by [SyncOptions.Prune].
	Pruned []string
	// PruneSkipped says why pruning was asked for but not done; empty otherwise.
	PruneSkipped string
}

// Sync hashes the library's media files (as found by [Scan]) and records them in db,
// so content already in the library is recognised as a duplicate. Files whose path,
// size and modification time match [DB.Files] are not hashed again unless
// [SyncOptions.Rehash] is set; paths no longer in the library are dropped from it. On
// success it also stores the number of files as [DB.LibraryFiles]. It returns early with
// ctx's error if ctx is cancelled, or with the database error if writes start failing.
//
// Files that cannot be read are reported in the result rather than stopping the sync:
// they are simply not protected against re-import.
//
// With [SyncOptions.Prune], hashes of content no longer found in the library are then
// removed from db.
func Sync(ctx context.Context, files Media, db *DB, opts SyncOptions) (SyncResult, error) {
	var res SyncResult
	stored, err := db.Files()
	if err != nil {
		return res, err
	}
	var mu sync.Mutex
	seen := make(map[string]struct{}, len(files.Paths))
	scanned := make(map[string]struct{}, len(files.Paths))
	parallel.ForEach(ctx, files.Paths, parallel.Options{
		Workers:  opts.Workers,
		Stop:     func() bool { return db.Err() != nil },
		Progress: opts.Progress,
		Label:    "Syncing library",
	}, func(p string) {
		rel := files.rel(p)
		hash, unchanged, err := syncFile(ctx, p, rel, stored, opts.Rehash, db)
		mu.Lock()
		defer mu.Unlock()
		scanned[rel] = struct{}{}
		switch {
		case err != nil:
			res.Failed = append(res.Failed, fmt.Sprintf("%s: %v", p, err))
		case unchanged:
			res.Unchanged++
			seen[hash] = struct{}{}
		default:
			res.Hashed++
			seen[hash] = struct{}{}
		}
	})

	if err := ctx.Err(); err != nil {
		return res, err
	}
	if err := db.Err(); err != nil {
		return res, err
	}
	var gone []string
	for p := range stored {
		if _, ok := scanned[p]; !ok {
			gone = append(gone, p)
		}
	}
	if err := db.ForgetFiles(gone); err != nil {
		return res, err
	}
	if opts.Prune {
		// A hash is only stale if we are sure its content is gone; an unreadable file
		// or an empty scan (say, an unmounted drive) would wrongly forget content.
		switch {
		case len(files.Paths) == 0:
			res.PruneSkipped = "no media files were found in the library"
		case len(files.Unreadable) > 0 || len(res.Failed) > 0:
			res.PruneSkipped = "some library paths could not be read"
		default:
			pruned, err := db.Prune(seen)
			if err != nil {
				return res, err
			}
			res.Pruned = pruned
		}
	}
	return res, db.SetLibraryFiles(len(files.Paths))
}

// syncFile records the library file at path in db and returns its hash. rel is its path
// as the database stores it. If that, its size and its modification time match stored,
// the stored hash is used without reading the file (unless rehash is set) and unchanged
// is true.
func syncFile(ctx context.Context, path, rel string, stored map[string]StoredFile, rehash bool, db *DB) (hash string, unchanged bool, err error) {
	// Stat before reading, so a file changed while it is hashed looks changed next time.
	state, err := StatFile(path, rel)
	if err != nil {
		return "", false, err
	}
	if s, ok := stored[rel]; ok && !rehash && s.FileState == state {
		// Already in library_files; make sure the hash is known too (a no-op normally).
		return s.Hash, true, db.Record(s.Hash, filepath.Base(path))
	}
	if hash, err = hashFile(ctx, path); err != nil {
		return "", false, err
	}
	return hash, false, db.RecordFile(hash, state)
}

func hashFile(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return Hash(ctx, f)
}
