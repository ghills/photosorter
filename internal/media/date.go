package media

import (
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// filenameDate matches YYYYMMDD, YYYY-MM-DD or YYYY_MM_DD anywhere in a name, as in
// IMG_20230514_120000.jpg, Screenshot_2023-05-14 or "WhatsApp Image 2023-05-14". It must
// not follow another digit: inside a longer number, such as the millisecond timestamp in
// FB_IMG_1620051212345.jpg, eight digits that look like a date are a coincidence.
var filenameDate = regexp.MustCompile(`(?:^|\D)((?:19|20)\d{2})[-_]?(\d{2})[-_]?(\d{2})`)

// DateFromFilename extracts a date from common camera file names such as
// IMG_20230514_120000.jpg. The result is the start of that day in loc.
func DateFromFilename(name string, loc *time.Location) (time.Time, bool) {
	for _, m := range filenameDate.FindAllStringSubmatch(filepath.Base(name), -1) {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		// time.Date normalizes out-of-range values (Feb 30 becomes Mar 2), so a date that
		// doesn't survive the round trip isn't a real one.
		t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		if t.Year() == year && t.Month() == time.Month(month) && t.Day() == day {
			return WallClockIn(t, loc), true
		}
	}
	return time.Time{}, false
}

// WallClockIn returns the time in loc that shows the same date and clock time as t.
//
// Where clocks go forward at midnight (as in Havana), that day has no 00:00, and
// [time.Date] may answer with 23:00 the day before. The date matters more than the
// hour, so the result is then the first moment after the change instead.
func WallClockIn(t time.Time, loc *time.Location) time.Time {
	got := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
	if got.Day() != t.Day() {
		got = got.Add(time.Hour)
	}
	return got
}
