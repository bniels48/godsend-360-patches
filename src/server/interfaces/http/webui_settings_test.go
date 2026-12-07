package http

import (
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"godsend/app"
)

func newSettingsDeps(t *testing.T) *Deps {
	t.Helper()
	t.Setenv("GODSEND_IA_COOKIE", "")
	t.Setenv("GODSEND_IA_AUTHORIZATION", "")
	return &Deps{App: &app.App{ToolsDir: t.TempDir()}}
}

func postSettings(t *testing.T, d *Deps, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	d.handleWebUISettings(rec, httptest.NewRequest(stdhttp.MethodPost, "/webui/settings", strings.NewReader(body)))
	return rec
}

// The API has no authentication, so a stored credential must never appear in
// any response - not from POST, not from a later GET.
func TestWebUISettingsNeverReturnIACredentials(t *testing.T) {
	d := newSettingsDeps(t)
	const cookie = "logged-in-user=someone%40example.com; logged-in-sig=SECRETSIG"
	const auth = "LOW ACCESSKEY:SECRETKEY"

	rec := postSettings(t, d, `{"ia_cookie":"`+cookie+`","ia_authorization":"`+auth+`"}`)
	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("POST status %d: %s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{"SECRETSIG", "SECRETKEY"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("POST response leaked %s: %s", secret, rec.Body.String())
		}
	}

	get := httptest.NewRecorder()
	d.handleWebUISettings(get, httptest.NewRequest(stdhttp.MethodGet, "/webui/settings", nil))
	for _, secret := range []string{"SECRETSIG", "SECRETKEY"} {
		if strings.Contains(get.Body.String(), secret) {
			t.Fatalf("GET response leaked %s: %s", secret, get.Body.String())
		}
	}
	var view webUISettingsView
	if err := json.Unmarshal(get.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.IACookieSet || !view.IAAuthorizationSet {
		t.Errorf("expected both credentials reported as set, got %+v", view)
	}

	// Applied live: the app's request headers now carry them.
	if d.App.IACookieHeader != cookie || d.App.IAAuthorizationHeader != auth {
		t.Errorf("credentials not applied to the app: cookie=%q auth=%q", d.App.IACookieHeader, d.App.IAAuthorizationHeader)
	}
}

func TestWebUISettingsSavingOneCredentialKeepsTheOther(t *testing.T) {
	d := newSettingsDeps(t)
	postSettings(t, d, `{"ia_cookie":"a=b","ia_authorization":"LOW x:y"}`)
	postSettings(t, d, `{"ia_cookie":"c=d"}`)
	stored := d.readWebUISettings()
	if stored.IACookie != "c=d" || stored.IAAuthorization != "LOW x:y" {
		t.Errorf("partial save clobbered a field: %+v", stored)
	}
	postSettings(t, d, `{"ia_cookie":"","ia_authorization":""}`)
	stored = d.readWebUISettings()
	if stored.IACookie != "" || stored.IAAuthorization != "" {
		t.Errorf("explicit empty values should clear: %+v", stored)
	}
	if d.App.IACookieHeader != "" || d.App.IAAuthorizationHeader != "" {
		t.Errorf("clearing did not reach the app")
	}
}

// A newline in a pasted value would inject a second header into every
// Internet Archive request.
func TestWebUISettingsRejectsHeaderInjection(t *testing.T) {
	d := newSettingsDeps(t)
	for _, body := range []string{
		`{"ia_cookie":"a=b\r\nX-Evil: 1"}`,
		`{"ia_authorization":"LOW x:y\nHost: evil"}`,
		`{"ia_cookie":"tab\there"}`,
	} {
		if rec := postSettings(t, d, body); rec.Code != stdhttp.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, rec.Code)
		}
	}
	if rec := postSettings(t, d, `{"ia_authorization":"`+strings.Repeat("x", 2000)+`"}`); rec.Code != stdhttp.StatusBadRequest {
		t.Errorf("oversized authorization: status %d, want 400", rec.Code)
	}
}

func TestWebUISettingsDlxbToggle(t *testing.T) {
	d := newSettingsDeps(t)
	if d.readWebUISettings().DlxbEnabled {
		t.Fatal("dlxb must default to off")
	}
	postSettings(t, d, `{"dlxb_enabled":true}`)
	if !d.readWebUISettings().DlxbEnabled {
		t.Fatal("dlxb_enabled did not persist")
	}
	// Saving an unrelated field leaves it alone.
	postSettings(t, d, `{"language":"en"}`)
	if !d.readWebUISettings().DlxbEnabled {
		t.Fatal("an unrelated save switched dlxb off")
	}
}

// The settings file now holds credentials, so it must not be world-readable.
func TestWebUISettingsFileIsPrivate(t *testing.T) {
	d := newSettingsDeps(t)
	postSettings(t, d, `{"ia_cookie":"a=b"}`)
	info, err := os.Stat(d.webUISettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Errorf("settings file mode %v is readable by others", info.Mode().Perm())
	}
}

// Saved credentials are restored at startup, but an operator-set environment
// value wins.
func TestApplyStoredIAAuthRespectsEnvironment(t *testing.T) {
	d := newSettingsDeps(t)
	postSettings(t, d, `{"ia_cookie":"stored=1"}`)
	d.App.IACookieHeader = ""
	os.Setenv("GODSEND_IA_COOKIE", "")
	d.applyStoredIAAuth()
	if d.App.IACookieHeader != "stored=1" {
		t.Errorf("stored cookie not restored: %q", d.App.IACookieHeader)
	}

	t.Setenv("GODSEND_IA_COOKIE", "from-env=1")
	d.App.LoadIAAuthFromEnv()
	d.applyStoredIAAuth()
	if d.App.IACookieHeader != "from-env=1" {
		t.Errorf("environment value was overridden: %q", d.App.IACookieHeader)
	}
}

func TestWebUISettingsAccentAndTransport(t *testing.T) {
	t.Setenv("GODSEND_XBOX_TRANSPORT", "")
	d := newSettingsDeps(t)
	if rec := postSettings(t, d, `{"accent":"cyan","xbox_transport":"ftp"}`); rec.Code != stdhttp.StatusOK {
		t.Fatalf("POST status %d: %s", rec.Code, rec.Body.String())
	}
	var view webUISettingsView
	get := httptest.NewRecorder()
	d.handleWebUISettings(get, httptest.NewRequest(stdhttp.MethodGet, "/webui/settings", nil))
	if err := json.Unmarshal(get.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Accent != "cyan" || view.XboxTransport != "ftp" || view.XboxTransportLock {
		t.Fatalf("view = %+v", view)
	}
	if d.App.XboxTransport() != "ftp" {
		t.Fatalf("transport not applied live: %s", d.App.XboxTransport())
	}
	for _, bad := range []string{`{"accent":"pink"}`, `{"xbox_transport":"smb"}`} {
		if rec := postSettings(t, d, bad); rec.Code != stdhttp.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", bad, rec.Code)
		}
	}
	t.Setenv("GODSEND_XBOX_TRANSPORT", "xbdm")
	if rec := postSettings(t, d, `{"xbox_transport":"auto"}`); rec.Code != stdhttp.StatusConflict {
		t.Errorf("pinned transport accepted a change: %d", rec.Code)
	}
}
