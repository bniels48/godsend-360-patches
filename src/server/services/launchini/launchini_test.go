package launchini

import (
	"errors"
	"strings"
	"testing"

	"godsend/infrastructure/xboxfs"
	"godsend/infrastructure/xboxfs/xboxfstest"
)

func newSvc(mem *xboxfstest.Mem) *Service {
	return &Service{Open: func(string) (xboxfs.FS, error) { return mem.Session("xbdm"), nil }}
}

const stock = "\xef\xbb\xbf; launch.xex V3.0 config file\r\n[Plugins]\r\nplugin2 = \r\nliveblock = true\r\n"

func TestNormalize(t *testing.T) {
	got, err := Normalize("a = 1\nb = 2\r\nc = 3\r", "NXE_Mode.ini")
	if err != nil {
		t.Fatal(err)
	}
	want := "\xef\xbb\xbf; godsend-profile: NXE_Mode.ini\r\na = 1\r\nb = 2\r\nc = 3\r\n"
	if string(got) != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// An older marker and a BOM are dropped, never doubled.
	got, _ = Normalize("\ufeff; godsend-profile: Old.ini\r\nx = 1\r\n", "New.ini")
	if string(got) != "\xef\xbb\xbf; godsend-profile: New.ini\r\nx = 1\r\n" {
		t.Fatalf("got %q", got)
	}
	for _, bad := range []string{"", "   \n", "; godsend-profile: A.ini\r\n", "a\x00b"} {
		if _, err := Normalize(bad, "A.ini"); !errors.Is(err, ErrBadContent) {
			t.Errorf("Normalize(%q) = %v, want ErrBadContent", bad, err)
		}
	}
	if _, err := Normalize(strings.Repeat("x", MaxSize+1), ""); !errors.Is(err, ErrBadContent) {
		t.Error("oversized text was accepted")
	}
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"NXE_Mode.ini", "Kids Mode.ini", "a.INI", "Test (2).ini"} {
		if !ValidName(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "launch.ini", "LAUNCH.INI", "../x.ini", "a/b.ini", `a\b.ini`, "x.txt", ".ini", " x.ini", "x.ini.bak", strings.Repeat("a", 70) + ".ini"} {
		if ValidName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSaveListReadDelete(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	s := newSvc(mem)
	st, err := s.List("ip")
	if err != nil || st.FolderExists || len(st.Profiles) != 0 || st.LiveExists {
		t.Fatalf("empty console: %+v %v", st, err)
	}
	if err := s.Save("ip", "Kids_Mode.ini", "liveblock = true", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("ip", "Kids_Mode.ini", "liveblock = false", false); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate save = %v, want ErrExists", err)
	}
	if err := s.Save("ip", "Kids_Mode.ini", "liveblock = false", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("ip", "../evil.ini", "x = 1", true); !errors.Is(err, ErrBadName) {
		t.Fatalf("path traversal = %v", err)
	}
	_ = s.Save("ip", "Blades_Mode.ini", "liveblock = false", false)
	mem.Put(Dir+"/notes.txt", []byte("not a profile"))

	st, _ = s.List("ip")
	if !st.FolderExists || len(st.Profiles) != 2 || st.Profiles[0].Name != "Blades_Mode.ini" {
		t.Fatalf("list = %+v", st)
	}
	text, err := s.Read("ip", "Kids_Mode.ini")
	if err != nil || text != "liveblock = false\r\n" {
		t.Fatalf("read = %q %v", text, err)
	}
	if _, err := s.Read("ip", "Nope.ini"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing read = %v", err)
	}
	if err := s.Delete("ip", "Kids_Mode.ini"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("ip", "Kids_Mode.ini"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	if _, ok := mem.Get(Dir + "/notes.txt"); !ok {
		t.Fatal("delete touched another file")
	}
}

func TestApplyStampsBacksUpAndSwitchesTheme(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	mem.Put(Live, []byte(stock))
	mem.Put(ReLiveINI, []byte("[User Interface]\r\nDefault Theme = NXE\r\nTheme Dashboard = true\r\n"))
	mem.Put(ThemesDir+"/Blades/x", []byte("x"))
	mem.Put(ThemesDir+"/NXE/x", []byte("x"))
	s := newSvc(mem)
	if err := s.Save("ip", "Blades_Mode.ini", "; godsend-relive-theme: Blades\n[Plugins]\nplugin2 = Hdd:\\ReLive.xex\nliveblock = false\n", false); err != nil {
		t.Fatal(err)
	}

	res, err := s.Apply("ip", "Blades_Mode.ini")
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != "Blades_Mode.ini" || res.Theme != "Blades" || !res.ThemeChanged || len(res.Warnings) != 0 {
		t.Fatalf("result = %+v", res)
	}
	live, _ := mem.Get(Live)
	if !strings.HasPrefix(string(live), "\xef\xbb\xbf; godsend-profile: Blades_Mode.ini\r\n") || !strings.Contains(string(live), "liveblock = false\r\n") {
		t.Fatalf("live = %q", live)
	}
	if old, _ := mem.Get(Backup); string(old) != stock {
		t.Fatalf("backup = %q", old)
	}
	if ini, _ := mem.Get(ReLiveINI); !strings.Contains(string(ini), "Default Theme = Blades\r\n") || !strings.Contains(string(ini), "Theme Dashboard = true") {
		t.Fatalf("ReLive.ini = %q", ini)
	}
	st, _ := s.List("ip")
	if st.Applied != "Blades_Mode.ini" || st.Theme != "Blades" || !st.LiveExists {
		t.Fatalf("state = %+v", st)
	}

	// Applying a profile with no theme directive leaves the theme alone.
	_ = s.Save("ip", "Plain.ini", "liveblock = true", false)
	res, err = s.Apply("ip", "Plain.ini")
	if err != nil || res.Theme != "" || res.ThemeChanged {
		t.Fatalf("plain apply = %+v %v", res, err)
	}
	if ini, _ := mem.Get(ReLiveINI); !strings.Contains(string(ini), "Default Theme = Blades") {
		t.Fatal("theme changed without a directive")
	}
}

func TestApplyThemeProblemsAreWarnings(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	mem.Put(Live, []byte(stock))
	mem.Put(ReLiveINI, []byte("[User Interface]\r\nDefault Theme = NXE\r\n"))
	mem.Put(ThemesDir+"/NXE/x", []byte("x"))
	s := newSvc(mem)
	_ = s.Save("ip", "Odd.ini", "; godsend-relive-theme: DoesNotExist\nliveblock = false", false)
	res, err := s.Apply("ip", "Odd.ini")
	if err != nil || res.ThemeChanged || len(res.Warnings) != 1 {
		t.Fatalf("apply = %+v %v", res, err)
	}
	if live, _ := mem.Get(Live); !strings.Contains(string(live), "godsend-profile: Odd.ini") {
		t.Fatal("launch.ini was not applied")
	}
}

func TestApplyMissingProfileLeavesLiveAlone(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	mem.Put(Live, []byte(stock))
	if _, err := newSvc(mem).Apply("ip", "Nope.ini"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if live, _ := mem.Get(Live); string(live) != stock {
		t.Fatal("live launch.ini changed")
	}
	if _, ok := mem.Get(Backup); ok {
		t.Fatal("backup written for a failed apply")
	}
}

func TestSaveLiveKeepsTypedMarkerAndBacksUp(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	mem.Put(Live, []byte(stock))
	s := newSvc(mem)
	if err := s.SaveLive("ip", "; godsend-profile: Hand.ini\nliveblock = true\n"); err != nil {
		t.Fatal(err)
	}
	live, _ := mem.Get(Live)
	if string(live) != "\xef\xbb\xbf; godsend-profile: Hand.ini\r\nliveblock = true\r\n" {
		t.Fatalf("live = %q", live)
	}
	if old, _ := mem.Get(Backup); string(old) != stock {
		t.Fatalf("backup = %q", old)
	}
	if err := s.SaveLive("ip", "   "); !errors.Is(err, ErrBadContent) {
		t.Fatalf("empty live save = %v", err)
	}
}
