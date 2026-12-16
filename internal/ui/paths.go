package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"photosorter/internal/config"
)

// fullPath expands a leading ~ in a path from the page, and rejects a relative one.
// Someone who double-clicked the program can't know its working directory, so a
// relative path would land somewhere unexpected.
func fullPath(p string) (string, error) {
	p = expandHome(strings.TrimSpace(p))
	if p != "" && !filepath.IsAbs(p) {
		return p, fmt.Errorf("%q is not a full path: choose it with the button, or type the whole path", p)
	}
	return p, nil
}

// absolute returns cfg with its library and input paths made absolute. Paths from
// the command line are relative to the folder the program started in, which the
// page can't show, and paths the page sends back must be full paths.
func absolute(cfg config.Config) config.Config {
	cfg.Library = absPath(cfg.Library)
	folders, zips := cfg.Folders, cfg.Zips
	cfg.Folders, cfg.Zips = nil, nil
	for _, p := range folders {
		cfg.Folders = append(cfg.Folders, absPath(p))
	}
	for _, p := range zips {
		cfg.Zips = append(cfg.Zips, absPath(p))
	}
	return cfg
}

// absPath returns p made absolute, or p itself if it is empty or can't be.
func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil && p != "" {
		return a
	}
	return p
}

// sameFolder reports whether a and b name the same folder. When both exist they are
// compared as files, so different spellings of one folder (letter case on macOS and
// Windows, a symlink) still match.
func sameFolder(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

// expandHome replaces a leading ~ with the home folder, as a shell would on the
// command line.
func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[1:])
}
