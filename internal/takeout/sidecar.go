package takeout

import (
	"io"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// How Takeout names sidecars
//
// For a media file "IMG_1234.jpg" the sidecar may be called any of:
//
//	IMG_1234.jpg.json                         older exports
//	IMG_1234.jpg.supplemental-metadata.json   newer exports
//	IMG_1234.json                             named after the stem
//	IMG_1234.jpg.supplem.json                 truncated to 51 characters total
//
// Duplicate names get a counter, which Takeout moves to the end of the sidecar name:
// "IMG_1234(1).jpg" is described by "IMG_1234.jpg(1).json" (or the supplemental and
// truncated forms with "(1)" before ".json").
//
// Edited copies ("IMG_1234-edited.jpg", with localized variants) usually have no
// sidecar of their own and share the original's.

const (
	supplementalSuffix = ".supplemental-metadata"

	// Takeout truncates sidecar names so they fit in 51 characters including ".json".
	sidecarStemLimit = 46

	// A stem truncated elsewhere must be at least this long to be accepted, which keeps
	// short names from matching unrelated sidecars.
	minTruncatedStem = 40

	// No filesystem allows a longer name, though a hostile zip can claim one.
	maxNameLength = 255
)

// editedSuffixes are the (localized) markers Google adds to edited copies.
var editedSuffixes = []string{"-edited", "-bearbeitet", "-modifié", "-modificato", "-editado"}

// counterSuffix matches Takeout's duplicate counter, e.g. the "(1)" in "IMG_1(1)".
var counterSuffix = regexp.MustCompile(`\(\d+\)$`)

// Opener opens the content of a sidecar file.
type Opener func() (io.ReadCloser, error)

// IsSidecar reports whether name looks like a Takeout metadata file.
func IsSidecar(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".json")
}

// SidecarIndex holds every sidecar found while scanning sources, by path.
//
// Populate it with [SidecarIndex.Add] while scanning sources, then look sidecars up
// with [SidecarIndex.Find]. All Add calls must finish before concurrent Find calls
// begin; Find itself is safe for concurrent use.
type SidecarIndex struct {
	byPath map[string]Opener
}

// NewSidecarIndex returns an empty index.
func NewSidecarIndex() *SidecarIndex {
	return &SidecarIndex{byPath: make(map[string]Opener)}
}

// Add registers the sidecar at p (forward slashes). If the same path is added twice,
// the first registration wins.
func (x *SidecarIndex) Add(p string, open Opener) {
	if _, exists := x.byPath[p]; !exists {
		x.byPath[p] = open
	}
}

// Find opens the sidecar describing the media file at p (forward slashes), if any.
// The sidecar must be in the same directory as the media file.
//
// Every name Takeout may have used is looked up directly, so the cost doesn't depend on
// how many sidecars there are. That matters for the many files that have none.
func (x *SidecarIndex) Find(p string) (io.ReadCloser, bool) {
	if x == nil {
		return nil, false
	}
	dir, name := path.Split(p)
	variants := mediaNameVariants(name)
	// Names Takeout is known to use come first, for every variant, then other
	// truncations.
	for _, candidates := range []func(string) []string{sidecarCandidates, truncatedCandidates} {
		for _, v := range variants {
			for _, cand := range candidates(v) {
				if open, ok := x.byPath[dir+cand]; ok {
					if rc, err := open(); err == nil {
						return rc, true
					}
				}
			}
		}
	}
	return nil, false
}

// mediaNameVariants returns the names whose sidecar may describe name: the name itself,
// then, for edited copies, the original it was derived from.
func mediaNameVariants(name string) []string {
	variants := []string{name}
	base, counter := splitCounter(name)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for _, s := range editedSuffixes {
		if strings.HasSuffix(stem, s) {
			variants = append(variants, strings.TrimSuffix(stem, s)+counter+ext)
			break
		}
	}
	return variants
}

// splitCounter separates Takeout's duplicate counter from a media file name:
// "IMG_1(1).jpg" -> ("IMG_1.jpg", "(1)").
func splitCounter(name string) (base, counter string) {
	ext := path.Ext(name)
	stem, counter := cutCounter(strings.TrimSuffix(name, ext))
	return stem + ext, counter
}

// cutCounter removes a trailing duplicate counter from s: "IMG_1(1)" -> ("IMG_1", "(1)").
func cutCounter(s string) (rest, counter string) {
	if m := counterSuffix.FindString(s); m != "" {
		return strings.TrimSuffix(s, m), m
	}
	return s, ""
}

// sidecarCandidates lists the exact sidecar file names Takeout may use for a media file name.
func sidecarCandidates(name string) []string {
	base, counter := splitCounter(name)
	stem := strings.TrimSuffix(base, path.Ext(base))

	cands := []string{
		base + counter + ".json",
		base + supplementalSuffix + counter + ".json",
		truncateRunes(base+supplementalSuffix, sidecarStemLimit) + counter + ".json",
		truncateRunes(base, sidecarStemLimit) + counter + ".json",
	}
	if counter == "" {
		// Sidecars named after the media stem rather than the full file name.
		cands = append(cands, stem+".json", stem+supplementalSuffix+".json")
	}
	return cands
}

// truncatedCandidates lists the sidecar names that are the full name, with
// supplementalSuffix, cut off at a length other than the usual one, longest first. There
// are none if the full name is short enough to need no truncation.
func truncatedCandidates(name string) []string {
	base, counter := splitCounter(name)
	full := []rune(base + supplementalSuffix)
	if len(full) <= sidecarStemLimit {
		return nil
	}
	var cands []string
	for n := min(len(full), maxNameLength); n >= minTruncatedStem; n-- {
		cands = append(cands, string(full[:n])+counter+".json")
	}
	return cands
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
