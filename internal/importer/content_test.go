package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"photosorter/internal/library"
	"photosorter/internal/media/mediatest"
)

// Reading the source is the slowest part of an import, so new content is read from it
// once however large it is.
func TestContent_NewFileIsReadOnce(t *testing.T) {
	for name, limit := range map[string]int64{"in memory": 1 << 20, "buffering off": 0, "too large": 5} {
		t.Run(name, func(t *testing.T) {
			im, _ := newTestImporter(t, Options{BufferLimit: limit})
			f := newMemFile("IMG_20230101.jpg", "small photo")
			run(t, im, sourceOf(f))
			if got := f.opens.Load(); got != 1 {
				t.Errorf("source opened %d times, want 1", got)
			}
			if got := readFile(t, im.opts.Library, "2023/2023-01-01", "IMG_20230101.jpg"); got != "small photo" {
				t.Errorf("output = %q", got)
			}
			if left := listDir(t, im.tempDir()); len(left) != 0 {
				t.Errorf("temp copies left: %v", left)
			}
		})
	}
}

// A large file that is probably a duplicate is hashed before anything is written, so
// importing the same videos again doesn't copy them all to the temp folder and back out.
func TestContent_LikelyDuplicateIsNotCopied(t *testing.T) {
	im, db := newTestImporter(t, Options{})
	run(t, im, sourceOf(newMemFile("IMG_20230101.jpg", "a large video")))

	again := New(db, Options{Library: im.opts.Library, Workers: 1})
	report := run(t, again, sourceOf(
		newMemFile("copy.jpg", "a large video"),
		newMemFile("IMG_20230102.jpg", "A LARGE VIDEO"), // same size, different content
	))
	if report.Duplicates != 1 || report.TotalImported() != 1 {
		t.Errorf("report = %+v, want one duplicate and one import", report)
	}
	if got := again.tempCount.Load(); got != 1 {
		t.Errorf("made %d temp copies, want 1 (only the new file)", got)
	}
	readFile(t, im.opts.Library, "2023/2023-01-02", "IMG_20230102.jpg")
}

// A zip header can understate a file's size. The content must still be imported intact,
// without holding more than BufferLimit in memory.
func TestContent_WrongSizeFallsBackToStreaming(t *testing.T) {
	im, _ := newTestImporter(t, Options{BufferLimit: 16})
	content := bytes.Repeat([]byte("0123456789"), 100)
	f := &memFile{name: "IMG_20230101.jpg", content: content, size: 8}

	run(t, im, sourceOf(f))
	if got := readFile(t, im.opts.Library, "2023/2023-01-01", "IMG_20230101.jpg"); got != string(content) {
		t.Errorf("output differs from source (len %d vs %d)", len(got), len(content))
	}
}

// The duplicate check must not depend on how a file was read.
func TestContent_HashIsTheSameForEveryRead(t *testing.T) {
	data := bytes.Repeat([]byte("duplicate me "), 1000)
	want := library.HashBytes(data)
	for name, opts := range map[string]Options{
		"in memory": {BufferLimit: 1 << 20},
		"temp copy": {},
		"hash only": {DryRun: true},
	} {
		im, _ := newTestImporter(t, opts)
		if err := im.cleanTempDir(); err != nil {
			t.Fatal(err)
		}
		c, err := im.read(context.Background(), newMemFile("a.jpg", string(data)))
		if err != nil {
			t.Fatal(err)
		}
		if c.hash != want {
			t.Errorf("%s: hash %s, want %s", name, c.hash, want)
		}
		im.discard(c)
		if left := listDir(t, im.tempDir()); len(left) != 0 {
			t.Errorf("%s: temp copies left: %v", name, left)
		}
	}
}

func TestContent_StopsOnCancel(t *testing.T) {
	for name, opts := range map[string]Options{"in memory": {BufferLimit: 1 << 20}, "temp copy": {}, "hash only": {DryRun: true}} {
		im, _ := newTestImporter(t, opts)
		if err := im.cleanTempDir(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := im.importFile(ctx, newMemFile("IMG_20230101.jpg", "x")); err == nil {
			t.Errorf("%s: expected an error for a cancelled context", name)
		}
		if left := listDir(t, im.tempDir()); len(left) != 0 {
			t.Errorf("%s: temp copies left: %v", name, left)
		}
	}
}

// Phones put a video's header after its footage. In a zip that can only be reached by
// reading everything before it, which must not cost large videos their date.
func TestContent_LargeZippedVideoWithHeaderAtEnd(t *testing.T) {
	mp4 := mediatest.MP4(time.Date(2021, 8, 9, 12, 0, 0, 0, time.UTC), time.Minute, 0)
	// mediatest puts the header before an empty mdat box; put footage in between.
	moov := bytes.Index(mp4, []byte("moov")) - 4
	path := filepath.Join(t.TempDir(), "v.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("clip.mp4")
	for _, part := range [][]byte{mp4[:moov], mediatest.Box("mdat", make([]byte, 70<<20)), mp4[moov : len(mp4)-8]} {
		if _, err := w.Write(part); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()

	im, _ := newTestImporter(t, Options{BufferLimit: 1 << 20, Location: time.UTC})
	run(t, im, openZip(t, path))
	if _, err := os.Stat(filepath.Join(im.opts.Library, "2021", "2021-08-09", "clip.mp4")); err != nil {
		t.Errorf("video not filed under its date: %v", err)
	}
}

func TestSizeIndex(t *testing.T) {
	s := &sizeIndex{load: func() map[int64]bool { return map[int64]bool{10: true} }}
	for _, tc := range []struct {
		size int64
		want bool
	}{{10, true}, {20, false}, {20, true}} {
		if got := s.seen(tc.size); got != tc.want {
			t.Errorf("seen(%d) = %v, want %v", tc.size, got, tc.want)
		}
	}
	unknown := &sizeIndex{load: func() map[int64]bool { return nil }}
	if !unknown.seen(1) {
		t.Error("without the library's sizes, any file may be a duplicate")
	}
}
