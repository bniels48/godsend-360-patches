// queue.go - downloading content and installing it on the console.
package content

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"godsend/infrastructure/helpers"
	"godsend/infrastructure/transfer"
	"godsend/infrastructure/xboxfs"
	"godsend/models"
	"godsend/utils"
)

// scheduleContentRetry persists a failed content install so it is retried
// forever, the same way a failed game transfer is. Content installs used to
// be fire-and-forget: a console that was asleep, busy, or briefly unreachable
// lost the install outright, while a game queued behind the same outage
// recovered on its own.
func (s *Service) scheduleContentRetry(queueKey, gameDir string, req models.ContentQueueRequest, xboxConn *models.XboxConnection, cause error) {
	s.App.Logf("CONTENT QUEUE: install of %s failed (%v) - scheduling for retry", req.DisplayName, cause)
	job := transfer.PendingFTPJob{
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
			fc, err := s.FTP.Broker.OpenRetry(xboxConn.IP, xboxfs.Transfer)
			if err != nil {
				s.scheduleContentRetry(queueKey, gameDir, req, xboxConn, err)
				return nil
			}
			defer fc.Close()
			_ = xboxfs.MkdirAll(fc, base)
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
				// Release this console's session before the retry worker
				// tries to take it, then hand the install to the same
				// persisted queue that games use.
				fc.Close()
				s.scheduleContentRetry(queueKey, gameDir, req, xboxConn, err)
				return nil
			}
			// A fresh TU must leave exactly one active file: disable every
			// existing bare TU sibling so the library page doesn't show two
			// "Active" rows (the old scan truth: any bare file = active).
			// Uses the session already held: opening another for the same
			// console could wait on the slot this one holds.
			if isTUContentType(req.ContentType) {
				if aerr := s.setTUActiveWithConn(fc, drive, req.TitleID, req.ContentType, fileName, true); aerr != nil {
					s.App.Logf("CONTENT QUEUE: post-upload TU activation failed: %v", aerr)
				}
			}
			// Keep the file so the queue can offer "Retry upload". gameDir
			// holds only this download, under the name it was uploaded as.
			s.FTP.CompleteTransfer(transfer.PendingFTPJob{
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
		fc, err := s.FTP.Broker.OpenRetry(xboxConn.IP, xboxfs.Transfer)
		if err != nil {
			s.App.LogStatus(queueKey, "Error", fmt.Sprintf("FTP connect: %v", err))
			return err
		}
		defer fc.Close()
		_ = xboxfs.MkdirAll(fc, base)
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
		// reusing the held session.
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
			s.FTP.CompleteTransfer(transfer.PendingFTPJob{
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
	fc, err := s.FTP.Broker.OpenRetry(xboxConn.IP, xboxfs.Transfer)
	if err != nil {
		s.App.LogStatus(queueKey, "Error", fmt.Sprintf("FTP connect: %v", err))
		return err
	}
	defer fc.Close()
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
		_ = xboxfs.MkdirAll(fc, base)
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
