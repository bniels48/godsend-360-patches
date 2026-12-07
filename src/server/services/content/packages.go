// packages.go - reading LIVE/PIRS/CON package headers: title ID, content type, display text.
package content

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf16"

	"godsend/infrastructure/xboxfs"
)

// minXboxPackageSize is the smallest a real content package can be: the
// LIVE/PIRS/CON header alone runs past 0x368 bytes. Anything shorter in a
// content folder is a partial or mis-delivered write, not installed content.
const minXboxPackageSize = 0x400

// readFile downloads a small remote file over an open session.
func (s *Service) readFile(conn xboxfs.FS, path string) ([]byte, error) {
	return xboxfs.ReadFile(conn, path)
}

// readHeader downloads the start of a remote package: enough for the
// content type, title ID, and the English display name and description.
// It used to read 1 KB, which stops just short of the display name at 0x411.
func (s *Service) readHeader(conn xboxfs.FS, path string) ([]byte, error) {
	buf, err := conn.ReadHead(path, packageTextEnd)
	if err != nil {
		return nil, err
	}
	if len(buf) < 0x368 {
		return nil, fmt.Errorf("header too short")
	}
	return buf, nil
}

// Offsets of the first-locale (English) strings in a LIVE/PIRS/CON header.
// Each locale slot is 0x80 bytes of big-endian UTF-16.
const (
	packageNameOffset        = 0x411
	packageDescriptionOffset = 0xD11
	packageTextSlot          = 0x80
	packageTextEnd           = packageDescriptionOffset + packageTextSlot
)

// parsePackageText returns the English display name and description stored
// in a package header, which is what the console's own storage screen shows.
// Missing or unreadable text comes back empty.
func parsePackageText(h []byte) (name, description string) {
	if title, _ := parseXboxHeaderBytes(h); title == "" {
		return "", ""
	}
	return utf16BEField(h, packageNameOffset), utf16BEField(h, packageDescriptionOffset)
}

func utf16BEField(h []byte, offset int) string {
	if len(h) < offset+packageTextSlot {
		return ""
	}
	units := make([]uint16, 0, packageTextSlot/2)
	for i := offset; i+1 < offset+packageTextSlot; i += 2 {
		u := binary.BigEndian.Uint16(h[i : i+2])
		if u == 0 {
			break
		}
		units = append(units, u)
	}
	text := strings.TrimSpace(string(utf16.Decode(units)))
	// Drop control characters so a malformed header cannot inject layout.
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, text)
}

// packageTextCache remembers names already read, keyed by path and size, so a
// rescan does not fetch every header again. A replaced file has a new size.
var packageTextCache sync.Map // map[string][2]string

// packageText reads a remote package's display name and description. Small
// packages are read whole rather than cut off after the header, so no
// transfer is aborted midway - Aurora's FTP server is touchy about that,
// and over xbdm an early stop costs a reconnect.
func (s *Service) packageText(conn xboxfs.FS, path string, size int64) (string, string) {
	key := fmt.Sprintf("%s|%d", strings.ToLower(path), size)
	if v, ok := packageTextCache.Load(key); ok {
		pair := v.([2]string)
		return pair[0], pair[1]
	}
	var h []byte
	var err error
	if size > 0 && size <= 512<<10 {
		h, err = s.readFile(conn, path)
	} else {
		h, err = s.readHeader(conn, path)
	}
	if err != nil {
		return "", ""
	}
	name, description := parsePackageText(h)
	packageTextCache.Store(key, [2]string{name, description})
	return name, description
}

// ContentTypeNames maps Xbox content type hex to human-readable names.
var ContentTypeNames = map[string]string{
	"00000000": "Game",
	"00000001": "Game DLC",
	"00000002": "DLC / Add-on",
	"00000003": "Avatar Item",
	"00000005": "Game Demo",
	"00000009": "Video",
	"00000010": "XNA Game",
	"00001000": "XBLA Title",
	"00002000": "XNA / XBLIG",
	"00005000": "Original Xbox Game",
	"00009000": "DLC / Add-on",
	"000B0000": "Title Update",
	"00040000": "System Update",
	"00030000": "Gamer Picture",
	"00020000": "Theme",
}

func contentTypeName(ct string) string {
	if n, ok := ContentTypeNames[strings.ToLower(ct)]; ok {
		return n
	}
	return "Content (" + ct + ")"
}

// parseXboxHeaderBytes reads a LIVE/PIRS/CON header from a byte slice and
// returns (TitleID hex, ContentType hex). Used when scanning over FTP.
func parseXboxHeaderBytes(h []byte) (string, string) {
	if len(h) < 0x368 {
		return "", ""
	}
	magic := string(h[0:4])
	if magic != "LIVE" && magic != "PIRS" && magic != "CON " {
		return "", ""
	}
	titleID := strings.ToUpper(fmt.Sprintf("%X", h[0x360:0x364]))
	ct := fmt.Sprintf("%08X", binary.BigEndian.Uint32(h[0x344:0x348]))
	return titleID, ct
}

// packageContentType reads the content type from a local LIVE/PIRS/CON
// package, or returns "" if the file is not one.
func packageContentType(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := make([]byte, 0x368)
	if _, err := io.ReadFull(f, h); err != nil {
		return ""
	}
	_, ct := parseXboxHeaderBytes(h)
	return ct
}

func joinFtpPath(parts ...string) string {
	return strings.Join(parts, "/")
}
