// Package cli is PhotoSorter's command-line front end. It turns arguments and the
// config file into settings, then drives one run:
//
//	open inputs → open library database → reorganize if asked → sync library if needed
//	→ import → report
//
// Status messages go to stdout; warnings, errors and progress bars go to stderr. A
// detailed per-file log is written to the library folder.
//
// With no arguments, or with -ui, it starts the browser interface (package ui)
// instead. That interface runs imports through [Execute], so both front ends share
// one pipeline and print the same messages.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"photosorter/internal/config"
	"photosorter/internal/library"
	"photosorter/internal/media"
	"photosorter/internal/source"
	"photosorter/internal/ui"
)

// Exit codes.
const (
	ExitOK          = 0   // everything was processed
	ExitFailure     = 1   // a fatal error, or some files could not be imported
	ExitInterrupted = 130 // stopped by a signal, such as Ctrl-C; safe to re-run
)

// maxListed caps how many unreadable or failed paths are printed to the terminal.
const maxListed = 10

// serveUI starts the browser interface. Tests replace it so no browser opens.
var serveUI = ui.Serve

// Run executes PhotoSorter with the given arguments (without the program name) and
// returns the process exit code. Cancelling ctx stops the run gracefully.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	p, err := parseArgs(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return ExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\nRun 'photosorter -h' for usage.\n", err)
		return ExitFailure
	}
	if p.ui {
		err := serveUI(ctx, ui.Options{
			Initial:    p.cfg,
			ConfigFile: p.configFile,
			Reload: func() (config.Config, string, error) {
				p, err := parseArgs(args, io.Discard)
				return p.cfg, p.configFile, err
			},
			Execute: Execute,
			Stdout:  stdout,
			Stderr:  stderr,
		})
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return ExitFailure
		}
		return ExitOK
	}
	return Execute(ctx, p.cfg, stdout, stderr)
}

// Execute performs one run with already-resolved settings and returns its exit code.
// Cancelling ctx stops the run gracefully.
//
// It validates cfg itself rather than trusting its caller, because the run reads
// derived values (the time zone, the media filter, the manual dates) without
// checking them again.
func Execute(ctx context.Context, cfg config.Config, stdout, stderr io.Writer) int {
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return ExitFailure
	}
	r := &runner{cfg: cfg, stdout: stdout, stderr: stderr}
	return r.run(ctx)
}

// runner holds the state of one run.
type runner struct {
	cfg            config.Config
	stdout, stderr io.Writer
	filter         media.Filter

	// log is this run's detail log, opened on first use by logger.
	log      *log.Logger
	closeLog func()
}

func (r *runner) printf(format string, args ...any) { fmt.Fprintf(r.stdout, format, args...) }

func (r *runner) errorf(format string, args ...any) {
	fmt.Fprintf(r.stderr, "error: "+format+"\n", args...)
}

func (r *runner) run(ctx context.Context) (code int) {
	r.filter, _ = r.cfg.Filter() // validated by Execute

	sources, err := source.Open(ctx, source.Inputs{
		Folders: r.cfg.Folders,
		Zips:    r.cfg.Zips,
		Library: r.cfg.Library,
		Filter:  r.filter,
	})
	if errors.Is(err, context.Canceled) {
		r.printf("Interrupted while scanning the inputs.\n")
		return ExitInterrupted
	}
	if err != nil {
		r.errorf("%v", err)
		return ExitFailure
	}
	defer source.CloseAll(sources)

	// A dry run must not create the library or touch its database.
	openDB := library.Open
	if r.cfg.DryRun {
		openDB = library.OpenReadOnly
	}
	db, err := openDB(r.cfg.Library)
	if errors.Is(err, library.ErrInUse) {
		r.errorf("%v; wait for it to finish, or stop it", err)
		return ExitFailure
	}
	if err != nil {
		r.errorf("cannot open library database: %v", err)
		return ExitFailure
	}
	// Closing flushes pending records, so its failure turns any result into a failure.
	defer func() {
		if err := db.Close(); err != nil {
			r.errorf("failed to save the library database: %v", err)
			fmt.Fprintln(r.stderr, "Files already written may be imported again next time; run with -sync to rebuild the database.")
			if code == ExitOK {
				code = ExitFailure
			}
		}
	}()

	defer func() {
		if r.closeLog != nil {
			r.closeLog()
		}
	}()

	if r.cfg.Reorganize {
		if code := r.reorganize(ctx, db); code != ExitOK {
			return code
		}
	}
	libraryFiles, code, ok := r.syncLibrary(ctx, db)
	if !ok {
		return code
	}
	if len(sources) > 0 {
		if code := r.importAll(ctx, db, sources, libraryFiles); code != ExitOK {
			return code
		}
	}
	r.printf("Done!\n")
	return ExitOK
}

// logger returns this run's detail log, opening it on first use.
func (r *runner) logger() *log.Logger {
	if r.log == nil {
		r.log, r.closeLog = r.openLog()
	}
	return r.log
}

// openLog creates this run's detail log in the library folder, or for a dry run in the
// system temp folder. If that fails, the run continues without one.
func (r *runner) openLog() (*log.Logger, func()) {
	dir := r.cfg.Library
	if r.cfg.DryRun {
		dir = os.TempDir()
	}
	path := filepath.Join(dir, fmt.Sprintf("photosorter_%s.log", time.Now().Format("20060102_150405")))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		fmt.Fprintf(r.stderr, "warning: cannot create log file, details will not be saved: %v\n", err)
		return log.New(io.Discard, "", 0), func() {}
	}
	r.printf("Writing detailed log to %s\n", path)
	return log.New(f, "", log.LstdFlags), func() { f.Close() }
}

// listPaths prints up to maxListed problem paths to stderr. Files in them are not
// tracked, so they may be imported again later.
func (r *runner) listPaths(what string, paths []string) {
	if len(paths) == 0 {
		return
	}
	fmt.Fprintf(r.stderr, "warning: %s %d path(s):\n", what, len(paths))
	for i, p := range paths {
		if i == maxListed {
			fmt.Fprintf(r.stderr, "  ... and %d more\n", len(paths)-maxListed)
			break
		}
		fmt.Fprintf(r.stderr, "  %s\n", p)
	}
}
