// Package xboxfs is GODsend's one way to touch files on a console.
//
// A console can be reached over two protocols:
//
//   - FTP, served by Aurora. Only exists while Aurora is the running title.
//   - xbdm, the debug monitor (TCP 730) that Xbox 360 Neighborhood uses.
//     Loaded as a DashLaunch plugin, so it is up on any dash and in games,
//     but it serves a single client at a time.
//
// Callers ask the Broker for a session with a purpose (Transfer, Read or
// Background) and get an FS back; they never pick a protocol. Paths are
// always written the way Aurora's FTP root shows them ("/Hdd1/Content/..."),
// whichever backend ends up carrying the request.
package xboxfs

import (
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"time"
)

// ErrNotExist is returned (wrapped) for a path that does not exist.
var ErrNotExist = os.ErrNotExist

// Entry is one item in a directory listing.
type Entry struct {
	Name     string
	Dir      bool
	Size     int64
	Modified time.Time
}

// FS is one open session with a console. It is not safe for concurrent use;
// Close it as soon as the work is done, because the console grants very few
// sessions (xbdm: one).
type FS interface {
	// Backend names the protocol carrying this session: "ftp" or "xbdm".
	Backend() string

	// Drives lists the console's drives as Aurora names them (Hdd1, Usb0).
	Drives() ([]string, error)
	// List returns a directory's entries without "." and "..".
	List(dir string) ([]Entry, error)
	// Size returns a file's size; errors.Is(err, ErrNotExist) when missing.
	Size(p string) (int64, error)
	// Open streams a whole file. The session must not be used again until
	// the reader is closed.
	Open(p string) (io.ReadCloser, error)
	// ReadHead returns up to n bytes from the start of a file.
	ReadHead(p string, n int) ([]byte, error)

	// Create writes size bytes from r to p, replacing any existing file.
	Create(p string, r io.Reader, size int64) error
	// Mkdir creates one directory; an existing one is not an error.
	Mkdir(p string) error
	// Remove deletes a file.
	Remove(p string) error
	// RemoveDir deletes an empty directory.
	RemoveDir(p string) error
	// Rename moves a file or directory.
	Rename(from, to string) error

	// Close ends the session and frees its slot.
	Close() error
	// Abort tears the session down from another goroutine, unblocking a
	// stalled call. The session is unusable afterwards; Close is still safe.
	Abort()
}

// Clean normalises a console path to "/Drive/a/b" form.
func Clean(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)
	return p
}

// Join joins path elements with forward slashes.
func Join(elem ...string) string { return Clean(path.Join(elem...)) }

// Split splits "/a/b/c" into ("/a/b", "c").
func Split(p string) (dir, leaf string) {
	p = Clean(p)
	dir, leaf = path.Split(p)
	if dir != "/" {
		dir = strings.TrimSuffix(dir, "/")
	}
	return dir, leaf
}

// IsNotExist reports whether err means the path does not exist.
func IsNotExist(err error) bool { return errors.Is(err, ErrNotExist) }
