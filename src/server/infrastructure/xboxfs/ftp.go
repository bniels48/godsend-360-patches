package xboxfs

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"time"

	goftp "github.com/jlaffaye/ftp"
)

// FTP tuning. These encode behaviour of Aurora's FtpDll observed against
// real consoles; see the comments on each use.
const (
	FTPPort        = 21
	FTPDialTimeout = 30 * time.Second
	// FTPWriteDeadline bounds a single socket write. A console that stops
	// reading its data channel leaves the write blocked on a zero TCP window
	// with retransmits backing off to minutes, so without a per-write
	// deadline the goroutine never returns and the session slot is held
	// forever. It bounds one write call, not the transfer: a chunk that
	// cannot move in this long means roughly half a KB/s.
	FTPWriteDeadline = 60 * time.Second
	// FTPListTimeout bounds one LIST. Aurora sometimes stalls opening the
	// PASV data channel after several consecutive listings.
	FTPListTimeout = 8 * time.Second
)

type ftpDeadlineConn struct{ net.Conn }

func (c ftpDeadlineConn) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(FTPWriteDeadline)); err != nil {
		return c.Conn.Write(b)
	}
	n, err := c.Conn.Write(b)
	_ = c.Conn.SetWriteDeadline(time.Time{})
	return n, err
}

// The dialer wraps both control and data connections (goftp dials both
// through it). Keepalive turns a silently dead console into an error within
// about 75s.
func ftpDial(network, address string) (net.Conn, error) {
	d := net.Dialer{Timeout: FTPDialTimeout, KeepAlive: 30 * time.Second}
	c, err := d.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return ftpDeadlineConn{c}, nil
}

type ftpFS struct {
	c *goftp.ServerConn
}

// ftpErr marks a 550 reply as not-exist. Anything else (a dead control
// connection, a timeout) stays a plain error, so callers do not mistake a
// broken session for a missing file.
func ftpErr(op, p string, err error) error {
	var te *textproto.Error
	if errors.As(err, &te) && te.Code == 550 {
		return fmt.Errorf("%s %s: %w (%v)", op, p, ErrNotExist, err)
	}
	return fmt.Errorf("%s %s: %v", op, p, err)
}

// Chdir changes the working directory and returns the server's spelling of
// it. Callers emulating an FTP session (the batch API) use it to avoid
// listing every ancestor.
func (f *ftpFS) Chdir(p string) (string, error) {
	if err := f.c.ChangeDir(Clean(p)); err != nil {
		return "", ftpErr("CWD", p, err)
	}
	dir, err := f.c.CurrentDir()
	if err != nil {
		return Clean(p), nil
	}
	return Clean(dir), nil
}

// DialFTP opens and logs into Aurora's FTP server.
func DialFTP(ip, user, pass string) (FS, error) {
	c, err := goftp.Dial(net.JoinHostPort(ip, fmt.Sprint(FTPPort)),
		goftp.DialWithTimeout(FTPDialTimeout),
		goftp.DialWithDialFunc(ftpDial),
		goftp.DialWithDisabledEPSV(true),
		goftp.DialWithDisabledUTF8(true))
	if err != nil {
		return nil, fmt.Errorf("FTP connect to %s failed: %v", ip, err)
	}
	if err := c.Login(user, pass); err != nil {
		c.Quit()
		return nil, fmt.Errorf("FTP login failed: %v", err)
	}
	return &ftpFS{c: c}, nil
}

func (f *ftpFS) Backend() string { return "ftp" }

func (f *ftpFS) Drives() ([]string, error) {
	entries, err := f.listRaw("/")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Dir {
			out = append(out, e.Name)
		}
	}
	return out, nil
}

// List changes into the directory and lists it relatively. Aurora answers
// "550 No such directory" to most absolute-path commands, so every path
// operation here works from the working directory.
func (f *ftpFS) List(dir string) ([]Entry, error) {
	dir = Clean(dir)
	if err := f.c.ChangeDir(dir); err != nil {
		return nil, ftpErr("CWD", dir, err)
	}
	return f.listRaw("")
}

func (f *ftpFS) listRaw(arg string) ([]Entry, error) {
	type result struct {
		entries []*goftp.Entry
		err     error
	}
	done := make(chan result, 1)
	go func() {
		e, err := f.c.List(arg)
		done <- result{e, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(FTPListTimeout):
		// The stalled LIST holds the session; tear it down so the goroutine
		// returns and the caller does not keep using a wedged connection.
		f.Abort()
		return nil, fmt.Errorf("LIST timed out after %s", FTPListTimeout)
	}
	if r.err != nil {
		return nil, fmt.Errorf("LIST: %v", r.err)
	}
	out := make([]Entry, 0, len(r.entries))
	for _, e := range r.entries {
		if e.Name == "." || e.Name == ".." {
			continue
		}
		out = append(out, Entry{
			Name:     e.Name,
			Dir:      e.Type == goftp.EntryTypeFolder,
			Size:     int64(e.Size),
			Modified: e.Time,
		})
	}
	return out, nil
}

func (f *ftpFS) Size(p string) (int64, error) {
	n, err := f.c.FileSize(Clean(p))
	if err != nil {
		return 0, ftpErr("SIZE", p, err)
	}
	return n, nil
}

// Open checks the file exists over the control connection before RETR.
//
// goftp dials the data connection before it sends RETR. On Aurora a RETR that
// then fails (550 for a missing file) leaves that connection queued on the
// server's single passive port, and every later transfer in the session is
// handed the previous one's connection: the next STOR stores zero bytes, the
// one after stores the previous payload. SIZE travels on the control
// connection only, so checking first means a missing file never gets a data
// connection the server will not consume.
func (f *ftpFS) Open(p string) (io.ReadCloser, error) {
	p = Clean(p)
	if _, err := f.Size(p); err != nil {
		return nil, err
	}
	r, err := f.c.Retr(p)
	if err != nil {
		return nil, fmt.Errorf("RETR %s: %v", p, err)
	}
	return r, nil
}

func (f *ftpFS) ReadHead(p string, n int) ([]byte, error) {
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

// Create deletes an existing file first: Aurora's FtpDll does not overwrite,
// STOR of an existing name answers "550 Could not create file".
func (f *ftpFS) Create(p string, r io.Reader, size int64) error {
	p = Clean(p)
	if _, err := f.c.FileSize(p); err == nil {
		if err := f.Remove(p); err != nil {
			return fmt.Errorf("replace %s: %v", p, err)
		}
	}
	if err := f.c.Stor(p, r); err != nil {
		return fmt.Errorf("STOR %s: %v", p, err)
	}
	return nil
}

func (f *ftpFS) Mkdir(p string) error {
	// Aurora answers an existing directory with an error; callers treat
	// MKD as idempotent, so failures are confirmed by checking it exists.
	p = Clean(p)
	if err := f.c.MakeDir(p); err != nil {
		if cwdErr := f.c.ChangeDir(p); cwdErr == nil {
			return nil
		}
		return fmt.Errorf("MKD %s: %v", p, err)
	}
	return nil
}

// Remove deletes from the parent directory: Aurora rejects absolute DELE.
func (f *ftpFS) Remove(p string) error {
	dir, leaf := Split(p)
	if err := f.c.ChangeDir(dir); err != nil {
		return f.c.Delete(Clean(p))
	}
	if err := f.c.Delete(leaf); err != nil {
		return ftpErr("DELE", p, err)
	}
	return nil
}

func (f *ftpFS) RemoveDir(p string) error {
	dir, leaf := Split(p)
	if err := f.c.ChangeDir(dir); err == nil {
		if err := f.c.RemoveDir(leaf); err == nil {
			return nil
		}
	}
	if err := f.c.RemoveDir(Clean(p)); err != nil {
		return fmt.Errorf("RMD %s: %v", p, err)
	}
	return nil
}

// Rename works from the source's parent. Within one directory the target is
// a bare name; across directories Aurora accepts an absolute RNTO.
func (f *ftpFS) Rename(from, to string) error {
	fromDir, fromLeaf := Split(from)
	toDir, toLeaf := Split(to)
	if err := f.c.ChangeDir(fromDir); err != nil {
		return f.c.Rename(Clean(from), Clean(to))
	}
	target := Clean(to)
	if fromDir == toDir {
		target = toLeaf
	}
	if err := f.c.Rename(fromLeaf, target); err != nil {
		return fmt.Errorf("RENAME %s -> %s: %v", from, to, err)
	}
	return nil
}

func (f *ftpFS) Close() error { return f.c.Quit() }

// Abort closes the control connection. A write blocked on the data channel
// is a different socket and is released by FTPWriteDeadline instead.
func (f *ftpFS) Abort() { _ = f.c.Quit() }
