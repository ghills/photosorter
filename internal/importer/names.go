package importer

import (
	"path/filepath"
	"regexp"
	"strings"
)

// reservedName matches names Windows keeps for devices, with or without an extension.
var reservedName = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9¹²³]|LPT[0-9¹²³])\s*(\.|$)`)

// PortableName returns name changed as little as needed to be usable as a single file or
// folder name on Windows, macOS and Linux, so that a library can be moved between them.
// Characters that aren't allowed become "_", as Google does in Takeout. A name that is
// returned unchanged is portable.
func PortableName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	// Windows drops trailing dots and spaces, so the name would no longer match.
	if trimmed := strings.TrimRight(name, ". "); trimmed != name {
		name = trimmed + "_"
	}
	if m := reservedName.FindStringSubmatchIndex(name); m != nil {
		name = name[:m[3]] + "_" + name[m[3]:]
	}
	if name == "" {
		return "_"
	}
	return name
}

// fileName returns the name a source file gets in the library.
func fileName(path string) string { return PortableName(filepath.Base(path)) }
