package media

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"time"
)

// EXIF data is a small TIFF file: a header giving the byte order and the offset of
// the first directory (IFD0), whose entries are 12-byte tags. Capture details live in
// a second directory that IFD0 points to. A JPEG carries it in an APP1 segment, a HEIC
// in an item (see heifEXIF), and a TIFF image is one itself.
//
// Only the date tags are read here, and everything else in those directories is
// stepped over. Real files often have a damaged or unusual tag somewhere, such as a
// maker note or a thumbnail directory, and that must not cost the photo its date. At
// most two directories are visited, so no arrangement of offsets can loop.

// exifReadLimit bounds how much of a JPEG or HEIF file is searched for EXIF data. The
// header sits at the start of the file, so this is plenty and keeps large files cheap.
const exifReadLimit = 256 << 10

// TIFF tags used to date a photo.
const (
	tagDateTime           = 0x0132 // in IFD0: when the file was last changed
	tagExifIFD            = 0x8769 // in IFD0: offset of the Exif directory
	tagDateTimeOriginal   = 0x9003 // in the Exif directory: when the photo was taken
	tagOffsetTime         = 0x9010 // UTC offset of DateTime
	tagOffsetTimeOriginal = 0x9011 // UTC offset of DateTimeOriginal
)

// tiffASCII is the TIFF field type of text values.
const tiffASCII = 2

// maxEXIFText is the longest text value read. Dates take 20 bytes and offsets 7.
const maxEXIFText = 64

var errNoEXIF = errors.New("no EXIF data")

// EXIFDate returns the DateTimeOriginal (or, without one, DateTime) recorded in r's
// EXIF data. r is a whole JPEG, TIFF or HEIF (HEIC) file, read from its start; the
// format is detected from its content.
//
// EXIF stores a wall-clock time. The returned time carries that wall clock as-is, so
// formatting it gives the date the camera showed, whatever zone the importer runs in.
// It is in the UTC offset the camera recorded if there is one, and in time.Local
// otherwise (see [EXIFHasZone]).
//
// A TIFF's directory may be anywhere in the file, often at the end. It is always found
// if r is an [io.ReaderAt]; otherwise only the start of the file is searched.
func EXIFDate(r io.Reader) (time.Time, bool) {
	br := bufio.NewReader(io.LimitReader(r, exifReadLimit))
	head, _ := br.Peek(8)

	var tiff io.ReaderAt
	switch {
	case isHEIF(head):
		// The meta box sits near the start; read up to the limit so it can be parsed whole.
		start, err := io.ReadAll(br)
		if err != nil {
			return time.Time{}, false
		}
		data, err := heifEXIF(start, r)
		if err != nil {
			return time.Time{}, false
		}
		tiff = bytes.NewReader(data)
	case isTIFF(head):
		if at, ok := r.(io.ReaderAt); ok {
			tiff = at
			break
		}
		start, err := io.ReadAll(br)
		if err != nil {
			return time.Time{}, false
		}
		tiff = bytes.NewReader(start)
	default:
		data, err := jpegEXIF(br)
		if err != nil {
			return time.Time{}, false
		}
		tiff = bytes.NewReader(data)
	}
	return tiffDate(tiff)
}

// EXIFHasZone reports whether t, from [EXIFDate], is in the UTC offset the camera
// recorded. Otherwise only its wall clock is known.
func EXIFHasZone(t time.Time) bool { return t.Location() != time.Local }

func isTIFF(head []byte) bool {
	return bytes.HasPrefix(head, []byte("II*\x00")) || bytes.HasPrefix(head, []byte("MM\x00*"))
}

// jpegEXIF returns the TIFF-format EXIF data of the JPEG in r. Other APP1 segments,
// such as XMP, may come before it.
func jpegEXIF(r *bufio.Reader) ([]byte, error) {
	var soi [2]byte
	if _, err := io.ReadFull(r, soi[:]); err != nil {
		return nil, err
	}
	if soi != [2]byte{0xFF, 0xD8} {
		return nil, errNoEXIF
	}
	for {
		marker, err := nextMarker(r)
		if err != nil {
			return nil, err
		}
		if marker == 0xDA || marker == 0xD9 { // image data or the end: no more headers
			return nil, errNoEXIF
		}
		var size [2]byte
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint16(size[:])) - 2 // the size includes itself
		if n < 0 {
			return nil, errNoEXIF
		}
		const intro = "Exif\x00\x00"
		if marker == 0xE1 && n > len(intro) {
			if id, _ := r.Peek(len(intro)); string(id) == intro {
				// A file cut short may still hold the directories, which come first.
				data, err := io.ReadAll(io.LimitReader(r, int64(n)))
				if err != nil || len(data) < len(intro) {
					return nil, errNoEXIF
				}
				return data[len(intro):], nil
			}
		}
		if _, err := r.Discard(n); err != nil {
			return nil, err
		}
	}
}

// nextMarker reads up to and including the next JPEG segment marker.
func nextMarker(r *bufio.Reader) (byte, error) {
	var prev byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		if prev == 0xFF && b != 0xFF { // 0xFF may be repeated as padding
			return b, nil
		}
		prev = b
	}
}

// tiffDate returns the capture date in the TIFF structure r.
func tiffDate(r io.ReaderAt) (time.Time, bool) {
	var head [8]byte
	if _, err := r.ReadAt(head[:], 0); err != nil {
		return time.Time{}, false
	}
	t := tiffReader{r: r}
	switch string(head[:4]) {
	case "II*\x00":
		t.order = binary.LittleEndian
	case "MM\x00*":
		t.order = binary.BigEndian
	default:
		return time.Time{}, false
	}

	main := t.directory(t.order.Uint32(head[4:]))
	var exif map[uint16]tiffEntry
	if ptr, ok := main[tagExifIFD]; ok {
		exif = t.directory(ptr.value)
	}
	// Some writers put everything in IFD0.
	for _, dir := range []map[uint16]tiffEntry{exif, main} {
		if e, ok := dir[tagDateTimeOriginal]; ok {
			return parseEXIFDate(t.text(e), t.text(dir[tagOffsetTimeOriginal]))
		}
	}
	return parseEXIFDate(t.text(main[tagDateTime]), t.text(exif[tagOffsetTime]))
}

// tiffReader reads directories and values from a TIFF structure.
type tiffReader struct {
	r     io.ReaderAt
	order binary.ByteOrder
}

// tiffEntry is one directory entry. value is the entry's last field: the value itself
// if it fits in 4 bytes (raw), and otherwise its offset.
type tiffEntry struct {
	typ   uint16
	count uint32
	raw   [4]byte
	value uint32
}

// directory returns the entries of the directory at offset, by tag; the first of any
// repeated tag wins. A directory that is cut short gives the entries that are there.
func (t tiffReader) directory(offset uint32) map[uint16]tiffEntry {
	var count [2]byte
	if _, err := t.r.ReadAt(count[:], int64(offset)); err != nil {
		return nil
	}
	const entrySize = 12
	b := make([]byte, int(t.order.Uint16(count[:]))*entrySize)
	n, _ := t.r.ReadAt(b, int64(offset)+2)

	entries := make(map[uint16]tiffEntry)
	for b = b[:n]; len(b) >= entrySize; b = b[entrySize:] {
		tag := t.order.Uint16(b)
		if _, dup := entries[tag]; dup {
			continue
		}
		entries[tag] = tiffEntry{
			typ:   t.order.Uint16(b[2:]),
			count: t.order.Uint32(b[4:]),
			raw:   [4]byte(b[8:12]),
			value: t.order.Uint32(b[8:]),
		}
	}
	return entries
}

// text returns e's value up to its first NUL, or "" if it isn't readable text.
func (t tiffReader) text(e tiffEntry) string {
	if e.typ != tiffASCII || e.count == 0 {
		return ""
	}
	b := make([]byte, min(e.count, maxEXIFText))
	if e.count <= uint32(len(e.raw)) {
		copy(b, e.raw[:])
	} else {
		n, _ := t.r.ReadAt(b, int64(e.value))
		b = b[:n]
	}
	b, _, _ = bytes.Cut(b, []byte{0})
	return strings.TrimSpace(string(b))
}

// parseEXIFDate parses an EXIF date and the UTC offset recorded for it, "" for none. It
// reports false for the blank and all-zero dates cameras write when their clock isn't
// set.
func parseEXIFDate(date, offset string) (time.Time, bool) {
	loc := time.Local
	if o, err := time.Parse("-07:00", offset); err == nil {
		_, secs := o.Zone()
		loc = time.FixedZone("", secs)
	}
	t, err := time.ParseInLocation("2006:01:02 15:04:05", date, loc)
	if err != nil || t.Year() < minPhotoYear {
		return time.Time{}, false
	}
	return t, true
}

// minPhotoYear is the earliest plausible capture year, that of the first photograph.
const minPhotoYear = 1826
