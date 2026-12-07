// archive.go - turning a downloaded archive into an install, shared by the Minerva and dlxbgame pipelines.
package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"godsend/infrastructure/helpers"
	"godsend/infrastructure/transfer"
	"godsend/models"
	"godsend/utils"
)

// uniquePasswords tries the unencrypted path first, then each distinct password.
func uniquePasswords(passwords []string) []string {
	seen := map[string]bool{"": true}
	out := []string{""}
	for _, p := range passwords {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func extractArchiveAny(path, dest string, passwords []string) error {
	var lastErr error
	for _, p := range uniquePasswords(passwords) {
		os.RemoveAll(dest)
		if err := utils.ExtractArchiveWithPassword(path, dest, p); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no password candidates")
	}
	return lastErr
}

func extractISOAny(path, safeName, tempRoot string, passwords []string) (string, error) {
	var lastErr error
	for _, p := range uniquePasswords(passwords) {
		iso, err := utils.ExtractISOWithPassword(path, safeName, tempRoot, p)
		if err == nil {
			return iso, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no password candidates")
	}
	return "", lastErr
}

// usableDownloadName reports whether a filename carries an extension the
// pipeline can process directly. Host token names (no extension) are dropped so
// aria2c asks the server for Content-Disposition instead.
func usableDownloadName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".iso", ".rar", ".zip", ".7z", ".bin":
		return true
	}
	return false
}

// pickPrimaryDownload prefers the first archive/ISO; otherwise the largest file.
func pickPrimaryDownload(files []string) string {
	for _, f := range files {
		switch strings.ToLower(filepath.Ext(f)) {
		case ".iso", ".rar", ".7z", ".zip":
			return f
		}
	}
	best := files[0]
	var bestSize int64
	for _, f := range files {
		if i, err := os.Stat(f); err == nil && i.Size() > bestSize {
			bestSize = i.Size()
			best = f
		}
	}
	return best
}

func fileSizeMB(path string) float64 {
	if i, err := os.Stat(path); err == nil {
		return float64(i.Size()) / 1048576
	}
	return 0
}

// ── shared post-download processing ─────────────────────────────────────────

// processDownloadedArchive turns a downloaded archive (or bare ISO) into a
// Ready GOD / content / XEX install. password may be empty.
//
// This is the same flow the Minerva source uses after aria2c finishes; it lives
// here so both sources share one implementation.
// Returns the detected TitleID/MediaID (empty for XEX) so multi-disc callers
// can install the remaining discs against the primary title.
func (s *Service) processDownloadedArchive(gameName, safeName, archivePath, installType string, xboxConn *models.XboxConnection, passwords []string) (string, string) {
	gameDir := filepath.Join(s.App.ToolsDir, "Ready", safeName)
	os.MkdirAll(gameDir, 0755)

	if installType == "xex" {
		extDir := filepath.Join(s.App.ToolsDir, "Temp", safeName+"_mext")
		os.RemoveAll(extDir)
		s.App.LogStatus(gameName, "Processing", "Extracting archive for XEX...")
		if err := extractArchiveAny(archivePath, extDir, passwords); err != nil {
			os.Remove(archivePath)
			s.App.LogStatus(gameName, "Error", fmt.Sprintf("Extract: %v", err))
			return "", ""
		}
		os.Remove(archivePath)
		xexFolder := helpers.FindXEXFolder(extDir)
		if xexFolder == "" {
			os.RemoveAll(extDir)
			s.App.LogStatus(gameName, "Error", "No default.xex found in archive")
			return "", ""
		}
		if !s.transferXEXFolder(gameName, safeName, gameDir, xexFolder, xboxConn) {
			os.RemoveAll(extDir)
		}
		return "", ""
	}

	var isoPath string
	if strings.EqualFold(filepath.Ext(archivePath), ".iso") {
		isoPath = archivePath
	} else {
		s.App.LogStatus(gameName, "Processing", "Extracting ISO...")
		var err error
		isoPath, err = extractISOAny(archivePath, safeName, filepath.Join(s.App.ToolsDir, "Temp"), passwords)
		os.Remove(archivePath)
		if err != nil {
			s.App.LogStatus(gameName, "Error", fmt.Sprintf("Extract: %v", err))
			return "", ""
		}
	}

	if installType == "content" {
		tid := s.processContentInstallFromISO(gameName, safeName, isoPath, xboxConn)
		os.Remove(isoPath)
		return tid, ""
	}

	s.App.LogStatus(gameName, "Processing", "Converting to GOD...")
	godDir := filepath.Join(s.App.ToolsDir, "Temp", safeName+"_MGOD")
	os.MkdirAll(godDir, 0755)
	if err := utils.RunIso2GodNative(isoPath, godDir, Iso2GodResolveDisplayTitle); err != nil {
		s.App.LogStatus(gameName, "Error", fmt.Sprintf("GOD convert: %v", err))
		os.Remove(isoPath)
		os.RemoveAll(godDir)
		return "", ""
	}
	os.Remove(isoPath)

	titleID, mediaID, err := helpers.DetectGodStructure(godDir)
	if err != nil {
		s.App.LogStatus(gameName, "Error", fmt.Sprintf("GOD detect: %v", err))
		os.RemoveAll(godDir)
		return "", ""
	}
	s.App.Logf("Downloaded ISO: TitleID=%s MediaID=%s", titleID, mediaID)
	s.finalizeGOD(gameName, safeName, gameDir, godDir, titleID, mediaID, xboxConn)
	return titleID, mediaID
}

// transferXEXFolder copies a loose XEX folder to the console (FTP) or packages
// it for an HTTP install.
// transferXEXFolder returns true when the transfer was scheduled for retry
// and the source folder must be kept on disk.
func (s *Service) transferXEXFolder(gameName, safeName, gameDir, xexFolder string, xboxConn *models.XboxConnection) bool {
	return s.transferXEXFolderNamed(gameName, safeName, gameDir, xexFolder, filepath.Base(xexFolder), xboxConn)
}

// transferXEXFolderNamed is transferXEXFolder with an explicit console folder
// name, used to keep Disc 2's XEX folder from colliding with Disc 1.
func (s *Service) transferXEXFolderNamed(gameName, safeName, gameDir, xexFolder, folderName string, xboxConn *models.XboxConnection) bool {
	if xboxConn.Pushes() {
		if err := s.FTP.TransferXEX(xexFolder, folderName, xboxConn, gameName); err != nil {
			s.App.Logf("FTP: initial XEX transfer failed for %s: %v - scheduling for retry", gameName, err)
			job := transfer.PendingFTPJob{
				ID:         helpers.SanitizeFilename(gameName) + "_" + strconv.FormatInt(time.Now().UnixNano(), 36),
				GameName:   gameName,
				Type:       "xex",
				SourceDir:  xexFolder,
				GameDir:    gameDir,
				XboxIP:     xboxConn.IP,
				Drive:      xboxConn.Drive,
				FolderName: folderName,
				CreatedAt:  time.Now(),
			}
			s.FTP.SchedulePendingFTP(job)
			return true
		}
		s.completeXEX(gameName, xexFolder, gameDir, folderName, xboxConn)
		return false
	}
	partName := fmt.Sprintf("%s_Part1.7z", safeName)
	if err := utils.CreateZipFromDir(xexFolder, filepath.Join(gameDir, partName)); err != nil {
		s.App.LogStatus(gameName, "Error", fmt.Sprintf("Archive XEX: %v", err))
		return false
	}
	s.App.GamePartsMap.Store(gameName, []string{partName})
	s.updateGameINI_XEX(gameDir, gameName, folderName, partName)
	s.App.LogStatus(gameName, "Ready", "Ready to Install")
	return false
}
