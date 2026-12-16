package media

import (
	"testing"
	"time"
)

func TestDateFromFilename(t *testing.T) {
	tests := []struct {
		filename string
		want     string // YYYY-MM-DD, "" for no match
	}{
		{"IMG_20231015_123456.jpg", "2023-10-15"},
		{"VID_2022-12-05.mp4", "2022-12-05"},
		{"WhatsApp Image 2021-01-01 at 12.00.00.jpg", "2021-01-01"},
		{"20201122_123.jpg", "2020-11-22"},
		{"Screenshot_2019-05-16_123.png", "2019-05-16"},
		{"some/dir/IMG_20231015.jpg", "2023-10-15"},
		{"random_file_name.jpg", ""},
		{"20231345_invalid_month.jpg", ""},
		{"IMG_20230231.jpg", ""}, // Feb 31 must not roll over into March
		{"IMG20230514123456.jpg", "2023-05-14"},
		{"scan 20231399 20230514.jpg", "2023-05-14"}, // an impossible date doesn't hide a real one
		// Digits inside a longer number are not a date.
		{"FB_IMG_1620051212345.jpg", ""},
		{"received_1020101231.jpeg", ""},
	}
	loc, _ := time.LoadLocation("Pacific/Honolulu")
	for _, tc := range tests {
		t.Run(tc.filename, func(t *testing.T) {
			got, ok := DateFromFilename(tc.filename, loc)
			if ok != (tc.want != "") {
				t.Fatalf("found = %v, want %v", ok, tc.want != "")
			}
			if ok && (got.Format("2006-01-02") != tc.want || got.Location() != loc) {
				t.Errorf("got %v, want %s in %v", got, tc.want, loc)
			}
		})
	}
}

// Clocks went forward at midnight on these days, so 00:00 doesn't exist.
func TestDateFromFilename_DayWithoutMidnight(t *testing.T) {
	for zone, day := range map[string]string{"America/Sao_Paulo": "2017-10-15", "America/Havana": "2023-03-12"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := DateFromFilename("IMG_"+day+".jpg", loc)
		if !ok || got.Format("2006-01-02") != day {
			t.Errorf("%s: got %v, %v; want %s", zone, got, ok, day)
		}
	}
}
