package content

import (
	"encoding/binary"
	"os"
	"strings"
	"testing"

	"godsend/app"
	"godsend/infrastructure/transfer"
	"godsend/infrastructure/xboxfs"
	"godsend/infrastructure/xboxfs/xboxfstest"
	"godsend/models"
)

func memContentService(t *testing.T, mem *xboxfstest.Mem) *Service {
	t.Helper()
	a := &app.App{ToolsDir: t.TempDir()}
	svc := &transfer.Service{App: a, Broker: xboxfs.NewBroker(xboxfs.Config{
		Transport: func() string { return xboxfs.TransportXbdm },
		DialXbdm:  func(string, int) (xboxfs.FS, error) { return mem.Session("xbdm"), nil },
	})}
	return &Service{App: a, FTP: svc}
}

// pkg builds a minimal LIVE package header for titleID / content type.
func pkg(titleID uint32, ct uint32) []byte {
	h := make([]byte, minXboxPackageSize)
	copy(h, "LIVE")
	binary.BigEndian.PutUint32(h[0x344:], ct)
	binary.BigEndian.PutUint32(h[0x360:], titleID)
	return h
}

func TestScanAndActivateOverXboxfs(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	base := "/Hdd1/Content/0000000000000000/415608CB"
	mem.Put(base+"/00000002/DLC1", pkg(0x415608CB, 2))
	mem.Put(base+"/000B0000/tu00000001_00000000", pkg(0x415608CB, 0xB0000))
	mem.Put(base+"/000B0000/tu00000002_00000000.disabled", pkg(0x415608CB, 0xB0000))
	mem.Put(base+"/000B0000/junk", []byte("x")) // failed-transfer debris
	s := memContentService(t, mem)

	report, err := s.ScanInstalledContent("10.0.0.20", "Hdd1:", "415608cb")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.DLCs) != 1 || len(report.TitleUpdates) != 2 {
		t.Fatalf("scan found %d DLC, %d TU: %+v", len(report.DLCs), len(report.TitleUpdates), report)
	}

	if err := s.SetTUActive("10.0.0.20", "Hdd1:", "415608CB", "000B0000", "tu00000002_00000000.disabled", true); err != nil {
		t.Fatal(err)
	}
	if _, ok := mem.Get(base + "/000B0000/tu00000002_00000000"); !ok {
		t.Error("activated TU not renamed to its bare name")
	}
	if _, ok := mem.Get(base + "/000B0000/tu00000001_00000000.disabled"); !ok {
		t.Error("previously active TU not disabled")
	}
}

func TestInstallPackageWritesMarkerAndActivatesTU(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	folder := "/Hdd1/Content/0000000000000000/415608CB/000B0000"
	mem.Put(folder+"/tu00000001_00000000", pkg(0x415608CB, 0xB0000))
	s := memContentService(t, mem)
	local := t.TempDir() + "/tu00000002_00000000"
	if err := os.WriteFile(local, pkg(0x415608CB, 0xB0000), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := s.FTP.Broker.Open("10.0.0.20", xboxfs.Transfer, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	item := models.ContentItem{TitleID: "415608CB", ContentType: "000B0000", FileName: "tu00000002_00000000", DisplayName: "TU 2", Source: "XboxUnity"}
	if err := s.installPackage(fs, "Hdd1:", item, local, "MW3 TU", 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, ok := mem.Get(folder + "/tu00000002_00000000"); !ok {
		t.Fatal("package not uploaded")
	}
	if _, ok := mem.Get(folder + "/tu00000001_00000000.disabled"); !ok {
		t.Error("older TU left active")
	}
	marker, ok := mem.Get(folder + "/" + godsendMarkerName)
	if !ok || !strings.Contains(string(marker), "TU 2") || !strings.Contains(string(marker), `"size":1024`) {
		t.Errorf("marker = %s", marker)
	}
}
