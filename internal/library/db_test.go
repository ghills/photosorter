package library

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openDB(t *testing.T, dir string) *DB {
	t.Helper()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// has reports whether hash is recorded, in memory or on disk.
func has(db *DB, hash string) (bool, error) {
	if v, ok := db.known.Load(hash); ok && v == true {
		return true, nil
	}
	return db.inSQL(hash)
}

func count(t *testing.T, db *DB) int {
	t.Helper()
	n, err := db.Count()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpen_CreatesDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new-library")
	db := openDB(t, dir)
	if n := count(t, db); n != 0 {
		t.Errorf("Count = %d, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(dir, DBFileName)); err != nil {
		t.Errorf("database file not created: %v", err)
	}
}

func TestOpen_ReportsCorruptDatabase(t *testing.T) {
	dir := t.TempDir()
	garbage := bytes.Repeat([]byte("not a database. "), 100)
	if err := os.WriteFile(filepath.Join(dir, DBFileName), garbage, 0644); err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func(string) (*DB, error){"Open": Open, "OpenReadOnly": OpenReadOnly} {
		if db, err := open(dir); err == nil || db != nil {
			t.Errorf("%s = %v, %v; want only an error", name, db, err)
		}
	}
}

// A run killed at the very start leaves an empty file, which is an empty database.
func TestOpen_EmptyDatabaseFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DBFileName), nil, 0644); err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func(string) (*DB, error){"OpenReadOnly": OpenReadOnly, "Open": Open} {
		db, err := open(dir)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := count(t, db); n != 0 {
			t.Errorf("%s: count = %d, want 0", name, n)
		}
		db.Close()
	}
}

func TestDB_HasAndRecord(t *testing.T) {
	db := openDB(t, t.TempDir())
	const hash = "e3b0c44298fc1c14"

	if ok, err := has(db, hash); err != nil || ok {
		t.Fatalf("Has before Record = %v, %v; want false", ok, err)
	}
	if err := db.Record(hash, "a.jpg"); err != nil {
		t.Fatal(err)
	}
	if ok, err := has(db, hash); err != nil || !ok {
		t.Errorf("Has after Record = %v, %v; want true", ok, err)
	}
	// Recording the same hash again is harmless (INSERT OR IGNORE).
	if err := db.Record(hash, "b.jpg"); err != nil {
		t.Errorf("duplicate Record: %v", err)
	}
}

func TestDB_ClaimIsExclusive(t *testing.T) {
	db := openDB(t, t.TempDir())

	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := db.Claim("same"); err == nil && ok {
				winners.Add(1)
				db.Keep("same") // let the others stop waiting
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("%d goroutines claimed the same hash, want 1", winners.Load())
	}
}

func TestDB_ClaimWaitsForReleasedClaim(t *testing.T) {
	db := openDB(t, t.TempDir())
	if ok, _ := db.Claim("same"); !ok {
		t.Fatal("first claim failed")
	}
	got := make(chan bool)
	go func() {
		ok, _ := db.Claim("same")
		got <- ok
	}()
	select {
	case <-got:
		t.Fatal("second Claim returned while the first was in flight")
	case <-time.After(50 * time.Millisecond):
	}
	// The first importer failed: the waiting one must get to import the content.
	db.Release("same")
	if ok := <-got; !ok {
		t.Error("Claim after Release = false, want true")
	}
}

func TestOpenReadOnly_WritesNothing(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	db.Record("persisted", "a.jpg")
	db.Close()

	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := ro.Claim("persisted"); ok {
		t.Error("read-only DB does not see persisted hash")
	}
	ro.Record("new", "b.jpg")
	if ok, _ := ro.Claim("new"); ok {
		t.Error("read-only DB forgot an in-memory record")
	}
	ro.SetLibraryFiles(5)
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	if n := count(t, openDB(t, dir)); n != 1 {
		t.Errorf("read-only DB wrote records: count = %d, want 1", n)
	}

	missing := filepath.Join(t.TempDir(), "missing")
	ro, err = OpenReadOnly(missing)
	if err != nil {
		t.Fatal(err)
	}
	ro.Record("x", "x.jpg")
	if n := count(t, ro); n != 0 {
		t.Errorf("empty read-only DB count = %d", n)
	}
	ro.Close()
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("read-only open created the library folder: %v", err)
	}
}

func TestDB_LibraryFiles(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	if _, ok, _ := db.LibraryFiles(); ok {
		t.Error("new DB should not know its file count")
	}
	if err := db.SetLibraryFiles(42); err != nil {
		t.Fatal(err)
	}
	if n, ok, err := db.LibraryFiles(); n != 42 || !ok || err != nil {
		t.Errorf("LibraryFiles = %d, %v, %v; want 42", n, ok, err)
	}
}

func TestDB_ClaimSeesPersistedHashes(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	db.Record("persisted", "a.jpg")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openDB(t, dir)
	if ok, err := db2.Claim("persisted"); err != nil || ok {
		t.Errorf("Claim of a stored hash = %v, %v; want false", ok, err)
	}
}

func TestDB_RecordAfterCloseReturnsError(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := db.Record("abc", "a.jpg"); err == nil {
		t.Error("expected error recording into a closed DB")
	}
	if err := db.Close(); err != nil {
		t.Errorf("second Close should be a no-op, got %v", err)
	}
}

func TestDB_CloseFlushesAndReportsWriteErrors(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 1200 {
		if err := db.Record(fmt.Sprintf("hash%d", i), "f.jpg"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, db2); n != 1200 {
		t.Errorf("persisted %d records, want 1200", n)
	}

	// Break the table so the background writer fails; the failure must surface.
	if _, err := db2.sql.Exec("DROP TABLE processed_hashes"); err != nil {
		t.Fatal(err)
	}
	db2.Record("x", "x.jpg")
	if err := db2.Close(); err == nil {
		t.Error("Close should report the failed background write")
	}
}

func TestDB_PragmasApplyAtOddPaths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my photos #1 100%?")
	db := openDB(t, dir)
	for pragma, want := range map[string]string{
		"busy_timeout": "2000",
		"synchronous":  "1", // NORMAL
		"journal_mode": "wal",
		"locking_mode": "exclusive",
	} {
		var got string
		if err := db.sql.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", pragma, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, DBFileName)); err != nil {
		t.Errorf("db not created at expected path: %v", err)
	}
}

// TestHelperProcess is not a test. It is another PhotoSorter process using the library
// in LIBRARY_DIR, for the tests below: it records a hash, says so, and waits to be killed.
func TestHelperProcess(t *testing.T) {
	dir := os.Getenv("LIBRARY_DIR")
	if dir == "" {
		t.Skip("only runs as a helper")
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RecordFile("h1", FileState{Path: "2023/a.jpg", Size: 1, ModTime: 1}); err != nil {
		t.Fatal(err)
	}
	for n := 0; n == 0; n = count(t, db) { // wait for the background writer
	}
	fmt.Println("ready")
	time.Sleep(time.Minute) // not select {}, which Go ends as a deadlock
}

// startHelper runs TestHelperProcess on dir and returns once it has the library open
// and its record written. kill ends it the way a crash would.
func startHelper(t *testing.T, dir string) (kill func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "LIBRARY_DIR="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	kill = func() { once.Do(func() { cmd.Process.Kill(); cmd.Wait() }) }
	t.Cleanup(kill)
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("helper said %q, %v", line, err)
	}
	return kill
}

func TestOpen_OneProcessAtATime(t *testing.T) {
	dir := t.TempDir()
	kill := startHelper(t, dir)
	if db, err := Open(dir); !errors.Is(err, ErrInUse) {
		if err == nil {
			db.Close()
		}
		t.Fatalf("Open while another process has the library = %v, want ErrInUse", err)
	}

	// The lock must not outlive the process, however it ended, nor its records be lost.
	kill()
	db := openDB(t, dir)
	if n := count(t, db); n != 1 {
		t.Errorf("after the other process was killed: %d hashes, want 1", n)
	}
}

// What a killed run recorded is still only in SQLite's write-ahead log. A dry run has to
// see it, without touching the library.
func TestOpenReadOnly_AfterKilledRun(t *testing.T) {
	dir := t.TempDir()
	startHelper(t, dir)()
	before := dirSizes(t, dir)
	if before[DBFileName+walSuffix] == 0 {
		t.Fatalf("no write-ahead log to test with: %v", before)
	}

	t.Setenv("TMPDIR", t.TempDir())
	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := ro.Claim("h1"); ok || err != nil {
		t.Errorf("Claim of a hash in the log = %v, %v; want it recognised", ok, err)
	}
	if files, err := ro.Files(); len(files) != 1 || err != nil {
		t.Errorf("Files = %v, %v; want one", files, err)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	if after := dirSizes(t, dir); !maps.Equal(after, before) {
		t.Errorf("opening read-only changed the library: %v, want %v", after, before)
	}
	if left := dirSizes(t, os.TempDir()); len(left) != 0 {
		t.Errorf("left temporary files behind: %v", left)
	}
}

// dirSizes returns the size of every entry in dir.
func dirSizes(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	sizes := make(map[string]int64)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		sizes[e.Name()] = info.Size()
	}
	return sizes
}

func TestDB_PruneReadOnlyWritesNothing(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	db.Record("keep", "a.jpg")
	db.Record("stale", "b.jpg")
	db.Close()

	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	names, err := ro.Prune(map[string]struct{}{"keep": {}})
	if err != nil || len(names) != 1 || names[0] != "b.jpg" {
		t.Fatalf("Prune = %v, %v; want [b.jpg]", names, err)
	}
	if ok, _ := ro.Claim("stale"); !ok {
		t.Error("read-only DB still treats pruned hash as present")
	}
	if ok, _ := ro.Claim("keep"); ok {
		t.Error("read-only DB forgot a kept hash")
	}
	ro.Close()
	if n := count(t, openDB(t, dir)); n != 2 {
		t.Errorf("read-only prune changed the database: count = %d, want 2", n)
	}
}

func TestDB_SetFilename(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	if err := db.Record("h1", "a.jpg"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db = openDB(t, dir)
	if err := db.SetFilename("h1", "a_1.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetFilename("missing", "x.jpg"); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.sql.QueryRow("SELECT filename FROM processed_hashes WHERE hash = 'h1'").Scan(&name); err != nil || name != "a_1.jpg" {
		t.Errorf("filename = %q, %v; want a_1.jpg", name, err)
	}
	if n := count(t, db); n != 1 {
		t.Errorf("count = %d, want 1", n)
	}
}

// An import that follows a sync in the same run relies on seeing what the sync recorded.
func TestFiles_IncludesQueuedRecords(t *testing.T) {
	db := openDB(t, t.TempDir())
	const n = 3 * maxBatch
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("%d.jpg", i)
		if err := db.RecordFile(name, FileState{Path: name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetLibraryFiles(n); err != nil {
		t.Fatal(err)
	}
	files, complete, err := db.CompleteFiles()
	if err != nil || len(files) != n || !complete {
		t.Errorf("CompleteFiles = %d files, %v, %v; want all %d", len(files), complete, err, n)
	}
}

// A failed write must not leave Files waiting for records that will never be written.
func TestFiles_AfterFailedWrite(t *testing.T) {
	db := openDB(t, t.TempDir())
	if _, err := db.sql.Exec("DROP TABLE processed_hashes"); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordFile("h", FileState{Path: "a.jpg"}); err != nil {
		t.Fatal(err)
	}
	if files, err := db.Files(); err != nil || len(files) != 0 {
		t.Errorf("Files = %v, %v; want none", files, err)
	}
	if db.Err() == nil {
		t.Error("the write failure was lost")
	}
}
