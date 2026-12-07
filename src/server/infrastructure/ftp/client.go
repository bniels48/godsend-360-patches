// client.go - FTP connection, upload, GOD/XEX/Content transfer, and pending FTP job queue.
package ftp

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"godsend/app"
	"godsend/infrastructure/helpers"
	"godsend/infrastructure/xboxfs"
	"godsend/models"
)

// UploadStallTimeout aborts an upload whose data channel has produced no
// bytes for this long. Aurora's FTP server occasionally drops the data conn
// silently mid-transfer; without this watchdog, Go's STOR Write blocks
// forever and holds the per-IP semaphore, freezing every other FTP op.
const UploadStallTimeout = 60 * time.Second

// Service installs content on a console: GOD, XEX and content-package
// transfers plus the pending-job queue that retries them. It reaches the
// console through Broker, which picks xbdm or FTP per session.
type Service struct {
	App    *app.App
	Broker *xboxfs.Broker
}

// NewService builds the transfer service and the console session broker it
// shares with the rest of the backend.
func NewService(a *app.App) *Service {
	return &Service{App: a, Broker: NewBroker(a)}
}

// NewBroker builds a session broker that reads its settings from a on every
// Open, so a transport change in the web UI applies without a restart.
func NewBroker(a *app.App) *xboxfs.Broker {
	return xboxfs.NewBroker(xboxfs.Config{
		Transport: a.XboxTransport,
		FTPUser:   func() string { return a.FTPUsername },
		FTPPass:   func() string { return a.FTPPassword },
		Logf:      a.Logf,
	})
}

// MkdirAll creates every directory in p, logging (not failing on) errors the
// way the old FTP helper did: the upload that follows reports the real
// problem if a directory is genuinely missing.
func (s *Service) mkdirAll(fs xboxfs.FS, p string) {
	if err := xboxfs.MkdirAll(fs, p); err != nil {
		s.App.Logf("XBOX: mkdir %s: %v", p, err)
	}
}

// ── Upload helpers ────────────────────────────────────────────────────

// UploadFile uploads one file over an open session with progress tracking.
//
// Resume is file-granular: a remote file of the same size is taken as done
// (an interrupted GOD transfer must not restart from file 1 forever), and a
// different size is a partial leftover that Create replaces. Aurora's FTP
// cannot overwrite, so its backend deletes first; xbdm overwrites natively.
func (s *Service) UploadFile(fs xboxfs.FS, localPath, remotePath, gameName string,
	transferred *int64, totalSize int64, fileNum, totalFiles int,
	overallStart time.Time, hwm *float64) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("open %s: %v", filepath.Base(localPath), err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %v", filepath.Base(localPath), err)
	}
	now := time.Now()
	fileMB := float64(info.Size()) / 1048576
	tag := strings.ToUpper(fs.Backend())

	if remoteSize, szErr := fs.Size(remotePath); szErr == nil {
		if remoteSize == info.Size() {
			*transferred += info.Size()
			s.App.Logf("%s [%d/%d] Skip (already uploaded): %s (%.1f MB)", tag, fileNum, totalFiles, filepath.Base(localPath), fileMB)
			return nil
		}
		s.App.Logf("%s [%d/%d] Replacing partial (%d remote / %.1f MB local): %s",
			tag, fileNum, totalFiles, remoteSize, fileMB, filepath.Base(localPath))
	}

	s.App.Logf("%s [%d/%d] Starting: %s (%.1f MB)", tag, fileNum, totalFiles, filepath.Base(localPath), fileMB)
	rdr := &ftpProgressReader{
		reader:       f,
		total:        info.Size(),
		gameName:     gameName,
		fileName:     filepath.Base(localPath),
		tag:          tag,
		lastLog:      now,
		startTime:    now,
		overallStart: overallStart,
		transferred:  transferred,
		totalSize:    totalSize,
		fileNum:      fileNum,
		totalFiles:   totalFiles,
		hwm:          hwm,
		app:          s.App,
	}
	// Stall watchdog: no bytes for UploadStallTimeout aborts the session so
	// the blocked write returns and the retry path can reconnect.
	stop := make(chan struct{})
	go s.watchUploadStall(fs, rdr, filepath.Base(localPath), stop)
	defer close(stop)

	if err = fs.Create(remotePath, rdr, info.Size()); err != nil {
		return fmt.Errorf("upload %s: %v", filepath.Base(localPath), err)
	}
	// A successful upload says the server accepted the bytes, not where they
	// went (Aurora's shifted data channels). Ask what it actually has; a
	// mismatch fails so the retry path starts a fresh session.
	if err := verifyRemoteSize(fs, remotePath, info.Size()); err != nil {
		return fmt.Errorf("upload %s: %v", filepath.Base(localPath), err)
	}
	*transferred += info.Size()
	s.App.Logf("%s [%d/%d] Done:     %s (%.1f MB)", tag, fileNum, totalFiles, filepath.Base(localPath), fileMB)
	return nil
}

// verifyRemoteSize confirms a just-written remote file has the expected size.
// A server that does not answer SIZE is given the benefit of the doubt.
func verifyRemoteSize(fs xboxfs.FS, remotePath string, want int64) error {
	got, err := fs.Size(remotePath)
	if err != nil {
		return nil
	}
	if got != want {
		return fmt.Errorf("console reports %d bytes after upload, expected %d", got, want)
	}
	return nil
}

// uploadWithRetry uploads a file, reconnecting once on failure. It may
// replace *fs with the new session; the caller keeps closing *fs.
func (s *Service) uploadWithRetry(fs *xboxfs.FS, xboxIP, localPath, remotePath, gameName string,
	transferred *int64, totalSize int64, fileNum, totalFiles int, overallStart time.Time) error {
	var hwm float64
	if err := s.UploadFile(*fs, localPath, remotePath, gameName, transferred, totalSize, fileNum, totalFiles, overallStart, &hwm); err == nil {
		return nil
	} else {
		s.App.Logf("XBOX [%d/%d] Upload failed (%v) - reconnecting and retrying: %s", fileNum, totalFiles, err, filepath.Base(localPath))
	}
	(*fs).Close()
	nfs, err := s.Broker.OpenRetry(xboxIP, xboxfs.Transfer)
	if err != nil {
		*fs = closedFS{}
		return fmt.Errorf("reconnect failed: %v", err)
	}
	*fs = nfs
	return s.UploadFile(nfs, localPath, remotePath, gameName, transferred, totalSize, fileNum, totalFiles, overallStart, &hwm)
}

// closedFS stands in for a session that could not be reopened, so the
// caller's deferred Close stays safe.
type closedFS struct{ xboxfs.FS }

func (closedFS) Close() error { return nil }

// Upload is one local file headed for one console path.
type Upload struct {
	Local  string
	Remote string
}

// UploadFiles sends a list of files over one transfer session, creating
// every destination folder first, with progress aggregated across the list.
// Each file gets the same resume and retry handling as a game transfer.
func (s *Service) UploadFiles(ip string, files []Upload, gameName string) error {
	var totalSize int64
	for _, f := range files {
		if info, err := os.Stat(f.Local); err == nil {
			totalSize += info.Size()
		}
	}
	fs, err := s.Broker.OpenRetry(ip, xboxfs.Transfer)
	if err != nil {
		return err
	}
	defer func() { fs.Close() }()

	made := map[string]bool{}
	for _, f := range files {
		if dir, _ := xboxfs.Split(f.Remote); !made[dir] {
			s.mkdirAll(fs, dir)
			made[dir] = true
		}
	}
	var xfer int64
	start := time.Now()
	for i, f := range files {
		if err := s.uploadWithRetry(&fs, ip, f.Local, f.Remote, gameName, &xfer, totalSize, i+1, len(files), start); err != nil {
			return err
		}
	}
	return nil
}

// uploadTree uploads every file under localDir to remoteBase and returns the
// relative paths uploaded, in walk order.
func (s *Service) uploadTree(fs *xboxfs.FS, xboxIP, localDir, remoteBase, gameName string) ([]string, error) {
	var totalFiles int
	var totalSize int64
	filepath.Walk(localDir, func(p string, i os.FileInfo, e error) error {
		if e == nil && !i.IsDir() {
			totalFiles++
			totalSize += i.Size()
		}
		return nil
	})
	var xferred int
	var xferSize int64
	var uploaded []string
	xferStart := time.Now()
	err := filepath.Walk(localDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(localDir, path)
		if rel == "." {
			return nil
		}
		rel = strings.ReplaceAll(rel, "\\", "/")
		remote := remoteBase + "/" + rel
		if info.IsDir() {
			if err := (*fs).Mkdir(remote); err != nil {
				s.App.Logf("XBOX: mkdir %s: %v", remote, err)
			}
			return nil
		}
		xferred++
		if err := s.uploadWithRetry(fs, xboxIP, path, remote, gameName, &xferSize, totalSize, xferred, totalFiles, xferStart); err != nil {
			return err
		}
		uploaded = append(uploaded, rel)
		return nil
	})
	return uploaded, err
}

// ── FTP progress reader ───────────────────────────────────────────────

type ftpProgressReader struct {
	reader             io.Reader
	total, written     int64
	gameName, fileName string
	tag                string // backend label for log lines: FTP or XBDM
	lastLog            time.Time
	startTime          time.Time
	overallStart       time.Time
	transferred        *int64
	totalSize          int64
	fileNum            int
	totalFiles         int
	hwm                *float64
	maxFilePct         float64
	app                *app.App
}

func (r *ftpProgressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	written := atomic.AddInt64(&r.written, int64(n))

	if time.Since(r.lastLog) > 2*time.Second {
		rawFilePct := float64(written) / float64(r.total) * 100
		if rawFilePct > r.maxFilePct {
			r.maxFilePct = rawFilePct
		}

		overallDone := *r.transferred + written
		rawOverallPct := float64(overallDone) / float64(r.totalSize) * 100
		if rawOverallPct > *r.hwm {
			*r.hwm = rawOverallPct
		}
		overallPct := *r.hwm

		overallMB := float64(overallDone) / 1048576
		totalMB := float64(r.totalSize) / 1048576

		fileElapsed := time.Since(r.startTime).Seconds()
		if fileElapsed < 0.001 {
			fileElapsed = 0.001
		}
		speedMBs := float64(written) / fileElapsed / 1048576

		overallElapsed := time.Since(r.overallStart).Seconds()
		if overallElapsed < 0.001 {
			overallElapsed = 0.001
		}
		elapsedStr := app.FmtDuration(overallElapsed)
		var etaStr string
		if speedMBs > 0 && overallPct < 100 {
			remainingBytes := r.totalSize - overallDone
			if remainingBytes < 0 {
				remainingBytes = 0
			}
			etaSecs := float64(remainingBytes) / (speedMBs * 1048576)
			etaStr = "~" + app.FmtDuration(etaSecs) + " left"
		} else {
			etaStr = "finishing"
		}

		r.app.Logf("%s [%d/%d] %s  file:%.1f%%  overall:%.1f%% (%.0f/%.0f MB)  @ %.1f MB/s  %s  %s",
			r.tag, r.fileNum, r.totalFiles, r.fileName,
			r.maxFilePct, overallPct, overallMB, totalMB,
			speedMBs, elapsedStr, etaStr)

		if r.fileNum > 0 {
			r.app.LogStatus(r.gameName, "Processing",
				fmt.Sprintf("%s: %d/%d (%.1f%%) @ %.1f MB/s | %s | %s",
					r.tag, r.fileNum, r.totalFiles, overallPct, speedMBs, elapsedStr, etaStr))
		}
		r.lastLog = time.Now()
	}
	return n, err
}

// watchUploadStall is launched in a goroutine for the duration of one upload.
// If no bytes have moved for UploadStallTimeout it aborts the session so the
// blocked write returns with an error.
func (s *Service) watchUploadStall(fs xboxfs.FS, rdr *ftpProgressReader, fileName string, stop <-chan struct{}) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	lastBytes := atomic.LoadInt64(&rdr.written)
	lastChange := time.Now()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			cur := atomic.LoadInt64(&rdr.written)
			if cur != lastBytes {
				lastBytes = cur
				lastChange = time.Now()
				continue
			}
			if time.Since(lastChange) >= UploadStallTimeout {
				s.App.Logf("%s STALL: no progress on %s for %s - aborting session", rdr.tag, fileName, UploadStallTimeout)
				fs.Abort()
				return
			}
		}
	}
}

// ── GOD Transfer ──────────────────────────────────────────────────────

// TransferGame uploads a GOD directory to the Xbox via FTP.
// godDestPath builds the Xbox-side destination directory for a GOD install.
//
// The default layout is /<drive>/GOD/<Name> - <TitleID>. A descriptive name is
// helpful there, because a standalone GOD folder is scanned by path and the
// folder name is only a label.
//
// When a custom GOD path is configured the install is normally being
// redirected into the Xbox Content tree, where the folder name is an index
// rather than a label: the console looks for
// Content\0000000000000000\<TitleID>\00007000\<package>. A descriptive name
// in that position is never matched, so neither the retail dashboard nor
// Aurora lists the title even though the package itself is intact. Use the
// bare Title ID in that case.
func godDestPath(drive, customGodPath, folderID, titleID string) string {
	godSubPath := "GOD"
	folderName := folderID + " - " + titleID
	if customGodPath != "" {
		godSubPath = strings.ReplaceAll(strings.Trim(customGodPath, "/\\"), "\\", "/")
		folderName = titleID
	}
	return fmt.Sprintf("/%s/%s/%s", strings.TrimSuffix(drive, ":"), godSubPath, folderName)
}

func (s *Service) TransferGame(godDir string, conn *models.XboxConnection, gameName, titleID, mediaID, resolvedName string) error {
	contentDir := filepath.Join(godDir, titleID)
	if _, err := os.Stat(contentDir); os.IsNotExist(err) {
		return fmt.Errorf("GOD content not found: %s", contentDir)
	}
	totalFiles, totalSize := localTreeSize(contentDir)
	if totalFiles == 0 {
		return fmt.Errorf("no files in GOD content")
	}

	fs, err := s.Broker.OpenRetry(conn.IP, xboxfs.Transfer)
	if err != nil {
		return err
	}
	defer func() { fs.Close() }()

	folderID := resolvedName
	if folderID == "" {
		folderID = "Title"
	}
	folderID = helpers.SanitizeFilename(folderID)
	base := godDestPath(conn.Drive, s.App.CustomGodPath, folderID, titleID)
	s.App.Logf("XBOX GOD Dest (%s): %s", fs.Backend(), base)
	s.App.Logf("XBOX GOD: %d files (%.2f GB)", totalFiles, float64(totalSize)/1073741824)
	s.mkdirAll(fs, base)
	_, err = s.uploadTree(&fs, conn.IP, contentDir, base, gameName)
	return err
}

// localTreeSize counts the files under dir and their total size.
func localTreeSize(dir string) (files int, size int64) {
	filepath.Walk(dir, func(p string, i os.FileInfo, e error) error {
		if e == nil && !i.IsDir() {
			files++
			size += i.Size()
		}
		return nil
	})
	return files, size
}

// TransferContent uploads extracted content files to
// {Drive}/Content/0000000000000000/{titleID}/{contentType}/ on the Xbox.
func (s *Service) TransferContent(contentDir string, conn *models.XboxConnection, gameName, titleID, contentType string) error {
	// An empty content type means DLC. Title updates and other content kinds
	// live in their own folder, so a retried install has to know which one;
	// without this the retry path could only ever reinstall DLC.
	if strings.TrimSpace(contentType) == "" {
		contentType = "00000002"
	}
	contentType = strings.ToUpper(strings.TrimSpace(contentType))

	fs, err := s.Broker.OpenRetry(conn.IP, xboxfs.Transfer)
	if err != nil {
		return err
	}
	defer func() { fs.Close() }()

	drive := strings.TrimSuffix(conn.Drive, ":")
	base := fmt.Sprintf("/%s/Content/0000000000000000/%s/%s", drive, titleID, contentType)
	s.App.Logf("XBOX Content Dest (%s): %s", fs.Backend(), base)
	s.mkdirAll(fs, base)

	uploaded, err := s.uploadTree(&fs, conn.IP, contentDir, base, gameName)
	if err != nil {
		return err
	}

	// A freshly installed title update has to end up as the only active one,
	// or the library shows two "Active" rows. The rename logic lives in the
	// content service, which already imports this package, so it registers a
	// hook here rather than this package importing it back.
	if hook := ContentPostTransferHook; hook != nil && len(uploaded) > 0 {
		if hookErr := hook(fs, drive, titleID, contentType, uploaded[0]); hookErr != nil {
			s.App.Logf("XBOX Content: post-transfer step failed for %s: %v", titleID, hookErr)
		}
	}
	return nil
}

// ContentPostTransferHook runs on the still-open session after a content
// package is uploaded. The content service installs it to activate a newly
// installed title update. It must use the session it is given: opening
// another one for the same purpose would wait on the slot this one holds.
var ContentPostTransferHook func(fs xboxfs.FS, drive, titleID, contentType, fileName string) error

// TransferXEX uploads the contents of a XEX folder to /<drive>/<xexPath>/<folderName>/.
func (s *Service) TransferXEX(xexFolder, folderName string, conn *models.XboxConnection, gameName string) error {
	fs, err := s.Broker.OpenRetry(conn.IP, xboxfs.Transfer)
	if err != nil {
		return err
	}
	defer func() { fs.Close() }()

	drive := strings.TrimSuffix(conn.Drive, ":")
	xexSubPath := "XEX"
	if s.App.CustomXexPath != "" {
		xexSubPath = strings.ReplaceAll(strings.Trim(s.App.CustomXexPath, "/\\"), "\\", "/")
	}
	base := fmt.Sprintf("/%s/%s/%s", drive, xexSubPath, folderName)
	s.App.Logf("XBOX XEX Dest (%s): %s", fs.Backend(), base)
	s.mkdirAll(fs, base)
	_, err = s.uploadTree(&fs, conn.IP, xexFolder, base, gameName)
	return err
}

// ── Pending FTP Queue ─────────────────────────────────────────────────

// PendingFTPJob describes a game transfer that should be retried indefinitely.
type PendingFTPJob struct {
	ID           string `json:"id"`
	GameName     string `json:"game_name"`
	Type         string `json:"type"`       // "god", "xex", "content"
	SourceDir    string `json:"source_dir"` // directory with files to upload
	GameDir      string `json:"game_dir"`   // Ready/ dir to remove on success (may be "")
	XboxIP       string `json:"xbox_ip"`
	Drive        string `json:"drive"`
	TitleID      string `json:"title_id,omitempty"`
	MediaID      string `json:"media_id,omitempty"`
	ResolvedName string `json:"resolved_name,omitempty"`
	FolderName   string `json:"folder_name,omitempty"` // xex only
	// ContentType is the Xbox content-type folder for a "content" job, for
	// example 00000002 for DLC or 000B0000 for a title update. Empty means
	// DLC, which keeps jobs written by older builds working.
	ContentType string    `json:"content_type,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *Service) pendingFTPJobPath(id string) string {
	return filepath.Join(s.App.PendingFTPDir, id+".json")
}

// SavePendingFTPJob persists a pending job to disk.
func (s *Service) SavePendingFTPJob(job PendingFTPJob) error {
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return os.WriteFile(s.pendingFTPJobPath(job.ID), data, 0644)
}

// DeletePendingFTPJob removes a persisted pending job.
func (s *Service) DeletePendingFTPJob(id string) {
	os.Remove(s.pendingFTPJobPath(id))
}

// LoadAllPendingFTPJobs reads all pending jobs from disk.
func (s *Service) LoadAllPendingFTPJobs() []PendingFTPJob {
	entries, err := os.ReadDir(s.App.PendingFTPDir)
	if err != nil {
		return nil
	}
	var jobs []PendingFTPJob
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.App.PendingFTPDir, e.Name()))
		if err != nil {
			continue
		}
		var job PendingFTPJob
		if err := json.Unmarshal(data, &job); err != nil {
			continue
		}
		jobs = append(jobs, job)
	}
	return jobs
}

// ExecutePendingFTPJob runs the actual FTP transfer for a pending job and, on
// success, deletes its local files.
func (s *Service) ExecutePendingFTPJob(job PendingFTPJob) error {
	if err := s.transferPendingJob(job); err != nil {
		return err
	}
	os.RemoveAll(job.SourceDir)
	if job.GameDir != "" {
		os.RemoveAll(job.GameDir)
	}
	return nil
}

// transferPendingJob uploads a job's files without touching them afterwards.
// Re-sending a retained upload uses this so the files survive for next time.
func (s *Service) transferPendingJob(job PendingFTPJob) error {
	conn := &models.XboxConnection{IP: job.XboxIP, Drive: job.Drive}
	switch job.Type {
	case "god":
		if err := s.TransferGame(job.SourceDir, conn, job.GameName, job.TitleID, job.MediaID, job.ResolvedName); err != nil {
			return err
		}
	case "xex":
		if err := s.TransferXEX(job.SourceDir, job.FolderName, conn, job.GameName); err != nil {
			return err
		}
	case "content":
		if err := s.TransferContent(job.SourceDir, conn, job.GameName, job.TitleID, job.ContentType); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown pending FTP job type: %s", job.Type)
	}
	return nil
}

// RetryFTPJobForever retries a pending FTP job indefinitely until it succeeds or is cancelled.
func (s *Service) RetryFTPJobForever(job PendingFTPJob) {
	backoff := 30 * time.Second
	const maxBackoff = 5 * time.Minute
	s.App.Logf("FTP PENDING: %s - will retry every %s", job.GameName, backoff)
	s.App.LogStatus(job.GameName, "Pending FTP", "Xbox unreachable - will retry automatically when FTP comes back online")

	for {
		time.Sleep(backoff)

		if _, suppressed := s.App.SuppressedJobs.Load(job.GameName); suppressed {
			s.App.Logf("FTP PENDING: %s - cancelled, removing", job.GameName)
			s.DeletePendingFTPJob(job.ID)
			os.RemoveAll(job.SourceDir)
			if job.GameDir != "" {
				os.RemoveAll(job.GameDir)
			}
			return
		}

		s.App.Logf("FTP PENDING: Retrying %s...", job.GameName)
		s.App.LogStatus(job.GameName, "Processing", "FTP retry: reconnecting to Xbox...")
		if err := s.transferPendingJob(job); err != nil {
			s.App.Logf("FTP PENDING: Retry failed for %s: %v", job.GameName, err)
			s.App.LogStatus(job.GameName, "Pending FTP", fmt.Sprintf("FTP retry failed - will try again: %v", err))
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}

		s.DeletePendingFTPJob(job.ID)
		s.CompleteTransfer(job)
		s.App.Logf("=== FTP PENDING Complete: %s ===", job.GameName)
		return
	}
}

// SchedulePendingFTP saves the job to disk and starts retrying in the background.
func (s *Service) SchedulePendingFTP(job PendingFTPJob) {
	if err := s.SavePendingFTPJob(job); err != nil {
		s.App.Logf("FTP PENDING: Failed to save job for %s: %v", job.GameName, err)
	}
	go s.RetryFTPJobForever(job)
}

// ── Completed uploads, kept for resending ────────────────────────────

// CompletedRetentionDefaultGB is how much finished-upload data is kept for
// "Retry upload" when GODSEND_RETAIN_GB is unset.
const CompletedRetentionDefaultGB = 100

// CompletedUpload describes a finished upload whose files were kept.
type CompletedUpload struct {
	Job         PendingFTPJob `json:"job"`
	CompletedAt time.Time     `json:"completed_at"`
	SizeBytes   int64         `json:"size_bytes"`
}

func (s *Service) completedRetentionBytes() int64 {
	gb := int64(CompletedRetentionDefaultGB)
	if v := strings.TrimSpace(os.Getenv("GODSEND_RETAIN_GB")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			gb = n
		}
	}
	return gb << 30
}

func (s *Service) completedDir() string       { return filepath.Join(s.App.ToolsDir, "Completed") }
func (s *Service) completedRecordDir() string { return filepath.Join(s.App.ToolsDir, "completed_ftp") }

func completedKey(gameName string) string { return helpers.SanitizeFilename(gameName) }

// CompleteTransfer reports a finished upload. Rather than deleting what was
// uploaded, it keeps the files and a record of how they were sent, so the job
// queue can offer "Retry upload" - useful when content later goes missing on
// the console - without downloading or converting anything again. Kept data
// is capped (GODSEND_RETAIN_GB, default 100); the oldest goes first, and 0
// restores the old delete-on-success behaviour.
func (s *Service) CompleteTransfer(job PendingFTPJob) {
	s.retainCompleted(job)
	s.App.LogFTPComplete(job.GameName, job.TitleID, job.XboxIP)
}

func (s *Service) retainCompleted(job PendingFTPJob) {
	discard := func() {
		if job.SourceDir != "" {
			os.RemoveAll(job.SourceDir)
		}
		if job.GameDir != "" {
			os.RemoveAll(job.GameDir)
		}
	}
	limit := s.completedRetentionBytes()
	if limit == 0 || job.SourceDir == "" || s.App == nil || s.App.ToolsDir == "" {
		discard()
		return
	}
	if info, err := os.Stat(job.SourceDir); err != nil || !info.IsDir() {
		discard()
		return
	}
	key := completedKey(job.GameName)
	payload := filepath.Join(s.completedDir(), key)
	// A newer completion of the same job replaces the older copy.
	if old, ok := s.LoadCompletedUpload(job.GameName); ok {
		os.RemoveAll(old.Job.SourceDir)
	}
	os.RemoveAll(payload)
	if err := os.MkdirAll(s.completedDir(), 0755); err != nil {
		discard()
		return
	}
	// Rename only: GODsend's working folders share one volume, so this is
	// instant. If it ever is not, keeping a copy is not worth copying
	// gigabytes, so fall back to the old behaviour.
	if err := os.Rename(job.SourceDir, payload); err != nil {
		s.App.Logf("RETAIN: could not keep %s for resending: %v", job.GameName, err)
		discard()
		return
	}
	if job.GameDir != "" && job.GameDir != job.SourceDir {
		os.RemoveAll(job.GameDir)
	}
	job.SourceDir = payload
	job.GameDir = ""
	record := CompletedUpload{Job: job, CompletedAt: time.Now(), SizeBytes: dirSize(payload)}
	data, err := json.Marshal(record)
	if err == nil {
		os.MkdirAll(s.completedRecordDir(), 0755)
		err = os.WriteFile(filepath.Join(s.completedRecordDir(), key+".json"), data, 0644)
	}
	if err != nil {
		os.RemoveAll(payload)
		return
	}
	s.evictCompleted(limit)
}

func dirSize(root string) int64 {
	var total int64
	filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// ListCompletedUploads returns every kept upload, newest first.
func (s *Service) ListCompletedUploads() []CompletedUpload {
	var out []CompletedUpload
	if s.App == nil || s.App.ToolsDir == "" {
		return out
	}
	entries, _ := os.ReadDir(s.completedRecordDir())
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.completedRecordDir(), e.Name()))
		if err != nil {
			continue
		}
		var record CompletedUpload
		if json.Unmarshal(data, &record) != nil || record.Job.SourceDir == "" {
			continue
		}
		if _, err := os.Stat(record.Job.SourceDir); err != nil {
			continue // files gone; nothing to resend
		}
		out = append(out, record)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CompletedAt.After(out[j].CompletedAt) })
	return out
}

// LoadCompletedUpload finds the kept upload for a job by its queue name.
func (s *Service) LoadCompletedUpload(gameName string) (CompletedUpload, bool) {
	if s.App == nil || s.App.ToolsDir == "" {
		return CompletedUpload{}, false
	}
	data, err := os.ReadFile(filepath.Join(s.completedRecordDir(), completedKey(gameName)+".json"))
	if err != nil {
		return CompletedUpload{}, false
	}
	var record CompletedUpload
	if json.Unmarshal(data, &record) != nil {
		return CompletedUpload{}, false
	}
	if _, err := os.Stat(record.Job.SourceDir); err != nil {
		return CompletedUpload{}, false
	}
	return record, true
}

// DeleteCompletedUpload discards a kept upload and its files.
func (s *Service) DeleteCompletedUpload(gameName string) {
	if record, ok := s.LoadCompletedUpload(gameName); ok {
		os.RemoveAll(record.Job.SourceDir)
	}
	os.Remove(filepath.Join(s.completedRecordDir(), completedKey(gameName)+".json"))
}

func (s *Service) evictCompleted(limit int64) {
	records := s.ListCompletedUploads()
	var total int64
	for _, r := range records {
		total += r.SizeBytes
	}
	// records is newest first; drop from the end.
	for i := len(records) - 1; i >= 0 && total > limit; i-- {
		s.App.Logf("RETAIN: dropping kept upload %s (%.1f GB) to stay under the limit", records[i].Job.GameName, float64(records[i].SizeBytes)/(1<<30))
		s.DeleteCompletedUpload(records[i].Job.GameName)
		total -= records[i].SizeBytes
	}
}

// ResendCompletedUpload uploads a kept job again, optionally to a different
// console address, and keeps its files afterwards for another resend. It
// reports progress and the outcome through the normal job status.
func (s *Service) ResendCompletedUpload(gameName, xboxIP string) error {
	record, ok := s.LoadCompletedUpload(gameName)
	if !ok {
		return fmt.Errorf("no kept files for %s", gameName)
	}
	job := record.Job
	if strings.TrimSpace(xboxIP) != "" {
		job.XboxIP = strings.TrimSpace(xboxIP)
	}
	s.App.SuppressedJobs.Delete(job.GameName)
	s.App.LogStatus(job.GameName, "Processing", "Re-sending to Xbox...")
	go func() {
		if err := s.transferPendingJob(job); err != nil {
			s.App.LogStatus(job.GameName, "Error", fmt.Sprintf("Retry upload failed: %v", err))
			return
		}
		s.App.LogFTPComplete(job.GameName, job.TitleID, job.XboxIP)
	}()
	return nil
}
