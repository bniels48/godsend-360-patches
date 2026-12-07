// config.go - constants, path setup (SetupPaths) and housekeeping. Sources live in sources.go, ROM systems in roms.go, environment settings in env.go.
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ── Constants ─────────────────────────────────────────────────────────

const (
	Port            = "8080"
	MaxPartSize     = 1800000000
	MaxDLCSizeBytes = 349 * 1024 * 1024
	CopyBufferSize  = 4 * 1024 * 1024
	ServeBufferSize = 128 * 1024
	FTPPort         = 21
	FTPTimeout      = 30 * time.Second
	FTPBufferSize   = 1 * 1024 * 1024
	FTPMaxRetries   = 3
	FTPRetryDelay   = 2 * time.Second
	TCPSendBuffer   = 512 * 1024
	TCPKeepAlive    = 30 * time.Second

	IADownloadBase = "https://archive.org/download/"

	// Minerva Archive browse base
	MinervaBrowseBase = "https://minerva-archive.org/browse/"

	// Internet Archive / HTTP range downloads
	IAChunkRetries       = 5
	IAChunkRetryBase     = 6 * time.Second
	IAParallelThreshold  = 32 * 1024 * 1024 // below this size, use a single HTTP stream
	IASegmentSize        = 4 * 1024 * 1024  // bytes per queued range job
	IAParallelMaxDefault = 16               // default concurrent range GETs
	IAParallelMaxCap     = 32               // upper bound for env-tuned parallelism
)

// ClampIAParallel clamps an IA parallel download count to valid range.
func ClampIAParallel(c int) int {
	if c < 1 {
		return 1
	}
	if c > IAParallelMaxCap {
		return IAParallelMaxCap
	}
	return c
}

// ── Internet Archive Collection Map ───────────────────────────────────

// SetupPaths resolves filesystem paths and environment config into App fields.
func (a *App) SetupPaths() error {
	ex, err := os.Executable()
	if err != nil {
		return fmt.Errorf("executable path: %w", err)
	}
	exDir := filepath.Dir(ex)
	a.GodsendExeDir = exDir
	if v := strings.TrimSpace(os.Getenv("GODSEND_HOME")); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return fmt.Errorf("GODSEND_HOME: %w", err)
		}
		a.ToolsDir = abs
		a.Logf("[INFO] Data directory (GODSEND_HOME): %s", a.ToolsDir)
		a.Logf("[INFO] Executable: %s", ex)
	} else {
		a.ToolsDir = exDir
	}
	for _, dir := range []string{"Ready", "Temp", "cache"} {
		if err := os.MkdirAll(filepath.Join(a.ToolsDir, dir), 0755); err != nil {
			return err
		}
	}
	a.TorrentTempDir = filepath.Join(a.ToolsDir, "Temp", "torrent-dl")
	if v := strings.TrimSpace(os.Getenv("GODSEND_TORRENT_TEMP")); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return fmt.Errorf("GODSEND_TORRENT_TEMP: %w", err)
		}
		a.TorrentTempDir = abs
		a.Logf("[INFO] Torrent download temp (GODSEND_TORRENT_TEMP): %s", a.TorrentTempDir)
	}
	if err := os.MkdirAll(a.TorrentTempDir, 0755); err != nil {
		return fmt.Errorf("torrent temp dir: %w", err)
	}
	// ROM install path (drive-relative, no drive letter, no trailing slash)
	a.ROMRootPath = "Emulators\\RetroArch\\roms"
	if v := strings.TrimSpace(os.Getenv("GODSEND_ROM_PATH")); v != "" {
		v = strings.ReplaceAll(v, "/", "\\")
		a.ROMRootPath = strings.TrimRight(v, "\\")
	}

	a.TransferDir = filepath.Join(a.ToolsDir, "Transfer")
	if v := strings.TrimSpace(os.Getenv("GODSEND_TRANSFER")); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return fmt.Errorf("GODSEND_TRANSFER: %w", err)
		}
		a.TransferDir = abs
		a.Logf("[INFO] Local Transfer folder (GODSEND_TRANSFER): %s", a.TransferDir)
	}
	if err := os.MkdirAll(a.TransferDir, 0755); err != nil {
		return err
	}

	a.DownloadsDir = filepath.Join(filepath.Dir(a.TransferDir), "Downloads")
	if v := strings.TrimSpace(os.Getenv("GODSEND_DOWNLOADS")); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return fmt.Errorf("GODSEND_DOWNLOADS: %w", err)
		}
		a.DownloadsDir = abs
		a.Logf("[INFO] Downloads folder (GODSEND_DOWNLOADS): %s", a.DownloadsDir)
	}

	a.SaveBackupDir = a.TransferDir // default: same as transfer folder
	if v := strings.TrimSpace(os.Getenv("GODSEND_SAVE_BACKUP")); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return fmt.Errorf("GODSEND_SAVE_BACKUP: %w", err)
		}
		a.SaveBackupDir = abs
		a.Logf("[INFO] Save backup folder (GODSEND_SAVE_BACKUP): %s", a.SaveBackupDir)
	}
	a.ServerPort = Port
	if v := strings.TrimSpace(os.Getenv("GODSEND_PORT")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("GODSEND_PORT must be an integer between 1 and 65535")
		}
		a.ServerPort = strconv.Itoa(n)
		a.Logf("[INFO] Server port (GODSEND_PORT): %s", a.ServerPort)
	}
	a.FTPUsername = "xboxftp"
	a.FTPPassword = "xboxftp"
	if v := strings.TrimSpace(os.Getenv("GODSEND_FTP_USER")); v != "" {
		a.FTPUsername = v
	}
	if v := os.Getenv("GODSEND_FTP_PASS"); v != "" {
		a.FTPPassword = v
	}
	a.PendingFTPDir = filepath.Join(a.ToolsDir, "pending_ftp")
	os.MkdirAll(a.PendingFTPDir, 0755)

	a.DefaultXboxDrive = strings.TrimSpace(os.Getenv("GODSEND_DEFAULT_DRIVE"))
	a.CustomGodPath = strings.TrimSpace(os.Getenv("GODSEND_CUSTOM_GOD_PATH"))
	a.CustomXexPath = strings.TrimSpace(os.Getenv("GODSEND_CUSTOM_XEX_PATH"))
	a.MCPEnabled = MCPEnabledFromEnv()
	if a.MCPEnabled {
		a.Logf("[INFO] MCP server enabled at /mcp (loopback clients only)")
	} else {
		a.Logf("[INFO] MCP server disabled (GODSEND_MCP_ENABLED)")
	}
	a.Aria2ListenPort = strings.TrimSpace(os.Getenv("GODSEND_ARIA2_LISTEN_PORT"))
	a.Aria2DhtPort = strings.TrimSpace(os.Getenv("GODSEND_ARIA2_DHT_PORT"))

	a.CleanupEmptyReadyDirs()
	return nil
}

// CleanupEmptyReadyDirs removes any subdirectory under Ready/ that contains no files.
func (a *App) CleanupEmptyReadyDirs() {
	readyDir := filepath.Join(a.ToolsDir, "Ready")
	entries, err := os.ReadDir(readyDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		subDir := filepath.Join(readyDir, e.Name())
		hasFiles := false
		filepath.Walk(subDir, func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				hasFiles = true
				return filepath.SkipAll
			}
			return nil
		})
		if !hasFiles {
			a.Logf("Cleanup: removing empty Ready dir: %s", e.Name())
			os.RemoveAll(subDir)
		}
	}
}
