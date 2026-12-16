package importer

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Report summarises an import run.
type Report struct {
	// DryRun is set when nothing was actually written.
	DryRun bool

	// Imported counts imported files by how their date was found.
	Imported map[DateSource]int

	// DateConflicts counts files filed under a forced date that have a different date
	// of their own (EXIF, sidecar or file name). The log lists them.
	DateConflicts int

	// XMPWritten counts XMP sidecars written (in a dry run, that would be written) for
	// files dated from their Takeout sidecar. XMPFailed counts those that could not be
	// written; the files were still imported, and the log says why.
	XMPWritten, XMPFailed int

	Duplicates  int // already in the library (or earlier in this run)
	ShortVideos int // skipped by the short-video rule
	Failed      int // could not be imported; see the log
	Interrupted int // aborted mid-copy by cancellation; safe to re-run
	Unreadable  int // paths a folder source could not read

	// Ignored counts input files of types that aren't imported, by extension (see
	// [source.Source]). They are reported because someone may delete the input after an
	// import, and one of those types could be a photo format.
	Ignored map[string]int
}

// TotalImported is the number of files imported, whatever their date source.
func (r Report) TotalImported() int {
	n := 0
	for _, c := range r.Imported {
		n += c
	}
	return n
}

// dateLabels describes each DateSource in the printed report.
var dateLabels = map[DateSource]string{
	DateFromEXIF:         "dated from EXIF",
	DateFromJSONTaken:    "dated from JSON (taken)",
	DateFromVideo:        "dated from video metadata",
	DateFromJSONCreation: "dated from JSON (created)",
	DateFromFilename:     "dated from file name",
	DateUnknown:          "date unknown",
	DateForced:           "dated by -date",
	DateFallback:         "dated by -fallback-date",
}

// optionalSources are only printed when they were used.
var optionalSources = map[DateSource]bool{DateForced: true, DateFallback: true}

// Print writes the report as an aligned table.
func (r Report) Print(w io.Writer) {
	row := func(label string, value any) { fmt.Fprintf(w, "%-28s: %v\n", label, value) }

	fmt.Fprintln(w, "\n--- Summary ---")
	if r.DryRun {
		fmt.Fprintln(w, "[DRY RUN: nothing was written]")
	}
	row("Imported", r.TotalImported())
	for _, src := range dateSources {
		if optionalSources[src] && r.Imported[src] == 0 {
			continue
		}
		row("  "+dateLabels[src], r.Imported[src])
		if src == DateForced && r.DateConflicts > 0 {
			row("    own date differed (log)", r.DateConflicts)
		}
	}
	if r.XMPWritten > 0 {
		label := "XMP sidecars written"
		if r.DryRun {
			label = "XMP sidecars to write"
		}
		row(label, r.XMPWritten)
	}
	if r.XMPFailed > 0 {
		row("XMP sidecars failed (log)", r.XMPFailed)
	}
	row("Duplicates skipped", r.Duplicates)
	row("Short videos skipped", r.ShortVideos)
	row("Failed", r.Failed)
	if r.Unreadable > 0 {
		row("Unreadable paths skipped", r.Unreadable)
	}
	if len(r.Ignored) > 0 {
		row("Other file types left out", r.ignoredSummary())
	}
	if r.Interrupted > 0 {
		row("Interrupted (safe to re-run)", r.Interrupted)
	}
}

// ignoredSummary describes Ignored, most common type first: "12 (.dng 10, .mpg 2)".
func (r Report) ignoredSummary() string {
	const maxTypes = 6
	total := 0
	exts := make([]string, 0, len(r.Ignored))
	for ext, n := range r.Ignored {
		total += n
		exts = append(exts, ext)
	}
	slices.SortFunc(exts, func(a, b string) int {
		return cmp.Or(cmp.Compare(r.Ignored[b], r.Ignored[a]), cmp.Compare(a, b))
	})
	var types []string
	for i, ext := range exts {
		if i == maxTypes {
			types = append(types, "...")
			break
		}
		types = append(types, fmt.Sprintf("%s %d", cmp.Or(ext, "no extension"), r.Ignored[ext]))
	}
	return fmt.Sprintf("%d (%s)", total, strings.Join(types, ", "))
}

// tally accumulates a Report from concurrent workers.
type tally struct {
	mu sync.Mutex
	r  Report
}

func newTally(dryRun bool) *tally {
	return &tally{r: Report{DryRun: dryRun, Imported: make(map[DateSource]int), Ignored: make(map[string]int)}}
}

func (t *tally) add(update func(*Report)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	update(&t.r)
}

// report returns a copy of the current totals.
func (t *tally) report() Report {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.r
	r.Imported, r.Ignored = maps.Clone(r.Imported), maps.Clone(r.Ignored)
	return r
}
