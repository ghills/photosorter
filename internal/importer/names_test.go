package importer

import "testing"

func TestPortableName(t *testing.T) {
	for name, want := range map[string]string{
		"IMG_1234.jpg":      "IMG_1234.jpg",
		"Café – été.jpg":    "Café – été.jpg",
		".hidden.jpg":       ".hidden.jpg",
		"What: now?":        "What_ now_",
		`a/b\c*"<>|.jpg`:    "a_b_c_____.jpg",
		"tab\there.jpg":     "tab_here.jpg",
		"caf\xe9.jpg":       "caf_.jpg", // a name from a zip in an old encoding
		"Trip.":             "Trip_",
		"Trip . ":           "Trip_",
		"CON":               "CON_",
		"con.jpg":           "con_.jpg",
		"LPT1.tar.gz":       "LPT1_.tar.gz",
		"COM²":              "COM²_",
		"Conference":        "Conference",
		"COM10":             "COM10",
		"..":                "_",
		"":                  "_",
		"Photos from Nul":   "Photos from Nul",
		"2023-05-14 Hawaii": "2023-05-14 Hawaii",
	} {
		got := PortableName(name)
		if got != want {
			t.Errorf("PortableName(%q) = %q, want %q", name, got, want)
		}
		if again := PortableName(got); again != got {
			t.Errorf("PortableName(%q) = %q, but that becomes %q", name, got, again)
		}
	}
}
