package importer

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"photosorter/internal/xmp"
)

func TestWriteTemp_FailureLeavesNothingBehind(t *testing.T) {
	im, _ := newTestImporter(t, Options{})
	if err := im.cleanTempDir(); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	_, err := im.writeTemp(func(w io.Writer) error {
		io.WriteString(w, "half of it")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want the write's error", err)
	}
	if left := listDir(t, im.tempDir()); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

func TestRun_ClearsCopiesOfAnInterruptedRun(t *testing.T) {
	im, _ := newTestImporter(t, Options{})
	if err := os.MkdirAll(im.tempDir(), 0755); err != nil {
		t.Fatal(err)
	}
	// The name the next run's first copy gets, so it must be gone by then.
	os.WriteFile(filepath.Join(im.tempDir(), "copy-1.tmp"), []byte("half a photo"), 0644)
	run(t, im, sourceOf(newMemFile("IMG_20230101.jpg", "photo")))
	if got := readFile(t, im.opts.Library, "2023/2023-01-01", "IMG_20230101.jpg"); got != "photo" {
		t.Errorf("imported %q", got)
	}
	if left := listDir(t, im.tempDir()); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

func TestWriteSidecar_NeverReplaces(t *testing.T) {
	im, _ := newTestImporter(t, Options{})
	if err := im.cleanTempDir(); err != nil {
		t.Fatal(err)
	}
	photo := filepath.Join(im.opts.Library, "a.jpg")
	path, err := im.writeSidecar(photo, xmp.Fields{Description: "first"})
	if err != nil || path != photo+".xmp" {
		t.Fatalf("writeSidecar = %q, %v", path, err)
	}
	if _, err := im.writeSidecar(photo, xmp.Fields{Description: "second"}); !errors.Is(err, fs.ErrExist) {
		t.Errorf("err = %v, want fs.ErrExist", err)
	}
	if got := readFile(t, path); !strings.Contains(got, "first") {
		t.Errorf("sidecar was replaced:\n%s", got)
	}
	if left := listDir(t, im.tempDir()); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}
