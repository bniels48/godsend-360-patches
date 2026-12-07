package saves

import (
	"sync/atomic"
	"testing"

	"godsend/app"
	"godsend/infrastructure/transfer"
	"godsend/infrastructure/xboxfs"
	"godsend/infrastructure/xboxfs/xboxfstest"
)

func TestDiscoverAndListUseOneSessionEach(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	const profile = "E88889F0BFEA04CF"
	mem.Put("/Hdd1/Content/"+profile+"/415608CB/00000001/savegame.svg", []byte("save"))
	mem.Put("/Hdd1/Content/"+profile+"/415608CB/00000001/other.svg", []byte("x"))
	mem.Put("/Hdd1/Content/0000000000000000/415608CB/000B0000/tu", []byte("tu"))

	var dials int32
	a := &app.App{ToolsDir: t.TempDir()}
	svc := &transfer.Service{App: a, Broker: xboxfs.NewBroker(xboxfs.Config{
		Transport: func() string { return xboxfs.TransportXbdm },
		DialXbdm: func(string, int) (xboxfs.FS, error) {
			atomic.AddInt32(&dials, 1)
			return mem.Session("xbdm"), nil
		},
	})}
	s := &Service{App: a, FTPMgr: transfer.NewManager(a, svc)}

	profiles, err := s.DiscoverSaves("10.0.0.20", "auto", "415608cb")
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || profiles[0].ProfileID != profile || profiles[0].SaveCount != 2 {
		t.Fatalf("profiles = %+v", profiles)
	}
	if dials != 1 {
		t.Errorf("DiscoverSaves opened %d sessions, want 1", dials)
	}

	dials = 0
	files, err := s.ListSaveFiles("10.0.0.20", "Hdd1", "415608CB", profile)
	if err != nil || len(files) != 2 {
		t.Fatalf("files = %+v, %v", files, err)
	}
	if dials != 1 {
		t.Errorf("ListSaveFiles opened %d sessions, want 1", dials)
	}
}
