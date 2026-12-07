// manager.go - console file manager: browse, batch and tracked jobs.
//
// Synchronous operations (list, mkdir, delete, rename, ping, drives, batch)
// and asynchronous tracked jobs (upload, copy, move-game, upload-scripts)
// with progress reporting via ManagerJob. Every operation goes through the
// session broker, so it works over xbdm or Aurora FTP alike.
package transfer

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"godsend/app"
	"godsend/infrastructure/xbdm"
	"godsend/infrastructure/xboxfs"
)

// ── Manager tracks async jobs ─────────────────────────────────────────

// Manager provides console file-manager operations (synchronous + tracked).
type Manager struct {
	App    *app.App
	FTP    *Service // transfer service; owns the session broker
	nextID int64

	mu   sync.RWMutex
	jobs map[int64]*ManagerJob
}

// ManagerJobState is the state of an async job.
type ManagerJobState string

const (
	JobQueued     ManagerJobState = "Queued"
	JobProcessing ManagerJobState = "Processing"
	JobReady      ManagerJobState = "Ready"
	JobError      ManagerJobState = "Error"
)

// ManagerJob represents an async job tracked by the Manager. ID, Name,
// RemotePath and CreatedAt never change; the rest is written by the job's
// goroutine under mu and read through snapshots.
type ManagerJob struct {
	mu sync.Mutex

	ID         int64           `json:"id"`
	Name       string          `json:"name"`
	RemotePath string          `json:"remotePath"`
	State      ManagerJobState `json:"state"`
	Progress   int             `json:"progress"` // 0-100
	Detail     string          `json:"detail,omitempty"`
	Speed      string          `json:"speed,omitempty"`
	Error      string          `json:"error,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
}

// set applies a change to the job's mutable fields.
func (j *ManagerJob) set(fn func(j *ManagerJob)) {
	j.mu.Lock()
	fn(j)
	j.mu.Unlock()
}

// Snapshot returns a consistent copy, safe to encode while the job runs.
func (j *ManagerJob) Snapshot() *ManagerJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	return &ManagerJob{
		ID: j.ID, Name: j.Name, RemotePath: j.RemotePath, State: j.State,
		Progress: j.Progress, Detail: j.Detail, Speed: j.Speed, Error: j.Error,
		CreatedAt: j.CreatedAt,
	}
}

func (j *ManagerJob) fail(err error) {
	j.set(func(j *ManagerJob) {
		j.State = JobError
		j.Error = err.Error()
	})
}

func (j *ManagerJob) done() {
	j.set(func(j *ManagerJob) {
		j.State = JobReady
		j.Progress = 100
		j.Detail = "Done"
		j.Speed = ""
	})
}

// NewManager creates a Manager.
func NewManager(a *app.App, svc *Service) *Manager {
	return &Manager{
		App:  a,
		FTP:  svc,
		jobs: make(map[int64]*ManagerJob),
	}
}

func (m *Manager) nextJobID() int64 {
	return atomic.AddInt64(&m.nextID, 1)
}

func (m *Manager) newJob(name, remotePath string) *ManagerJob {
	j := &ManagerJob{
		ID:         m.nextJobID(),
		Name:       name,
		RemotePath: remotePath,
		State:      JobQueued,
		CreatedAt:  time.Now(),
	}
	m.mu.Lock()
	m.jobs[j.ID] = j
	m.mu.Unlock()
	return j
}

// ListJobs returns snapshots of all tracked async jobs.
func (m *Manager) ListJobs() []*ManagerJob {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*ManagerJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, j.Snapshot())
	}
	sort.Slice(out, func(i, k int) bool { return out[i].ID < out[k].ID })
	return out
}

// RemoveJob removes a completed/failed job from tracking.
func (m *Manager) RemoveJob(id int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.jobs[id]; ok {
		delete(m.jobs, id)
		return true
	}
	return false
}

// ── Sessions ──────────────────────────────────────────────────────────

func (m *Manager) open(ip string) (xboxfs.FS, error) {
	return m.FTP.Broker.Open(ip, xboxfs.Read, 0)
}

// with runs fn on a short-lived read session.
func (m *Manager) with(ip string, fn func(fs xboxfs.FS) error) error {
	fs, err := m.open(ip)
	if err != nil {
		return err
	}
	defer fs.Close()
	return fn(fs)
}

// ── Synchronous utility operations ────────────────────────────────────

// DirEntry describes one entry in a directory listing.
type DirEntry struct {
	Name string `json:"name"`
	Type string `json:"type"` // "dir" or "file"
	Size int64  `json:"size"`
}

func dirEntries(entries []xboxfs.Entry) []DirEntry {
	out := make([]DirEntry, 0, len(entries))
	for _, e := range entries {
		t := "file"
		if e.Dir {
			t = "dir"
		}
		out = append(out, DirEntry{Name: e.Name, Type: t, Size: e.Size})
	}
	return out
}

// List returns the contents of a remote directory.
func (m *Manager) List(ip, remotePath string) ([]DirEntry, error) {
	var out []DirEntry
	err := m.with(ip, func(fs xboxfs.FS) error {
		if remotePath == "" {
			remotePath = "/"
		}
		entries, err := fs.List(remotePath)
		out = dirEntries(entries)
		return err
	})
	return out, err
}

// Ping tests connectivity to an Xbox.
func (m *Manager) Ping(ip string) error {
	return m.with(ip, func(xboxfs.FS) error { return nil })
}

// Mkdir creates a directory (including parents) on the Xbox.
func (m *Manager) Mkdir(ip, remotePath string) error {
	return m.with(ip, func(fs xboxfs.FS) error { return xboxfs.MkdirAll(fs, remotePath) })
}

// Delete removes a remote file or directory tree.
func (m *Manager) Delete(ip, remotePath string) error {
	return m.with(ip, func(fs xboxfs.FS) error { return xboxfs.RemoveAll(fs, remotePath) })
}

// Rename renames (or moves) a remote file or directory.
func (m *Manager) Rename(ip, from, to string) error {
	return m.with(ip, func(fs xboxfs.FS) error { return fs.Rename(from, to) })
}

// Size returns the size of a remote file.
func (m *Manager) Size(ip, remotePath string) (int64, error) {
	var n int64
	err := m.with(ip, func(fs xboxfs.FS) error {
		var err error
		n, err = fs.Size(remotePath)
		return err
	})
	return n, err
}

// DownloadFile downloads a remote file to a local path.
func (m *Manager) DownloadFile(ip, remotePath, localPath string) error {
	return m.with(ip, func(fs xboxfs.FS) error {
		return downloadFile(fs, remotePath, localPath, nil)
	})
}

// UploadSingleFile uploads a local file to a remote path.
func (m *Manager) UploadSingleFile(ip, localPath, remotePath string) error {
	return m.with(ip, func(fs xboxfs.FS) error {
		return uploadFile(fs, localPath, remotePath, nil)
	})
}

// ListDrives returns Xbox storage drives (Hdd<N>, Usb<N>) as "Name:".
func (m *Manager) ListDrives(ip string) ([]string, error) {
	var drives []string
	err := m.with(ip, func(fs xboxfs.FS) error {
		names, err := fs.Drives()
		if err != nil {
			return err
		}
		for _, n := range names {
			lower := strings.ToLower(n)
			if len(lower) >= 4 && lower[len(lower)-1] >= '0' && lower[len(lower)-1] <= '9' &&
				(strings.HasPrefix(lower, "hdd") || strings.HasPrefix(lower, "usb")) {
				drives = append(drives, n+":")
			}
		}
		return nil
	})
	return drives, err
}

// ── Connectivity test (verbose diagnostics) ───────────────────────────

// TestResult holds the outcome of a verbose connectivity test.
type TestResult struct {
	OK  bool     `json:"ok"`
	Log []string `json:"log"`
}

// Test checks both ways into the console and returns a log of steps. OK
// means at least one of them works; the log says which.
func (m *Manager) Test(ip, user, password string) *TestResult {
	r := &TestResult{Log: []string{}}
	logLine := func(f string, a ...interface{}) { r.Log = append(r.Log, fmt.Sprintf(f, a...)) }

	if user == "" {
		user = m.App.FTPUsername
	}
	if password == "" {
		password = m.App.FTPPassword
	}
	logLine("[TEST] Transport setting: %s", xboxfs.NormalizeTransport(m.App.XboxTransport()))

	probe := func(name string, fs xboxfs.FS, err error) {
		if err != nil {
			logLine("[TEST] %s: FAILED: %v", name, err)
			return
		}
		defer fs.Close()
		entries, err := fs.List("/")
		if err != nil {
			logLine("[TEST] %s: connected, but listing / failed: %v", name, err)
			return
		}
		logLine("[TEST] %s: connected. Drives:", name)
		for _, e := range entries {
			logLine("  DIR  %s", e.Name)
		}
		r.OK = true
	}

	logLine("[TEST] FTP (Aurora) on %s:%d as %s...", ip, xboxfs.FTPPort, user)
	fs, err := xboxfs.DialFTP(ip, user, password)
	probe("FTP", fs, err)

	// Bypass the broker on purpose: this is a diagnostic of each protocol,
	// not a routed session. xbdm only allows one client, so a transfer in
	// progress shows up here as "no banner".
	logLine("[TEST] xbdm (debug monitor) on %s:%d...", ip, xbdm.Port)
	fs, err = xboxfs.DialXbdm(ip, 0)
	probe("xbdm", fs, err)

	if r.OK {
		logLine("[TEST] Connection test PASSED.")
	}
	return r
}

// ── Batch operation ───────────────────────────────────────────────────

// BatchOp describes one operation in a batch request.
type BatchOp struct {
	Op         string `json:"op"`                    // "list", "size", "download", "download_base64", "upload", "upload_base64", "ensure_dir", "remove", "remove_dir", "cd", "pwd"
	Path       string `json:"path,omitempty"`        // remote path (relative paths resolve against "cd")
	LocalPath  string `json:"local_path,omitempty"`  // for download/upload to local filesystem
	Data       string `json:"data,omitempty"`        // base64 payload for upload_base64
	RemotePath string `json:"remote_path,omitempty"` // alias for path in some ops
}

// BatchResult holds the result of one batch operation.
type BatchResult struct {
	OK    bool        `json:"ok"`
	Error string      `json:"error,omitempty"`
	Data  interface{} `json:"data,omitempty"`
}

// BatchTry is like Batch but gives up if no session frees up within
// lockWait. Used for background polls (Aurora library fingerprint check,
// prefetch) so they skip a tick instead of queueing behind an upload.
func (m *Manager) BatchTry(ip string, ops []BatchOp, lockWait time.Duration) ([]BatchResult, error) {
	wait := lockWait
	if wait <= 0 {
		wait = -1
	}
	fs, err := m.FTP.Broker.Open(ip, xboxfs.Background, wait)
	if err != nil {
		return nil, err
	}
	defer fs.Close()
	return m.runBatchOps(fs, ops), nil
}

// Batch executes multiple operations over a single session.
func (m *Manager) Batch(ip string, ops []BatchOp) []BatchResult {
	fs, err := m.open(ip)
	if err != nil {
		results := make([]BatchResult, len(ops))
		for i := range results {
			results[i] = BatchResult{OK: false, Error: err.Error()}
		}
		return results
	}
	defer fs.Close()
	return m.runBatchOps(fs, ops)
}

// batchCwd emulates an FTP working directory so "cd"/"pwd" batches work over
// any backend. A cd resolves each segment against the real listing,
// case-insensitively, so pwd reports the console's own spelling the way
// Aurora's PWD did.
type batchCwd struct {
	fs  xboxfs.FS
	cwd string
}

func (b *batchCwd) resolve(p string) string {
	if p == "" {
		return b.cwd
	}
	if strings.HasPrefix(strings.ReplaceAll(p, "\\", "/"), "/") {
		return xboxfs.Clean(p)
	}
	return xboxfs.Join(b.cwd, p)
}

// chdirer is implemented by backends with a real working directory (FTP).
type chdirer interface {
	Chdir(p string) (string, error)
}

func (b *batchCwd) cd(p string) error {
	target := b.resolve(p)
	if c, ok := b.fs.(interface{ Unwrap() xboxfs.FS }); ok {
		if ch, ok := c.Unwrap().(chdirer); ok {
			dir, err := ch.Chdir(target)
			if err != nil {
				return err
			}
			b.cwd = dir
			return nil
		}
	}
	// Emulate: resolve only the segments below the current directory, which
	// is already in the console's spelling, so a chain of single-segment cds
	// costs one listing each.
	cur, rest := "/", strings.Trim(target, "/")
	if base := strings.TrimSuffix(b.cwd, "/") + "/"; b.cwd != "/" && strings.HasPrefix(strings.ToLower(target+"/"), strings.ToLower(base)) {
		cur, rest = b.cwd, strings.Trim(target[len(base)-1:], "/")
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" {
			continue
		}
		entries, err := b.fs.List(cur)
		if err != nil {
			return err
		}
		found := ""
		for _, e := range entries {
			if e.Dir && strings.EqualFold(e.Name, seg) {
				found = e.Name
				break
			}
		}
		if found == "" {
			return fmt.Errorf("CWD %s: %w", target, xboxfs.ErrNotExist)
		}
		cur = xboxfs.Join(cur, found)
	}
	b.cwd = cur
	return nil
}

// runBatchOps executes ops on an already-open session.
func (m *Manager) runBatchOps(fs xboxfs.FS, ops []BatchOp) []BatchResult {
	results := make([]BatchResult, len(ops))
	cwd := &batchCwd{fs: fs, cwd: "/"}
	fail := func(i int, err error) { results[i] = BatchResult{OK: false, Error: err.Error()} }
	ok := func(i int, data interface{}) { results[i] = BatchResult{OK: true, Data: data} }

	for i, op := range ops {
		raw := op.Path
		if raw == "" {
			raw = op.RemotePath
		}
		p := cwd.resolve(raw)

		switch op.Op {
		case "list":
			if entries, err := fs.List(p); err != nil {
				fail(i, err)
			} else {
				ok(i, dirEntries(entries))
			}

		case "size":
			if sz, err := fs.Size(p); err != nil {
				fail(i, err)
			} else {
				ok(i, sz)
			}

		case "download":
			if err := downloadFile(fs, p, op.LocalPath, nil); err != nil {
				fail(i, err)
			} else {
				ok(i, nil)
			}

		case "download_base64":
			if buf, err := xboxfs.ReadFile(fs, p); err != nil {
				fail(i, err)
			} else {
				ok(i, base64.StdEncoding.EncodeToString(buf))
			}

		case "upload":
			if err := uploadFile(fs, op.LocalPath, p, nil); err != nil {
				fail(i, err)
			} else {
				ok(i, nil)
			}

		case "upload_base64":
			data, err := base64.StdEncoding.DecodeString(op.Data)
			if err != nil {
				fail(i, fmt.Errorf("base64 decode: %v", err))
				continue
			}
			if err := xboxfs.WriteFile(fs, p, data); err != nil {
				fail(i, err)
			} else if err := verifyRemoteSize(fs, p, int64(len(data))); err != nil {
				fail(i, err)
			} else {
				ok(i, nil)
			}

		case "ensure_dir":
			// Errors were never reported here; the op that follows does.
			_ = xboxfs.MkdirAll(fs, p)
			ok(i, nil)

		case "remove":
			if err := fs.Remove(p); err != nil {
				fail(i, err)
			} else {
				ok(i, nil)
			}

		case "remove_dir":
			if err := xboxfs.RemoveAll(fs, p); err != nil {
				fail(i, err)
			} else {
				ok(i, nil)
			}

		case "cd":
			if err := cwd.cd(raw); err != nil {
				fail(i, err)
			} else {
				ok(i, nil)
			}

		case "pwd":
			ok(i, cwd.cwd)

		default:
			fail(i, fmt.Errorf("unknown batch op: %s", op.Op))
		}
	}
	return results
}

// ── Async jobs ────────────────────────────────────────────────────────

// openTransfer opens a bulk-transfer session for a job, recording failure.
func (m *Manager) openTransfer(ip string, j *ManagerJob) (xboxfs.FS, bool) {
	fs, err := m.FTP.Broker.Open(ip, xboxfs.Transfer, 0)
	if err != nil {
		j.fail(err)
		return nil, false
	}
	m.App.Logf("XBOX JOB %d (%s): over %s", j.ID, j.Name, fs.Backend())
	return fs, true
}

// Upload starts an async job per local file/folder, uploading it into a
// remote directory. Returns the jobs immediately.
func (m *Manager) Upload(ip string, localPaths []string, remotePath string) []*ManagerJob {
	var jobs []*ManagerJob
	for _, lp := range localPaths {
		name := filepath.Base(lp)
		j := m.newJob(name, remotePath+"/"+name)
		jobs = append(jobs, j)
		go m.doUpload(ip, lp, remotePath+"/"+name, j)
	}
	return jobs
}

func (m *Manager) doUpload(ip, localPath, remotePath string, j *ManagerJob) {
	j.set(func(j *ManagerJob) { j.State = JobProcessing })
	info, err := os.Stat(localPath)
	if err != nil {
		j.fail(err)
		return
	}
	fs, ok := m.openTransfer(ip, j)
	if !ok {
		return
	}
	defer fs.Close()

	if info.IsDir() {
		err = uploadTree(fs, localPath, remotePath, &progress{job: j, max: 100})
	} else {
		parent, _ := xboxfs.Split(remotePath)
		_ = xboxfs.MkdirAll(fs, parent)
		err = uploadFile(fs, localPath, remotePath, &progress{job: j, total: info.Size(), max: 100})
	}
	if err != nil {
		j.fail(err)
		return
	}
	j.done()
}

// Copy starts an async job that copies a remote file/directory to a new
// location. Consoles have no server-side copy, so it downloads to a temp
// folder and uploads again.
func (m *Manager) Copy(ip, src, dst string, isDir bool) *ManagerJob {
	j := m.newJob(fmt.Sprintf("Copy: %s → %s", filepath.Base(src), dst), dst)
	go m.doCopy(ip, src, dst, isDir, j)
	return j
}

func (m *Manager) doCopy(ip, src, dst string, isDir bool, j *ManagerJob) {
	j.set(func(j *ManagerJob) { j.State = JobProcessing })
	j.set(func(j *ManagerJob) { j.Detail = "Connecting…" })

	tmpDir := filepath.Join(m.App.ToolsDir, "Temp", fmt.Sprintf("godsend-ftp-copy-%d", time.Now().UnixNano()))
	os.MkdirAll(tmpDir, 0755)
	defer os.RemoveAll(tmpDir)

	fs, ok := m.openTransfer(ip, j)
	if !ok {
		return
	}
	defer fs.Close()

	j.set(func(j *ManagerJob) { j.Detail = "Scanning size…" })
	var total int64
	if isDir {
		total, _ = xboxfs.DirSize(fs, src)
	} else {
		total, _ = fs.Size(src)
	}
	local := filepath.Join(tmpDir, filepath.Base(src))

	j.set(func(j *ManagerJob) { j.Progress = 0 })
	j.set(func(j *ManagerJob) { j.Detail = "Downloading from Xbox…" })
	down := &progress{job: j, total: total, max: 50}
	var err error
	if isDir {
		err = downloadTree(fs, src, local, down)
	} else {
		err = downloadFile(fs, src, local, down)
	}
	if err != nil {
		j.fail(fmt.Errorf("download: %v", err))
		return
	}

	j.set(func(j *ManagerJob) { j.Progress = 50 })
	j.set(func(j *ManagerJob) { j.Detail = "Uploading to Xbox…" })
	j.set(func(j *ManagerJob) { j.Speed = "" })
	up := &progress{job: j, total: total, base: 50, max: 100}
	if isDir {
		err = uploadTree(fs, local, dst, up)
	} else {
		err = uploadFile(fs, local, dst, up)
	}
	if err != nil {
		j.fail(fmt.Errorf("upload: %v", err))
		return
	}
	j.done()
}

// MoveGame starts an async job that moves a game between Xbox drives.
// Tries a rename first (same drive); falls back to download, upload and
// delete (cross drive).
func (m *Manager) MoveGame(ip, gameName, srcDrive, directory, targetDrive string) *ManagerJob {
	dirNorm := strings.TrimLeft(strings.ReplaceAll(directory, "\\", "/"), "/")
	srcPath := "/" + srcDrive + "/" + dirNorm
	dstDriveClean := strings.TrimSuffix(targetDrive, ":")
	dstPath := "/" + dstDriveClean + "/" + dirNorm

	j := m.newJob(fmt.Sprintf("Move: %s → %s", gameName, dstDriveClean), dstPath)
	go m.doMoveGame(ip, gameName, srcPath, dstPath, j)
	return j
}

func (m *Manager) doMoveGame(ip, gameName, srcPath, dstPath string, j *ManagerJob) {
	j.set(func(j *ManagerJob) { j.State = JobProcessing })
	j.set(func(j *ManagerJob) { j.Detail = "Connecting…" })
	m.App.Logf("XBOX MOVE %s: connecting to %s", gameName, ip)

	fs, ok := m.openTransfer(ip, j)
	if !ok {
		m.App.Logf("XBOX MOVE %s: connect failed: %s", gameName, j.Snapshot().Error)
		return
	}
	defer func() { fs.Close() }()

	dstParent, _ := xboxfs.Split(dstPath)
	_ = xboxfs.MkdirAll(fs, dstParent)

	j.set(func(j *ManagerJob) { j.Detail = "Attempting same-drive rename…" })
	m.App.Logf("XBOX MOVE %s: attempting rename %s → %s", gameName, srcPath, dstPath)
	if err := fs.Rename(srcPath, dstPath); err == nil {
		j.done()
		m.App.Logf("XBOX MOVE %s: rename succeeded - done", gameName)
		return
	}
	m.App.Logf("XBOX MOVE %s: rename not possible (cross-drive?), copying instead", gameName)

	j.set(func(j *ManagerJob) { j.Detail = "Scanning game size…" })
	total, _ := xboxfs.DirSize(fs, srcPath)
	m.App.Logf("XBOX MOVE %s: total size = %d bytes", gameName, total)

	tmpDir := filepath.Join(m.App.ToolsDir, "Temp", fmt.Sprintf("godsend-move-%d", time.Now().UnixNano()))
	os.MkdirAll(tmpDir, 0755)
	defer os.RemoveAll(tmpDir)

	j.set(func(j *ManagerJob) { j.Progress = 0 })
	j.set(func(j *ManagerJob) { j.Detail = "Downloading from Xbox…" })
	localDir := filepath.Join(tmpDir, filepath.Base(srcPath))
	if err := downloadTree(fs, srcPath, localDir, &progress{job: j, total: total, max: 45}); err != nil {
		j.fail(fmt.Errorf("download: %v", err))
		m.App.Logf("XBOX MOVE %s: download failed: %v", gameName, err)
		return
	}

	// A long download may have outlived the session; start a fresh one.
	j.set(func(j *ManagerJob) { j.Progress = 45 })
	j.set(func(j *ManagerJob) { j.Detail = "Reconnecting for upload…" })
	j.set(func(j *ManagerJob) { j.Speed = "" })
	fs.Close()
	if fs, ok = m.openTransfer(ip, j); !ok {
		fs = closedFS{}
		return
	}

	j.set(func(j *ManagerJob) { j.Detail = "Uploading to Xbox…" })
	if err := uploadTree(fs, localDir, dstPath, &progress{job: j, total: total, base: 45, max: 90}); err != nil {
		j.fail(fmt.Errorf("upload: %v", err))
		m.App.Logf("XBOX MOVE %s: upload failed: %v", gameName, err)
		return
	}

	j.set(func(j *ManagerJob) { j.Progress = 90 })
	j.set(func(j *ManagerJob) { j.Detail = "Removing source files…" })
	j.set(func(j *ManagerJob) { j.Speed = "" })
	if err := xboxfs.RemoveAll(fs, srcPath); err != nil {
		m.App.Logf("XBOX MOVE %s: WARNING: could not remove source: %v", gameName, err)
	}
	j.done()
	m.App.Logf("XBOX MOVE %s: complete", gameName)
}

// UploadScripts uploads Aurora scripts to the Xbox with state.lua patching.
func (m *Manager) UploadScripts(ip, scriptsDir, remotePath, serverIP, serverPort string) *ManagerJob {
	j := m.newJob("Upload Aurora Scripts", remotePath)
	go m.doUploadScripts(ip, scriptsDir, remotePath, serverIP, serverPort, j)
	return j
}

func (m *Manager) doUploadScripts(ip, scriptsDir, remotePath, serverIP, serverPort string, j *ManagerJob) {
	j.set(func(j *ManagerJob) { j.State = JobProcessing })
	m.App.Logf("XBOX SCRIPTS: uploading from %s to %s:%s", scriptsDir, ip, remotePath)

	entries, err := os.ReadDir(scriptsDir)
	if err != nil {
		j.fail(fmt.Errorf("read scripts dir: %v", err))
		return
	}
	fs, ok := m.openTransfer(ip, j)
	if !ok {
		return
	}
	defer fs.Close()
	_ = xboxfs.MkdirAll(fs, remotePath)

	for i, entry := range entries {
		localFile := filepath.Join(scriptsDir, entry.Name())
		remote := remotePath + "/" + entry.Name()
		switch {
		case entry.IsDir():
			err = uploadTree(fs, localFile, remote, nil)
		case entry.Name() == "state.lua" && serverIP != "":
			// Point the script at this server before it lands on the console.
			err = uploadPatchedStateLua(fs, localFile, remote, serverIP, serverPort)
		default:
			err = uploadFile(fs, localFile, remote, nil)
		}
		if err != nil {
			j.fail(fmt.Errorf("upload %s: %v", entry.Name(), err))
			return
		}
		j.set(func(j *ManagerJob) { j.Progress = int(float64(i+1) / float64(len(entries)) * 100) })
	}
	j.done()
	m.App.Logf("XBOX SCRIPTS: upload complete to %s:%s", ip, remotePath)
}

// uploadPatchedStateLua patches BRAIN_IP and PORT in state.lua and uploads it.
func uploadPatchedStateLua(fs xboxfs.FS, localPath, remotePath, serverIP, serverPort string) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "BRAIN_IP") && strings.Contains(trimmed, "=") {
			lines[i] = fmt.Sprintf(`BRAIN_IP = "%s"`, serverIP)
		}
		if strings.HasPrefix(trimmed, "PORT") && strings.Contains(trimmed, "=") && !strings.HasPrefix(trimmed, "PORT_") {
			lines[i] = fmt.Sprintf(`PORT = "%s"`, serverPort)
		}
	}
	return xboxfs.WriteFile(fs, remotePath, []byte(strings.Join(lines, "\n")))
}

// ── Tree copy helpers ─────────────────────────────────────────────────

// progress maps bytes moved onto a job's progress range [base, max] and
// keeps a rolling speed. A nil *progress means untracked.
type progress struct {
	job       *ManagerJob
	total     int64 // bytes expected across the whole operation (0 = unknown)
	done      int64
	base, max int

	lastUpdate  time.Time
	windowStart time.Time
	windowBytes int64
}

func (p *progress) add(n int) {
	if p == nil {
		return
	}
	p.done += int64(n)
	p.windowBytes += int64(n)
	now := time.Now()
	if p.windowStart.IsZero() {
		p.windowStart = now
	}
	if now.Sub(p.lastUpdate) < 500*time.Millisecond {
		return
	}
	if p.total > 0 {
		frac := float64(p.done) / float64(p.total)
		if frac > 1 {
			frac = 1
		}
		pct := p.base + int(frac*float64(p.max-p.base))
		p.job.set(func(j *ManagerJob) { j.Progress = pct })
	}
	if elapsed := now.Sub(p.windowStart).Seconds(); elapsed > 0.5 {
		speed := formatSpeed(float64(p.windowBytes) / elapsed)
		p.job.set(func(j *ManagerJob) { j.Speed = speed })
		p.windowBytes = 0
		p.windowStart = now
	}
	p.lastUpdate = now
}

func (p *progress) detail(s string) {
	if p != nil {
		p.job.set(func(j *ManagerJob) { j.Detail = s })
	}
}

type countingReader struct {
	r io.Reader
	p *progress
}

func (c countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.p.add(n)
	return n, err
}

type countingWriter struct {
	w io.Writer
	p *progress
}

func (c countingWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.p.add(n)
	return n, err
}

func uploadFile(fs xboxfs.FS, localPath, remotePath string, p *progress) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("open %s: %v", localPath, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	p.detail("Uploading " + info.Name())
	return fs.Create(remotePath, countingReader{f, p}, info.Size())
}

func downloadFile(fs xboxfs.FS, remotePath, localPath string, p *progress) error {
	if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
		return fmt.Errorf("create local dir: %v", err)
	}
	r, err := fs.Open(remotePath)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.Create(localPath)
	if err != nil {
		return fmt.Errorf("create local file: %v", err)
	}
	defer f.Close()
	_, name := xboxfs.Split(remotePath)
	p.detail("Downloading " + name)
	_, err = io.Copy(countingWriter{f, p}, r)
	return err
}

// uploadTree uploads a local directory tree into remoteDir.
func uploadTree(fs xboxfs.FS, localDir, remoteDir string, p *progress) error {
	_ = xboxfs.MkdirAll(fs, remoteDir)
	if p != nil && p.total == 0 {
		_, p.total = localTreeSize(localDir)
	}
	return filepath.Walk(localDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(localDir, path)
		if rel == "." {
			return nil
		}
		remote := remoteDir + "/" + filepath.ToSlash(rel)
		if info.IsDir() {
			// Best effort, as before: Aurora sometimes refuses MKD for a
			// folder it then accepts files in. A truly missing folder
			// surfaces as the upload error that follows.
			_ = fs.Mkdir(remote)
			return nil
		}
		return uploadFile(fs, path, remote, p)
	})
}

// downloadTree downloads a remote directory tree into localDir.
func downloadTree(fs xboxfs.FS, remoteDir, localDir string, p *progress) error {
	if err := os.MkdirAll(localDir, 0755); err != nil {
		return err
	}
	entries, err := fs.List(remoteDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		remote := xboxfs.Join(remoteDir, e.Name)
		local := filepath.Join(localDir, e.Name)
		if e.Dir {
			err = downloadTree(fs, remote, local, p)
		} else {
			err = downloadFile(fs, remote, local, p)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func formatSpeed(bytesPerSec float64) string {
	switch {
	case bytesPerSec >= 1024*1024:
		return fmt.Sprintf("%.1f MB/s", bytesPerSec/(1024*1024))
	case bytesPerSec >= 1024:
		return fmt.Sprintf("%.0f KB/s", bytesPerSec/1024)
	default:
		return fmt.Sprintf("%.0f B/s", bytesPerSec)
	}
}

// ── Helpers for services that hold their own session ──────────────────

// DirEntries converts a listing to the file manager's JSON shape.
func DirEntries(entries []xboxfs.Entry) []DirEntry { return dirEntries(entries) }

// Get copies one console file to a local path over an open session.
func Get(fs xboxfs.FS, remotePath, localPath string) error {
	return downloadFile(fs, remotePath, localPath, nil)
}

// Put copies one local file to the console over an open session,
// replacing any existing file.
func Put(fs xboxfs.FS, localPath, remotePath string) error {
	return uploadFile(fs, localPath, remotePath, nil)
}
