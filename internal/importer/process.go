package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"photosorter/internal/library"
	"photosorter/internal/media"
	"photosorter/internal/source"
	"photosorter/internal/takeout"
	"photosorter/internal/xmp"
)

// outcome is what happened to a file that was processed without error.
type outcome int

const (
	imported outcome = iota
	duplicate
	shortVideo
)

// result describes one processed file. date and dest are set only when imported.
type result struct {
	outcome outcome
	date    dated
	dest    string // path relative to the library

	// xmp is the XMP sidecar written next to dest, relative to the library, or ""
	// for none. xmpErr is why writing one failed; the file is still imported.
	xmp    string
	xmpErr error

	// mtimeErr is why the copy's modification time could not be set to its date; the
	// file is still imported.
	mtimeErr error
}

// importFile runs the per-file pipeline described in the package documentation.
func (im *Importer) importFile(ctx context.Context, f source.File) (result, error) {
	// 1. Read and hash the content, keeping it at hand for the steps below.
	c, err := im.read(ctx, f)
	if err != nil {
		return result{}, err
	}
	defer im.discard(c)

	// 2. Claim the hash so concurrent workers can't both import identical content.
	hash := c.hash
	claimed, err := im.db.Claim(hash)
	if err != nil {
		return result{}, err
	}
	if !claimed {
		return result{outcome: duplicate}, nil
	}
	keepClaim := false
	defer func() {
		if !keepClaim {
			im.db.Release(hash)
		}
	}()

	// New content that isn't in memory is dated from its temp copy.
	if !im.opts.DryRun && c.buf == nil {
		if err := im.stage(ctx, c); err != nil {
			return result{}, err
		}
		if c.hash != hash {
			return result{}, errors.New("the file changed while it was being read")
		}
	}

	// 3. Skip motion-photo clips and other very short videos. They are not recorded, so
	// a later run with a lower threshold can still import them.
	movie := readMovie(c)
	if im.isShortVideo(movie) {
		return result{outcome: shortVideo}, nil
	}

	// 4 & 5. Date the file and choose its folder.
	meta := sync.OnceValue(func() takeout.Metadata { return readSidecar(c) })
	date := im.dateFile(c, movie, meta)
	dir := im.opts.Layout.Dir(f.Name(), date.t, date.prec, date.src)
	rel := filepath.Join(dir, fileName(f.Name()))
	var fields xmp.Fields
	if !im.opts.NoXMP && date.fromSidecar() {
		fields = xmpFields(meta(), date)
	}

	if im.opts.DryRun {
		keepClaim = true
		im.db.Keep(hash) // so identical files later in the run count as duplicates
		res := result{outcome: imported, date: date, dest: rel}
		if !fields.Empty() {
			res.xmp = xmp.SidecarPath(rel)
		}
		return res, nil
	}

	// 6. Put the copy under a free name, date its modification time, then record the hash.
	if err := im.stage(ctx, c); err != nil {
		return result{}, err
	}
	if err := os.MkdirAll(filepath.Join(im.opts.Library, dir), 0755); err != nil {
		return result{}, err
	}
	written, err := library.PlaceFile(c.temp, filepath.Join(im.opts.Library, rel))
	if err != nil {
		return result{}, err
	}
	rel, _ = filepath.Rel(im.opts.Library, written)
	res := result{outcome: imported, date: date, dest: rel}
	// Before StatFile, so the recorded modification time is the one the file keeps.
	res.mtimeErr = setModTime(written, date, im.opts.Location)

	// Remember where the file went, so a later sync needn't hash it again.
	if state, statErr := library.StatFile(written, rel); statErr == nil {
		err = im.db.RecordFile(hash, state)
	} else {
		err = im.db.Record(hash, filepath.Base(written))
	}
	if err != nil {
		return result{}, err
	}
	keepClaim = true

	// 7. Carry the sidecar's metadata over, if the date came from it.
	if !fields.Empty() {
		if sc, err := im.writeSidecar(written, fields); err != nil {
			res.xmpErr = err
		} else {
			res.xmp, _ = filepath.Rel(im.opts.Library, sc)
		}
	}
	return res, nil
}

// readMovie returns f's MP4/QuickTime movie header, or nil if f is not such a video or
// the header can't be read. It is read once and used for both the short-video check
// and the date.
func readMovie(f source.File) *media.MovieHeader {
	if !media.IsMP4(f.Name()) {
		return nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil
	}
	defer rc.Close()
	h, err := media.ReadMovieHeader(rc)
	if err != nil {
		return nil
	}
	return &h
}

// isShortVideo reports whether movie is no longer than the configured threshold.
// Videos whose duration can't be read are never considered short.
func (im *Importer) isShortVideo(movie *media.MovieHeader) bool {
	if im.opts.SkipVideosUpTo <= 0 || movie == nil {
		return false
	}
	d, err := movie.Duration()
	return err == nil && d > 0 && d <= im.opts.SkipVideosUpTo
}
