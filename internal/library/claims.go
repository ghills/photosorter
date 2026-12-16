package library

import (
	"database/sql"
	"errors"
)

// claim is an in-flight import of a hash. done is closed once the claim is recorded,
// kept or released.
type claim struct{ done chan struct{} }

// Claim atomically reserves hash for the caller. It returns true only for the first
// caller to claim a hash that is not already recorded, so concurrent workers holding
// identical content cannot both import it. If another caller holds the claim, Claim
// waits for its outcome: false if it was recorded or kept, otherwise the claim is
// tried again. A successful claim must be followed by [DB.Record] or [DB.Keep] (on
// success) or [DB.Release] (on failure).
func (db *DB) Claim(hash string) (bool, error) {
	for {
		c := &claim{done: make(chan struct{})}
		v, loaded := db.known.LoadOrStore(hash, c)
		if !loaded {
			found, err := db.inSQL(hash)
			switch {
			case err != nil:
				db.known.Delete(hash)
			case found:
				// Already persisted: cache it so later lookups short-circuit.
				db.known.Store(hash, true)
			}
			if err != nil || found {
				close(c.done)
				return false, err
			}
			return true, nil
		}
		other, pending := v.(*claim)
		if !pending {
			return false, nil
		}
		<-other.done
	}
}

// Keep marks a claimed hash as present for the rest of this run without recording it.
func (db *DB) Keep(hash string) {
	db.settle(hash, true)
}

// Release drops a claim that was not followed by Record or Keep, so a caller waiting
// in Claim can import the same content instead.
func (db *DB) Release(hash string) {
	db.settle(hash, false)
}

// settle ends any in-flight claim on hash, leaving the hash known or forgotten.
func (db *DB) settle(hash string, known bool) {
	var prev any
	if known {
		prev, _ = db.known.Swap(hash, true)
	} else {
		prev, _ = db.known.LoadAndDelete(hash)
	}
	if c, ok := prev.(*claim); ok {
		close(c.done)
	}
}

func (db *DB) inSQL(hash string) (bool, error) {
	if _, ok := db.pruned.Load(hash); ok {
		return false, nil
	}
	var one int
	err := db.existsStmt.QueryRow(hash).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
