package takeout

import (
	"path/filepath"
	"regexp"
	"strings"
)

// photosFolder is the Takeout folder that holds the Google Photos export.
const photosFolder = "Google Photos"

// generatedFolder matches the folders Google makes itself: "Photos from 2023", and the
// YYYY-MM-DD folders of older exports. The whole name has to match, since an album can
// be called "Photos from Grandma".
var generatedFolder = regexp.MustCompile(`^(?:Photos from \d{4}|(?:19|20)\d{2}-\d{2}-\d{2})$`)

// AlbumName returns the user-created album a Takeout file belongs to, or "" if it
// is not in one.
//
// Takeout places media at "Takeout/Google Photos/<folder>/<file>". <folder> is an
// album unless it is one Google generates (see generatedFolder). Names that can't be a
// folder (".", "..") are ignored.
func AlbumName(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	// Need "Google Photos", the folder, and the file name.
	for i := 0; i < len(parts)-2; i++ {
		if parts[i] != photosFolder {
			continue
		}
		folder := parts[i+1]
		if folder == "" || folder == "." || folder == ".." || generatedFolder.MatchString(folder) {
			continue
		}
		return folder
	}
	return ""
}
