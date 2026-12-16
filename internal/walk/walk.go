// Package walk lists the files under a folder. Everything that scans a folder uses it,
// so input folders and the library are read by the same rules.
package walk

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
)

// Files calls fn for every file under root, with its path and that path relative to
// root. Paths that can't be read go to unreadable, and the walk carries on. It stops
// early only if ctx is cancelled, with ctx's error.
//
// root may be a symlink to a folder, as a library on an external drive often is.
// Symlinks below root are passed to fn and not followed, so a loop can't trap the walk.
// Pipes, sockets and devices are left out: opening one can block forever.
func Files(ctx context.Context, root string, fn func(path, rel string, d fs.DirEntry), unreadable func(path string, err error)) error {
	// WalkDir doesn't follow a root that is itself a symlink, so it would find nothing.
	// The trailing separator makes the operating system resolve it.
	start := filepath.Clean(root)
	if !os.IsPathSeparator(start[len(start)-1]) {
		start += string(filepath.Separator)
	}
	return filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		const special = fs.ModeNamedPipe | fs.ModeSocket | fs.ModeDevice
		switch {
		case err != nil:
			unreadable(p, err)
		case d.IsDir() || d.Type()&special != 0:
		default:
			rel, err := filepath.Rel(start, p)
			if err != nil { // can't happen: p is always below start
				rel = p
			}
			fn(p, rel, d)
		}
		return nil
	})
}
