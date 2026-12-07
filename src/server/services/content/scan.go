// scan.go - ScanInstalledContent: what DLC and title updates a console has for a title.
package content

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"godsend/infrastructure/helpers"
	"godsend/infrastructure/xboxfs"
	"godsend/models"
)

// ScanInstalledContent lists all DLC and TUs already present on the Xbox
// under /{drive}/Content/0000000000000000/{titleID}/.
func (s *Service) ScanInstalledContent(xboxIP, drive, titleID string) (*models.InstalledContentReport, error) {
	conn, err := s.FTP.Broker.OpenRetry(xboxIP, xboxfs.Read)
	if err != nil {
		return nil, err
	}
	// Closure so a mid-scan reconnect (see below) still closes the session
	// held at return, not the first one.
	defer func() { conn.Close() }()

	driveClean := strings.TrimSuffix(drive, ":")
	base := fmt.Sprintf("/%s/Content/0000000000000000/%s", driveClean, strings.ToUpper(titleID))
	s.App.Logf("CONTENT SCAN (%s): drive=%s base=%s", conn.Backend(), drive, base)

	entries, err := conn.List(base)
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
		if idx > 0 && conn.Backend() == "ftp" {
			time.Sleep(150 * time.Millisecond)
		}
		s.App.Logf("CONTENT SCAN: processing entry %s", e.Name)
		if !e.Dir {
			s.App.Logf("CONTENT SCAN: skipping non-folder %s", e.Name)
			continue
		}
		ct := strings.ToLower(e.Name)
		if len(ct) != 8 || !helpers.IsHexString(ct) {
			s.App.Logf("CONTENT SCAN: skipping non-hex folder %s", e.Name)
			continue
		}
		folder := joinFtpPath(base, e.Name)
		subFiles, listErr := conn.List(folder)
		if listErr != nil && !xboxfs.IsNotExist(listErr) {
			// Aurora's FTP server intermittently stalls on consecutive PASV
			// data-channel opens within one session; the backend aborts a
			// stalled LIST. Retry the folder once on a fresh session - the
			// first List on a new session reliably succeeds.
			s.App.Logf("CONTENT SCAN: List failed for %s (%v) - reconnecting and retrying", e.Name, listErr)
			conn.Close()
			newConn, rerr := s.FTP.Broker.OpenRetry(xboxIP, xboxfs.Read)
			if rerr != nil {
				s.App.Logf("CONTENT SCAN: reconnect failed: %v", rerr)
				conn = closedSession{}
				break
			}
			conn = newConn
			subFiles, listErr = conn.List(folder)
			if listErr == nil {
				s.App.Logf("CONTENT SCAN: reconnect recovered %s (%d entries)", e.Name, len(subFiles))
			}
		}
		if listErr != nil {
			s.App.Logf("CONTENT SCAN: List failed for %s: %v", folder, listErr)
			continue
		}
		var size int64
		var fileNames []string
		var hasMarker bool
		for _, sf := range subFiles {
			if !sf.Dir {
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
			markerPath := joinFtpPath(folder, godsendMarkerName)
			if data, err := s.readFile(conn, markerPath); err == nil {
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

		// Determine true content type: trust folder name for known types, but
		// read file header when the folder name is an unknown / non-DLC/TU type.
		s.App.Logf("CONTENT SCAN: determining true CT for folder %s (ct=%s)", e.Name, ct)
		trueCT := ct
		if item.FileName != "" && ct != "00000002" && ct != "00000001" && !isTUContentType(ct) {
			headerPath := joinFtpPath(base, e.Name, item.FileName)
			if h, err := s.readHeader(conn, headerPath); err == nil {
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
				if sf.Dir {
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
				display, _ := tuMetaFromFiles([]xboxfs.Entry{{Name: bare, Size: sf.Size}})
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
				if sf.Dir {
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

// tuMetaFromFiles derives a TU display name (from the highest TUxx file) and
// whether the TU is "active" (any file present) from an already-fetched FTP
// listing. Avoids a second List on the same folder, which Aurora's FTP
// server has been observed to stall on.
func tuMetaFromFiles(entries []xboxfs.Entry) (string, bool) {
	var bestVer int
	var fileCount int
	for _, e := range entries {
		if e.Dir {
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
