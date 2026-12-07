package xbdm

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
)

func TestPath(t *testing.T) {
	cases := map[string]string{
		"/Hdd1/Content/0000000000000000/415608CB": `HDD:\Content\0000000000000000\415608CB`,
		"/Hdd1": `HDD:\`,
	}
	for in, want := range cases {
		got, ok := Path(in)
		if !ok || got != want {
			t.Errorf("Path(%q)=%q,%v want %q", in, got, ok, want)
		}
	}
	if got, _ := Path("/Usb0/GOD/x"); got != `USB0:\GOD\x` {
		t.Errorf("Usb0 mapped to %q", got)
	}
	if _, ok := Path("/"); ok {
		t.Error("root has no xbdm path")
	}
	for _, d := range []string{"Hdd1", "Usb0", "Game"} {
		if back := FTPDriveName(DriveName(d)); back != d {
			t.Errorf("drive %s round-tripped to %s", d, back)
		}
	}
}

func TestParseEntry(t *testing.T) {
	// Real lines from a console.
	e := parseEntry(`name="RGH Nation Pre-Loads" sizehi=0x0 sizelo=0x0 createhi=0x01c5ef5c createlo=0xf8cad800 changehi=0x01c5ef5c changelo=0xf8cad800 directory`)
	if e.Name != "RGH Nation Pre-Loads" || !e.Dir || e.Size != 0 {
		t.Fatalf("dir entry: %+v", e)
	}
	e = parseEntry(`name="launch.ini" sizehi=0x0 sizelo=0x31ef createhi=0x01dd860f createlo=0x2a1a9700 changehi=0x01dd860f changelo=0x2a1a9700`)
	if e.Name != "launch.ini" || e.Dir || e.Size != 0x31ef {
		t.Fatalf("file entry: %+v", e)
	}
	if e.Modified.Year() != 2026 {
		t.Fatalf("FILETIME decoded to %v", e.Modified)
	}
	if e := parseEntry(`name="a b=c" sizehi=0x1 sizelo=0x2`); e.Name != "a b=c" || e.Size != 1<<32|2 {
		t.Fatalf("quoted name with = : %+v", e)
	}
}

// fake serves one session with a few commands.
func fake(t *testing.T) (string, int, *bytes.Buffer) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	got := &bytes.Buffer{}
	go func() {
		c, _ := ln.Accept()
		defer c.Close()
		r := bufio.NewReader(c)
		io.WriteString(c, "201- connected\r\n")
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			l = strings.TrimSpace(l)
			switch {
			case strings.HasPrefix(l, "sendfile"):
				io.WriteString(c, "204- send binary data\r\n")
				var n int
				for _, f := range strings.Fields(l) {
					if strings.HasPrefix(f, "length=0x") {
						var v int
						for _, ch := range f[9:] {
							v = v*16 + strings.IndexRune("0123456789abcdef", ch)
						}
						n = v
					}
				}
				io.CopyN(got, r, int64(n))
				io.WriteString(c, "200- OK\r\n")
			case strings.HasPrefix(l, "getfileattributes") && strings.Contains(l, "nope"):
				io.WriteString(c, "402- file not found\r\n")
			case strings.HasPrefix(l, "getfileattributes"):
				io.WriteString(c, "202- multiline response follows\r\nsizehi=0x1 sizelo=0x10 createhi=0x0\r\n.\r\n")
			case strings.HasPrefix(l, "mkdir"):
				io.WriteString(c, "410- file already exists\r\n")
			case l == "bye":
				return
			}
		}
	}()
	a := ln.Addr().(*net.TCPAddr)
	return a.IP.String(), a.Port, got
}

func TestClient(t *testing.T) {
	ip, port, got := fake(t)
	c, err := Dial(ip, port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n, err := c.Size(`HDD:\a`); err != nil || n != 1<<32|0x10 {
		t.Fatalf("Size=%d,%v", n, err)
	}
	if _, err := c.Size(`HDD:\nope`); err != ErrNotFound {
		t.Fatalf("want ErrNotFound got %v", err)
	}
	if err := c.Mkdir(`HDD:\x`); err != nil {
		t.Fatalf("existing dir must be ok: %v", err)
	}
	if err := c.Send(`HDD:\f`, strings.NewReader("hello world"), 11); err != nil {
		t.Fatal(err)
	}
	if got.String() != "hello world" {
		t.Fatalf("server got %q", got.String())
	}
	if err := c.Send(`HDD:\f`, strings.NewReader("short"), 11); err == nil {
		t.Fatal("short reader must error")
	}
}

func TestDialBusy(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() { c, _ := ln.Accept(); _ = c }() // accepts, never sends a banner
	a := ln.Addr().(*net.TCPAddr)
	HandshakeTimeoutSave := HandshakeTimeout
	_ = HandshakeTimeoutSave
	if _, err := Dial(a.IP.String(), a.Port); err == nil {
		t.Fatal("silent server must fail Dial")
	}
}
