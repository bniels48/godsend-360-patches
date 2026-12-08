// middleware.go - HTTP middleware and JSON response helpers.
package http

import (
	"encoding/json"
	stdhttp "net/http"
	"runtime"

	"godsend/app"
	"godsend/infrastructure/transfer"
	"godsend/services/cache"
	"godsend/services/content"
	"godsend/services/launchini"
	"godsend/services/local"
	"godsend/services/pipeline"
	"godsend/services/saves"
)

// Deps holds all dependencies needed by HTTP handlers.
type Deps struct {
	App      *app.App
	IA       *cache.IAService
	Minerva  *cache.MinervaService
	Dlxb     *cache.DlxbService
	ROM      *cache.ROMService
	Local    *local.Service
	Pipeline *pipeline.Service
	FTP      *transfer.Service
	FTPMgr   *transfer.Manager
	Content  *content.Service
	Saves    *saves.Service
	// LaunchINI manages launch.ini profiles on the console.
	LaunchINI *launchini.Service
}

// saves returns the shared saves service (assembled for partial test Deps).
func (d *Deps) saves() *saves.Service {
	if d.Saves != nil {
		return d.Saves
	}
	return &saves.Service{App: d.App, FTPMgr: d.FTPMgr}
}

// launchINI returns the launch.ini manager service.
func (d *Deps) launchINI() *launchini.Service {
	if d.LaunchINI != nil {
		return d.LaunchINI
	}
	return launchini.New(d.FTP.Broker)
}

// content returns the shared content service. Tests that build a partial
// Deps get one assembled from what they set.
func (d *Deps) content() *content.Service {
	if d.Content != nil {
		return d.Content
	}
	svc := &content.Service{App: d.App, FTP: d.FTP}
	if d.Pipeline != nil {
		svc.Torrent = d.Pipeline.Torrent
	}
	return svc
}

// jsonError writes a JSON error response.
func jsonError(w stdhttp.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"state": "Error", "message": message})
}

// jsonSuccess writes a JSON success response.
func jsonSuccess(w stdhttp.ResponseWriter, data map[string]string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

// RecoverMiddleware wraps a handler with panic recovery.
func RecoverMiddleware(a *app.App, next stdhttp.HandlerFunc) stdhttp.HandlerFunc {
	return func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		webCORS(w, r)
		if r.Method == stdhttp.MethodOptions {
			w.WriteHeader(stdhttp.StatusNoContent)
			return
		}
		defer func() {
			if err := recover(); err != nil {
				a.Logf("PANIC: %s %s: %v", r.Method, r.URL.Path, err)
				buf := make([]byte, 4096)
				n := runtime.Stack(buf, false)
				a.Logf("STACK: %s", string(buf[:n]))
				jsonError(w, 500, "Internal server error")
			}
		}()
		next(w, r)
	}
}

// wrap is a shorthand for RecoverMiddleware.
func (d *Deps) wrap(fn stdhttp.HandlerFunc) stdhttp.HandlerFunc {
	return RecoverMiddleware(d.App, fn)
}
