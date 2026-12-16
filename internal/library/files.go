package library

import (
	"os"
	"path/filepath"
)

// FileState identifies one version of a file in the library: if a file at Path still
// has this Size and ModTime, its content is taken to be unchanged.
type FileState struct {
	Path    string // relative to the library root, slash-separated
	Size    int64
	ModTime int64 // Unix nanoseconds
}

// StatFile returns the FileState of the file at path, which is relPath relative to
// the library root.
func StatFile(path, relPath string) (FileState, error) {
	info, err := os.Stat(path)
	if err != nil {
		return FileState{}, err
	}
	return FileState{Path: filepath.ToSlash(relPath), Size: info.Size(), ModTime: info.ModTime().UnixNano()}, nil
}

// StoredFile is what the database knows about a file in the library.
type StoredFile struct {
	FileState
	Hash string
}

// Count returns the number of hashes committed to disk.
func (db *DB) Count() (int, error) {
	var n int
	err := db.sql.QueryRow("SELECT COUNT(*) FROM processed_hashes").Scan(&n)
	return n, err
}

// LibraryFiles returns how many media files the library held after the last sync or
// import. ok is false if that is unknown, as with databases from earlier versions.
func (db *DB) LibraryFiles() (n int, ok bool, err error) {
	err = db.sql.QueryRow("SELECT files FROM library_state WHERE id = 1").Scan(&n)
	if err != nil {
		// No row yet, or (read-only) no table yet: either way, unknown.
		return 0, false, nil
	}
	return n, true, nil
}

// SetLibraryFiles stores n as [DB.LibraryFiles]. It does nothing in a read-only database.
func (db *DB) SetLibraryFiles(n int) error {
	if db.readOnly {
		return nil
	}
	_, err := db.sql.Exec("INSERT OR REPLACE INTO library_state (id, files) VALUES (1, ?)", n)
	return err
}

// Files returns every file recorded with [DB.RecordFile], by path, including those just
// queued. A database from an earlier version has none.
func (db *DB) Files() (map[string]StoredFile, error) {
	db.waitWritten()
	files := make(map[string]StoredFile)
	rows, err := db.sql.Query("SELECT path, size, mtime, hash FROM library_files")
	if err != nil {
		// Read-only databases from earlier versions have no library_files table.
		if db.readOnly {
			return files, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f StoredFile
		if err := rows.Scan(&f.Path, &f.Size, &f.ModTime, &f.Hash); err != nil {
			return nil, err
		}
		files[f.Path] = f
	}
	return files, rows.Err()
}

// CompleteFiles is [DB.Files] for callers that need every file in the library to be in
// it. ok is false if some may be missing, because the database counts more files than
// it has paths for: earlier versions of PhotoSorter only recorded hashes.
func (db *DB) CompleteFiles() (files map[string]StoredFile, ok bool, err error) {
	if files, err = db.Files(); err != nil {
		return nil, false, err
	}
	counted, known, err := db.LibraryFiles()
	if err == nil && !known {
		counted, err = db.Count() // at least one file per hash
	}
	if err != nil {
		return nil, false, err
	}
	return files, len(files) >= counted, nil
}

// ForgetFiles removes the given paths from [DB.Files], for files no longer in the
// library. Their hashes stay recorded (see [DB.Prune]). It does nothing in a
// read-only database.
func (db *DB) ForgetFiles(paths []string) error {
	if db.readOnly || len(paths) == 0 {
		return nil
	}
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare("DELETE FROM library_files WHERE path = ?")
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, p := range paths {
		if _, err := stmt.Exec(p); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// MovePath updates [DB.Files] after the file or folder at from (relative to the
// library root) was renamed to to, so files moved without being changed are still
// recognised as unchanged. It does nothing in a read-only database.
func (db *DB) MovePath(from, to string) error {
	if db.readOnly {
		return nil
	}
	from, to = filepath.ToSlash(from), filepath.ToSlash(to)
	_, err := db.sql.Exec(`UPDATE OR REPLACE library_files SET path = ?2 || substr(path, length(?1) + 1)
		WHERE path = ?1 OR substr(path, 1, length(?1) + 1) = ?1 || '/'`, from, to)
	return err
}

// SetFilename changes the file name hash is recorded under, for when a file in the
// library is renamed. It does nothing if hash is not recorded, or in a read-only
// database. Records still queued are not affected.
func (db *DB) SetFilename(hash, name string) error {
	if db.readOnly {
		return nil
	}
	_, err := db.sql.Exec("UPDATE processed_hashes SET filename = ? WHERE hash = ?", name, hash)
	return err
}

// Prune forgets every recorded hash not in keep, so content that has left the library
// can be imported again. It returns the file names the removed hashes were recorded
// under. Records still queued are not affected; callers should only queue hashes that
// are in keep. In a read-only database nothing is removed from disk, but the names are
// still returned and the hashes are forgotten for the rest of the run.
func (db *DB) Prune(keep map[string]struct{}) ([]string, error) {
	rows, err := db.sql.Query("SELECT hash, COALESCE(filename, '') FROM processed_hashes")
	if err != nil {
		return nil, err
	}
	var stale, names []string
	for rows.Next() {
		var hash, name string
		if err := rows.Scan(&hash, &name); err != nil {
			rows.Close()
			return nil, err
		}
		if _, ok := keep[hash]; !ok {
			stale = append(stale, hash)
			names = append(names, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(stale) == 0 {
		return nil, nil
	}

	if !db.readOnly {
		tx, err := db.sql.Begin()
		if err != nil {
			return nil, err
		}
		stmt, err := tx.Prepare("DELETE FROM processed_hashes WHERE hash = ?")
		if err != nil {
			tx.Rollback()
			return nil, err
		}
		defer stmt.Close()
		for _, hash := range stale {
			if _, err := stmt.Exec(hash); err != nil {
				tx.Rollback()
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	for _, hash := range stale {
		if db.readOnly {
			db.pruned.Store(hash, true)
		}
		db.settle(hash, false)
	}
	return names, nil
}
