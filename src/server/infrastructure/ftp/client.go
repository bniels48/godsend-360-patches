// client.go - FTP connection, upload, GOD/XEX/Content transfer, and pending FTP job queue.
package ftp

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"godsend/app"
	"godsend/infrastructure/helpers"
	"godsend/models"

	goftp "github.com/jlaffaye/ftp"
)

// FTPUploadStallTimeout aborts an upload whose data channel has produced no
// bytes for this long. Aurora's FTP server occasionally drops the data conn
// silently mid-transfer; without this watchdog, Go's STOR Write blocks
// forever and holds the per-IP semaphore, freezing every other FTP op.
const FTPUploadStallTimeout = 60 * time.Second

// Service provides FTP transfer functionality.
type Service struct {
	App *app.App

	// Per-IP semaphores serializing all FTP sessions to one console at a time.
	// Aurora's FTP server is known to mishandle multiple concurrent data
	// channels (PASV port collisions); without this gate, parallel ops to the
	// same console can stall indefinitely on List/Retr.
	ipSems    sync.Map // map[string]chan struct{} (1-buffered = mutex)
	connOwner sync.Map // map[*goftp.ServerConn]string - IP that owns each issued conn
}

func (s *Service) ipSem(ip string) chan struct{} {
	if v, ok := s.ipSems.Load(ip); ok {
		return v.(chan struct{})
	}
	ch := make(chan struct{}, 1)
	actual, _ := s.ipSems.LoadOrStore(ip, ch)
	return actual.(chan struct{})
}

func (s *Service) acquireIP(ip string) { s.ipSem(ip) <- struct{}{} }
func (s *Service) releaseIP(ip string) {
	select {
	case <-s.ipSem(ip):
	default:
	}
}

// tryAcquireIP attempts to grab the per-IP semaphore with a bounded wait.
// Returns true on success. Background ops (Aurora library refresh, cover
// prefetch) use this so a long-running upload doesn't make them spin
// forever - they just skip the tick and try again later.
func (s *Service) tryAcquireIP(ip string, wait time.Duration) bool {
	sem := s.ipSem(ip)
	if wait <= 0 {
		select {
		case sem <- struct{}{}:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case sem <- struct{}{}:
		return true
	case <-t.C:
		return false
	}
}

// QuitConn closes an FTP connection issued by ConnectToXboxFTP/ConnectWithRetry
// and releases the per-IP semaphore. Always pair with the connect call:
//
//	c, err := s.FTP.ConnectWithRetry(ip)
//	if err != nil { ... }
//	defer s.FTP.QuitConn(c)
func (s *Service) QuitConn(c *goftp.ServerConn) error {
	if c == nil {
		return nil
	}
	if v, ok := s.connOwner.LoadAndDelete(c); ok {
		s.releaseIP(v.(string))
	}
	return c.Quit()
}

// RetrExisting opens a remote file for reading, but only after the server has
// confirmed on the control connection that the file exists.
//
// goftp dials the data connection before it sends RETR. On Aurora's FTP
// server a RETR that then fails - typically 550 for a missing file - leaves
// that dialled connection queued on the server's single passive port. The
// next transfer in the same session is handed the stale connection instead of
// its own, and the shift carries on down the session: the next STOR stores
// zero bytes, the STOR after it stores the previous one's payload, and a large
// upload stalls writing into a connection nobody reads.
//
// Reproduced against a console: a RETR of a missing file, then STOR a.txt
// ("AAAA") and STOR b.txt ("BBBBBBBB"), left a.txt empty and b.txt holding
// "AAAA". The same uploads in a fresh session landed correctly.
//
// SIZE travels on the control connection only, so checking first means a
// missing file never gets a data connection the server will not consume.
func RetrExisting(c *goftp.ServerConn, path string) (*goftp.Response, error) {
	if _, err := c.FileSize(path); err != nil {
		return nil, fmt.Errorf("%s: %w (%v)", path, os.ErrNotExist, err)
	}
	return c.Retr(path)
}

// ── Connection helpers ────────────────────────────────────────────────

// keepAliveDialer dials with TCP keepalive enabled so a silently-dead Xbox
// FTP control connection generates RST/EOF within ~75s rather than hanging
// the goroutine forever.
var keepAliveDialer = net.Dialer{
	Timeout:   app.FTPTimeout,
	KeepAlive: 30 * time.Second,
}

// FTPWriteDeadline bounds a single socket write. A console that stops reading
// its data channel leaves the write blocked on a zero TCP receive window; the
// kernel then retransmits with exponential backoff, reaching intervals of many
// minutes, and the goroutine never returns.
//
// Closing the control connection does not help: the blocked write is on the
// separate data connection, so the stall watchdog's Quit() cannot reach it.
// The upload goroutine stays parked holding the per-IP semaphore, which blocks
// every other FTP operation to that console - library reads, content scans,
// queued installs - until the process restarts.
//
// A per-write deadline gives the write its own way out. Transfers that are
// merely slow are unaffected: this bounds one write call, not the transfer,
// and a chunk that cannot move in this long means roughly half a KB/s.
const FTPWriteDeadline = 60 * time.Second

// deadlineConn applies FTPWriteDeadline to every write. It wraps both the
// control and data connections, since goftp dials both through the same
// dial func.
type deadlineConn struct{ net.Conn }

func (c deadlineConn) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(FTPWriteDeadline)); err != nil {
		// A connection that cannot take a deadline still gets to write; it
		// just keeps the old blocking behaviour.
		return c.Conn.Write(b)
	}
	n, err := c.Conn.Write(b)
	// Clear it so a later caller is not surprised by an inherited deadline.
	_ = c.Conn.SetWriteDeadline(time.Time{})
	return n, err
}

// ftpDialFunc dials with keepalive and wraps the result so writes are bounded.
func ftpDialFunc(network, address string) (net.Conn, error) {
	conn, err := keepAliveDialer.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return deadlineConn{conn}, nil
}

// ConnectToXboxFTP dials and logs into the Xbox Aurora FTP server.
// Acquires a per-IP semaphore; release with QuitConn.
func (s *Service) ConnectToXboxFTP(ip string) (*goftp.ServerConn, error) {
	return s.connectToXboxFTPLocked(ip, true /* blocking acquire */, 0)
}

// TryConnectToXboxFTP is like ConnectToXboxFTP but gives up if the per-IP
// semaphore can't be acquired within `lockWait`. Use for opportunistic
// background ops (Aurora library refresh, periodic prefetch) that should
// skip a tick rather than queue behind a multi-minute upload.
func (s *Service) TryConnectToXboxFTP(ip string, lockWait time.Duration) (*goftp.ServerConn, error) {
	return s.connectToXboxFTPLocked(ip, false /* bounded acquire */, lockWait)
}

func (s *Service) connectToXboxFTPLocked(ip string, blocking bool, lockWait time.Duration) (*goftp.ServerConn, error) {
	if blocking {
		s.acquireIP(ip)
	} else if !s.tryAcquireIP(ip, lockWait) {
		return nil, fmt.Errorf("FTP busy on %s (lock not acquired within %s)", ip, lockWait)
	}
	s.App.Logf("FTP: Connecting to %s:%d...", ip, app.FTPPort)
	c, err := goftp.Dial(fmt.Sprintf("%s:%d", ip, app.FTPPort),
		goftp.DialWithTimeout(app.FTPTimeout),
		goftp.DialWithDialFunc(ftpDialFunc),
		goftp.DialWithDisabledEPSV(true),
		goftp.DialWithDisabledUTF8(true))
	if err != nil {
		s.releaseIP(ip)
		return nil, fmt.Errorf("FTP connect to %s failed: %v", ip, err)
	}
	if err = c.Login(s.App.FTPUsername, s.App.FTPPassword); err != nil {
		c.Quit()
		s.releaseIP(ip)
		return nil, fmt.Errorf("FTP login failed: %v", err)
	}
	s.connOwner.Store(c, ip)
	s.App.Logf("FTP: Connected to %s", ip)
	return c, nil
}

// ConnectWithRetry tries to connect up to FTPMaxRetries times.
// Acquires a per-IP semaphore; release with QuitConn.
func (s *Service) ConnectWithRetry(ip string) (*goftp.ServerConn, error) {
	var last error
	for i := 1; i <= app.FTPMaxRetries; i++ {
		c, err := s.ConnectToXboxFTP(ip)
		if err == nil {
			return c, nil
		}
		last = err
		if i < app.FTPMaxRetries {
			s.App.Logf("FTP: Attempt %d/%d failed, retry...", i, app.FTPMaxRetries)
			time.Sleep(app.FTPRetryDelay)
		}
	}
	return nil, fmt.Errorf("FTP failed after %d attempts: %v", app.FTPMaxRetries, last)
}

// MkdirAll creates all directories in path on the FTP server.
func MkdirAll(conn *goftp.ServerConn, path string) {
	cur := ""
	for _, p := range strings.Split(strings.Trim(path, "/"), "/") {
		cur += "/" + p
		conn.MakeDir(cur)
	}
}

// ── Upload helpers ────────────────────────────────────────────────────

// UploadFile uploads one file via FTP with progress tracking.
func (s *Service) UploadFile(conn *goftp.ServerConn, localPath, remotePath, gameName string,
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

	// Aurora's FtpDll does NOT overwrite: STOR of an already-existing remote
	// filename returns "550 Could not create file". An interrupted GOD transfer
	// leaves already-uploaded files behind on the console, so every retry
	// re-STORs from file 1, hits 550 on the first existing file, and the whole
	// game loops forever (5-min backoff, infinite). Reconcile with the remote
	// before STOR: equal size -> already done, skip it (count toward progress);
	// exists but size differs -> partial leftover, delete so STOR recreates;
	// absent (FileSize errors) -> just store. ponytail: file-granular resume;
	// byte-granular resume via StorFrom is the upgrade path if re-uploading a
	// large partial file from byte 0 ever becomes costly.
	if remoteSize, szErr := conn.FileSize(remotePath); szErr == nil {
		if remoteSize == info.Size() {
			*transferred += info.Size()
			s.App.Logf("FTP [%d/%d] Skip (already uploaded): %s (%.1f MB)", fileNum, totalFiles, filepath.Base(localPath), fileMB)
			return nil
		}
		s.App.Logf("FTP [%d/%d] Replacing partial (%d remote / %.1f MB local): %s",
			fileNum, totalFiles, remoteSize, fileMB, filepath.Base(localPath))
		if delErr := conn.Delete(remotePath); delErr != nil {
			return fmt.Errorf("delete partial %s: %v", filepath.Base(localPath), delErr)
		}
	}

	s.App.Logf("FTP [%d/%d] Starting: %s (%.1f MB)", fileNum, totalFiles, filepath.Base(localPath), fileMB)
	rdr := &ftpProgressReader{
		reader:       f,
		total:        info.Size(),
		gameName:     gameName,
		fileName:     filepath.Base(localPath),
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
	// Stall watchdog: if the data channel stops producing bytes for
	// FTPUploadStallTimeout, abort the upload by closing the FTP control
	// connection. Stor() will then return with an error and the caller
	// (UploadWithRetry / the queue worker) can decide what to do next.
	stop := make(chan struct{})
	go s.watchUploadStall(conn, rdr, filepath.Base(localPath), stop)
	defer close(stop)

	if err = conn.Stor(remotePath, rdr); err != nil {
		return fmt.Errorf("STOR %s: %v", filepath.Base(localPath), err)
	}
	// A successful STOR only means the server accepted a data connection and
	// replied 226; it does not say which bytes went into which file. Ask the
	// console what it actually has. A mismatch is reported as a failure so the
	// retry path reconnects - a fresh session is what clears a shifted one.
	if err := VerifyRemoteSize(conn, remotePath, info.Size()); err != nil {
		return fmt.Errorf("STOR %s: %v", filepath.Base(localPath), err)
	}
	*transferred += info.Size()
	s.App.Logf("FTP [%d/%d] Done:     %s (%.1f MB)", fileNum, totalFiles, filepath.Base(localPath), fileMB)
	return nil
}

// VerifyRemoteSize confirms a just-written remote file has the expected size.
// A server that does not answer SIZE is given the benefit of the doubt, since
// failing every upload on such a server would be worse than not checking.
func VerifyRemoteSize(conn *goftp.ServerConn, remotePath string, want int64) error {
	got, err := conn.FileSize(remotePath)
	if err != nil {
		return nil
	}
	if got != want {
		return fmt.Errorf("console reports %d bytes after upload, expected %d", got, want)
	}
	return nil
}

// UploadWithRetry uploads a file, reconnecting once on failure.
func (s *Service) UploadWithRetry(conn *goftp.ServerConn, xboxIP, localPath, remotePath, gameName string,
	transferred *int64, totalSize int64, fileNum, totalFiles int, overallStart time.Time) error {
	var hwm float64
	if err := s.UploadFile(conn, localPath, remotePath, gameName, transferred, totalSize, fileNum, totalFiles, overallStart, &hwm); err == nil {
		return nil
	}
	s.App.Logf("FTP [%d/%d] Upload failed - reconnecting and retrying: %s", fileNum, totalFiles, filepath.Base(localPath))
	// Release the broken conn's per-IP lock before reconnecting; otherwise
	// ConnectToXboxFTP would deadlock waiting for the lock we still hold.
	// The caller's outer `defer QuitConn(conn)` becomes a safe no-op.
	s.QuitConn(conn)
	nc, err := s.ConnectToXboxFTP(xboxIP)
	if err != nil {
		return fmt.Errorf("reconnect failed: %v", err)
	}
	defer s.QuitConn(nc)
	return s.UploadFile(nc, localPath, remotePath, gameName, transferred, totalSize, fileNum, totalFiles, overallStart, &hwm)
}

// ── FTP progress reader ───────────────────────────────────────────────

type ftpProgressReader struct {
	reader             io.Reader
	total, written     int64
	gameName, fileName string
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

		r.app.Logf("FTP [%d/%d] %s  file:%.1f%%  overall:%.1f%% (%.0f/%.0f MB)  @ %.1f MB/s  %s  %s",
			r.fileNum, r.totalFiles, r.fileName,
			r.maxFilePct, overallPct, overallMB, totalMB,
			speedMBs, elapsedStr, etaStr)

		if r.fileNum > 0 {
			r.app.LogStatus(r.gameName, "Processing",
				fmt.Sprintf("FTP: %d/%d (%.1f%%) @ %.1f MB/s | %s | %s",
					r.fileNum, r.totalFiles, overallPct, speedMBs, elapsedStr, etaStr))
		}
		r.lastLog = time.Now()
	}
	return n, err
}

// watchUploadStall is launched in a goroutine for the duration of one upload.
// It polls the progress counter and, if no bytes have moved for
// FTPUploadStallTimeout, force-closes the FTP control connection so the
// blocked Stor call returns with an error.
func (s *Service) watchUploadStall(conn *goftp.ServerConn, rdr *ftpProgressReader, fileName string, stop <-chan struct{}) {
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
			if time.Since(lastChange) >= FTPUploadStallTimeout {
				s.App.Logf("FTP STALL: no progress on %s for %s - closing conn to abort", fileName, FTPUploadStallTimeout)
				// Quit closes the control connection, which is enough when
				// Stor is waiting on a control response. It is NOT enough
				// when Stor is blocked writing the data channel: that is a
				// different socket, and closing this one leaves the write
				// parked. FTPWriteDeadline is what unblocks that case, so
				// treat Quit as the fast path rather than the guarantee.
				_ = conn.Quit()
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
	fc, err := s.ConnectWithRetry(conn.IP)
	if err != nil {
		return err
	}
	defer s.QuitConn(fc)

	folderID := resolvedName
	if folderID == "" {
		folderID = "Title"
	}
	folderID = helpers.SanitizeFilename(folderID)
	base := godDestPath(conn.Drive, s.App.CustomGodPath, folderID, titleID)
	s.App.Logf("FTP GOD Dest: %s", base)
	MkdirAll(fc, base)

	contentDir := filepath.Join(godDir, titleID)
	if _, err := os.Stat(contentDir); os.IsNotExist(err) {
		return fmt.Errorf("GOD content not found: %s", contentDir)
	}

	var totalFiles int
	var totalSize int64
	filepath.Walk(contentDir, func(p string, i os.FileInfo, e error) error {
		if e == nil && !i.IsDir() {
			totalFiles++
			totalSize += i.Size()
		}
		return nil
	})
	if totalFiles == 0 {
		return fmt.Errorf("no files in GOD content")
	}
	s.App.Logf("FTP GOD: %d files (%.2f GB)", totalFiles, float64(totalSize)/1073741824)

	var xferred int
	var xferSize int64
	xferStart := time.Now()
	return filepath.Walk(contentDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(contentDir, path)
		rel = strings.ReplaceAll(rel, "\\", "/")
		remote := base + "/" + rel
		if info.IsDir() {
			fc.MakeDir(remote)
			return nil
		}
		xferred++
		return s.UploadWithRetry(fc, conn.IP, path, remote, gameName, &xferSize, totalSize, xferred, totalFiles, xferStart)
	})
}

// TransferContent FTPs extracted content files to
// {Drive}/Content/0000000000000000/{titleID}/00000002/ on the Xbox.
func (s *Service) TransferContent(contentDir string, conn *models.XboxConnection, gameName, titleID, contentType string) error {
	fc, err := s.ConnectWithRetry(conn.IP)
	if err != nil {
		return err
	}
	defer s.QuitConn(fc)

	// An empty content type means DLC. Title updates and other content kinds
	// live in their own folder, so a retried install has to know which one;
	// without this the retry path could only ever reinstall DLC.
	if strings.TrimSpace(contentType) == "" {
		contentType = "00000002"
	}
	contentType = strings.ToUpper(strings.TrimSpace(contentType))

	drive := strings.TrimSuffix(conn.Drive, ":")
	base := fmt.Sprintf("/%s/Content/0000000000000000/%s/%s", drive, titleID, contentType)
	s.App.Logf("FTP Content Dest: %s", base)
	MkdirAll(fc, base)

	var totalFiles int
	var totalSize int64
	filepath.Walk(contentDir, func(p string, i os.FileInfo, e error) error {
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
	if walkErr := filepath.Walk(contentDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(contentDir, path)
		rel = strings.ReplaceAll(rel, "\\", "/")
		remote := base + "/" + rel
		if info.IsDir() {
			fc.MakeDir(remote)
			return nil
		}
		xferred++
		if uploadErr := s.UploadWithRetry(fc, conn.IP, path, remote, gameName, &xferSize, totalSize, xferred, totalFiles, xferStart); uploadErr != nil {
			return uploadErr
		}
		uploaded = append(uploaded, rel)
		return nil
	}); walkErr != nil {
		return walkErr
	}

	// A freshly installed title update has to end up as the only active one,
	// or the library shows two "Active" rows. The rename logic lives in the
	// content service, which already imports this package, so it registers a
	// hook here rather than this package importing it back.
	if hook := ContentPostTransferHook; hook != nil && len(uploaded) > 0 {
		if hookErr := hook(fc, drive, titleID, contentType, uploaded[0]); hookErr != nil {
			s.App.Logf("FTP Content: post-transfer step failed for %s: %v", titleID, hookErr)
		}
	}
	return nil
}

// ContentPostTransferHook runs on the still-open connection after a content
// package is uploaded. The content service installs it to activate a newly
// installed title update. Reconnecting inside the hook would deadlock: this
// console's per-IP FTP slot is held by the transfer that just finished.
var ContentPostTransferHook func(conn *goftp.ServerConn, drive, titleID, contentType, fileName string) error

// TransferXEX uploads the contents of a XEX folder to /<drive>/<xexPath>/<folderName>/.
func (s *Service) TransferXEX(xexFolder, folderName string, conn *models.XboxConnection, gameName string) error {
	fc, err := s.ConnectWithRetry(conn.IP)
	if err != nil {
		return err
	}
	defer s.QuitConn(fc)

	drive := strings.TrimSuffix(conn.Drive, ":")

	// Use custom XEX path if configured, otherwise default to "XEX"
	xexSubPath := "XEX"
	if s.App.CustomXexPath != "" {
		xexSubPath = strings.ReplaceAll(strings.Trim(s.App.CustomXexPath, "/\\"), "\\", "/")
	}
	base := fmt.Sprintf("/%s/%s/%s", drive, xexSubPath, folderName)
	s.App.Logf("FTP XEX Dest: %s", base)
	MkdirAll(fc, base)

	var totalSize int64
	var totalFiles int
	filepath.Walk(xexFolder, func(p string, i os.FileInfo, e error) error {
		if e == nil && !i.IsDir() {
			totalFiles++
			totalSize += i.Size()
		}
		return nil
	})

	var xferSize int64
	var xferred int
	xferStart := time.Now()
	return filepath.Walk(xexFolder, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(xexFolder, path)
		rel = strings.ReplaceAll(rel, "\\", "/")
		remote := base + "/" + rel
		xferred++
		return s.UploadWithRetry(fc, conn.IP, path, remote, gameName, &xferSize, totalSize, xferred, totalFiles, xferStart)
	})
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
