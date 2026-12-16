package library

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/glebarez/go-sqlite" // also registers the pure-Go "sqlite" driver
)

// DBFileName is the cache file PhotoSorter keeps at the root of the library.
const DBFileName = ".photosorter_cache.db"

const (
	// writeQueueSize is how many records may wait for the background writer before
	// Record blocks.
	writeQueueSize = 1000

	// maxBatch is the most records written in one transaction.
	maxBatch = 500
)

var errClosed = errors.New("library database is closed")

// ErrInUse is returned by [Open] when another PhotoSorter process has the library open.
var ErrInUse = errors.New("another PhotoSorter run is using this library")

// DB records the content hash of every file in the library, so content that is
// already present is never imported again.
//
// It also remembers how many media files the library held after the last sync or
// import ([DB.LibraryFiles]), so files added by other means can be noticed, and the
// path, size and modification time of each file it hashed ([DB.Files]), so a later
// [Sync] only hashes files that are new or changed.
//
// Lookups are served from an in-memory set backed by SQLite. Writes are queued and
// committed in batches by a background goroutine; [DB.Close] flushes the queue. If a
// background write fails, the error is kept, [DB.Err] reports it, and further
// [DB.Record] calls fail, so callers can stop instead of importing files that would
// not be remembered.
//
// All methods are safe for concurrent use.
type DB struct {
	sql        *sql.DB
	existsStmt *sql.Stmt
	insertStmt *sql.Stmt
	fileStmt   *sql.Stmt // nil in a read-only database

	// known holds every hash seen this run. The value is true once the hash is recorded,
	// kept or confirmed in SQLite, or a *claim while a worker is still importing it.
	known sync.Map

	// readOnly keeps records in memory only (see [OpenReadOnly]).
	readOnly bool

	// pruned holds hashes [DB.Prune] removed from a read-only database, which are
	// still on disk but must be treated as absent.
	pruned sync.Map

	queue      chan record
	writerDone chan struct{}

	// mu guards closed so Record can never send on a closed channel.
	mu     sync.RWMutex
	closed bool

	// err holds the first background write failure.
	errMu sync.Mutex
	err   error

	// snapshot is the temporary folder holding the copy a read-only database was opened
	// from, or "" (see [OpenReadOnly]).
	snapshot string
}

type record struct {
	hash     string
	filename string
	file     *FileState // also stored in library_files if set

	// written, if set, makes this a marker rather than a record: it is closed once
	// everything queued before it has been written (see waitWritten).
	written chan struct{}
}

// Open opens (creating if needed) the database in the library folder dir. dir itself
// is created if it does not exist.
//
// Only one process can have a library open at a time, until it calls [DB.Close] or
// exits, however it exits. For any other, Open fails with [ErrInUse]. Two runs at once
// would each import what the other is importing, and clear each other's unfinished copies.
func Open(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	db, err := open(sqliteDSN(filepath.Join(dir, DBFileName)), false, true)
	if isBusy(err) {
		return nil, ErrInUse
	}
	return db, err
}

// OpenReadOnly opens the database in the library folder dir without writing anything
// to the library, for dry runs. Records are kept in memory for the rest of the run
// only. A missing database (or library folder) behaves as an empty one.
func OpenReadOnly(dir string) (*DB, error) {
	empty := func() (*DB, error) { return open("file::memory:", true, true) }
	path := filepath.Join(dir, DBFileName)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return empty()
	} else if err != nil {
		return nil, err
	}

	// A run that was killed, or is still going, leaves records in the write-ahead log that
	// aren't in the main file yet. Reading the log means writing next to it, so that is
	// done on a copy. Otherwise, immutable=1 reads the file without locks, journals or a
	// shared-memory file.
	var snapshot string
	dsn := "file:" + escapePath(path) + "?immutable=1"
	if info, err := os.Stat(path + walSuffix); err == nil && info.Size() > 0 {
		if snapshot, err = snapshotDB(path); err != nil {
			return nil, err
		}
		dsn = "file:" + escapePath(filepath.Join(snapshot, DBFileName))
	}
	db, err := open(dsn, true, false)
	if err != nil {
		os.RemoveAll(snapshot)
		return nil, err
	}
	db.snapshot = snapshot

	// The driver reads nothing until the first query, so a damaged file would only show
	// up later. A run killed while creating the database leaves one without tables.
	var tables int
	err = db.sql.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'processed_hashes'").Scan(&tables)
	if err != nil || tables == 0 {
		db.Close()
		if err != nil {
			return nil, err
		}
		return empty()
	}
	return db, nil
}

// walSuffix names SQLite's write-ahead log, which sits next to the database.
const walSuffix = "-wal"

// snapshotDB copies the database at path, with its write-ahead log, into a new
// temporary folder and returns that folder.
func snapshotDB(path string) (dir string, err error) {
	dir, err = os.MkdirTemp("", "photosorter-*")
	if err != nil {
		return "", err
	}
	for _, suffix := range []string{"", walSuffix} {
		data, err := os.ReadFile(path + suffix)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, DBFileName+suffix), data, 0600)
		}
		if err != nil {
			os.RemoveAll(dir)
			return "", err
		}
	}
	return dir, nil
}

func open(dsn string, readOnly, createSchema bool) (db *DB, err error) {
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// The exclusive lock (see sqliteDSN) belongs to one connection and shuts out any other,
	// and every connection to :memory: would get its own empty database.
	sqlDB.SetMaxOpenConns(1)
	opened := &DB{sql: sqlDB, readOnly: readOnly}
	db = opened
	defer func() {
		if err != nil {
			opened.closeSQL()
		}
	}()

	// The schema is shared with earlier versions of PhotoSorter; keep it compatible.
	// library_state and library_files are newer, so they may be missing from a database
	// opened read-only.
	if createSchema {
		if _, err = sqlDB.Exec(`
			CREATE TABLE IF NOT EXISTS processed_hashes (
				hash TEXT PRIMARY KEY,
				filename TEXT,
				processed_at DATETIME DEFAULT CURRENT_TIMESTAMP
			);
			CREATE TABLE IF NOT EXISTS library_state (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				files INTEGER NOT NULL
			);
			CREATE TABLE IF NOT EXISTS library_files (
				path TEXT PRIMARY KEY,
				size INTEGER NOT NULL,
				mtime INTEGER NOT NULL,
				hash TEXT NOT NULL
			)`); err != nil {
			return nil, err
		}
	}
	if db.existsStmt, err = sqlDB.Prepare("SELECT 1 FROM processed_hashes WHERE hash = ?"); err != nil {
		return nil, err
	}
	if db.insertStmt, err = sqlDB.Prepare("INSERT OR IGNORE INTO processed_hashes (hash, filename) VALUES (?, ?)"); err != nil {
		return nil, err
	}
	if !readOnly {
		if db.fileStmt, err = sqlDB.Prepare("INSERT OR REPLACE INTO library_files (path, size, mtime, hash) VALUES (?, ?, ?, ?)"); err != nil {
			return nil, err
		}
	}

	db.queue = make(chan record, writeQueueSize)
	db.writerDone = make(chan struct{})
	go db.writer()
	return db, nil
}

// sqliteDSN builds the URI for a writable database.
//
// The exclusive locking mode is what keeps a second run out (see [Open]). It has to be
// set before the journal mode, so that SQLite never makes the shared-memory file that
// would let others in. That also lets the write-ahead log work on network drives. The
// busy timeout covers another run that is just finishing.
func sqliteDSN(path string) string {
	return "file:" + escapePath(path) +
		"?_pragma=busy_timeout(2000)&_pragma=locking_mode(EXCLUSIVE)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
}

// isBusy reports whether err is SQLite failing to lock the database.
func isBusy(err error) bool {
	const sqliteBusy = 5 // SQLITE_BUSY; the bits above the low byte only add detail
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xFF == sqliteBusy
}

// escapePath escapes the characters that are special in an SQLite URI.
func escapePath(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// Record queues hash (with the file name it was stored under) for writing, ending any
// claim on it. It fails if the database is closed or an earlier background write
// failed. In a read-only database the record is kept in memory only.
func (db *DB) Record(hash, filename string) error {
	return db.record(record{hash: hash, filename: filename})
}

// RecordFile is [DB.Record] for a file now in the library at f.Path, which is also
// remembered in [DB.Files] so [Sync] can skip it while it is unchanged.
func (db *DB) RecordFile(hash string, f FileState) error {
	return db.record(record{hash: hash, filename: filepath.Base(filepath.FromSlash(f.Path)), file: &f})
}

func (db *DB) record(r record) error {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return errClosed
	}
	if err := db.Err(); err != nil {
		return err
	}
	db.settle(r.hash, true)
	if !db.readOnly {
		db.queue <- r
	}
	return nil
}

// waitWritten returns once everything recorded so far is written, or has failed to be
// (see [DB.Err]), so that a query sees it.
func (db *DB) waitWritten() {
	db.mu.RLock()
	if db.closed || db.readOnly {
		db.mu.RUnlock()
		return
	}
	written := make(chan struct{})
	db.queue <- record{written: written}
	db.mu.RUnlock()
	<-written
}

// Err returns the first background write error, if any.
func (db *DB) Err() error {
	db.errMu.Lock()
	defer db.errMu.Unlock()
	return db.err
}

func (db *DB) setErr(err error) {
	db.errMu.Lock()
	defer db.errMu.Unlock()
	if db.err == nil {
		db.err = err
	}
}

// Close flushes queued records and closes the database. It returns the first write
// error seen, so callers learn if any record failed to persist. Calling it more than
// once is safe.
func (db *DB) Close() error {
	db.mu.Lock()
	if !db.closed {
		db.closed = true
		close(db.queue)
	}
	db.mu.Unlock()
	<-db.writerDone

	closeErr := db.closeSQL()
	if err := db.Err(); err != nil {
		return err
	}
	return closeErr
}

func (db *DB) closeSQL() error {
	if db.existsStmt != nil {
		db.existsStmt.Close()
	}
	if db.insertStmt != nil {
		db.insertStmt.Close()
	}
	if db.fileStmt != nil {
		db.fileStmt.Close()
	}
	err := db.sql.Close()
	if db.snapshot != "" {
		os.RemoveAll(db.snapshot)
	}
	return err
}

// writer drains the queue, committing whatever has accumulated (up to maxBatch) in
// one transaction.
func (db *DB) writer() {
	defer close(db.writerDone)
	for first := range db.queue {
		batch := []record{first}
	fill:
		for len(batch) < maxBatch {
			select {
			case r, ok := <-db.queue:
				if !ok {
					break fill
				}
				batch = append(batch, r)
			default:
				break fill
			}
		}
		db.flush(batch)
		for _, r := range batch {
			if r.written != nil {
				close(r.written)
			}
		}
	}
}

// flush writes one batch in a single transaction. Failures are recorded rather than
// dropped; the writer keeps draining so producers never block on a dead writer.
func (db *DB) flush(batch []record) {
	if db.Err() != nil {
		return
	}
	tx, err := db.sql.Begin()
	if err != nil {
		db.setErr(err)
		return
	}
	stmt := tx.Stmt(db.insertStmt)
	defer stmt.Close()
	fileStmt := tx.Stmt(db.fileStmt)
	defer fileStmt.Close()
	for _, r := range batch {
		if r.written != nil {
			continue
		}
		_, err := stmt.Exec(r.hash, r.filename)
		if err == nil && r.file != nil {
			_, err = fileStmt.Exec(r.file.Path, r.file.Size, r.file.ModTime, r.hash)
		}
		if err != nil {
			tx.Rollback()
			db.setErr(err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		db.setErr(err)
	}
}
