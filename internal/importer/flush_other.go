//go:build !darwin

package importer

import "os"

// flush writes f's content to the drive.
func flush(f *os.File) error { return f.Sync() }
