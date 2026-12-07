// content.go - DLC / Title Update discovery and management service.
package content

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"godsend/app"
	"godsend/infrastructure/ftp"
	"godsend/infrastructure/helpers"
	"godsend/infrastructure/torrent"
	"godsend/models"
	"godsend/utils"

	goftp "github.com/jlaffaye/ftp"
)

// Service handles DLC/TU discovery, scanning, and queueing.
type Service struct {
	App     *app.App
	FTP     *ftp.Service
	Torrent *torrent.Service
}

// contentMarker is the JSON shape written to .godsend.json on the Xbox
// so the scanner can map an installed file back to its source metadata.
type contentMarker struct {
	FileName     string `json:"file_name"`
	DisplayName  string `json:"display_name"`
	Source       string `json:"source"`
	SourceURL    string `json:"source_url,omitempty"`
	Size         int64  `json:"size"`
	DownloadedAt string `json:"downloaded_at"`
}

const godsendMarkerName = ".godsend.json"

// minXboxPackageSize is the smallest a real content package can be: the
// LIVE/PIRS/CON header alone runs past 0x368 bytes. Anything shorter in a
// content folder is a partial or mis-delivered write, not installed content.
const minXboxPackageSize = 0x400

// ftpReadFile downloads a small remote file via an open FTP connection.
func (s *Service) ftpReadFile(conn *goftp.ServerConn, path string) ([]byte, error) {
	r, err := ftp.RetrExisting(conn, path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// ftpReadHeader downloads the start of a remote package: enough for the
// content type, title ID, and the English display name and description.
// It used to read 1 KB, which stops just short of the display name at 0x411.
func (s *Service) ftpReadHeader(conn *goftp.ServerConn, path string) ([]byte, error) {
	r, err := ftp.RetrExisting(conn, path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	buf := make([]byte, packageTextEnd)
	n, _ := io.ReadFull(r, buf)
	if n < 0x368 {
		return nil, fmt.Errorf("header too short")
	}
	return buf[:n], nil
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
// transfer is aborted midway - Aurora's FTP server is touchy about that.
func (s *Service) packageText(conn *goftp.ServerConn, path string, size int64) (string, string) {
	key := fmt.Sprintf("%s|%d", strings.ToLower(path), size)
	if v, ok := packageTextCache.Load(key); ok {
		pair := v.([2]string)
		return pair[0], pair[1]
	}
	var h []byte
	var err error
	if size > 0 && size <= 512<<10 {
		h, err = s.ftpReadFile(conn, path)
	} else {
		h, err = s.ftpReadHeader(conn, path)
	}
	if err != nil {
		return "", ""
	}
	name, description := parsePackageText(h)
	packageTextCache.Store(key, [2]string{name, description})
	return name, description
}

// writeContentMarker creates or updates the .godsend.json marker in the
// Xbox content directory so ScanInstalledContent can recover rich metadata.
func (s *Service) writeContentMarker(conn *goftp.ServerConn, basePath string, item models.ContentItem) error {
	markerPath := joinFtpPath(basePath, godsendMarkerName)
	var existing []contentMarker
	if data, err := s.ftpReadFile(conn, markerPath); err == nil {
		_ = json.Unmarshal(data, &existing)
	}

	// Replace any existing entry for the same file_name + source, otherwise append.
	found := false
	for i := range existing {
		if strings.EqualFold(existing[i].FileName, item.FileName) &&
			strings.EqualFold(existing[i].Source, item.Source) {
			existing[i].DisplayName = item.DisplayName
			existing[i].SourceURL = item.SourceURL
			existing[i].Size = item.Size
			existing[i].DownloadedAt = time.Now().UTC().Format(time.RFC3339)
			found = true
			break
		}
	}
	if !found {
		existing = append(existing, contentMarker{
			FileName:     item.FileName,
			DisplayName:  item.DisplayName,
			Source:       item.Source,
			SourceURL:    item.SourceURL,
			Size:         item.Size,
			DownloadedAt: time.Now().UTC().Format(time.RFC3339),
		})
	}

	data, err := json.Marshal(existing)
	if err != nil {
		return err
	}
	if err := conn.Stor(markerPath, bytes.NewReader(data)); err != nil {
		return err
	}
	// The read above used to be a bare RETR, which on a first install fails
	// with 550 and leaves its data connection queued on Aurora's passive port.
	// Every later transfer in the session then received the previous one's
	// bytes: this marker stored nothing and the package stored this JSON.
	// ftpReadFile now checks existence first; verifying here catches anything
	// else that shifts a session.
	return ftp.VerifyRemoteSize(conn, markerPath, int64(len(data)))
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

// ScanInstalledContent lists all DLC and TUs already present on the Xbox
// under /{drive}/Content/0000000000000000/{titleID}/.
func (s *Service) ScanInstalledContent(xboxIP, drive, titleID string) (*models.InstalledContentReport, error) {
	conn, err := s.FTP.ConnectWithRetry(xboxIP)
	if err != nil {
		return nil, err
	}
	// Closure so a mid-scan reconnect (see below) still cleans up the
	// currently-held conn on return - `defer s.FTP.QuitConn(conn)` would
	// capture the original pointer and leak the replacement.
	defer func() { s.FTP.QuitConn(conn) }()

	driveClean := strings.TrimSuffix(drive, ":")
	base := fmt.Sprintf("/%s/Content/0000000000000000/%s", driveClean, strings.ToUpper(titleID))
	s.App.Logf("CONTENT SCAN: drive=%s base=%s", drive, base)

	// Xbox FTP servers may ignore absolute paths in List(); navigate first.
	if err := conn.ChangeDir(base); err != nil {
		s.App.Logf("CONTENT SCAN: ChangeDir error for %s: %v", base, err)
		return &models.InstalledContentReport{TitleID: strings.ToUpper(titleID)}, nil
	}
	entries, err := conn.List("")
	if err != nil {
		s.App.Logf("CONTENT SCAN: list error for %s: %v", base, err)
		return &models.InstalledContentReport{TitleID: strings.ToUpper(titleID)}, nil
	}
	s.App.Logf("CONTENT SCAN: found %d entries in %s", len(entries), base)

	var dlcs, tus []models.ContentItem
	for idx, e := range entries {
		// Aurora's FTP server has been observed to stall when consecutive
		// data-channel (PASV) opens happen too quickly. Give the server a
		// brief breather between subfolder lists.
		if idx > 0 {
			time.Sleep(150 * time.Millisecond)
		}
		s.App.Logf("CONTENT SCAN: processing entry %s", e.Name)
		if e.Type != goftp.EntryTypeFolder {
			s.App.Logf("CONTENT SCAN: skipping non-folder %s", e.Name)
			continue
		}
		ct := strings.ToLower(e.Name)
		if len(ct) != 8 || !helpers.IsHexString(ct) {
			s.App.Logf("CONTENT SCAN: skipping non-hex folder %s", e.Name)
			continue
		}
		if err := conn.ChangeDir(joinFtpPath(base, e.Name)); err != nil {
			s.App.Logf("CONTENT SCAN: ChangeDir error for %s: %v", joinFtpPath(base, e.Name), err)
			continue
		}
		// Bounded-time List so a stalled subfolder cannot hang the whole scan.
		subFiles, listErr := listWithTimeout(conn, 8*time.Second)
		if listErr != nil {
			// Aurora's FTP server intermittently stalls on consecutive PASV
			// data-channel opens within the same session. Drop the poisoned
			// conn and retry the subfolder once with a fresh connection - the
			// first List on a brand-new conn reliably succeeds.
			s.App.Logf("CONTENT SCAN: List timeout for %s - reconnecting and retrying", e.Name)
			s.FTP.QuitConn(conn)
			newConn, rerr := s.FTP.ConnectWithRetry(xboxIP)
			if rerr != nil {
				s.App.Logf("CONTENT SCAN: reconnect failed: %v", rerr)
				conn = nil
				break
			}
			conn = newConn
			if err := conn.ChangeDir(joinFtpPath(base, e.Name)); err != nil {
				s.App.Logf("CONTENT SCAN: ChangeDir after reconnect failed for %s: %v", e.Name, err)
				continue
			}
			subFiles, listErr = listWithTimeout(conn, 8*time.Second)
			if listErr != nil {
				s.App.Logf("CONTENT SCAN: List still failed after reconnect for %s: %v", e.Name, listErr)
				continue
			}
			s.App.Logf("CONTENT SCAN: reconnect recovered %s (%d entries)", e.Name, len(subFiles))
		}
		var size int64
		var fileNames []string
		var hasMarker bool
		for _, sf := range subFiles {
			if sf.Type == goftp.EntryTypeFile {
				// Skip GODsend marker files; Xbox ignores them.
				if strings.EqualFold(sf.Name, godsendMarkerName) {
					hasMarker = true
					continue
				}
				if strings.HasPrefix(strings.ToLower(sf.Name), ".godsend") {
					continue
				}
				size += int64(sf.Size)
				fileNames = append(fileNames, sf.Name)
			}
		}
		item := models.ContentItem{
			TitleID:     strings.ToUpper(titleID),
			ContentType: ct,
			DisplayName: contentTypeName(ct),
			Size:        size,
			Installed:   true,
			Active:      false,
		}
		if len(fileNames) > 0 {
			item.FileName = fileNames[0]
		}
		s.App.Logf("CONTENT SCAN: ct=%s file=%s count=%d", ct, item.FileName, len(fileNames))
		s.App.Logf("CONTENT SCAN: created item %s (%s)", item.DisplayName, item.ContentType)

		// Read .godsend.json markers only when the directory listing showed
		// the marker file - otherwise we'd pay an FTP RETR roundtrip per
		// subfolder just to learn the file is missing.
		markersByFile := map[string]contentMarker{}
		if hasMarker {
			markerPath := joinFtpPath(".", godsendMarkerName)
			if data, err := s.ftpReadFile(conn, markerPath); err == nil {
				var markers []contentMarker
				if json.Unmarshal(data, &markers) == nil {
					for _, m := range markers {
						markersByFile[strings.ToLower(m.FileName)] = m
					}
					if m, ok := markersByFile[strings.ToLower(item.FileName)]; ok && item.FileName != "" {
						item.DisplayName = m.DisplayName
						item.Source = m.Source
						item.SourceURL = m.SourceURL
						item.Size = m.Size
					}
				}
			}
		}

		// Change back to base directory for next iteration
		if err := conn.ChangeDir(base); err != nil {
			s.App.Logf("CONTENT SCAN: failed to change back to base: %v", err)
			// Continue anyway - next iteration will try to change dir and likely fail
		}

		// Determine true content type: trust folder name for known types, but
		// read file header when the folder name is an unknown / non-DLC/TU type.
		s.App.Logf("CONTENT SCAN: determining true CT for folder %s (ct=%s)", e.Name, ct)
		trueCT := ct
		if item.FileName != "" && ct != "00000002" && ct != "00000001" && !isTUContentType(ct) {
			headerPath := joinFtpPath(base, e.Name, item.FileName)
			if h, err := s.ftpReadHeader(conn, headerPath); err == nil {
				_, headerCT := parseXboxHeaderBytes(h)
				if headerCT != "" {
					s.App.Logf("CONTENT SCAN: header says ct=%s for folder %s", headerCT, ct)
					trueCT = strings.ToLower(headerCT)
					item.ContentType = trueCT
					// Only overwrite generic display name; preserve marker-enriched name.
					if item.DisplayName == "" || item.DisplayName == contentTypeName(ct) {
						item.DisplayName = contentTypeName(trueCT)
					}
				}
			} else {
				s.App.Logf("CONTENT SCAN: header read error for %s: %v", headerPath, err)
			}
		} else {
			s.App.Logf("CONTENT SCAN: using folder name as CT: %s", trueCT)
		}

		if isTUContentType(trueCT) {
			// One row per TU file in the folder so the user can independently
			// activate / deactivate each one. A file ending in `.disabled` is
			// treated as installed-but-inactive - Aurora and the Xbox loader
			// ignore non-matching filenames, so renaming is a safe toggle.
			//
			// Display name + version come from the bare (without `.disabled`)
			// filename via tuMetaFromFiles so a single-file folder produces a
			// clean "Title Update vN" label.
			for _, sf := range subFiles {
				if sf.Type != goftp.EntryTypeFile {
					continue
				}
				if strings.EqualFold(sf.Name, godsendMarkerName) ||
					strings.HasPrefix(strings.ToLower(sf.Name), ".godsend") {
					continue
				}
				if int64(sf.Size) < minXboxPackageSize {
					// Too small to carry a LIVE/PIRS/CON header, so it is
					// debris from a failed transfer rather than content.
					// Reporting it as installed - and, for a title update,
					// as active - would have the console try to load it.
					s.App.Logf("CONTENT SCAN: ignoring %s (%d bytes): too small to be a package", sf.Name, sf.Size)
					continue
				}
				bare := strings.TrimSuffix(sf.Name, ".disabled")
				active := !strings.HasSuffix(strings.ToLower(sf.Name), ".disabled")
				display, _ := tuMetaFromFiles([]*goftp.Entry{{Name: bare, Type: goftp.EntryTypeFile, Size: sf.Size}})
				tuItem := models.ContentItem{
					TitleID:     strings.ToUpper(titleID),
					ContentType: trueCT,
					DisplayName: display,
					FileName:    sf.Name,
					Size:        int64(sf.Size),
					Installed:   true,
					Active:      active,
					Drive:       driveClean,
				}
				// Per-file marker enrichment (match by bare name so a
				// `.disabled` rename doesn't break the link to its source).
				if m, ok := markersByFile[strings.ToLower(bare)]; ok {
					if m.DisplayName != "" {
						tuItem.DisplayName = m.DisplayName
					}
					tuItem.Source = m.Source
					tuItem.SourceURL = m.SourceURL
					if m.Size > 0 {
						tuItem.Size = m.Size
					}
				}
				tus = append(tus, tuItem)
				s.App.Logf("CONTENT SCAN: added TU %s (%s, active=%v, file=%s)", tuItem.DisplayName, tuItem.ContentType, tuItem.Active, tuItem.FileName)
			}
		} else if trueCT == "00000002" || trueCT == "00000001" || trueCT == "00009000" {
			// One row per DLC file in the folder. Xbox 360 bundles every DLC
			// for a title into a single 00000002 directory, so picking just
			// fileNames[0] previously hid all but the first installed file
			// from the UI. Each row carries its own filename so the renderer
			// can target deletes / moves precisely.
			// 00009000 is a non-standard content type seen in some Minerva/
			// No-Intro DLC archives - the file header confirms it.
			for _, sf := range subFiles {
				if sf.Type != goftp.EntryTypeFile {
					continue
				}
				if strings.EqualFold(sf.Name, godsendMarkerName) ||
					strings.HasPrefix(strings.ToLower(sf.Name), ".godsend") {
					continue
				}
				if int64(sf.Size) < minXboxPackageSize {
					// Too small to carry a LIVE/PIRS/CON header, so it is
					// debris from a failed transfer rather than content.
					// Reporting it as installed - and, for a title update,
					// as active - would have the console try to load it.
					s.App.Logf("CONTENT SCAN: ignoring %s (%d bytes): too small to be a package", sf.Name, sf.Size)
					continue
				}
				dlcItem := models.ContentItem{
					TitleID:     strings.ToUpper(titleID),
					ContentType: trueCT,
					FileName:    sf.Name,
					Size:        int64(sf.Size),
					Installed:   true,
					Active:      false,
					Drive:       driveClean,
					DisplayName: sf.Name,
				}
				// The package's own header names it the way the console's
				// storage screen does. Without this, content installed by the
				// console or Aurora showed up as a raw 32-character filename.
				if name, description := s.packageText(conn, joinFtpPath(base, e.Name, sf.Name), int64(sf.Size)); name != "" {
					dlcItem.DisplayName = name
					dlcItem.Description = description
				}
				// Per-file marker enrichment so each bundled DLC keeps its
				// own display name / source / source-url. Without this, the
				// previous code reused fileNames[0]'s marker data for every
				// file in the folder.
				if m, ok := markersByFile[strings.ToLower(sf.Name)]; ok {
					if m.DisplayName != "" {
						dlcItem.DisplayName = m.DisplayName
					}
					dlcItem.Source = m.Source
					dlcItem.SourceURL = m.SourceURL
					if m.Size > 0 {
						dlcItem.Size = m.Size
					}
				}
				dlcs = append(dlcs, dlcItem)
				s.App.Logf("CONTENT SCAN: added DLC %s (%s, file=%s)", dlcItem.DisplayName, dlcItem.ContentType, dlcItem.FileName)
			}
		} else {
			s.App.Logf("CONTENT SCAN: ct=%s not DLC/TU, skipping", ct)
		}
	}

	return &models.InstalledContentReport{
		TitleID:      strings.ToUpper(titleID),
		DLCs:         dlcs,
		TitleUpdates: tus,
	}, nil
}

// SetTUActive activates or deactivates a single TU file under
// /{drive}/Content/0000000000000000/{TitleID}/{ContentType}/.
//
// Activation strategy: a bare filename is "active"; a `<name>.disabled`
// filename is "inactive". When activating, every other non-disabled sibling
// in the same folder is renamed to `.disabled` so only one TU is active.
func (s *Service) SetTUActive(xboxIP, drive, titleID, contentType, fileName string, setActive bool) error {
	conn, err := s.FTP.ConnectWithRetry(xboxIP)
	if err != nil {
		return err
	}
	// Closure so a reconnect below still quits the live connection - a plain
	// defer evaluated the original pointer and leaked the reconnected slot.
	defer func() { s.FTP.QuitConn(conn) }()
	if err := s.setTUActiveWithConn(conn, drive, titleID, contentType, fileName, setActive); err == nil {
		return nil
	}
	// One reconnect retry on a stalled session (Aurora FTP failure mode).
	s.FTP.QuitConn(conn)
	retry, rerr := s.FTP.ConnectWithRetry(xboxIP)
	if rerr != nil {
		return rerr
	}
	conn = retry
	return s.setTUActiveWithConn(conn, drive, titleID, contentType, fileName, setActive)
}

// setTUActiveWithConn is the core of SetTUActive on an already-held FTP
// session. The upload paths use it directly: they already own the console's
// per-IP connection slot, and ConnectWithRetry would deadlock on it.
// RegisterFTPHooks installs content-specific behaviour on the FTP layer so a
// retried install behaves like a first-attempt one. Without it a title update
// that only succeeded on retry would leave its older siblings active too.
// Call once at startup.
func RegisterFTPHooks(a *app.App) {
	ftp.ContentPostTransferHook = func(conn *goftp.ServerConn, drive, titleID, contentType, fileName string) error {
		if !isTUContentType(contentType) {
			return nil
		}
		svc := &Service{App: a}
		return svc.setTUActiveWithConn(conn, drive, titleID, contentType, fileName, true)
	}
}

// scheduleContentRetry persists a failed content install so it is retried
// forever, the same way a failed game transfer is. Content installs used to
// be fire-and-forget: a console that was asleep, busy, or briefly unreachable
// lost the install outright, while a game queued behind the same outage
// recovered on its own.
func (s *Service) scheduleContentRetry(queueKey, gameDir string, req models.ContentQueueRequest, xboxConn *models.XboxConnection, cause error) {
	s.App.Logf("CONTENT QUEUE: install of %s failed (%v) - scheduling for retry", req.DisplayName, cause)
	job := ftp.PendingFTPJob{
		ID:          helpers.SanitizeFilename(queueKey) + "_" + strconv.FormatInt(time.Now().UnixNano(), 36),
		GameName:    queueKey,
		Type:        "content",
		SourceDir:   gameDir,
		XboxIP:      xboxConn.IP,
		Drive:       xboxConn.Drive,
		TitleID:     req.TitleID,
		ContentType: req.ContentType,
		CreatedAt:   time.Now(),
	}
	s.FTP.SchedulePendingFTP(job)
}

func (s *Service) setTUActiveWithConn(conn *goftp.ServerConn, drive, titleID, contentType, fileName string, setActive bool) error {
	driveClean := strings.TrimSuffix(drive, ":")
	folder := fmt.Sprintf("/%s/Content/0000000000000000/%s/%s",
		driveClean, strings.ToUpper(titleID), strings.ToLower(contentType))

	bare := strings.TrimSuffix(fileName, ".disabled")
	disabled := bare + ".disabled"

	// Aurora's FTP server replies "550 No such directory" to commands with
	// absolute paths in some configurations; CD into the folder first and
	// operate on bare filenames.
	if err := conn.ChangeDir(folder); err != nil {
		s.App.Logf("CONTENT SET-ACTIVE: ChangeDir %s: %v", folder, err)
		return err
	}

	if setActive {
		// Rename the target back to bare if it's currently disabled.
		// (Ignore "550" / file-not-found - the user may have clicked twice.)
		_ = conn.Rename(disabled, bare)

		// Deactivate every other active TU file in this folder.
		entries, err := listWithTimeout(conn, 8*time.Second)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Type != goftp.EntryTypeFile {
				continue
			}
			if strings.EqualFold(e.Name, bare) {
				continue
			}
			lower := strings.ToLower(e.Name)
			if strings.HasSuffix(lower, ".disabled") || strings.HasPrefix(lower, ".godsend") {
				continue
			}
			if rerr := conn.Rename(e.Name, e.Name+".disabled"); rerr != nil {
				s.App.Logf("CONTENT SET-ACTIVE: failed to disable sibling %s: %v", e.Name, rerr)
			} else {
				s.App.Logf("CONTENT SET-ACTIVE: disabled sibling %s", e.Name)
			}
		}
		s.App.Logf("CONTENT SET-ACTIVE: activated %s in %s", bare, folder)
		return nil
	}

	// Deactivating: rename bare → .disabled.
	if err := conn.Rename(bare, disabled); err != nil {
		return fmt.Errorf("rename to disabled failed: %v", err)
	}
	s.App.Logf("CONTENT SET-ACTIVE: deactivated %s in %s", bare, folder)
	return nil
}

// listWithTimeout runs conn.List("") under a hard deadline so a stalled
// PASV data-channel open (a known Aurora FTP failure mode after several
// consecutive listings) can't hang the whole scan indefinitely.
//
// On timeout the goroutine running List may continue to leak in the
// background until the FTP server eventually responds or the connection is
// closed by the caller's QuitConn - both are bounded by the deferred Quit.
func listWithTimeout(conn *goftp.ServerConn, d time.Duration) ([]*goftp.Entry, error) {
	type result struct {
		entries []*goftp.Entry
		err     error
	}
	done := make(chan result, 1)
	go func() {
		e, err := conn.List("")
		done <- result{e, err}
	}()
	select {
	case r := <-done:
		return r.entries, r.err
	case <-time.After(d):
		return nil, fmt.Errorf("List timed out after %s", d)
	}
}

// tuMetaFromFiles derives a TU display name (from the highest TUxx file) and
// whether the TU is "active" (any file present) from an already-fetched FTP
// listing. Avoids a second ChangeDir/List on the same folder, which Aurora's
// FTP server has been observed to stall on.
func tuMetaFromFiles(entries []*goftp.Entry) (string, bool) {
	var bestVer int
	var fileCount int
	for _, e := range entries {
		if e.Type != goftp.EntryTypeFile {
			continue
		}
		fileCount++
		if v := extractTUVersion(e.Name); v > bestVer {
			bestVer = v
		}
	}
	name := "Title Update"
	if bestVer > 0 {
		name = "Title Update v" + strconv.Itoa(bestVer)
	}
	return name, fileCount > 0
}

// ============================================================
// Discovery - separated into DLC (Minerva/IA) and TU (XboxUnity)
// ============================================================

// DiscoverDLC fetches available DLC for a TitleID from Minerva and IA,
// merging with installed items from Xbox. Does NOT call XboxUnity.
func (s *Service) DiscoverDLC(titleID, gameName string, xboxIP, drive string) (*models.ContentManifest, error) {
	titleID = strings.ToUpper(titleID)
	manifest := &models.ContentManifest{
		TitleID:      titleID,
		GameName:     gameName,
		DLCs:         []models.ContentItem{},
		TitleUpdates: []models.ContentItem{},
	}

	var installed *models.InstalledContentReport
	if xboxIP != "" && drive != "" {
		scanned, err := s.ScanInstalledContent(xboxIP, drive, titleID)
		if err == nil {
			installed = scanned
		} else {
			s.App.Logf("CONTENT DISCOVER: installed scan error: %v", err)
		}
	}
	return s.discoverDLCWithInstalled(manifest, gameName, installed)
}

// DiscoverDLCWithInstalled merges a catalog lookup with an installed set the
// caller already has, instead of scanning the console for it. Callers that
// keep their own index of what is installed use this so a catalog lookup
// never has to wait for the console's FTP lock.
func (s *Service) DiscoverDLCWithInstalled(titleID, gameName string, installed *models.InstalledContentReport) (*models.ContentManifest, error) {
	titleID = strings.ToUpper(titleID)
	manifest := &models.ContentManifest{
		TitleID:      titleID,
		GameName:     gameName,
		DLCs:         []models.ContentItem{},
		TitleUpdates: []models.ContentItem{},
	}
	return s.discoverDLCWithInstalled(manifest, gameName, installed)
}

func (s *Service) discoverDLCWithInstalled(manifest *models.ContentManifest, gameName string, installed *models.InstalledContentReport) (*models.ContentManifest, error) {
	titleID := manifest.TitleID
	if installed != nil {
		manifest.DLCs = append(manifest.DLCs, installed.DLCs...)
		manifest.TitleUpdates = append(manifest.TitleUpdates, installed.TitleUpdates...)
		s.App.Logf("CONTENT DISCOVER: installed set has %d DLC, %d TU", len(installed.DLCs), len(installed.TitleUpdates))
	}

	// Search IA + Minerva for DLC only (no XboxUnity).
	s.App.Logf("CONTENT DISCOVER: starting Minerva scan for %s", gameName)
	candidates := s.discoverFromMinerva(gameName, titleID)
	s.App.Logf("CONTENT DISCOVER: Minerva returned %d items", len(candidates))
	candidates = append(candidates, s.discoverFromIA(gameName, titleID)...)
	s.App.Logf("CONTENT DISCOVER: %d candidates from Minerva+IA", len(candidates))

	for _, it := range candidates {
		if isTitleUpdateEntry(it.DisplayName) {
			if !s.containsTU(manifest.TitleUpdates, it) {
				manifest.TitleUpdates = append(manifest.TitleUpdates, it)
			}
		} else {
			if !s.containsDLC(manifest.DLCs, it) {
				manifest.DLCs = append(manifest.DLCs, it)
			}
		}
	}
	s.App.Logf("CONTENT DISCOVER: final manifest %d DLC, %d TU", len(manifest.DLCs), len(manifest.TitleUpdates))

	// Keep the highest TU version information for display.
	s.normalizeTUVersions(manifest.TitleUpdates)

	return manifest, nil
}

// DiscoverTitleUpdates fetches available Title Updates for a TitleID from XboxUnity.
// Returns only TUs, not DLC.
func (s *Service) DiscoverTitleUpdates(titleID string) []models.ContentItem {
	titleID = strings.ToUpper(titleID)
	var tus []models.ContentItem

	// XboxUnity API call (can be slow, so it’s separate from DLC loading)
	tus = append(tus, s.discoverFromXboxUnity(titleID)...)

	// Also check Minerva/IA for any TU entries they might have
	// (some games have TUs in the dlc/digital collections)
	tus = append(tus, s.discoverFromMinerva("", titleID)...)
	tus = append(tus, s.discoverFromIA("", titleID)...)

	// Deduplicate
	deduped := make([]models.ContentItem, 0)
	seen := make(map[string]bool)
	for _, tu := range tus {
		key := tu.FileName
		if key == "" {
			key = tu.DisplayName + ":" + tu.SourceURL
		}
		if !seen[key] {
			seen[key] = true
			deduped = append(deduped, tu)
		}
	}

	s.App.Logf("CONTENT TU: %d title updates for %s", len(deduped), titleID)
	return deduped
}

// ============================================================
// Source helpers
// ============================================================

// isTUContentType reports whether ct is the title update content type.
//
// Title updates are 000B0000. 00005000 is the Original Xbox game type - the
// ISO converter in utils/iso2god.go uses it for exactly that - and treating it
// as a TU sent every XboxUnity download to a folder the console does not load
// updates from, while listing real Original Xbox games as title updates.
func isTUContentType(ct string) bool {
	return strings.EqualFold(ct, "000b0000")
}

func (s *Service) containsTU(list []models.ContentItem, candidate models.ContentItem) bool {
	for _, it := range list {
		// Exact file-name match (works when both sides have a known filename).
		if candidate.FileName != "" && strings.EqualFold(it.FileName, candidate.FileName) {
			return true
		}
		// Display-name match (useful for TUs with versioned names).
		if candidate.DisplayName != "" && strings.EqualFold(it.DisplayName, candidate.DisplayName) {
			return true
		}
		// Source URL match - strongest identifier when both sides know the origin.
		if candidate.SourceURL != "" && strings.EqualFold(it.SourceURL, candidate.SourceURL) {
			return true
		}
		// Weak dedup: if the same TU version is already installed for this
		// TitleID, treat the discovered item as a likely duplicate.
		// We compare using isTUContentType so 00005000 and 000b0000 are treated
		// as equivalent - the file header may report one while the candidate guesses the other.
		if it.Installed && isTUContentType(it.ContentType) && isTUContentType(candidate.ContentType) && it.TitleID == candidate.TitleID && it.Version == candidate.Version {
			return true
		}
	}
	return false
}

func (s *Service) containsDLC(list []models.ContentItem, candidate models.ContentItem) bool {
	for _, it := range list {
		// Exact file-name match.
		if candidate.FileName != "" && strings.EqualFold(it.FileName, candidate.FileName) {
			return true
		}
		// Display-name match (rare for DLC because installed names are generic,
		// but catches cases where a custom INI or previous scan set a real name).
		if candidate.DisplayName != "" && strings.EqualFold(it.DisplayName, candidate.DisplayName) {
			return true
		}
		// Source URL match - strongest identifier when both sides know the origin.
		if candidate.SourceURL != "" && strings.EqualFold(it.SourceURL, candidate.SourceURL) {
			return true
		}
		// (Per-content-type weak dedup intentionally removed: Xbox 360 bundles
		// every DLC for a title into one 00000002 folder, so the old rule
		// "any installed DLC of the same content type = duplicate" hid every
		// Minerva/IA candidate the moment a single DLC was installed. Each
		// installed file now gets its own row from the scan, so accurate
		// dedup happens at the filename / display-name / source-url level.)
	}
	return false
}

// isTitleUpdateEntry returns true when the raw title name looks like a TU.
func isTitleUpdateEntry(name string) bool {
	lower := strings.ToLower(name)
	return strings.Contains(lower, "title update") || strings.Contains(lower, "tu ") || strings.Contains(lower, " (tu)") || strings.Contains(lower, "(title update)") || strings.Contains(lower, "title-update") || strings.Contains(lower, "data for tu") || strings.Contains(lower, "title update-ban")
}

// normalizeTUVersions detects version numbers from TU filenames and
// populates the Version / DisplayName fields for sorting.
func (s *Service) normalizeTUVersions(tus []models.ContentItem) {
	for i := range tus {
		v := extractTUVersion(tus[i].DisplayName)
		tus[i].Version = v
		if v > 0 {
			tus[i].DisplayName = fmt.Sprintf("Title Update v%d", v)
		}
	}
	// No Active stamping here: the FTP scan derives Active from the
	// `.disabled` suffix, which is the ground truth for what the console
	// actually loads. Marking the highest-version row active from a merged
	// installed+candidate list used to flip "Active" onto a TU that isn't
	// even installed.
}

func extractTUVersion(name string) int {
	lower := strings.ToLower(name)
	// "Title Update v1", "TU 2", "(v3)", "v1.4", etc.
	patterns := []string{
		`\(v(\d+)\)`,
		`\bv(\d+)\b`,
		` \(v(\d+)\)`,
		`tu\s+(\d+)`,
		`title\s+update\s+(\d+)`,
		`title\s+update\s+v(\d+)`,
	}
	best := math.MaxInt
	bestVer := 0
	for _, pat := range patterns {
		// naive manual extraction without regex for speed
		_ = pat
	}
	// Simple string scan for patterns that actually appear in filenames
	if idx := strings.Index(lower, "title update v"); idx >= 0 {
		start := idx + len("title update v")
		numStr := ""
		for i := start; i < len(lower) && (lower[i] >= '0' && lower[i] <= '9'); i++ {
			numStr += string(lower[i])
		}
		if v, err := strconv.Atoi(numStr); err == nil && v > 0 && v < best {
			best = v
			bestVer = v
		}
	}
	if idx := strings.Index(lower, "(v"); idx >= 0 {
		start := idx + 2
		numStr := ""
		for i := start; i < len(lower) && (lower[i] >= '0' && lower[i] <= '9'); i++ {
			numStr += string(lower[i])
		}
		if v, err := strconv.Atoi(numStr); err == nil && v > 0 && v < best {
			best = v
			bestVer = v
		}
	}
	if idx := strings.Index(lower, "tu "); idx >= 0 {
		start := idx + 3
		numStr := ""
		for i := start; i < len(lower) && (lower[i] >= '0' && lower[i] <= '9'); i++ {
			numStr += string(lower[i])
		}
		if v, err := strconv.Atoi(numStr); err == nil && v > 0 && v < best {
			best = v
			bestVer = v
		}
	}
	// Names like `545408A7_TU27_0C48794E.bin` (the exact name GODSend uploads
	// for XboxUnity TUs), Horizon-style `TU27…`, or `tu_27…` - every "tu"
	// occurrence followed by a digit run that ends at a separator or the end
	// of the name. The end-boundary keeps hex title IDs out of the number
	// (`TU_4D5307D8` must not parse as v4), the cap keeps junk like a
	// concatenated hash out (real TU versions are small).
	if bestVer == 0 {
		for idx := strings.Index(lower, "tu"); idx >= 0; {
			start := idx + 2
			for start < len(lower) && (lower[start] == '_' || lower[start] == '-' || lower[start] == ' ') {
				start++
			}
			end := start
			for end < len(lower) && lower[end] >= '0' && lower[end] <= '9' {
				end++
			}
			if end > start && (end == len(lower) ||
				lower[end] == '_' || lower[end] == '-' || lower[end] == '.' || lower[end] == ' ') {
				if v, err := strconv.Atoi(lower[start:end]); err == nil && v > 0 && v < 1000 && v > bestVer {
					bestVer = v
				}
			}
			next := strings.Index(lower[idx+2:], "tu")
			if next < 0 {
				break
			}
			idx = idx + 2 + next
		}
	}
	return bestVer
}

// ============================================================
//  Minerva Archive discovery
// ============================================================

func (s *Service) discoverFromMinerva(gameName, titleID string) []models.ContentItem {
	var items []models.ContentItem
	searchLower := strings.ToLower(gameName)

	// Copy data under lock to avoid holding locks during iteration
	s.App.MinervaGameCacheMu.RLock()
	minervaCache := make(map[string][]string)
	for k, v := range s.App.MinervaGameCache {
		minervaCache[k] = append([]string(nil), v...)
	}
	s.App.MinervaGameCacheMu.RUnlock()

	s.App.MinervaEntryMapMu.RLock()
	entryMap := make(map[string]models.MinervaEntry)
	for k, v := range s.App.MinervaEntryMap {
		entryMap[k] = v
	}
	s.App.MinervaEntryMapMu.RUnlock()

	for _, platform := range []string{"dlc", "xbla", "digital", "xblig", "games"} {
		games, ok := minervaCache[platform]
		if !ok {
			continue
		}
		for _, g := range games {
			lower := strings.ToLower(g)
			entry, ok := entryMap[lower]
			if !ok {
				continue
			}
			// Scene-style DLC packs ("Alan.Wake.DLC.RF.X360-ZTM") are matched and
			// shown by their game name, not the dotted release name.
			display, matchName := g, lower
			if game, tag, isScene := sceneDLCName(g); isScene {
				display = game + " - DLC pack"
				if tag != "" {
					display += " (" + tag + ")"
				}
				matchName = strings.ToLower(game)
			}
			if !s.matchesGameName(matchName, searchLower, titleID) {
				continue
			}
			items = append(items, models.ContentItem{
				TitleID:     strings.ToUpper(titleID),
				ContentType: guessContentTypeFromName(g),
				DisplayName: display,
				FileName:    entry.FileName,
				Source:      "minerva",
				SourceURL:   entry.PathParam,
				Installed:   false,
			})
		}
	}
	return items
}

// ============================================================
//  Internet Archive discovery
// ============================================================

func (s *Service) discoverFromIA(gameName, titleID string) []models.ContentItem {
	var items []models.ContentItem
	searchLower := strings.ToLower(gameName)

	// Copy data under lock, then iterate without holding locks
	s.App.IAGameCacheMu.RLock()
	iaCache := make(map[string][]string)
	for k, v := range s.App.IAGameCache {
		iaCache[k] = append([]string(nil), v...)
	}
	s.App.IAGameCacheMu.RUnlock()

	s.App.GameEntryMapMu.RLock()
	entryMap := make(map[string]models.IAGameEntry)
	for k, v := range s.App.GameEntryMap {
		entryMap[k] = v
	}
	s.App.GameEntryMapMu.RUnlock()

	for _, platform := range []string{"dlc", "xbla", "digital", "xblig", "games"} {
		games, ok := iaCache[platform]
		if !ok {
			continue
		}
		for _, g := range games {
			lower := strings.ToLower(g)
			if !s.matchesGameName(lower, searchLower, titleID) {
				continue
			}
			entry, ok := entryMap[lower]
			if !ok {
				continue
			}
			items = append(items, models.ContentItem{
				TitleID:     strings.ToUpper(titleID),
				ContentType: guessContentTypeFromName(g),
				DisplayName: g,
				FileName:    entry.FileName,
				Source:      "ia",
				SourceURL:   app.IADownloadBase + entry.CollectionID + "/" + entry.FileName,
				Installed:   false,
			})
		}
	}
	return items
}

// ============================================================
//  XboxUnity Title Update discovery
// ============================================================

func (s *Service) discoverFromXboxUnity(titleID string) []models.ContentItem {
	var items []models.ContentItem
	apiURL := "http://xboxunity.net/Resources/Lib/TitleUpdateInfo.php?titleid=" + strings.ToUpper(titleID)
	client := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		s.App.Logf("XboxUnity TU: request build error: %v", err)
		return items
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := client.Do(req)
	if err != nil {
		s.App.Logf("XboxUnity TU: request failed for %s: %v", titleID, err)
		return items
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		s.App.Logf("XboxUnity TU: HTTP %d for %s", resp.StatusCode, titleID)
		return items
	}

	var result struct {
		Type     int `json:"Type"`
		MediaIDS []struct {
			MediaID string `json:"MediaID"`
			Updates []struct {
				TitleUpdateID string `json:"TitleUpdateID"`
				Version       string `json:"Version"`
				Hash          string `json:"hash"`
				Size          string `json:"Size"`
				UploadDate    string `json:"UploadDate"`
				Name          string `json:"Name"`
				BaseVersion   string `json:"BaseVersion"`
			} `json:"Updates"`
			Count int `json:"Count"`
		} `json:"MediaIDS"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		s.App.Logf("XboxUnity TU: JSON decode error for %s: %v", titleID, err)
		return items
	}

	for _, media := range result.MediaIDS {
		for _, u := range media.Updates {
			ver, _ := strconv.Atoi(u.Version)
			size, _ := strconv.ParseInt(u.Size, 10, 64)
			size *= 1024 // Size is in KB
			items = append(items, models.ContentItem{
				TitleID:     strings.ToUpper(titleID),
				ContentType: "000B0000",
				DisplayName: fmt.Sprintf("Title Update v%s", u.Version),
				FileName:    fmt.Sprintf("%s_TU%s_%s.bin", strings.ToUpper(titleID), u.Version, media.MediaID),
				Source:      "xboxunity",
				SourceURL:   fmt.Sprintf("http://xboxunity.net/Resources/Lib/TitleUpdate.php?tuid=%s", u.TitleUpdateID),
				Size:        size,
				Version:     ver,
				Installed:   false,
			})
		}
	}
	s.App.Logf("XboxUnity TU: found %d updates for %s", len(items), titleID)
	return items
}

// ============================================================
//  Matching helpers
// ============================================================

func (s *Service) matchesGameName(candidateNameLower, searchNameLower, titleID string) bool {
	if searchNameLower != "" {
		if strings.Contains(candidateNameLower, searchNameLower) {
			return true
		}
		// Fuzzy: strip parenthetical suffixes and compare bases
		candidateBase := strings.ToLower(strings.Split(candidateNameLower, " (")[0])
		searchBase := strings.ToLower(strings.Split(searchNameLower, " (")[0])
		if candidateBase == searchBase {
			return true
		}
	}
	// Also allow matching by TitleID if it appears in the filename.
	// This is rarer but useful for games with very different naming.
	if titleID != "" && strings.Contains(strings.ToUpper(candidateNameLower), titleID) {
		return true
	}
	return false
}

var sceneDLCRe = regexp.MustCompile(`^(.+)\.DLC\.([A-Za-z]{2,4})\.(?:X360|XBLA)-[A-Za-z0-9]+$`)

// sceneDLCName turns a release name such as "Alan.Wake.DLC.RF.X360-ZTM" into
// the game name ("Alan Wake") and a region tag worth showing ("" for RF,
// region free). ok is false for names that do not follow the pattern.
func sceneDLCName(name string) (game, tag string, ok bool) {
	m := sceneDLCRe.FindStringSubmatch(name)
	if m == nil {
		return "", "", false
	}
	game = strings.TrimSpace(strings.ReplaceAll(m[1], ".", " "))
	if !strings.EqualFold(m[2], "RF") {
		tag = strings.ToUpper(m[2])
	}
	return game, tag, game != ""
}

func isArchiveFileName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".rar", ".zip", ".7z":
		return true
	}
	return false
}

func guessContentTypeFromName(name string) string {
	lower := strings.ToLower(name)
	if isTitleUpdateEntry(name) {
		return "000B0000"
	}
	if strings.Contains(lower, "(xbla)") || strings.Contains(lower, "arcade") {
		return "00001000"
	}
	if strings.Contains(lower, "(xblig)") || strings.Contains(lower, "indie") {
		return "00002000"
	}
	if strings.Contains(lower, "(digital)") || strings.Contains(lower, "world) (v") {
		return "00000002"
	}
	return "00000002" // default DLC / add-on
}

// QueueContentDownload prepares a content file for download & FTP.
func (s *Service) QueueContentDownload(req models.ContentQueueRequest, xboxConn *models.XboxConnection) error {
	// Callers that only know the title ID used to produce a queue key of
	// " - Title Update v80", which showed up as a nameless job.
	if strings.TrimSpace(req.GameName) == "" {
		req.GameName = strings.ToUpper(req.TitleID)
	}
	queueKey := req.GameName + " - " + req.DisplayName
	safeName := helpers.SanitizeFilename(req.GameName + "_" + req.DisplayName)
	gameDir := filepath.Join(s.App.ToolsDir, "Ready", safeName)
	os.MkdirAll(gameDir, 0755)

	// Minerva sources expose torrent paths (e.g. "./No-Intro/.../foo.zip"),
	// not HTTP URLs - route them through the aria2 torrent + extract flow.
	if strings.EqualFold(req.Source, "minerva") {
		s.App.LogStatus(queueKey, "Queued", fmt.Sprintf("Queued %s", req.DisplayName))
		s.App.Logf("CONTENT QUEUE (minerva): %s file=%s", req.DisplayName, req.FileName)
		return s.queueViaTorrent(req, xboxConn, queueKey, safeName, gameDir)
	}

	if req.SourceURL != "" {
		s.App.LogStatus(queueKey, "Queued", fmt.Sprintf("Queued %s", req.DisplayName))
		s.App.Logf("CONTENT QUEUE: %s from %s", req.DisplayName, req.SourceURL)
		// Prefer req.FileName (already sanitized by the discovery layer),
		// then fall back to a safe basename derived from the URL.
		fileName := req.FileName
		if fileName == "" {
			fileName = filepath.Base(req.SourceURL)
			// URLs like http://xboxunity.net/TitleUpdate.php?tuid=123 produce
			// a basename with query params - strip them.
			if idx := strings.IndexAny(fileName, "?=&"); idx > 0 {
				fileName = fileName[:idx]
			}
		}
		if fileName == "" {
			fileName = helpers.SanitizeFilename(req.DisplayName) + ".bin"
		}
		localPath := filepath.Join(gameDir, fileName)
		s.App.LogStatus(queueKey, "Processing", fmt.Sprintf("Downloading %s…", fileName))
		serverName, err := s.downloadURLToFile(req.SourceURL, localPath)
		if err != nil {
			s.App.LogStatus(queueKey, "Error", fmt.Sprintf("Download failed: %v", err))
			return err
		}
		// A RAR/ZIP/7z (the Archive.org DLC packs) holds the real packages:
		// unpack it and install each one instead of uploading the archive.
		if isArchiveFileName(fileName) {
			return s.installFromArchive(req, xboxConn, queueKey, safeName, gameDir, localPath)
		}
		// Keep the file under the name the source gave it. The local name is
		// also the remote name - here and in the persisted retry, which
		// uploads the folder as-is - so rename once, locally.
		if serverName != "" && serverName != fileName {
			renamed := filepath.Join(gameDir, serverName)
			if rerr := os.Rename(localPath, renamed); rerr == nil {
				s.App.Logf("CONTENT QUEUE: using source filename %s (was %s)", serverName, fileName)
				fileName, localPath = serverName, renamed
			}
		}
		// The package header is authoritative about what it is; a catalog
		// label is a guess. Trust the header whenever there is one.
		if hdrCT := packageContentType(localPath); hdrCT != "" && !strings.EqualFold(hdrCT, req.ContentType) {
			s.App.Logf("CONTENT QUEUE: header says content type %s, catalog said %s - using header", hdrCT, req.ContentType)
			req.ContentType = hdrCT
		}

		if xboxConn != nil && xboxConn.Mode == "ftp" {
			drive := strings.TrimSuffix(xboxConn.Drive, ":")
			base := fmt.Sprintf("/%s/Content/0000000000000000/%s/%s", drive, strings.ToUpper(req.TitleID), strings.ToUpper(req.ContentType))
			s.App.LogStatus(queueKey, "Processing", fmt.Sprintf("FTP uploading to %s…", base))
			fc, err := s.FTP.ConnectWithRetry(xboxConn.IP)
			if err != nil {
				s.scheduleContentRetry(queueKey, gameDir, req, xboxConn, err)
				return nil
			}
			defer s.FTP.QuitConn(fc)
			ftp.MkdirAll(fc, base)
			info, _ := os.Stat(localPath)
			// Pre-upload marker (see queueViaTorrent for rationale): leaves a
			// dedup breadcrumb if the upload stalls partway.
			_ = s.writeContentMarker(fc, base, models.ContentItem{
				TitleID:     req.TitleID,
				ContentType: req.ContentType,
				FileName:    fileName,
				DisplayName: req.DisplayName,
				Source:      req.Source,
				SourceURL:   req.SourceURL,
				Size:        info.Size(),
			})
			var xfer int64
			// Progress is reported under the job's own queue key. Reporting it
			// under req.GameName created a second queue entry, named after the
			// game (or blank), that never received a finished state.
			if err := s.FTP.UploadFile(fc, localPath, base+"/"+fileName, queueKey, &xfer, info.Size(), 1, 1, time.Now(), new(float64)); err != nil {
				// Release this console's FTP slot before the retry worker
				// tries to take it, then hand the install to the same
				// persisted queue that games use.
				s.FTP.QuitConn(fc)
				s.scheduleContentRetry(queueKey, gameDir, req, xboxConn, err)
				return nil
			}
			// A fresh TU must leave exactly one active file: disable every
			// existing bare TU sibling so the library page doesn't show two
			// "Active" rows (the old scan truth: any bare file = active).
			// Uses the already-held connection - ConnectWithRetry here would
			// deadlock on this console's per-IP FTP slot.
			if isTUContentType(req.ContentType) {
				if aerr := s.setTUActiveWithConn(fc, drive, req.TitleID, req.ContentType, fileName, true); aerr != nil {
					s.App.Logf("CONTENT QUEUE: post-upload TU activation failed: %v", aerr)
				}
			}
			// Keep the file so the queue can offer "Retry upload". gameDir
			// holds only this download, under the name it was uploaded as.
			s.FTP.CompleteTransfer(ftp.PendingFTPJob{
				ID:       helpers.SanitizeFilename(queueKey) + "_" + strconv.FormatInt(time.Now().UnixNano(), 36),
				GameName: queueKey, Type: "content", SourceDir: gameDir,
				XboxIP: xboxConn.IP, Drive: xboxConn.Drive,
				TitleID: req.TitleID, ContentType: req.ContentType, CreatedAt: time.Now(),
			})
		} else {
			relPath := fmt.Sprintf("Content\\0000000000000000\\%s\\%s\\", strings.ToUpper(req.TitleID), strings.ToUpper(req.ContentType))
			s.updateContentINI(gameDir, req.GameName, req.TitleID, fileName, relPath)
			s.App.LogStatus(queueKey, "Ready", "Ready to Install")
		}
	} else {
		s.App.Logf("CONTENT QUEUE: %s has no direct URL - needs manual trigger from browse store", req.DisplayName)
	}
	return nil
}

// queueViaTorrent downloads a Minerva DLC/TU via aria2 + torrent, extracts the
// archive, locates the Xbox content file (LIVE/PIRS/CON header), and uploads it
// to the Xbox under Content/0000000000000000/<TitleID>/<ContentType>/.
func (s *Service) queueViaTorrent(req models.ContentQueueRequest, xboxConn *models.XboxConnection, queueKey, safeName, gameDir string) error {
	if s.Torrent == nil {
		s.App.LogStatus(queueKey, "Error", "Torrent service not configured")
		return fmt.Errorf("torrent service not configured")
	}
	if req.FileName == "" {
		s.App.LogStatus(queueKey, "Error", "Missing file_name for Minerva source")
		return fmt.Errorf("missing file_name for minerva source")
	}

	torrentDir := filepath.Join(s.App.ToolsDir, "Temp", safeName+"_dlctorrent")
	os.MkdirAll(torrentDir, 0755)
	defer os.RemoveAll(torrentDir)

	s.App.LogStatus(queueKey, "Processing", fmt.Sprintf("Torrenting %s…", req.FileName))
	entry := models.MinervaEntry{FileName: req.FileName, PathParam: req.SourceURL}
	// ponytail: Debrid acceleration is wired for the main game-download pipeline
	// only; this DLC path (small files, no download.Service here) uses P2P. Pass a
	// debridTorrentDownloader here if DLC acceleration is ever needed.
	archivePath, err := s.Torrent.DownloadViaTorrent("dlc", torrentDir, queueKey, entry, nil)
	if err != nil {
		s.App.LogStatus(queueKey, "Error", fmt.Sprintf("Torrent: %v", err))
		return err
	}

	s.App.LogStatus(queueKey, "Processing", "Extracting…")
	extDir := filepath.Join(s.App.ToolsDir, "Temp", safeName+"_dlcext")
	os.RemoveAll(extDir)
	defer os.RemoveAll(extDir)
	if err := utils.ExtractArchive(archivePath, extDir); err != nil {
		s.App.LogStatus(queueKey, "Error", fmt.Sprintf("Extract: %v", err))
		return err
	}

	// ponytail: first-match-wins is correct here, unlike the digital/Minerva
	// pipelines (see findDigitalContentFiles) - req names one specific DLC
	// file the user picked from a listing, so the torrent this downloads
	// contains exactly one package, not a bundle of several.
	var contentFile, headerTitleID, typeDir string
	filepath.Walk(extDir, func(p string, i os.FileInfo, e error) error {
		if e != nil || i.IsDir() || i.Size() < 0x368 {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext == ".txt" || ext == ".nfo" || ext == ".jpg" {
			return nil
		}
		tid, ct := helpers.ParseXboxHeader(p)
		if tid != "" {
			contentFile = p
			headerTitleID = tid
			typeDir = fmt.Sprintf("%08X", ct)
			return io.EOF
		}
		return nil
	})
	if contentFile == "" {
		s.App.LogStatus(queueKey, "Error", "No valid Xbox content found in archive")
		return fmt.Errorf("no content file in archive")
	}

	// Use the game's TitleID from the request for the upload path so the
	// scan on the game's page finds it. The Xbox reads the file header anyway.
	destTitleID := strings.ToUpper(req.TitleID)
	if headerTitleID != "" && !strings.EqualFold(headerTitleID, destTitleID) {
		s.App.Logf("CONTENT QUEUE: header TitleID %s differs from request %s - uploading to request folder", headerTitleID, destTitleID)
	}

	finalName := filepath.Base(contentFile)
	if xboxConn != nil && xboxConn.Mode == "ftp" {
		drive := strings.TrimSuffix(xboxConn.Drive, ":")
		base := fmt.Sprintf("/%s/Content/0000000000000000/%s/%s", drive, destTitleID, typeDir)
		s.App.LogStatus(queueKey, "Processing", fmt.Sprintf("FTP uploading to %s…", base))
		fc, err := s.FTP.ConnectWithRetry(xboxConn.IP)
		if err != nil {
			s.App.LogStatus(queueKey, "Error", fmt.Sprintf("FTP connect: %v", err))
			return err
		}
		defer s.FTP.QuitConn(fc)
		ftp.MkdirAll(fc, base)
		info, _ := os.Stat(contentFile)
		// Pre-upload marker - written BEFORE the bytes go up so a stalled or
		// aborted upload still leaves a breadcrumb tying the partial file on
		// the Xbox to its Minerva source. Without it, a half-installed DLC
		// shows on the library page as a hash-named row that can't be
		// matched to its catalog entry. Size will be overwritten with the
		// real value once the upload completes.
		_ = s.writeContentMarker(fc, base, models.ContentItem{
			TitleID:     destTitleID,
			ContentType: typeDir,
			FileName:    finalName,
			DisplayName: req.DisplayName,
			Source:      req.Source,
			SourceURL:   req.SourceURL,
			Size:        info.Size(),
		})
		var xfer int64
		if err := s.FTP.UploadFile(fc, contentFile, base+"/"+finalName, queueKey, &xfer, info.Size(), 1, 1, time.Now(), new(float64)); err != nil {
			s.App.LogStatus(queueKey, "Error", fmt.Sprintf("FTP upload: %v", err))
			return err
		}
		_ = s.writeContentMarker(fc, base, models.ContentItem{
			TitleID:     destTitleID,
			ContentType: typeDir,
			FileName:    finalName,
			DisplayName: req.DisplayName,
			Source:      req.Source,
			SourceURL:   req.SourceURL,
			Size:        info.Size(),
		})
		// Same single-active guarantee for the torrent path (Minerva TUs),
		// reusing the held connection (per-IP slot is already taken).
		if isTUContentType(typeDir) {
			if aerr := s.setTUActiveWithConn(fc, drive, destTitleID, typeDir, finalName, true); aerr != nil {
				s.App.Logf("CONTENT QUEUE: post-upload TU activation failed: %v", aerr)
			}
		}
		// Keep just the uploaded package for "Retry upload": move it into a
		// folder of its own under its uploaded name, then drop the rest of
		// the extracted archive.
		keepDir := filepath.Join(s.App.ToolsDir, "Ready", safeName+"_upload")
		os.RemoveAll(keepDir)
		if os.MkdirAll(keepDir, 0755) == nil && os.Rename(contentFile, filepath.Join(keepDir, finalName)) == nil {
			os.RemoveAll(gameDir)
			s.FTP.CompleteTransfer(ftp.PendingFTPJob{
				ID:       helpers.SanitizeFilename(queueKey) + "_" + strconv.FormatInt(time.Now().UnixNano(), 36),
				GameName: queueKey, Type: "content", SourceDir: keepDir,
				XboxIP: xboxConn.IP, Drive: xboxConn.Drive,
				TitleID: destTitleID, ContentType: typeDir, CreatedAt: time.Now(),
			})
		} else {
			os.RemoveAll(keepDir)
			os.RemoveAll(gameDir)
			s.App.LogFTPComplete(queueKey, destTitleID, xboxConn.IP)
		}
	} else {
		relPath := fmt.Sprintf("Content\\0000000000000000\\%s\\%s\\", destTitleID, typeDir)
		if err := helpers.CopyFileBuffered(contentFile, filepath.Join(gameDir, finalName)); err != nil {
			s.App.LogStatus(queueKey, "Error", fmt.Sprintf("Copy: %v", err))
			return err
		}
		s.updateContentINI(gameDir, req.GameName, destTitleID, finalName, relPath)
		s.App.LogStatus(queueKey, "Ready", "Ready to Install")
	}
	return nil
}

// downloadURLToFile saves url to dest and returns the filename the server
// asked for in Content-Disposition, if it gave a usable one.
//
// That name matters for title updates: XboxUnity serves them under the name
// Xbox Live uses (tu00000001_00000000 for every Minecraft update, for
// example), which is how the console and Aurora's own downloader store them.
func (s *Service) downloadURLToFile(url, dest string) (string, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}
	// Adds the Internet Archive sign-in to archive.org requests only (login-gated
	// items need it); other hosts get just the User-Agent.
	s.App.ApplyArchiveOrgHeaders(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return "", err
	}
	written, err := f.ReadFrom(resp.Body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if resp.ContentLength > 0 && written != resp.ContentLength {
		return "", fmt.Errorf("short download: got %d of %d bytes", written, resp.ContentLength)
	}
	return contentDispositionFilename(resp.Header.Get("Content-Disposition")), nil
}

// contentDispositionFilename extracts a filename that is safe to use as an
// FATX file name, or "" if the header is absent or the name is unusable.
func contentDispositionFilename(header string) string {
	if header == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(header)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(params["filename"])
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\:*?"<>|`) ||
		strings.HasPrefix(name, ".") || len(name) > 42 {
		return ""
	}
	return name
}

func (s *Service) updateContentINI(dir, gameName, titleID, fileName, relPath string) {
	iniPath := filepath.Join(dir, ".game.ini")
	lines := []string{
		"[Content]",
		fmt.Sprintf("name=%s", gameName),
		fmt.Sprintf("titleid=%s", strings.ToUpper(titleID)),
		fmt.Sprintf("filename=%s", fileName),
		fmt.Sprintf("path=%s", relPath),
		"type=raw",
	}
	os.WriteFile(iniPath, []byte(strings.Join(lines, "\n")+"\n"), 0644)
}

// extractDLCArchive unpacks with the built-in readers first and falls back to
// the 7-Zip binary (which also reads RAR5) when they cannot open the file.
func extractDLCArchive(archivePath, destDir string) error {
	err := utils.ExtractArchive(archivePath, destDir)
	if err == nil {
		return nil
	}
	for _, bin := range []string{"7zz", "7z", "7za"} {
		path, lookErr := exec.LookPath(bin)
		if lookErr != nil {
			continue
		}
		os.RemoveAll(destDir)
		os.MkdirAll(destDir, 0755)
		if out, runErr := exec.Command(path, "x", "-y", "-bd", "-o"+destDir, archivePath).CombinedOutput(); runErr == nil {
			return nil
		} else {
			err = fmt.Errorf("%v; 7-Zip: %v: %s", err, runErr, strings.TrimSpace(string(out)))
		}
	}
	return err
}

type dlcPackage struct {
	path, titleID, typeDir string
}

// findDLCPackages lists every Xbox content package (LIVE/PIRS/CON header) in a
// folder, skipping notes and images.
func findDLCPackages(dir string) []dlcPackage {
	var found []dlcPackage
	filepath.Walk(dir, func(p string, i os.FileInfo, e error) error {
		if e != nil || i.IsDir() || i.Size() < 0x368 {
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".txt", ".nfo", ".jpg", ".jpeg", ".png", ".diz", ".sfv", ".xml":
			return nil
		}
		if tid, ct := helpers.ParseXboxHeader(p); tid != "" {
			found = append(found, dlcPackage{path: p, titleID: tid, typeDir: fmt.Sprintf("%08X", ct)})
		}
		return nil
	})
	return found
}

// installFromArchive unpacks a downloaded DLC archive and installs every
// package inside it under Content/0000000000000000/<TitleID>/<type>/. A pack can
// hold several packages, so each is uploaded and kept for "Retry upload" on its own.
func (s *Service) installFromArchive(req models.ContentQueueRequest, xboxConn *models.XboxConnection, queueKey, safeName, gameDir, archivePath string) error {
	s.App.LogStatus(queueKey, "Processing", "Extracting…")
	extDir := filepath.Join(s.App.ToolsDir, "Temp", safeName+"_dlcext")
	os.RemoveAll(extDir)
	defer os.RemoveAll(extDir)
	if err := extractDLCArchive(archivePath, extDir); err != nil {
		s.App.LogStatus(queueKey, "Error", fmt.Sprintf("Extract: %v", err))
		return err
	}
	os.Remove(archivePath) // the archive can be huge; the packages are what we keep
	packages := findDLCPackages(extDir)
	if len(packages) == 0 {
		s.App.LogStatus(queueKey, "Error", "No valid Xbox content found in archive")
		return fmt.Errorf("no content file in archive")
	}
	s.App.Logf("CONTENT QUEUE: %s holds %d package(s)", req.DisplayName, len(packages))

	if xboxConn == nil || xboxConn.Mode != "ftp" {
		for _, pkg := range packages {
			name := filepath.Base(pkg.path)
			if err := helpers.CopyFileBuffered(pkg.path, filepath.Join(gameDir, name)); err != nil {
				s.App.LogStatus(queueKey, "Error", fmt.Sprintf("Copy: %v", err))
				return err
			}
			relPath := fmt.Sprintf("Content\\0000000000000000\\%s\\%s\\", pkg.titleID, pkg.typeDir)
			s.updateContentINI(gameDir, req.GameName, pkg.titleID, name, relPath)
		}
		s.App.LogStatus(queueKey, "Ready", "Ready to Install")
		return nil
	}

	drive := strings.TrimSuffix(xboxConn.Drive, ":")
	fc, err := s.FTP.ConnectWithRetry(xboxConn.IP)
	if err != nil {
		s.App.LogStatus(queueKey, "Error", fmt.Sprintf("FTP connect: %v", err))
		return err
	}
	defer s.FTP.QuitConn(fc)
	for n, pkg := range packages {
		name := filepath.Base(pkg.path)
		// The header says which game a package belongs to; that is where the
		// console looks for it, even if the pack was picked under another name.
		destTitleID := pkg.titleID
		if destTitleID == "" || destTitleID == "00000000" {
			destTitleID = strings.ToUpper(req.TitleID)
		}
		if !strings.EqualFold(destTitleID, req.TitleID) {
			s.App.Logf("CONTENT QUEUE: %s belongs to title %s (requested under %s) - installing under %s", name, pkg.titleID, req.TitleID, destTitleID)
		}
		base := fmt.Sprintf("/%s/Content/0000000000000000/%s/%s", drive, destTitleID, pkg.typeDir)
		s.App.LogStatus(queueKey, "Processing", fmt.Sprintf("FTP uploading %d/%d to %s…", n+1, len(packages), base))
		ftp.MkdirAll(fc, base)
		info, _ := os.Stat(pkg.path)
		item := models.ContentItem{
			TitleID: destTitleID, ContentType: pkg.typeDir, FileName: name,
			DisplayName: req.DisplayName, Source: req.Source, SourceURL: req.SourceURL, Size: info.Size(),
		}
		_ = s.writeContentMarker(fc, base, item)
		var xfer int64
		if err := s.FTP.UploadFile(fc, pkg.path, base+"/"+name, queueKey, &xfer, info.Size(), n+1, len(packages), time.Now(), new(float64)); err != nil {
			s.App.LogStatus(queueKey, "Error", fmt.Sprintf("FTP upload: %v", err))
			return err
		}
		_ = s.writeContentMarker(fc, base, item)
		if isTUContentType(pkg.typeDir) {
			if aerr := s.setTUActiveWithConn(fc, drive, destTitleID, pkg.typeDir, name, true); aerr != nil {
				s.App.Logf("CONTENT QUEUE: post-upload TU activation failed: %v", aerr)
			}
		}
	}
	// Finished: drop the extracted files and the working folder. (Packages from
	// archives are not kept for Retry upload; re-queue the pack to repeat it.)
	os.RemoveAll(gameDir)
	s.App.LogFTPComplete(queueKey, strings.ToUpper(req.TitleID), xboxConn.IP)
	return nil
}
