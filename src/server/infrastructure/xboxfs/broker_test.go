package xboxfs_test

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"godsend/infrastructure/xboxfs"
	"godsend/infrastructure/xboxfs/xboxfstest"
)

type dialer struct {
	mem               *xboxfstest.Mem
	ftpDown, xbdmDown bool
	ftpDials          int32
	xbdmDials         int32
}

func (d *dialer) broker(transport string) *xboxfs.Broker {
	return xboxfs.NewBroker(xboxfs.Config{
		Transport: func() string { return transport },
		DialFTP: func(ip, u, p string) (xboxfs.FS, error) {
			atomic.AddInt32(&d.ftpDials, 1)
			if d.ftpDown {
				return nil, errors.New("connection refused")
			}
			return d.mem.Session("ftp"), nil
		},
		DialXbdm: func(ip string, port int) (xboxfs.FS, error) {
			atomic.AddInt32(&d.xbdmDials, 1)
			if d.xbdmDown {
				return nil, errors.New("no banner")
			}
			return d.mem.Session("xbdm"), nil
		},
	})
}

func open(t *testing.T, b *xboxfs.Broker, p xboxfs.Purpose) xboxfs.FS {
	t.Helper()
	fs, err := b.Open("10.0.0.20", p, time.Second)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return fs
}

func TestTransferUsesXbdmAndReadsFlowOverFTP(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1")}
	b := d.broker(xboxfs.TransportAuto)

	xfer := open(t, b, xboxfs.Transfer)
	if xfer.Backend() != "xbdm" {
		t.Fatalf("transfer went over %s", xfer.Backend())
	}
	// While the transfer holds xbdm, a read must not wait for it.
	r := open(t, b, xboxfs.Read)
	if r.Backend() != "ftp" {
		t.Fatalf("read during transfer went over %s", r.Backend())
	}
	r.Close()
	xfer.Close()

	// Idle console: reads prefer FTP so xbdm stays free for installs.
	r = open(t, b, xboxfs.Read)
	if r.Backend() != "ftp" {
		t.Fatalf("idle read went over %s", r.Backend())
	}
	// ...and a transfer started meanwhile still gets xbdm.
	x := open(t, b, xboxfs.Transfer)
	if x.Backend() != "xbdm" {
		t.Fatalf("transfer during a read went over %s", x.Backend())
	}
	x.Close()
	r.Close()
}

func TestTransferUsesIdleFTPWhenXbdmIsBusy(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1")}
	b := d.broker(xboxfs.TransportAuto)
	first := open(t, b, xboxfs.Transfer)
	second := open(t, b, xboxfs.Transfer)
	defer first.Close()
	defer second.Close()
	if first.Backend() != "xbdm" || second.Backend() != "ftp" {
		t.Fatalf("got %s and %s, want xbdm then ftp", first.Backend(), second.Backend())
	}
}

func TestBackgroundSkipsWhenBothBusy(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1")}
	b := d.broker(xboxfs.TransportAuto)
	x := open(t, b, xboxfs.Transfer)
	f := open(t, b, xboxfs.Read)
	defer x.Close()
	defer f.Close()
	if _, err := b.Open("10.0.0.20", xboxfs.Background, 0); !errors.Is(err, xboxfs.ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
}

func TestXbdmDownFallsBackAndIsSkippedAfterwards(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1"), xbdmDown: true}
	b := d.broker(xboxfs.TransportAuto)
	x := open(t, b, xboxfs.Transfer)
	if x.Backend() != "ftp" {
		t.Fatalf("fallback went over %s", x.Backend())
	}
	x.Close()
	// The failure is remembered: no second handshake for a while.
	x = open(t, b, xboxfs.Transfer)
	x.Close()
	if d.xbdmDials != 1 {
		t.Fatalf("xbdm dialled %d times, want 1", d.xbdmDials)
	}
}

func TestAuroraClosedReadsUseXbdm(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1"), ftpDown: true}
	b := d.broker(xboxfs.TransportAuto)
	r := open(t, b, xboxfs.Read)
	if r.Backend() != "xbdm" {
		t.Fatalf("read with Aurora closed went over %s", r.Backend())
	}
	r.Close()
	// FTP's failure is remembered: the next read does not dial it again.
	open(t, b, xboxfs.Read).Close()
	if d.ftpDials != 1 {
		t.Fatalf("ftp dialled %d times, want 1", d.ftpDials)
	}
	// While xbdm is held, a read waits for it rather than failing.
	x := open(t, b, xboxfs.Transfer)
	done := make(chan xboxfs.FS)
	go func() {
		fs, err := b.Open("10.0.0.20", xboxfs.Read, 2*time.Second)
		if err != nil {
			t.Error(err)
		}
		done <- fs
	}()
	time.Sleep(50 * time.Millisecond)
	x.Close()
	fs := <-done
	if fs == nil || fs.Backend() != "xbdm" {
		t.Fatalf("read did not move to xbdm")
	}
	fs.Close()
}

func TestTransportFTPNeverTouchesXbdm(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1")}
	b := d.broker(xboxfs.TransportFTP)
	open(t, b, xboxfs.Transfer).Close()
	open(t, b, xboxfs.Read).Close()
	if d.xbdmDials != 0 {
		t.Fatalf("xbdm dialled with transport=ftp")
	}
}

func TestTransportXbdmOnly(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1"), xbdmDown: true}
	b := d.broker(xboxfs.TransportXbdm)
	if _, err := b.Open("10.0.0.20", xboxfs.Read, time.Second); err == nil {
		t.Fatal("xbdm-only with xbdm down must fail")
	}
	if d.ftpDials != 0 {
		t.Fatal("ftp dialled with transport=xbdm")
	}
}

func TestCloseReleasesOnce(t *testing.T) {
	d := &dialer{mem: xboxfstest.New("Hdd1")}
	b := d.broker(xboxfs.TransportXbdm)
	a := open(t, b, xboxfs.Transfer)
	a.Close()
	a.Close() // a double close must not free a slot someone else holds
	c := open(t, b, xboxfs.Transfer)
	defer c.Close()
	if _, err := b.Open("10.0.0.20", xboxfs.Background, 0); !errors.Is(err, xboxfs.ErrBusy) {
		t.Fatalf("double Close leaked a slot: %v", err)
	}
}

func TestHelpers(t *testing.T) {
	m := xboxfstest.New("Hdd1")
	fs := m.Session("mem")
	if err := xboxfs.MkdirAll(fs, "/Hdd1/a/b/c"); err != nil {
		t.Fatal(err)
	}
	if err := xboxfs.WriteFile(fs, "/Hdd1/a/b/c/f.bin", []byte("12345")); err != nil {
		t.Fatal(err)
	}
	m.Put("/Hdd1/a/x.bin", []byte("1"))
	if n, err := xboxfs.DirSize(fs, "/Hdd1/a"); err != nil || n != 6 {
		t.Fatalf("DirSize=%d,%v", n, err)
	}
	if b, err := xboxfs.ReadFile(fs, "/Hdd1/a/b/c/f.bin"); err != nil || string(b) != "12345" {
		t.Fatalf("ReadFile=%q,%v", b, err)
	}
	if err := xboxfs.RemoveAll(fs, "/Hdd1/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.List("/Hdd1/a"); !xboxfs.IsNotExist(err) {
		t.Fatalf("RemoveAll left the tree: %v", err)
	}
	if err := xboxfs.RemoveAll(fs, "/Hdd1/missing"); err != nil {
		t.Fatalf("RemoveAll of a missing path: %v", err)
	}
	if d, l := xboxfs.Split("/Hdd1/a"); d != "/Hdd1" || l != "a" {
		t.Fatalf("Split=%q,%q", d, l)
	}
	if d, l := xboxfs.Split("/Hdd1"); d != "/" || l != "Hdd1" {
		t.Fatalf("Split root=%q,%q", d, l)
	}
}
