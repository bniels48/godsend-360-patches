// Package xbdm is a minimal client for the Xbox 360 debug monitor (the
// service Xbox 360 Neighborhood talks to, TCP 730). It implements only what a
// file transfer needs: stat, mkdir, delete, rename and sendfile.
//
// xbdm serves ONE client at a time and has no authentication. A second
// connection hangs silently without a banner, so Dial bounds the handshake and
// callers are expected to fall back to FTP when it fails.
package xbdm

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	Port             = 730
	HandshakeTimeout = 6 * time.Second
	ReplyTimeout     = 30 * time.Second
	// WriteDeadline bounds one socket write so a console that stops reading
	// cannot park a transfer forever.
	WriteDeadline = 60 * time.Second
	// SendReplyTimeout bounds the wait for sendfile's final reply, which
	// comes after the console has flushed and closed the file; slow USB
	// flash can take a while for a large one.
	SendReplyTimeout = 5 * time.Minute
	// MaxFileSize is the largest file sendfile can describe (32-bit length).
	MaxFileSize = int64(1<<32 - 1)
)

// ErrNotFound is returned for a path that does not exist.
var ErrNotFound = errors.New("xbdm: file not found")

// ErrAccessDenied is xbdm's 414. getfile and dirlist also answer it for a
// missing path, so callers that need to tell the two apart ask Size, which
// answers 402 for a missing path.
var ErrAccessDenied = errors.New("xbdm: access denied")

// Reply codes this client acts on.
const (
	codeOK           = 200
	codeConnected    = 201
	codeMultiline    = 202
	codeBinary       = 203
	codeSendBinary   = 204
	codeNotFound     = 402
	codeAccessDenied = 414 // also what getfile/dirlist answer for a missing path
	codeExists       = 410
)

// Client is one xbdm session.
type Client struct {
	raw  net.Conn // for writes that must not get WriteDeadline (Close)
	conn net.Conn
	r    *bufio.Reader
}

type deadlineConn struct{ net.Conn }

func (c deadlineConn) Write(p []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(WriteDeadline)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// Dial connects and waits for the "201- connected" banner. A console whose
// xbdm slot is taken accepts the TCP connection but never sends it.
func Dial(ip string, port int) (*Client, error) {
	if port == 0 {
		port = Port
	}
	nc, err := net.DialTimeout("tcp", net.JoinHostPort(ip, strconv.Itoa(port)), HandshakeTimeout)
	if err != nil {
		return nil, err
	}
	c := &Client{raw: nc, conn: deadlineConn{nc}, r: bufio.NewReader(nc)}
	nc.SetReadDeadline(time.Now().Add(HandshakeTimeout))
	line, err := c.readLine()
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("xbdm: no banner (session busy?): %v", err)
	}
	if !strings.HasPrefix(line, strconv.Itoa(codeConnected)) {
		nc.Close()
		return nil, fmt.Errorf("xbdm: unexpected banner %q", line)
	}
	return c, nil
}

// Close ends the session politely so the single slot is released.
func (c *Client) Close() {
	if c == nil || c.conn == nil {
		return
	}
	c.raw.SetWriteDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(c.raw, "bye\r\n")
	c.conn.Close()
	c.conn = nil
}

// Abort drops the socket without the courtesy "bye". Safe to call from a
// watchdog goroutine to unblock a stalled Send.
func (c *Client) Abort() {
	if c != nil && c.conn != nil {
		c.conn.Close()
	}
}

func (c *Client) readLine() (string, error) {
	l, err := c.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(l, "\r\n"), nil
}

func (c *Client) reply() (int, string, error) {
	return c.replyWithin(ReplyTimeout)
}

func (c *Client) replyWithin(d time.Duration) (int, string, error) {
	c.conn.SetReadDeadline(time.Now().Add(d))
	line, err := c.readLine()
	if err != nil {
		return 0, "", err
	}
	code := 0
	if len(line) >= 3 {
		code, _ = strconv.Atoi(line[:3])
	}
	// Multiline replies (202) end with a lone ".".
	if code == codeMultiline {
		var body []string
		for {
			l, err := c.readLine()
			if err != nil {
				return code, "", err
			}
			if l == "." {
				break
			}
			body = append(body, l)
		}
		return code, strings.Join(body, "\n"), nil
	}
	return code, line, nil
}

func (c *Client) do(cmd string) (int, string, error) {
	c.conn.SetWriteDeadline(time.Now().Add(WriteDeadline))
	if _, err := io.WriteString(c.conn, cmd+"\r\n"); err != nil {
		return 0, "", err
	}
	return c.reply()
}

// Path converts a GODsend FTP-style path ("/Hdd1/Content/x") to an xbdm path
// (`HDD:\Content\x`). Aurora's FTP root names drives Hdd1, Usb0, ...; xbdm
// calls the same drives HDD, USB0, ... ok is false for the bare root, which has
// no xbdm equivalent (use Drives instead).
func Path(p string) (string, bool) {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.Trim(p, "/")
	drive, rest, _ := strings.Cut(p, "/")
	drive = strings.TrimSuffix(drive, ":")
	if drive == "" {
		return "", false
	}
	return DriveName(drive) + `:\` + strings.ReplaceAll(rest, "/", `\`), true
}

// DriveName maps an Aurora FTP drive name to its xbdm name.
func DriveName(ftp string) string {
	if strings.EqualFold(ftp, "Hdd1") {
		return "HDD"
	}
	return strings.ToUpper(ftp)
}

// FTPDriveName maps an xbdm drive name back to Aurora's FTP spelling, so
// paths built from a drive list look the same whichever backend produced it.
func FTPDriveName(x string) string {
	u := strings.ToUpper(x)
	switch {
	case u == "HDD":
		return "Hdd1"
	case strings.HasPrefix(u, "USB") && len(u) > 3:
		return "Usb" + u[3:]
	case u == "GAME":
		return "Game"
	}
	return x
}

func quote(s string) string { return `"` + s + `"` }

// Size returns a file's size, or ErrNotFound.
func (c *Client) Size(path string) (int64, error) {
	code, body, err := c.do("getfileattributes name=" + quote(path))
	if err != nil {
		return 0, err
	}
	if code == codeNotFound {
		return 0, ErrNotFound
	}
	if code == codeAccessDenied {
		return 0, ErrAccessDenied
	}
	if code != codeMultiline {
		return 0, fmt.Errorf("xbdm getfileattributes: %s", body)
	}
	return parseEntry(body).Size, nil
}

// Entry is one dirlist line.
type Entry struct {
	Name     string
	Size     int64
	Dir      bool
	Modified time.Time
}

// parseEntry reads `name="x" sizehi=0x0 sizelo=0x10 ... changehi=.. changelo=.. directory`.
func parseEntry(line string) Entry {
	var e Entry
	if i := strings.Index(line, `name="`); i >= 0 {
		rest := line[i+6:]
		if j := strings.IndexByte(rest, '"'); j >= 0 {
			e.Name = rest[:j]
			line = line[:i] + rest[j+1:]
		}
	}
	var sizeHi, sizeLo, chHi, chLo uint64
	for _, f := range strings.Fields(line) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			if f == "directory" {
				e.Dir = true
			}
			continue
		}
		n, _ := strconv.ParseUint(strings.TrimPrefix(v, "0x"), 16, 64)
		switch k {
		case "sizehi":
			sizeHi = n
		case "sizelo":
			sizeLo = n
		case "changehi":
			chHi = n
		case "changelo":
			chLo = n
		}
	}
	e.Size = int64(sizeHi<<32 | sizeLo)
	if ft := int64(chHi<<32 | chLo); ft > 0 {
		// FILETIME: 100ns ticks since 1601-01-01.
		const epochDiff = 116444736000000000
		e.Modified = time.Unix(0, (ft-epochDiff)*100).UTC()
	}
	return e
}

// List returns the entries of a directory ("HDD:\\Content").
func (c *Client) List(dir string) ([]Entry, error) {
	if !strings.HasSuffix(dir, `\`) && strings.HasSuffix(dir, ":") {
		dir += `\`
	}
	code, body, err := c.do("dirlist name=" + quote(dir))
	if err != nil {
		return nil, err
	}
	if code == codeNotFound {
		return nil, ErrNotFound
	}
	if code == codeAccessDenied {
		return nil, ErrAccessDenied
	}
	if code != codeMultiline {
		return nil, fmt.Errorf("xbdm dirlist %s: %s", dir, body)
	}
	var out []Entry
	for _, l := range strings.Split(body, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, parseEntry(l))
	}
	return out, nil
}

// Drives lists drive names (HDD, USB0, ...).
func (c *Client) Drives() ([]string, error) {
	code, body, err := c.do("drivelist")
	if err != nil {
		return nil, err
	}
	if code != codeMultiline {
		return nil, fmt.Errorf("xbdm drivelist: %s", body)
	}
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if e := parseEntry(strings.Replace(l, "drivename=", "name=", 1)); e.Name != "" {
			out = append(out, e.Name)
		}
	}
	return out, nil
}

// Get starts a file download. The returned reader yields exactly the file's
// bytes; the session is unusable until it has been read to the end, so a
// caller that stops early must Abort (and redial) instead of reusing c.
// This xbdm build ignores getfile's offset/size, so there is no ranged read.
func (c *Client) Get(path string) (io.Reader, int64, error) {
	c.conn.SetWriteDeadline(time.Now().Add(WriteDeadline))
	if _, err := io.WriteString(c.conn, "getfile name="+quote(path)+"\r\n"); err != nil {
		return nil, 0, err
	}
	code, body, err := c.reply()
	if err != nil {
		return nil, 0, err
	}
	if code == codeNotFound {
		return nil, 0, ErrNotFound
	}
	if code == codeAccessDenied {
		return nil, 0, ErrAccessDenied
	}
	if code != codeBinary {
		return nil, 0, fmt.Errorf("xbdm getfile %s: %s", path, body)
	}
	var hdr [4]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return nil, 0, err
	}
	n := int64(uint32(hdr[0]) | uint32(hdr[1])<<8 | uint32(hdr[2])<<16 | uint32(hdr[3])<<24)
	return &deadlineReader{c: c, r: io.LimitReader(c.r, n)}, n, nil
}

// deadlineReader refreshes the read deadline per call so a long download is
// bounded per chunk, not as a whole.
type deadlineReader struct {
	c *Client
	r io.Reader
}

func (d *deadlineReader) Read(p []byte) (int, error) {
	d.c.conn.SetReadDeadline(time.Now().Add(ReplyTimeout))
	return d.r.Read(p)
}

// RemoveDir deletes an empty directory.
func (c *Client) RemoveDir(path string) error {
	code, body, err := c.do("delete name=" + quote(path) + " dir")
	if err != nil {
		return err
	}
	if code != codeOK {
		return fmt.Errorf("xbdm rmdir %s: %s", path, body)
	}
	return nil
}

// Mkdir creates one directory; an existing directory is not an error.
func (c *Client) Mkdir(path string) error {
	code, body, err := c.do("mkdir name=" + quote(path))
	if err != nil {
		return err
	}
	if code != codeOK && code != codeExists {
		return fmt.Errorf("xbdm mkdir %s: %s", path, body)
	}
	return nil
}

// MkdirAll creates every directory in path ("HDD:\a\b\c").
func (c *Client) MkdirAll(path string) error {
	drive, rest, _ := strings.Cut(path, `:\`)
	cur := drive + `:`
	for _, p := range strings.Split(rest, `\`) {
		if p == "" {
			continue
		}
		cur += `\` + p
		if err := c.Mkdir(cur); err != nil {
			return err
		}
	}
	return nil
}

// Delete removes a file.
func (c *Client) Delete(path string) error {
	code, body, err := c.do("delete name=" + quote(path))
	if err != nil {
		return err
	}
	if code == codeNotFound {
		return ErrNotFound
	}
	if code == codeAccessDenied {
		return ErrAccessDenied
	}
	if code != codeOK {
		return fmt.Errorf("xbdm delete %s: %s", path, body)
	}
	return nil
}

// Rename moves a file or directory.
func (c *Client) Rename(from, to string) error {
	code, body, err := c.do("rename name=" + quote(from) + " newname=" + quote(to))
	if err != nil {
		return err
	}
	if code != codeOK {
		return fmt.Errorf("xbdm rename: %s", body)
	}
	return nil
}

// Send streams exactly size bytes from r to path. sendfile truncates and
// overwrites an existing file, unlike Aurora's FTP STOR.
func (c *Client) Send(path string, r io.Reader, size int64) error {
	if size < 0 || size > MaxFileSize {
		return fmt.Errorf("xbdm: file size %d not sendable (limit %d)", size, MaxFileSize)
	}
	code, body, err := c.do(fmt.Sprintf("sendfile name=%s length=0x%x", quote(path), size))
	if err != nil {
		return err
	}
	if code != codeSendBinary {
		return fmt.Errorf("xbdm sendfile %s: %s", path, body)
	}
	n, err := io.CopyN(c.conn, r, size)
	if err != nil {
		return fmt.Errorf("xbdm sendfile after %d/%d bytes: %v", n, size, err)
	}
	code, body, err = c.replyWithin(SendReplyTimeout)
	if err != nil {
		return err
	}
	if code != codeOK {
		return fmt.Errorf("xbdm sendfile %s: %s", path, body)
	}
	return nil
}
