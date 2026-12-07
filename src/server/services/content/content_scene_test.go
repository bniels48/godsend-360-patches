package content

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSceneDLCName(t *testing.T) {
	cases := []struct {
		in, game, tag string
		ok            bool
	}{
		{"Alan.Wake.DLC.RF.X360-ZTM", "Alan Wake", "", true},
		{"Absolute.Blazing.Infinity.DLC.JAP.X360-ZTM", "Absolute Blazing Infinity", "JAP", true},
		{"Adventure.Time.Finn.&.Jake.Investigations.DLC.RF.X360-ZTM", "Adventure Time Finn & Jake Investigations", "", true},
		{"3D.Ultra.Minigolf.Adventures.2.DLC.RF.XBLA-ZTM", "3D Ultra Minigolf Adventures 2", "", true},
		{"Halo 3 (USA) (DLC)", "", "", false},
		{"Plain.Name", "", "", false},
	}
	for _, c := range cases {
		game, tag, ok := sceneDLCName(c.in)
		if game != c.game || tag != c.tag || ok != c.ok {
			t.Errorf("sceneDLCName(%q) = %q,%q,%v", c.in, game, tag, ok)
		}
	}
}

func TestIsArchiveFileName(t *testing.T) {
	for name, want := range map[string]bool{"a.RAR": true, "a.zip": true, "a.7z": true, "a.bin": false, "tu00000001_00000000": false} {
		if isArchiveFileName(name) != want {
			t.Errorf("isArchiveFileName(%q) != %v", name, want)
		}
	}
}

func TestFindDLCPackagesReadsHeadersAndSkipsNotes(t *testing.T) {
	dir := t.TempDir()
	pkg := make([]byte, 0x400)
	copy(pkg, "LIVE")
	copy(pkg[0x360:], []byte{0x4D, 0x53, 0x08, 0x2D})
	pkg[0x347] = 0x02
	os.MkdirAll(filepath.Join(dir, "sub"), 0755)
	os.WriteFile(filepath.Join(dir, "sub", "ABCDEF0123456789"), pkg, 0644)
	os.WriteFile(filepath.Join(dir, "readme.nfo"), make([]byte, 0x400), 0644)
	os.WriteFile(filepath.Join(dir, "junk"), make([]byte, 0x400), 0644)
	got := findDLCPackages(dir)
	if len(got) != 1 || got[0].titleID != "4D53082D" || got[0].typeDir != "00000002" {
		t.Fatalf("got %+v", got)
	}
}
