package transfer

import (
	"testing"
)

func TestGodDestPath(t *testing.T) {
	cases := []struct {
		name, drive, custom, folderID, titleID, want string
	}{
		{"default GOD folder keeps the descriptive name",
			"Hdd1:", "", "Blur", "41560845", "/Hdd1/GOD/Blur - 41560845"},
		{"drive without a trailing colon",
			"Hdd1", "", "Blur", "41560845", "/Hdd1/GOD/Blur - 41560845"},
		{"content tree uses the bare title id",
			"Hdd1:", "Content/0000000000000000", "Blur", "41560845",
			"/Hdd1/Content/0000000000000000/41560845"},
		{"backslashes and stray slashes are normalised",
			"Hdd1:", "\\Content\\0000000000000000\\", "Blur", "41560845",
			"/Hdd1/Content/0000000000000000/41560845"},
		{"custom path that is not the content tree still uses the title id",
			"Usb0:", "MyGames", "Blur", "41560845", "/Usb0/MyGames/41560845"},
		{"missing resolved name falls back without breaking the layout",
			"Hdd1:", "", "Title", "41560845", "/Hdd1/GOD/Title - 41560845"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := godDestPath(c.drive, c.custom, c.folderID, c.titleID); got != c.want {
				t.Errorf("godDestPath(%q, %q, %q, %q)\n  got  %q\n  want %q",
					c.drive, c.custom, c.folderID, c.titleID, got, c.want)
			}
		})
	}
}
