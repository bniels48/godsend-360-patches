// handlers.go - server data status/clear, server config and debug routes.
package http

import (
	"encoding/json"
	"fmt"
	stdhttp "net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"godsend/infrastructure/transfer"
	"godsend/models"
)

func (d *Deps) handleDataStatus(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	var activeJobs int
	d.App.JobQueue.Range(func(k, v interface{}) bool {
		gs := v.(models.GameStatus)
		if gs.State == "Processing" || gs.State == "Pending FTP" {
			activeJobs++
		}
		return true
	})
	pendingJobs := d.FTP.LoadAllPendingFTPJobs()
	pendingFTPJobs := len(pendingJobs)

	// Calculate local data size (Ready/ + Temp/ directories)
	var localDataBytes int64
	for _, dir := range []string{"Ready", "Temp"} {
		filepath.Walk(filepath.Join(d.App.ToolsDir, dir), func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				localDataBytes += info.Size()
			}
			return nil
		})
	}
	// Also count pending_ftp source dirs
	for _, job := range pendingJobs {
		filepath.Walk(job.SourceDir, func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				localDataBytes += info.Size()
			}
			return nil
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"active_jobs":      activeJobs,
		"pending_ftp_jobs": pendingFTPJobs,
		"local_data_bytes": localDataBytes,
		"local_data_mb":    localDataBytes / 1048576,
	})
}

func (d *Deps) handleDataClear(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	// Clear all job statuses
	d.App.JobQueue.Range(func(k, v interface{}) bool {
		d.App.SuppressedJobs.Store(k, true)
		d.App.JobQueue.Delete(k)
		return true
	})
	// Clear pending FTP jobs (goroutines will detect suppression and exit)
	pendingJobs := d.FTP.LoadAllPendingFTPJobs()
	for _, job := range pendingJobs {
		d.App.SuppressedJobs.Store(job.GameName, true)
		d.FTP.DeletePendingFTPJob(job.ID)
		go func(j transfer.PendingFTPJob) {
			time.Sleep(2 * time.Second)
			os.RemoveAll(j.SourceDir)
			if j.GameDir != "" {
				os.RemoveAll(j.GameDir)
			}
		}(job)
	}
	// Clear Ready/ and Temp/ directories
	os.RemoveAll(filepath.Join(d.App.ToolsDir, "Ready"))
	os.RemoveAll(filepath.Join(d.App.ToolsDir, "Temp"))
	os.MkdirAll(filepath.Join(d.App.ToolsDir, "Ready"), 0755)
	os.MkdirAll(filepath.Join(d.App.ToolsDir, "Temp"), 0755)

	jsonSuccess(w, map[string]string{"status": "cleared"})
}

func (d *Deps) handleServerConfig(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"default_drive":   d.App.DefaultXboxDrive,
		"custom_god_path": d.App.CustomGodPath,
		"custom_xex_path": d.App.CustomXexPath,
	})
}

func (d *Deps) handleDebug(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<h2>GODSend Debug v7.0-IA</h2><p>Server: %s:%s</p>", d.App.ServerIP, d.App.ServerPort)
	fmt.Fprintf(w, "<h3>Cache Status:</h3><ul>")
	d.App.BuildStatesMu.Lock()
	for p, s := range d.App.BuildStates {
		d.App.IAGameCacheMu.RLock()
		count := len(d.App.IAGameCache[p])
		d.App.IAGameCacheMu.RUnlock()
		fmt.Fprintf(w, "<li>%s: %s %d/%d (%d games)</li>",
			p, s.State, atomic.LoadInt32(&s.Loaded), atomic.LoadInt32(&s.Total), count)
	}
	d.App.BuildStatesMu.Unlock()
	fmt.Fprintf(w, "</ul><h3>Transfer (Local ISOs):</h3><ul>")
	for _, g := range d.Local.ScanTransferFolder() {
		fmt.Fprintf(w, "<li>%s</li>", g)
	}
	fmt.Fprintf(w, "</ul><h3>Ready Games:</h3><ul>")
	if files, err := os.ReadDir(filepath.Join(d.App.ToolsDir, "Ready")); err == nil {
		for _, f := range files {
			if f.IsDir() {
				fmt.Fprintf(w, "<li>%s</li>", f.Name())
			}
		}
	}
	fmt.Fprintf(w, "</ul><h3>Active Jobs:</h3><ul>")
	d.App.JobQueue.Range(func(k, v interface{}) bool {
		gs := v.(models.GameStatus)
		fmt.Fprintf(w, "<li>%s: [%s] %s</li>", k, gs.State, gs.Message)
		return true
	})
	fmt.Fprintf(w, "</ul><p><b>Queue:</b> GET or POST <code>/queue/remove?game=ExactName</code> to drop one job (omit <code>game</code> to clear all). Suppresses in-flight status updates until that game is triggered again.</p>")
	fmt.Fprintf(w, "<h3>Xbox Connections:</h3><ul>")
	d.App.XboxConnections.Range(func(k, v interface{}) bool {
		c := v.(models.XboxConnection)
		fmt.Fprintf(w, "<li>%s: IP=%s Mode=%s Drive=%s (%s ago)</li>",
			c.GameName, c.IP, c.Mode, c.Drive, time.Since(c.Timestamp).Round(time.Second))
		return true
	})
	fmt.Fprintf(w, "</ul>")
}

// ==========================================
// FILE SERVING
// ==========================================
