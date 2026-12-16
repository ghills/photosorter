package media

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"time"

	"photosorter/internal/media/mediatest"
)

// tag is a TIFF directory entry whose value fits in the entry itself.
type tag struct {
	id, typ uint16
	count   uint32
	value   uint32
}

const testDate = "2019:07:04 12:30:45"

// tiffData builds a TIFF whose IFD0 holds a DateTime of testDate after the given
// entries. The directory starts after pad bytes, and is followed by next as the offset
// of another one.
func tiffData(order binary.AppendByteOrder, pad int, next uint32, entries ...tag) []byte {
	out := []byte("MM\x00*")
	if order.String() == binary.LittleEndian.String() {
		out = []byte("II*\x00")
	}
	out = order.AppendUint32(out, uint32(8+pad))
	out = append(out, make([]byte, pad)...)
	n := len(entries) + 1
	dateAt := len(out) + 2 + 12*n + 4
	out = order.AppendUint16(out, uint16(n))
	for _, e := range append(entries, tag{tagDateTime, tiffASCII, uint32(len(testDate) + 1), uint32(dateAt)}) {
		out = order.AppendUint16(out, e.id)
		out = order.AppendUint16(out, e.typ)
		out = order.AppendUint32(out, e.count)
		out = order.AppendUint32(out, e.value)
	}
	out = order.AppendUint32(out, next)
	return append(out, testDate+"\x00"...)
}

// jpegData builds a JPEG with the given APP1 segments.
func jpegData(segments ...[]byte) []byte {
	out := []byte{0xFF, 0xD8}
	for _, s := range segments {
		out = append(out, 0xFF, 0xE1)
		out = binary.BigEndian.AppendUint16(out, uint16(2+len(s)))
		out = append(out, s...)
	}
	return append(out, 0xFF, 0xDA, 0, 2, 0xFF, 0xD9)
}

func exifSegment(tiff []byte) []byte { return append([]byte("Exif\x00\x00"), tiff...) }

func TestEXIFDate_SurvivesDamage(t *testing.T) {
	be, le := binary.BigEndian, binary.LittleEndian
	plain := tiffData(be, 0, 0)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"big-endian JPEG", jpegData(exifSegment(plain))},
		{"little-endian JPEG", jpegData(exifSegment(tiffData(le, 0, 0)))},
		{"TIFF", plain},
		{"XMP segment first", jpegData([]byte("http://ns.adobe.com/xap/1.0/\x00<x/>"), exifSegment(plain))},
		{"padding before the marker", bytes.Replace(jpegData(exifSegment(plain)), []byte{0xFF, 0xE1}, []byte{0xFF, 0xFF, 0xFF, 0xE1}, 1)},

		// Damage elsewhere in the directories must not cost the photo its date.
		{"empty tag", jpegData(exifSegment(tiffData(be, 0, 0, tag{0x010E, tiffASCII, 0, 0})))},
		{"tag of an unknown type", jpegData(exifSegment(tiffData(be, 0, 0, tag{0xC4A5, 99, 1, 0})))},
		{"value outside the data", jpegData(exifSegment(tiffData(be, 0, 0, tag{0x010F, tiffASCII, 1 << 30, 1 << 31})))},
		{"bad thumbnail directory", jpegData(exifSegment(tiffData(be, 0, 0x00FFFFFF)))},
		{"directory that is its own thumbnail", jpegData(exifSegment(tiffData(be, 0, 8)))},
		{"bad Exif directory", jpegData(exifSegment(tiffData(be, 0, 0, tag{tagExifIFD, 4, 1, 0x00FFFFFF})))},
		{"Exif directory pointing back", jpegData(exifSegment(tiffData(be, 0, 0, tag{tagExifIFD, 4, 1, 8})))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := EXIFDate(bytes.NewReader(tc.data))
			if !ok || got.Format("2006:01:02 15:04:05") != testDate {
				t.Errorf("EXIFDate = %v, %v; want %s", got, ok, testDate)
			}
			if EXIFHasZone(got) {
				t.Error("a date without an offset should have no zone")
			}
		})
	}
}

// Scanners and image editors write a TIFF's directory after its pixels.
func TestEXIFDate_TIFFDirectoryAtEnd(t *testing.T) {
	data := tiffData(binary.LittleEndian, 2*exifReadLimit, 0)
	if got, ok := EXIFDate(bytes.NewReader(data)); !ok || got.Format("2006:01:02 15:04:05") != testDate {
		t.Errorf("EXIFDate = %v, %v; want %s", got, ok, testDate)
	}
	// Without random access, only the start of the file is looked at.
	if _, ok := EXIFDate(struct{ io.Reader }{bytes.NewReader(data)}); ok {
		t.Error("found a date beyond the read limit")
	}
}

func TestEXIFDate_None(t *testing.T) {
	blank := func(date string) []byte {
		return bytes.Replace(jpegData(exifSegment(tiffData(binary.BigEndian, 0, 0))), []byte(testDate), []byte(date), 1)
	}
	for name, data := range map[string][]byte{
		"empty":         nil,
		"not an image":  []byte("not a jpeg"),
		"JPEG, no EXIF": jpegData([]byte("http://ns.adobe.com/xap/1.0/\x00<x/>")),
		"clock not set": blank("0000:00:00 00:00:00"),
		"blank date":    blank("    :  :     :  :  "),
		"absurd year":   blank("0001:01:01 00:00:00"),
	} {
		if got, ok := EXIFDate(bytes.NewReader(data)); ok {
			t.Errorf("%s: unexpected date %v", name, got)
		}
	}
}

// Newer cameras record the UTC offset of their clock, which makes the date an instant.
func TestEXIFDate_RecordedOffset(t *testing.T) {
	// "+09:00" needs 7 bytes, so it lives right after the date at the end of the data.
	entry := tag{tagOffsetTime, tiffASCII, 7, 0}
	exifDir := func(at uint32) []byte {
		entry.value = at + 2 + 12 + 4
		out := binary.BigEndian.AppendUint16(nil, 1)
		out = binary.BigEndian.AppendUint16(out, entry.id)
		out = binary.BigEndian.AppendUint16(out, entry.typ)
		out = binary.BigEndian.AppendUint32(out, entry.count)
		out = binary.BigEndian.AppendUint32(out, entry.value)
		out = binary.BigEndian.AppendUint32(out, 0)
		return append(out, "+09:00\x00"...)
	}
	size := uint32(len(tiffData(binary.BigEndian, 0, 0, tag{})))
	data := tiffData(binary.BigEndian, 0, 0, tag{tagExifIFD, 4, 1, size})
	data = append(data, exifDir(size)...)

	got, ok := EXIFDate(bytes.NewReader(data))
	want := time.Date(2019, 7, 4, 3, 30, 45, 0, time.UTC)
	if !ok || !got.Equal(want) || !EXIFHasZone(got) {
		t.Errorf("EXIFDate = %v, %v; want %v with a zone", got, ok, want)
	}
	if got.Format("2006:01:02 15:04:05") != testDate {
		t.Errorf("wall clock = %v, want %s", got, testDate)
	}
}

// FuzzEXIFDate checks that no input makes the parser panic, hang or read without bound.
func FuzzEXIFDate(f *testing.F) {
	taken := time.Date(2023, 5, 14, 12, 0, 0, 0, time.UTC)
	f.Add(mediatest.JPEG(taken))
	f.Add(mediatest.TIFF(taken))
	f.Add(mediatest.HEIC(taken, mediatest.HEICOptions{}))
	f.Add(mediatest.HEIC(taken, mediatest.HEICOptions{InIdat: true}))
	f.Add(tiffData(binary.LittleEndian, 16, 8))
	f.Fuzz(func(t *testing.T, data []byte) {
		if got, ok := EXIFDate(bytes.NewReader(data)); ok && got.Year() < minPhotoYear {
			t.Errorf("implausible date %v", got)
		}
		EXIFDate(struct{ io.Reader }{bytes.NewReader(data)})
	})
}

// FuzzReadMovieHeader is FuzzEXIFDate for video headers.
func FuzzReadMovieHeader(f *testing.F) {
	recorded := time.Date(2023, 5, 14, 12, 0, 0, 0, time.UTC)
	f.Add(mediatest.MP4(recorded, time.Minute, 64))
	f.Add(mediatest.AppleMOV(recorded, "2023-05-14T12:34:56-0700"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, r := range []io.Reader{bytes.NewReader(data), struct{ io.Reader }{bytes.NewReader(data)}} {
			if h, err := ReadMovieHeader(r); err == nil {
				h.Duration()
				h.Created(time.UTC)
			}
		}
	})
}
