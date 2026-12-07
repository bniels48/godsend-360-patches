package http

import (
	"encoding/json"
	"net"
	stdhttp "net/http"
	"strings"
	"time"
)

type retainedUploadView struct {
	Game        string    `json:"game"`
	Type        string    `json:"type"`
	TitleID     string    `json:"title_id,omitempty"`
	SizeBytes   int64     `json:"size_bytes"`
	CompletedAt time.Time `json:"completed_at"`
}

// GET /webui/retained
//
// Finished uploads whose files GODsend kept, so the job queue knows which
// completed jobs can offer "Retry upload". Only names and sizes are returned;
// where the files sit on the server is not the browser's business.
func (d *Deps) handleWebUIRetained(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method != stdhttp.MethodGet {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "GET required")
		return
	}
	views := []retainedUploadView{}
	if d.FTP != nil && d.App != nil {
		for _, record := range d.FTP.ListCompletedUploads() {
			views = append(views, retainedUploadView{
				Game: record.Job.GameName, Type: record.Job.Type, TitleID: record.Job.TitleID,
				SizeBytes: record.SizeBytes, CompletedAt: record.CompletedAt,
			})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "uploads": views})
}

// POST /webui/retry-upload  { "game": "...", "ip": "optional console address" }
//
// Sends a finished upload to the console again from the files GODsend kept,
// without downloading or converting anything. Progress and the result show in
// the job queue like any other transfer.
func (d *Deps) handleWebUIRetryUpload(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method != stdhttp.MethodPost {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "POST required")
		return
	}
	if d.FTP == nil || d.App == nil {
		jsonError(w, 500, "server is not fully configured")
		return
	}
	var req struct {
		Game string `json:"game"`
		IP   string `json:"ip"`
	}
	if err := json.NewDecoder(stdhttp.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.Game) == "" {
		jsonError(w, stdhttp.StatusBadRequest, "game is required")
		return
	}
	if req.IP != "" && net.ParseIP(req.IP) == nil {
		jsonError(w, stdhttp.StatusBadRequest, "ip must be a valid address")
		return
	}
	if err := d.FTP.ResendCompletedUpload(req.Game, req.IP); err != nil {
		jsonError(w, stdhttp.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "status": "resending"})
}
