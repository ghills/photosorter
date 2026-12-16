package walk

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// list returns the relative paths Files finds under root, and the unreadable ones.
func list(t *testing.T, root string) (files, unreadable []string) {
	t.Helper()
	err := Files(context.Background(), root, func(path, rel string, _ fs.DirEntry) {
		if path != filepath.Join(root, rel) {
			t.Errorf("path %q doesn't match %q under %q", path, rel, root)
		}
		files = append(files, filepath.ToSlash(rel))
	}, func(path string, _ error) { unreadable = append(unreadable, path) })
	if err != nil {
		t.Fatal(err)
	}
	return files, unreadable
}

func makeTree(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(filepath.Join(root, "sub", "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a.jpg", "sub/b.jpg"} {
		if err := os.WriteFile(filepath.Join(root, p), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestFiles(t *testing.T) {
	root := makeTree(t)
	want := []string{"a.jpg", "sub/b.jpg"}
	if got, bad := list(t, root); !slices.Equal(got, want) || len(bad) != 0 {
		t.Errorf("Files = %v, unreadable %v; want %v", got, bad, want)
	}

	link := filepath.Join(filepath.Dir(root), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Skip(err)
	}
	if got, _ := list(t, link); !slices.Equal(got, want) {
		t.Errorf("through a symlink: Files = %v, want %v", got, want)
	}

	// A link back to the root must not be followed.
	if err := os.Symlink(root, filepath.Join(root, "sub", "loop")); err != nil {
		t.Fatal(err)
	}
	if got, _ := list(t, root); !slices.Equal(got, append(want, "sub/loop")) {
		t.Errorf("with a loop: Files = %v", got)
	}
}

func TestFiles_MissingRootIsUnreadable(t *testing.T) {
	files, unreadable := list(t, filepath.Join(t.TempDir(), "missing"))
	if len(files) != 0 || len(unreadable) != 1 {
		t.Errorf("files %v, unreadable %v; want only the root unreadable", files, unreadable)
	}
}

func TestFiles_StopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Files(ctx, makeTree(t), func(path, _ string, _ fs.DirEntry) { t.Errorf("visited %s", path) }, func(string, error) {})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
