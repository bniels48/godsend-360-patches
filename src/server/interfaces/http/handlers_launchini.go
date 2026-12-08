// handlers_launchini.go - HTTP handlers for the launch.ini manager.
package http

import (
	"encoding/json"
	"errors"
	"net/http"

	"godsend/services/launchini"
)

// launchINIStatus maps a service error to an HTTP status.
func launchINIStatus(err error) int {
	switch {
	case errors.Is(err, launchini.ErrBadName), errors.Is(err, launchini.ErrBadContent):
		return http.StatusBadRequest
	case errors.Is(err, launchini.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, launchini.ErrExists):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func (d *Deps) launchINIFail(w http.ResponseWriter, what string, err error) {
	d.App.Logf("LAUNCHINI: %s: %v", what, err)
	jsonError(w, launchINIStatus(err), err.Error())
}

func launchINIReply(w http.ResponseWriter, v map[string]interface{}) {
	v["ok"] = true
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// decodeLaunchINI reads a bounded JSON body and checks the console IP.
func decodeLaunchINI(w http.ResponseWriter, r *http.Request, req interface{}, ip func() string) bool {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2*launchini.MaxSize+4096)
	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid JSON body")
		return false
	}
	if ip() == "" {
		jsonError(w, http.StatusBadRequest, "Missing ip")
		return false
	}
	return true
}

// handleLaunchINIList returns the profiles, the applied one and the theme.
// GET /launchini/list?ip=X
func (d *Deps) handleLaunchINIList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	ip := r.URL.Query().Get("ip")
	if ip == "" {
		jsonError(w, http.StatusBadRequest, "Missing ip parameter")
		return
	}
	st, err := d.launchINI().List(ip)
	if err != nil {
		d.launchINIFail(w, "list", err)
		return
	}
	launchINIReply(w, map[string]interface{}{
		"folder_exists": st.FolderExists, "profiles": st.Profiles,
		"applied": st.Applied, "live_exists": st.LiveExists, "theme": st.Theme,
	})
}

// handleLaunchINIFile returns one profile's text, or the live launch.ini
// when name is empty.
// GET /launchini/file?ip=X&name=NXE_Mode.ini
func (d *Deps) handleLaunchINIFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		jsonError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	ip, name := r.URL.Query().Get("ip"), r.URL.Query().Get("name")
	if ip == "" {
		jsonError(w, http.StatusBadRequest, "Missing ip parameter")
		return
	}
	var text string
	var err error
	if name == "" {
		text, err = d.launchINI().ReadLive(ip)
	} else {
		text, err = d.launchINI().Read(ip, name)
	}
	if err != nil {
		d.launchINIFail(w, "read", err)
		return
	}
	launchINIReply(w, map[string]interface{}{"name": name, "content": text})
}

// handleLaunchINISave writes a profile, or the live launch.ini when name is
// empty. An existing profile is only replaced when overwrite is true.
// POST /launchini/save {ip, name, content, overwrite}
func (d *Deps) handleLaunchINISave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IP        string `json:"ip"`
		Name      string `json:"name"`
		Content   string `json:"content"`
		Overwrite bool   `json:"overwrite"`
	}
	if !decodeLaunchINI(w, r, &req, func() string { return req.IP }) {
		return
	}
	var err error
	if req.Name == "" {
		err = d.launchINI().SaveLive(req.IP, req.Content)
	} else {
		err = d.launchINI().Save(req.IP, req.Name, req.Content, req.Overwrite)
	}
	if err != nil {
		d.launchINIFail(w, "save", err)
		return
	}
	d.App.Logf("LAUNCHINI: saved %q on %s", req.Name, req.IP)
	launchINIReply(w, map[string]interface{}{"name": req.Name})
}

// handleLaunchINIApply makes a profile the console's launch.ini.
// POST /launchini/apply {ip, name}
func (d *Deps) handleLaunchINIApply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IP   string `json:"ip"`
		Name string `json:"name"`
	}
	if !decodeLaunchINI(w, r, &req, func() string { return req.IP }) {
		return
	}
	res, err := d.launchINI().Apply(req.IP, req.Name)
	if err != nil {
		d.launchINIFail(w, "apply", err)
		return
	}
	d.App.Logf("LAUNCHINI: applied %q on %s", res.Applied, req.IP)
	launchINIReply(w, map[string]interface{}{
		"applied": res.Applied, "theme": res.Theme,
		"theme_changed": res.ThemeChanged, "warnings": res.Warnings,
	})
}

// handleLaunchINIDelete removes a profile.
// POST /launchini/delete {ip, name}
func (d *Deps) handleLaunchINIDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IP   string `json:"ip"`
		Name string `json:"name"`
	}
	if !decodeLaunchINI(w, r, &req, func() string { return req.IP }) {
		return
	}
	if err := d.launchINI().Delete(req.IP, req.Name); err != nil {
		d.launchINIFail(w, "delete", err)
		return
	}
	d.App.Logf("LAUNCHINI: deleted %q on %s", req.Name, req.IP)
	launchINIReply(w, map[string]interface{}{})
}
