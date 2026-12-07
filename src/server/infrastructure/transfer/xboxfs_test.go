package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"godsend/app"
	"godsend/infrastructure/xboxfs"
	"godsend/infrastructure/xboxfs/xboxfstest"
	"godsend/models"
)

// memService returns a transfer service whose broker serves mem over
// "xbdm", optionally refusing xbdm so the FTP fallback is exercised.
func memService(t *testing.T, mem *xboxfstest.Mem, xbdmDown bool) *Service {
	t.Helper()
	a := &app.App{ToolsDir: t.TempDir()}
	s := &Service{App: a}
	s.Broker = xboxfs.NewBroker(xboxfs.Config{
		Transport: func() string { return xboxfs.TransportAuto },
		DialXbdm: func(string, int) (xboxfs.FS, error) {
			if xbdmDown {
				return nil, errors.New("no banner")
			}
			return mem.Session("xbdm"), nil
		},
		DialFTP: func(string, string, string) (xboxfs.FS, error) { return mem.Session("ftp"), nil },
	})
	return s
}

func writeLocal(t *testing.T, dir, rel, data string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	os.MkdirAll(filepath.Dir(p), 0755)
	if err := os.WriteFile(p, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestTransferGameResumesAndReplacesPartials(t *testing.T) {
	for _, down := range []bool{false, true} {
		mem := xboxfstest.New("Hdd1")
		s := memService(t, mem, down)
		god := t.TempDir()
		writeLocal(t, god, "4D5307E6/00007000/ABCDEF", "header")
		writeLocal(t, god, "4D5307E6/00007000/ABCDEF.data/Data0000", "0123456789")
		writeLocal(t, god, "4D5307E6/00007000/ABCDEF.data/Data0001", "abc")

		base := "/Hdd1/GOD/Halo 3 - 4D5307E6/00007000"
		mem.Put(base+"/ABCDEF", []byte("header"))            // already complete
		mem.Put(base+"/ABCDEF.data/Data0000", []byte("012")) // partial leftover

		conn := &models.XboxConnection{IP: "10.0.0.20", Drive: "Hdd1:"}
		if err := s.TransferGame(god, conn, "Halo 3", "4D5307E6", "", "Halo 3"); err != nil {
			t.Fatalf("xbdmDown=%v: %v", down, err)
		}
		for rel, want := range map[string]string{
			"/ABCDEF": "header", "/ABCDEF.data/Data0000": "0123456789", "/ABCDEF.data/Data0001": "abc",
		} {
			if got, _ := mem.Get(base + rel); string(got) != want {
				t.Errorf("xbdmDown=%v %s = %q, want %q", down, rel, got, want)
			}
		}
		for _, c := range mem.Calls {
			if c == "create "+base+"/ABCDEF" {
				t.Errorf("xbdmDown=%v: a complete file was uploaded again", down)
			}
		}
	}
}

func TestUploadFilesCreatesFolders(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	s := memService(t, mem, false)
	dir := t.TempDir()
	writeLocal(t, dir, "a.bin", "AAAA")
	writeLocal(t, dir, "b.bin", "BB")
	err := s.UploadFiles("10.0.0.20", []Upload{
		{Local: filepath.Join(dir, "a.bin"), Remote: "/Hdd1/Content/0000000000000000/415608CB/00000002/a.bin"},
		{Local: filepath.Join(dir, "b.bin"), Remote: "/Hdd1/Content/0000000000000000/415608CB/000B0000/b.bin"},
	}, "MW3")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get("/Hdd1/Content/0000000000000000/415608CB/000B0000/b.bin"); string(got) != "BB" {
		t.Fatalf("b.bin = %q", got)
	}
}

func TestBatchCwdEmulation(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	mem.Put("/Hdd1/Aurora/Data/Databases/content.db", []byte("db"))
	s := memService(t, mem, false)
	m := NewManager(s.App, s)
	res := m.Batch("10.0.0.20", []BatchOp{
		{Op: "cd", Path: "/"},
		{Op: "cd", Path: "hdd1"},
		{Op: "cd", Path: "AURORA"},
		{Op: "cd", Path: "Data"},
		{Op: "cd", Path: "databases"},
		{Op: "pwd"},
		{Op: "download_base64", Path: "content.db"},
		{Op: "cd", Path: "Nope"},
	})
	for i := 0; i < 6; i++ {
		if !res[i].OK {
			t.Fatalf("op %d failed: %s", i, res[i].Error)
		}
	}
	if res[5].Data != "/Hdd1/Aurora/Data/Databases" {
		t.Fatalf("pwd = %v, want the console's own spelling", res[5].Data)
	}
	if res[6].Data != "ZGI=" {
		t.Fatalf("relative download = %v", res[6].Data)
	}
	if res[7].OK {
		t.Fatal("cd into a missing folder must fail")
	}
}

func TestManagerDeleteAndMove(t *testing.T) {
	mem := xboxfstest.New("Hdd1", "Usb0")
	mem.Put("/Hdd1/GOD/Game/a", []byte("1"))
	mem.Put("/Hdd1/GOD/Game/sub/b", []byte("22"))
	s := memService(t, mem, false)
	m := NewManager(s.App, s)

	j := m.MoveGame("10.0.0.20", "Game", "Hdd1", "GOD/Game", "Usb0:")
	deadline := time.Now().Add(5 * time.Second)
	snap := j.Snapshot()
	for snap.State != JobReady && snap.State != JobError && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		snap = j.Snapshot()
	}
	if snap.State != JobReady {
		t.Fatalf("move: %s %s", snap.State, snap.Error)
	}
	if got, _ := mem.Get("/Usb0/GOD/Game/sub/b"); string(got) != "22" {
		t.Fatalf("moved file = %q", got)
	}
	if err := m.Delete("10.0.0.20", "/Usb0/GOD/Game"); err != nil {
		t.Fatal(err)
	}
	if entries, err := m.List("10.0.0.20", "/Usb0/GOD"); err != nil || len(entries) != 0 {
		t.Fatalf("after delete: %v %v", entries, err)
	}
}
