package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"photosorter/internal/library"
)

// symlink links to target, or skips the test where that isn't possible (Windows needs a
// special privilege for it).
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symlink: %v", err)
	}
}

// A link to a photo folder must not look like an empty one.
func TestRun_FollowsLinksToTheGivenFolders(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "photos", "IMG_20230514.jpg"), "photo")
	writeFile(t, filepath.Join(dir, "library", "mine", "old.jpg"), "already here")
	in, lib := filepath.Join(dir, "in"), filepath.Join(dir, "lib")
	symlink(t, filepath.Join(dir, "photos"), in)
	symlink(t, filepath.Join(dir, "library"), lib)

	code, out := runCLI(t, "-out", lib, in)
	if code != ExitOK || !strings.Contains(out, "1 files hashed") {
		t.Errorf("exit %d, want the linked library synced first:\n%s", code, out)
	}
	want := []string{"2023/2023-05-14/IMG_20230514.jpg", "mine/old.jpg"}
	if got := mediaIn(t, filepath.Join(dir, "library")); !slices.Equal(got, want) {
		t.Errorf("library holds %v, want %v", got, want)
	}
}

// Anything that can't be imported from must fail, not report success with nothing done.
func TestRun_RejectsZipGivenAsFolder(t *testing.T) {
	dir := t.TempDir()
	code, out := runCLI(t, "-out", filepath.Join(dir, "lib"), "-in", takeoutFixture(t, dir))
	if code != ExitFailure || !strings.Contains(out, "is not a folder") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestRun_MentionsTypesLeftOut(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "in", "IMG_20230514.dng"), "raw photo")
	code, out := runCLI(t, "-out", filepath.Join(dir, "lib"), filepath.Join(dir, "in"))
	if code != ExitOK || !strings.Contains(out, "Other file types left out") || !strings.Contains(out, ".dng 1") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// Two runs sharing a library would each miss what the other is importing.
func TestRun_OneRunPerLibrary(t *testing.T) {
	dir := t.TempDir()
	lib, in := filepath.Join(dir, "lib"), filepath.Join(dir, "in")
	writeFile(t, filepath.Join(in, "IMG_20230514.jpg"), "photo")
	db, err := library.Open(lib)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	code, out := runCLI(t, "-out", lib, in)
	if code != ExitFailure || !strings.Contains(out, "wait for it to finish") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if got := mediaIn(t, lib); len(got) != 0 {
		t.Errorf("imported %v while another run had the library open", got)
	}
}

// Adding one file by hand and deleting another leaves the number of files unchanged. The
// added one must still be noticed, or its content would be imported a second time.
func TestRun_SyncsWhenAFileWasSwapped(t *testing.T) {
	dir := t.TempDir()
	in, lib := filepath.Join(dir, "in"), filepath.Join(dir, "lib")
	writeFile(t, filepath.Join(in, "IMG_20230514.jpg"), "one")
	writeFile(t, filepath.Join(in, "IMG_20230515.jpg"), "two")
	if code, out := runCLI(t, "-out", lib, in); code != ExitOK {
		t.Fatalf("import: exit %d\n%s", code, out)
	}
	if err := os.Remove(filepath.Join(lib, "2023", "2023-05-14", "IMG_20230514.jpg")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(lib, "mine", "three.jpg"), "three")
	writeFile(t, filepath.Join(in, "IMG_20230516.jpg"), "three")

	code, out := runCLI(t, "-out", lib, in)
	if code != ExitOK || !strings.Contains(out, "syncing the library first") {
		t.Errorf("exit %d\n%s", code, out)
	}
	want := []string{"2023/2023-05-15/IMG_20230515.jpg", "mine/three.jpg"}
	if got := mediaIn(t, lib); !slices.Equal(got, want) {
		t.Errorf("library holds %v, want %v", got, want)
	}

	// The database is up to date again, so the next run goes straight to importing.
	if _, out := runCLI(t, "-out", lib, in); strings.Contains(out, "syncing the library first") {
		t.Errorf("synced again for no reason:\n%s", out)
	}
}

func TestRun_InterruptedWhileScanning(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "in", "IMG_20230514.jpg"), "photo")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if code := Run(ctx, []string{"-out", filepath.Join(dir, "lib"), filepath.Join(dir, "in")}, &out, &out); code != ExitInterrupted {
		t.Errorf("exit %d, want %d\n%s", code, ExitInterrupted, &out)
	}
}
