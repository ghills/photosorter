package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"photosorter/internal/config"
	"photosorter/internal/importer"
	"photosorter/internal/library"
	"photosorter/internal/source"
)

// importAll runs the importer over every source and prints its report. libraryFiles
// is the library's media file count before the import; the files imported are added
// to it in the database.
func (r *runner) importAll(ctx context.Context, db *library.DB, sources []source.Source, libraryFiles int) int {
	logger := r.logger()
	loc, _ := r.cfg.Location()                  // validated by Execute
	forced, fallback, _ := r.cfg.Manual.Dates() // validated by Execute
	if summary := r.manualSummary(); summary != "" {
		r.printf("%s\n", summary)
		logger.Print(summary)
	}
	im := importer.New(db, importer.Options{
		Library: r.cfg.Library,
		Layout: importer.Layout{
			DateFormat: r.cfg.Layout.DateFormat,
			UnknownDir: r.cfg.Layout.UnknownDir,
			AlbumsDir:  r.cfg.Layout.AlbumsDir,
			KeepAlbums: r.cfg.Layout.Albums == config.AlbumsFolder,
			Album:      r.cfg.Manual.Album,
			Event:      r.cfg.Manual.Event,
		},
		ForcedDate:     forced,
		FallbackDate:   fallback,
		Workers:        r.cfg.Workers,
		BufferLimit:    r.cfg.BufferLimit(),
		SkipVideosUpTo: r.cfg.ShortVideoLimit(),
		NoXMP:          r.cfg.NoXMP,
		DryRun:         r.cfg.DryRun,
		Location:       loc,
		Log:            logger,
		Progress:       r.stderr,
	})

	report, err := im.Run(ctx, sources)
	report.Print(r.stdout)
	if n := report.TotalImported(); n > 0 && db.Err() == nil {
		if err := db.SetLibraryFiles(libraryFiles + n); err != nil {
			fmt.Fprintf(r.stderr, "warning: cannot update the library file count: %v\n", err)
		}
	}

	var failed *importer.FilesFailedError
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, context.Canceled):
		r.printf("Interrupted. Finished files were recorded; run again to continue.\n")
		return ExitInterrupted
	case errors.As(err, &failed):
		r.printf("Finished, but %d file(s) could not be imported. See the log for details.\n", failed.Count)
		return ExitFailure
	default:
		r.errorf("%v", err)
		return ExitFailure
	}
}

// manualSummary describes the manual-import settings in effect, or returns "" if
// there are none, so the user can see what a run will do before it starts.
func (r *runner) manualSummary() string {
	m := r.cfg.Manual
	var parts []string
	switch {
	case m.Date != "":
		parts = append(parts, "every file dated "+m.Date)
	case m.FallbackDate != "":
		parts = append(parts, "files without a date of their own dated "+m.FallbackDate)
	}
	if m.Event != "" {
		parts = append(parts, fmt.Sprintf("event %q", m.Event))
	}
	if m.Album != "" {
		parts = append(parts, fmt.Sprintf("everything in album %q", m.Album))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Manual import: " + strings.Join(parts, ", ") + "."
}
