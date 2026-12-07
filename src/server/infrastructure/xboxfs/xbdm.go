package xboxfs

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"godsend/infrastructure/xbdm"
)

// xbdmFS carries a session over the debug monitor. xbdm has no ranged reads
// and a partly read download leaves the socket mid-stream, so any read that
// stops early drops the connection and redials. That costs one handshake.
type xbdmFS struct {
	ip   string
	port int

	mu sync.Mutex // guards c against Abort from a watchdog goroutine
	c  *xbdm.Client
}

// DialXbdm opens an xbdm session. It fails fast (xbdm.HandshakeTimeout) when
// another client holds the console's single slot.
func DialXbdm(ip string, port int) (FS, error) {
	c, err := xbdm.Dial(ip, port)
	if err != nil {
		return nil, err
	}
	return &xbdmFS{ip: ip, port: port, c: c}, nil
}

func (f *xbdmFS) Backend() string { return "xbdm" }

func (f *xbdmFS) client() (*xbdm.Client, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c == nil {
		c, err := xbdm.Dial(f.ip, f.port)
		if err != nil {
			return nil, err
		}
		f.c = c
	}
	return f.c, nil
}

func (f *xbdmFS) redial() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c != nil {
		f.c.Abort()
		f.c = nil
	}
}

func xpath(p string) (string, error) {
	x, ok := xbdm.Path(Clean(p))
	if !ok {
		return "", fmt.Errorf("xbdm: no device path for %q", p)
	}
	return x, nil
}

func notExist(p string, err error) error {
	if errors.Is(err, xbdm.ErrNotFound) {
		return fmt.Errorf("%s: %w", p, ErrNotExist)
	}
	if errors.Is(err, xbdm.ErrAccessDenied) {
		return fmt.Errorf("%s: %w", p, err)
	}
	return err
}

// resolve414 turns getfile/dirlist's ambiguous "access denied" into
// not-exist when the path really is missing (getfileattributes says 402),
// and leaves it as access denied (a file the title holds open) otherwise.
func (f *xbdmFS) resolve414(p, x string, err error) error {
	if !errors.Is(err, xbdm.ErrAccessDenied) || f.c == nil {
		return notExist(p, err)
	}
	if _, serr := f.c.Size(x); errors.Is(serr, xbdm.ErrNotFound) {
		return fmt.Errorf("%s: %w", p, ErrNotExist)
	}
	return fmt.Errorf("%s: %w", p, err)
}

func (f *xbdmFS) Drives() ([]string, error) {
	c, err := f.client()
	if err != nil {
		return nil, err
	}
	names, err := c.Drives()
	if err != nil {
		return nil, err
	}
	// xbdm can list one drive under two names (HDD and Hdd1, say); report
	// each Aurora name once.
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		name := xbdm.FTPDriveName(n)
		if !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			out = append(out, name)
		}
	}
	return out, nil
}

func (f *xbdmFS) List(dir string) ([]Entry, error) {
	if Clean(dir) == "/" {
		drives, err := f.Drives()
		if err != nil {
			return nil, err
		}
		out := make([]Entry, len(drives))
		for i, d := range drives {
			out[i] = Entry{Name: d, Dir: true}
		}
		return out, nil
	}
	x, err := xpath(dir)
	if err != nil {
		return nil, err
	}
	c, err := f.client()
	if err != nil {
		return nil, err
	}
	list, err := c.List(x)
	if err != nil {
		return nil, f.resolve414(dir, x, err)
	}
	out := make([]Entry, 0, len(list))
	for _, e := range list {
		out = append(out, Entry{Name: e.Name, Dir: e.Dir, Size: e.Size, Modified: e.Modified})
	}
	return out, nil
}

func (f *xbdmFS) Size(p string) (int64, error) {
	x, err := xpath(p)
	if err != nil {
		return 0, err
	}
	c, err := f.client()
	if err != nil {
		return 0, err
	}
	n, err := c.Size(x)
	return n, notExist(p, err)
}

// download wraps a getfile stream so closing it early redials.
type download struct {
	f    *xbdmFS
	r    io.Reader
	left int64
}

func (d *download) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	d.left -= int64(n)
	return n, err
}

func (d *download) Close() error {
	if d.left > 0 {
		d.f.redial()
	}
	return nil
}

func (f *xbdmFS) Open(p string) (io.ReadCloser, error) {
	x, err := xpath(p)
	if err != nil {
		return nil, err
	}
	c, err := f.client()
	if err != nil {
		return nil, err
	}
	r, n, err := c.Get(x)
	if err != nil {
		return nil, f.resolve414(p, x, err)
	}
	return &download{f: f, r: r, left: n}, nil
}

func (f *xbdmFS) ReadHead(p string, n int) ([]byte, error) {
	r, err := f.Open(p)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	buf := make([]byte, n)
	got, err := io.ReadFull(r, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	return buf[:got], nil
}

func (f *xbdmFS) Create(p string, r io.Reader, size int64) error {
	x, err := xpath(p)
	if err != nil {
		return err
	}
	c, err := f.client()
	if err != nil {
		return err
	}
	if err := c.Send(x, r, size); err != nil {
		// A failed send can leave the socket mid-payload.
		f.redial()
		return err
	}
	return nil
}

func (f *xbdmFS) do(p string, op func(*xbdm.Client, string) error) error {
	x, err := xpath(p)
	if err != nil {
		return err
	}
	c, err := f.client()
	if err != nil {
		return err
	}
	return notExist(p, op(c, x))
}

func (f *xbdmFS) Mkdir(p string) error {
	return f.do(p, (*xbdm.Client).Mkdir)
}

func (f *xbdmFS) Remove(p string) error {
	return f.do(p, (*xbdm.Client).Delete)
}

func (f *xbdmFS) RemoveDir(p string) error {
	return f.do(p, (*xbdm.Client).RemoveDir)
}

func (f *xbdmFS) Rename(from, to string) error {
	xt, err := xpath(to)
	if err != nil {
		return err
	}
	return f.do(from, func(c *xbdm.Client, xf string) error { return c.Rename(xf, xt) })
}

func (f *xbdmFS) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c != nil {
		f.c.Close()
		f.c = nil
	}
	return nil
}

func (f *xbdmFS) Abort() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.c != nil {
		f.c.Abort()
	}
}
