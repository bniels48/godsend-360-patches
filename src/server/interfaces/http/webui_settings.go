package http

import (
	"encoding/json"
	"errors"
	"net"
	stdhttp "net/http"
	stdurl "net/url"
	"os"
	"path/filepath"
	"strings"
)

// webUISettings is the persisted shape of the browser-independent console
// settings. Fields are stored in webui-settings.json alongside the other
// webui-*.json files in the GODsend data folder.
type webUISettings struct {
	XboxIP      string `json:"xbox_ip"`
	AuroraRoot  string `json:"aurora_root"`
	Language    string `json:"language"`
	CFSolverURL string `json:"cf_solver_url"`
	// DlxbEnabled shows dlxbgame.com as a catalog source. Off by default:
	// it is a third-party site, and the desktop app also keeps it opt-in.
	DlxbEnabled bool `json:"dlxb_enabled"`
	// CompletedCleanupMinutes is how long a finished upload stays in the job
	// queue, with its kept files, before both are removed. A pointer because
	// an unset value must mean "never" (-1), not "instantly" (0).
	CompletedCleanupMinutes *int `json:"completed_cleanup_minutes,omitempty"`
	// Internet Archive credentials. Stored server-side only and never
	// returned by GET - the API has no authentication, so anything it echoes
	// is readable by every device on the network.
	IACookie        string `json:"ia_cookie,omitempty"`
	IAAuthorization string `json:"ia_authorization,omitempty"`
}

// webUISettingsView is what GET returns: the stored settings with the
// credentials replaced by whether each one is set.
type webUISettingsView struct {
	XboxIP             string `json:"xbox_ip"`
	AuroraRoot         string `json:"aurora_root"`
	Language           string `json:"language"`
	CFSolverURL        string `json:"cf_solver_url"`
	DlxbEnabled        bool   `json:"dlxb_enabled"`
	CompletedCleanup   int    `json:"completed_cleanup_minutes"`
	IACookieSet        bool   `json:"ia_cookie_set"`
	IAAuthorizationSet bool   `json:"ia_authorization_set"`
}

// maxCleanupMinutes caps the removal delay at a year.
const maxCleanupMinutes = 525600

// cleanupMinutes resolves the removal delay: -1 never, 0 immediately.
func (s webUISettings) cleanupMinutes() int {
	if s.CompletedCleanupMinutes == nil {
		return -1
	}
	return *s.CompletedCleanupMinutes
}

func (s webUISettings) view() webUISettingsView {
	return webUISettingsView{
		XboxIP: s.XboxIP, AuroraRoot: s.AuroraRoot, Language: s.Language,
		CFSolverURL: s.CFSolverURL, DlxbEnabled: s.DlxbEnabled,
		CompletedCleanup:   s.cleanupMinutes(),
		IACookieSet:        strings.TrimSpace(s.IACookie) != "",
		IAAuthorizationSet: strings.TrimSpace(s.IAAuthorization) != "",
	}
}

// webUISettingsPatch mirrors webUISettings with pointer fields so an absent
// key leaves the stored value untouched while an explicit empty string clears
// it. That lets a page save one setting without clobbering the others.
type webUISettingsPatch struct {
	XboxIP           *string `json:"xbox_ip"`
	AuroraRoot       *string `json:"aurora_root"`
	Language         *string `json:"language"`
	CFSolverURL      *string `json:"cf_solver_url"`
	DlxbEnabled      *bool   `json:"dlxb_enabled"`
	CompletedCleanup *int    `json:"completed_cleanup_minutes"`
	IACookie         *string `json:"ia_cookie"`
	IAAuthorization  *string `json:"ia_authorization"`
}

// validIAHeaderValue rejects anything that could not be sent as a single HTTP
// header value. A stray newline would otherwise let a pasted value inject a
// second header into every Internet Archive request.
func validIAHeaderValue(raw string, max int) bool {
	if len(raw) > max {
		return false
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// applyIAAuth publishes the stored credentials into the environment and has
// the app re-read them. Requests build their IA headers from the app at the
// point of use, so this takes effect without a restart.
func (d *Deps) applyIAAuth(cookie, authorization string) {
	os.Setenv("GODSEND_IA_COOKIE", strings.TrimSpace(cookie))
	os.Setenv("GODSEND_IA_AUTHORIZATION", strings.TrimSpace(authorization))
	if d.App != nil {
		d.App.LoadIAAuthFromEnv()
	}
}

// applyStoredIAAuth restores saved credentials at startup. As with the solver
// URL, values set in the server's own environment win.
func (d *Deps) applyStoredIAAuth() {
	if d.App == nil {
		return
	}
	if strings.TrimSpace(os.Getenv("GODSEND_IA_COOKIE")) != "" || strings.TrimSpace(os.Getenv("GODSEND_IA_AUTHORIZATION")) != "" {
		return
	}
	stored := d.readWebUISettings()
	if strings.TrimSpace(stored.IACookie) == "" && strings.TrimSpace(stored.IAAuthorization) == "" {
		return
	}
	d.applyIAAuth(stored.IACookie, stored.IAAuthorization)
	d.App.Logf("WEBUI: Internet Archive credentials set from saved settings")
}

func (d *Deps) webUISettingsPath() string {
	return filepath.Join(d.App.ToolsDir, "webui-settings.json")
}

func (d *Deps) readWebUISettings() webUISettings {
	if d.App == nil || d.App.ToolsDir == "" {
		return webUISettings{}
	}
	data, err := os.ReadFile(d.webUISettingsPath())
	if err != nil {
		return webUISettings{}
	}
	var settings webUISettings
	if json.Unmarshal(data, &settings) != nil {
		return webUISettings{}
	}
	return settings
}

func validWebUILanguage(language string) bool {
	return language == "" || language == "en" || language == "pt-BR"
}

// validCFSolverURL accepts an empty value (solver disabled) or an absolute
// http/https URL. FlareSolverr and Byparr both expose a /v1 endpoint.
func validCFSolverURL(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return true
	}
	u, err := stdurl.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// applyCFSolver publishes the stored solver URL into the process environment.
// The dlxb resolver reads GODSEND_CF_SOLVER_URL at the point of use, so this
// takes effect without a restart. os.Setenv is mutex-guarded, so it is safe to
// call from a request handler while background refreshes read the value.
func applyCFSolver(raw string) {
	os.Setenv("GODSEND_CF_SOLVER_URL", strings.TrimSpace(raw))
}

// applyStoredCFSolver restores the saved solver URL at startup. An explicit
// environment variable wins, so an operator-set value is never overwritten by
// a stale stored one.
func (d *Deps) applyStoredCFSolver() {
	if d.App == nil {
		return
	}
	if strings.TrimSpace(os.Getenv("GODSEND_CF_SOLVER_URL")) != "" {
		return
	}
	if stored := strings.TrimSpace(d.readWebUISettings().CFSolverURL); stored != "" {
		applyCFSolver(stored)
		d.App.Logf("WEBUI: Cloudflare solver set from saved settings")
	}
}

func (d *Deps) writeWebUISettings(settings webUISettings) error {
	if d.App == nil || d.App.ToolsDir == "" {
		return errors.New("no data directory configured")
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(d.App.ToolsDir, 0755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(d.App.ToolsDir, ".webui-settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(data); err == nil {
		err = temp.Close()
	} else {
		temp.Close()
	}
	if err != nil {
		return err
	}
	return os.Rename(temp.Name(), d.webUISettingsPath())
}

func (d *Deps) handleWebUISettings(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method == stdhttp.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(d.readWebUISettings().view())
		return
	}
	if r.Method != stdhttp.MethodPost {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "GET or POST required")
		return
	}

	var patch webUISettingsPatch
	if err := json.NewDecoder(stdhttp.MaxBytesReader(w, r.Body, 16<<10)).Decode(&patch); err != nil {
		jsonError(w, stdhttp.StatusBadRequest, "invalid JSON body")
		return
	}
	if patch.XboxIP != nil && *patch.XboxIP != "" && net.ParseIP(*patch.XboxIP) == nil {
		jsonError(w, stdhttp.StatusBadRequest, "xbox_ip must be a valid IP address or empty")
		return
	}
	if patch.AuroraRoot != nil && *patch.AuroraRoot != "" && !validWebUIAuroraRoot(*patch.AuroraRoot) {
		jsonError(w, stdhttp.StatusBadRequest, "aurora_root must be an absolute path or empty")
		return
	}
	if patch.Language != nil && !validWebUILanguage(*patch.Language) {
		jsonError(w, stdhttp.StatusBadRequest, "language must be en, pt-BR, or empty")
		return
	}
	if patch.CFSolverURL != nil && !validCFSolverURL(*patch.CFSolverURL) {
		jsonError(w, stdhttp.StatusBadRequest, "cf_solver_url must be an http(s) URL or empty")
		return
	}
	if patch.CompletedCleanup != nil && (*patch.CompletedCleanup < -1 || *patch.CompletedCleanup > maxCleanupMinutes) {
		jsonError(w, stdhttp.StatusBadRequest, "completed_cleanup_minutes must be -1 (never), 0 (immediately) or up to 525600 (a year)")
		return
	}
	if patch.IACookie != nil && !validIAHeaderValue(*patch.IACookie, 8192) {
		jsonError(w, stdhttp.StatusBadRequest, "ia_cookie must be a single line of at most 8192 characters")
		return
	}
	if patch.IAAuthorization != nil && !validIAHeaderValue(*patch.IAAuthorization, 1024) {
		jsonError(w, stdhttp.StatusBadRequest, "ia_authorization must be a single line of at most 1024 characters")
		return
	}

	settings := d.readWebUISettings()
	if patch.XboxIP != nil {
		settings.XboxIP = *patch.XboxIP
	}
	if patch.AuroraRoot != nil {
		settings.AuroraRoot = *patch.AuroraRoot
	}
	if patch.Language != nil {
		settings.Language = *patch.Language
	}
	if patch.CFSolverURL != nil {
		settings.CFSolverURL = strings.TrimSpace(*patch.CFSolverURL)
	}
	if patch.DlxbEnabled != nil {
		settings.DlxbEnabled = *patch.DlxbEnabled
	}
	if patch.CompletedCleanup != nil {
		minutes := *patch.CompletedCleanup
		settings.CompletedCleanupMinutes = &minutes
	}
	if patch.IACookie != nil {
		settings.IACookie = strings.TrimSpace(*patch.IACookie)
	}
	if patch.IAAuthorization != nil {
		settings.IAAuthorization = strings.TrimSpace(*patch.IAAuthorization)
	}
	if err := d.writeWebUISettings(settings); err != nil {
		jsonError(w, 500, err.Error())
		return
	}
	if patch.CFSolverURL != nil {
		applyCFSolver(settings.CFSolverURL)
	}
	if patch.IACookie != nil || patch.IAAuthorization != nil {
		d.applyIAAuth(settings.IACookie, settings.IAAuthorization)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(settings.view())
}
