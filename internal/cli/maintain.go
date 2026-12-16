package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"photosorter/internal/library"
)

// syncLibrary hashes the existing library when asked to, or when the database looks
// out of date. It returns how many media files the library is known to hold, for
// importAll to update. ok is false if the run should stop with code.
func (r *runner) syncLibrary(ctx context.Context, db *library.DB) (libraryFiles, code int, ok bool) {
	tracked, err := db.Count()
	if err != nil {
		r.errorf("cannot read library database: %v", err)
		return 0, ExitFailure, false
	}
	r.printf("Library database: %d files tracked.\n", tracked)
	// Databases from older versions don't store the file count; the hash count is the
	// closest estimate (it undercounts libraries holding duplicate content).
	libraryFiles, known, err := db.LibraryFiles()
	if err != nil {
		r.errorf("cannot read library database: %v", err)
		return 0, ExitFailure, false
	}
	if !known {
		libraryFiles = tracked
	}

	forced := r.cfg.Sync || r.cfg.Rehash || r.cfg.Prune
	if !forced && r.cfg.NoSync {
		return libraryFiles, ExitOK, true
	}
	files, err := library.Scan(ctx, r.cfg.Library, r.filter)
	if err != nil { // only cancellation stops a scan
		r.printf("Interrupted while scanning the library.\n")
		return 0, ExitInterrupted, false
	}
	if !forced {
		reason, err := whySync(files, db, tracked, libraryFiles)
		if err != nil {
			r.errorf("cannot read library database: %v", err)
			return 0, ExitFailure, false
		}
		if reason == "" {
			return libraryFiles, ExitOK, true
		}
		r.printf("%s; syncing the library first.\n", reason)
	}

	r.printf("Syncing library %s...\n", r.cfg.Library)
	res, err := library.Sync(ctx, files, db, library.SyncOptions{
		Workers:  r.cfg.Workers,
		Progress: r.stderr,
		Prune:    r.cfg.Prune,
		Rehash:   r.cfg.Rehash,
	})
	r.listPaths("could not read", files.Unreadable)
	r.listPaths("could not hash", res.Failed)
	switch {
	case errors.Is(err, context.Canceled):
		r.printf("Interrupted during sync.\n")
		return 0, ExitInterrupted, false
	case err != nil:
		r.errorf("sync failed: %v", err)
		return 0, ExitFailure, false
	}
	r.printf("Sync complete: %d files hashed, %d unchanged since the last sync.\n", res.Hashed, res.Unchanged)
	if r.cfg.Prune {
		r.reportPrune(res)
	}
	return len(files.Paths), ExitOK, true
}

// whySync says why the library must be synced before importing into it, or returns "" if
// the database is up to date. tracked is the number of hashes in db, and libraryFiles how
// many media files the library held after the last run.
func whySync(files library.Media, db *library.DB, tracked, libraryFiles int) (string, error) {
	onDisk := len(files.Paths)
	if onDisk > 0 && tracked == 0 {
		return fmt.Sprintf("Found %d media files but an empty database", onDisk), nil
	}
	switch n, ok, err := library.Unrecorded(files, db); {
	case err != nil:
		return "", err
	case ok && n > 0:
		return fmt.Sprintf("The library has %d media files the database hasn't seen (added by hand?)", n), nil
	case !ok && onDisk > libraryFiles:
		// Without a path for every file, the count is all there is to go by.
		return fmt.Sprintf("The library has %d media files but the database knows of %d (added by hand?)", onDisk, libraryFiles), nil
	}
	return "", nil
}

// reportPrune prints the outcome of a -prune sync.
func (r *runner) reportPrune(res library.SyncResult) {
	if res.PruneSkipped != "" {
		fmt.Fprintf(r.stderr, "warning: not pruning the database: %s.\n", res.PruneSkipped)
		return
	}
	verb := "Pruned"
	if r.cfg.DryRun {
		verb = "Would prune"
	}
	r.printf("%s %d cached hash(es) of files no longer in the library.\n", verb, len(res.Pruned))
	for i, name := range res.Pruned {
		if i == maxListed {
			r.printf("  ... and %d more\n", len(res.Pruned)-maxListed)
			break
		}
		r.printf("  %s\n", name)
	}
}

// reorganize moves the library's top-level dated folders into year folders and
// reports what it did. It returns ExitOK if the run should go on.
func (r *runner) reorganize(ctx context.Context, db *library.DB) int {
	logger := r.logger()
	loc, _ := r.cfg.Location() // validated by Execute
	// Only the first component of a nested folder setting sits at the top level.
	top := func(dir string) string { return strings.SplitN(dir, "/", 2)[0] }
	r.printf("Reorganizing %s into year folders...\n", r.cfg.Library)
	res, err := library.Reorganize(ctx, r.cfg.Library, db, library.ReorganizeOptions{
		Filter:   r.filter,
		Skip:     []string{top(r.cfg.Layout.UnknownDir), top(r.cfg.Layout.AlbumsDir)},
		Location: loc,
		Workers:  r.cfg.Workers,
		DryRun:   r.cfg.DryRun,
		Progress: r.stderr,
	})

	would := func(done, planned string) string {
		if r.cfg.DryRun {
			return planned
		}
		return done
	}
	for _, m := range res.Moved {
		how := "moved"
		if m.Merged {
			how = "merged"
		}
		logger.Printf("REORGANIZE %s: %s -> %s", how, m.From, m.To)
	}
	for _, m := range res.Renamed {
		logger.Printf("REORGANIZE renamed (name taken): %s -> %s", m.From, m.To)
	}
	for _, p := range res.Duplicates {
		logger.Printf("REORGANIZE removed duplicate: %s", p)
	}
	skips := make([]string, len(res.Skipped))
	for i, s := range res.Skipped {
		skips[i] = fmt.Sprintf("%s (%s)", s.Dir, s.Reason)
		logger.Printf("REORGANIZE skipped: %s", skips[i])
	}
	for _, f := range res.Failed {
		logger.Printf("REORGANIZE failed: %s", f)
	}

	switch {
	case errors.Is(err, context.Canceled):
		r.printf("Interrupted while reorganizing. Run again to continue.\n")
		return ExitInterrupted
	case err != nil:
		r.errorf("reorganize failed: %v", err)
		return ExitFailure
	}

	merged := 0
	for i, m := range res.Moved {
		if m.Merged {
			merged++
		}
		if i < maxListed {
			r.printf("  %s -> %s\n", m.From, m.To)
		} else if i == maxListed {
			r.printf("  ... and %d more\n", len(res.Moved)-maxListed)
		}
	}
	r.printf("%s %d folder(s) into year folders", would("Moved", "Would move"), len(res.Moved))
	if merged > 0 {
		r.printf(" (%d merged into existing folders)", merged)
	}
	r.printf(".\n")
	if n := len(res.Duplicates); n > 0 {
		r.printf("%s %d file(s) already in the target folder.\n", would("Removed", "Would remove"), n)
	}
	if n := len(res.Renamed); n > 0 {
		r.printf("%s %d file(s) whose name was taken in the target folder.\n", would("Renamed", "Would rename"), n)
	}
	r.listPaths("left in place", skips)
	if len(res.Failed) > 0 {
		r.listPaths("could not move", res.Failed)
		return ExitFailure
	}
	return ExitOK
}
