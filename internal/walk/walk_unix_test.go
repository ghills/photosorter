//go:build unix

package walk

import (
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// Opening a pipe nobody writes to would hang the import.
func TestFiles_SkipsPipes(t *testing.T) {
	root := makeTree(t)
	if err := syscall.Mkfifo(filepath.Join(root, "pipe.jpg"), 0644); err != nil {
		t.Skip(err)
	}
	if got, _ := list(t, root); slices.Contains(got, "pipe.jpg") {
		t.Errorf("Files = %v, want the pipe left out", got)
	}
}
