package content

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// 00005000 is the Original Xbox game type. Only 000B0000 is a title update.
func TestIsTUContentType(t *testing.T) {
	cases := map[string]bool{
		"000B0000": true,
		"000b0000": true,
		"00005000": false, // Original Xbox game, not an update
		"00000002": false,
		"00007000": false,
		"":         false,
	}
	for ct, want := range cases {
		if got := isTUContentType(ct); got != want {
			t.Errorf("isTUContentType(%q) = %v, want %v", ct, got, want)
		}
	}
}

func TestGuessContentTypeFromNameUsesTUType(t *testing.T) {
	name := "Some Game (Title Update 5)"
	if !isTitleUpdateEntry(name) {
		t.Fatalf("precondition: %q should be recognised as a title update", name)
	}
	if got := guessContentTypeFromName(name); got != "000B0000" {
		t.Errorf("title update entry guessed as %q, want 000B0000", got)
	}
}

// XboxUnity serves title updates as "attachment; filename=tu00000001_00000000".
// Anything that is not a plain FATX-safe basename must be rejected.
func TestContentDispositionFilename(t *testing.T) {
	cases := []struct{ header, want string }{
		{"attachment; filename=tu00000001_00000000", "tu00000001_00000000"},
		{`attachment; filename="tu00000002_00000000"`, "tu00000002_00000000"},
		{"", ""},
		{"attachment", ""},
		{"attachment; filename=../../etc/passwd", ""},
		{`attachment; filename="a\b"`, ""},
		{"attachment; filename=.godsend.json", ""},
		{"attachment; filename=" + string(make([]byte, 0)) + "this_name_is_far_too_long_for_an_fatx_volume_entry", ""},
		{"not a valid ; ; header===", ""},
	}
	for _, testCase := range cases {
		if got := contentDispositionFilename(testCase.header); got != testCase.want {
			t.Errorf("contentDispositionFilename(%q) = %q, want %q", testCase.header, got, testCase.want)
		}
	}
}

func writePackage(t *testing.T, magic string, contentType uint32) string {
	t.Helper()
	h := make([]byte, 0x400)
	copy(h, magic)
	binary.BigEndian.PutUint32(h[0x344:], contentType)
	binary.BigEndian.PutUint32(h[0x360:], 0x584111F7)
	path := filepath.Join(t.TempDir(), "pkg")
	if err := os.WriteFile(path, h, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The header is what decides where a package goes, not the catalog label.
func TestPackageContentTypeReadsHeader(t *testing.T) {
	if got := packageContentType(writePackage(t, "LIVE", 0x000B0000)); got != "000B0000" {
		t.Errorf("LIVE title update read as %q, want 000B0000", got)
	}
	if got := packageContentType(writePackage(t, "PIRS", 0x00000002)); got != "00000002" {
		t.Errorf("PIRS DLC read as %q, want 00000002", got)
	}
	if got := packageContentType(writePackage(t, "NOPE", 0x000B0000)); got != "" {
		t.Errorf("non-package read as %q, want empty", got)
	}
	short := filepath.Join(t.TempDir(), "short")
	os.WriteFile(short, []byte("LIVE"), 0644)
	if got := packageContentType(short); got != "" {
		t.Errorf("truncated file read as %q, want empty", got)
	}
	if got := packageContentType(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Errorf("missing file read as %q, want empty", got)
	}
}

func putUTF16BE(h []byte, offset int, text string) {
	for i, r := range text {
		binary.BigEndian.PutUint16(h[offset+i*2:], uint16(r))
	}
}

// Console-installed DLC has no GODsend marker, so the header is the only
// source of a readable name. Without it the UI showed 32-character filenames.
func TestParsePackageText(t *testing.T) {
	h := make([]byte, packageTextEnd)
	copy(h, "PIRS")
	binary.BigEndian.PutUint32(h[0x344:], 0x00000002)
	binary.BigEndian.PutUint32(h[0x360:], 0x584111F7)
	putUTF16BE(h, packageNameOffset, "Festive Skin Pack")
	putUTF16BE(h, packageDescriptionOffset, "Seasonal skins\tfor every player")

	name, description := parsePackageText(h)
	if name != "Festive Skin Pack" {
		t.Errorf("name = %q", name)
	}
	if description != "Seasonal skinsfor every player" {
		t.Errorf("description = %q (control characters should be dropped)", description)
	}

	if n, d := parsePackageText(h[:0x400]); n != "" || d != "" {
		t.Errorf("a header cut short of the name should give nothing, got %q / %q", n, d)
	}
	notPackage := append([]byte(nil), h...)
	copy(notPackage, "NOPE")
	if n, _ := parsePackageText(notPackage); n != "" {
		t.Errorf("non-package gave a name: %q", n)
	}
}
