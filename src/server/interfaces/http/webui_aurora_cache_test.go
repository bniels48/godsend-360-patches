package http

import (
	"encoding/base64"
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"godsend/app"
)

func newAuroraCacheDeps(t *testing.T) *Deps {
	t.Helper()
	return &Deps{App: &app.App{ToolsDir: t.TempDir()}}
}

func decodeAuroraResponse(t *testing.T, recorder *httptest.ResponseRecorder) auroraCacheResponse {
	t.Helper()
	var response auroraCacheResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v (body %q)", err, recorder.Body.String())
	}
	return response
}

func TestNormalizeAuroraCacheRoot(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"already normal", "/Hdd1/Aurora", "/Hdd1/Aurora"},
		{"backslashes", `\Hdd1\Aurora_USB`, "/Hdd1/Aurora_USB"},
		{"trailing slash", "/Hdd1/Aurora/", "/Hdd1/Aurora"},
		{"several trailing slashes", "/Hdd1/Aurora///", "/Hdd1/Aurora"},
		{"surrounding spaces", "  /Hdd1/Aurora  ", "/Hdd1/Aurora"},
		{"root stays", "/", "/"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := normalizeAuroraCacheRoot(testCase.in); got != testCase.want {
				t.Errorf("normalizeAuroraCacheRoot(%q) = %q, want %q", testCase.in, got, testCase.want)
			}
		})
	}
}

// Spellings of the same root must share a cache entry, or one browser warms a
// cache the next one cannot find.
func TestAuroraCacheKeyFoldsRootSpellings(t *testing.T) {
	base := auroraCacheKey("192.0.2.10", "/Hdd1/Aurora_USB")
	for _, variant := range []string{`\Hdd1\Aurora_USB`, "/Hdd1/Aurora_USB/", "  /Hdd1/Aurora_USB  "} {
		if got := auroraCacheKey("192.0.2.10", variant); got != base {
			t.Errorf("key for %q = %q, want %q", variant, got, base)
		}
	}
	if auroraCacheKey("192.0.2.11", "/Hdd1/Aurora_USB") == base {
		t.Error("different consoles must not share a cache entry")
	}
	if auroraCacheKey("192.0.2.10", "/Hdd1/Aurora") == base {
		t.Error("different roots must not share a cache entry")
	}
}

func TestStoreAndLoadAuroraCache(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	key := auroraCacheKey("192.0.2.10", "/Hdd1/Aurora")
	content := []byte("content-database-bytes")
	settings := []byte("settings-database-bytes")

	if err := deps.storeAuroraCache(key, "192.0.2.10", "/Hdd1/Aurora", content, settings); err != nil {
		t.Fatalf("storeAuroraCache: %v", err)
	}
	meta, ok := deps.readAuroraCacheMeta(key)
	if !ok {
		t.Fatal("expected metadata after store")
	}
	if meta.ContentLen != len(content) || meta.SettingLen != len(settings) {
		t.Errorf("recorded lengths %d/%d, want %d/%d", meta.ContentLen, meta.SettingLen, len(content), len(settings))
	}
	gotContent, gotSettings, ok := deps.loadAuroraCacheBlobs(key, meta)
	if !ok {
		t.Fatal("expected blobs to load back")
	}
	if string(gotContent) != string(content) || string(gotSettings) != string(settings) {
		t.Error("blobs did not round-trip")
	}
}

// A truncated blob must read as a miss. Handing sql.js half a database is
// worse than reporting no cache at all.
func TestLoadAuroraCacheRejectsTruncatedBlob(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	key := auroraCacheKey("192.0.2.10", "/Hdd1/Aurora")
	if err := deps.storeAuroraCache(key, "192.0.2.10", "/Hdd1/Aurora", []byte("full-content"), []byte("full-settings")); err != nil {
		t.Fatalf("storeAuroraCache: %v", err)
	}
	meta, _ := deps.readAuroraCacheMeta(key)
	_, contentPath, _ := deps.auroraCachePaths(key)
	if err := os.WriteFile(contentPath, []byte("short"), 0644); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if _, _, ok := deps.loadAuroraCacheBlobs(key, meta); ok {
		t.Error("expected a truncated blob to be treated as a cache miss")
	}
}

// The drive map is resolved by a separate expensive probe; refreshing the
// databases must not discard it.
func TestStoreAuroraCachePreservesDriveMap(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	key := auroraCacheKey("192.0.2.10", "/Hdd1/Aurora")
	if err := deps.storeAuroraCache(key, "192.0.2.10", "/Hdd1/Aurora", []byte("v1"), []byte("s1")); err != nil {
		t.Fatalf("storeAuroraCache: %v", err)
	}

	body := `{"ip":"192.0.2.10","root":"/Hdd1/Aurora","drives":{"1":"Hdd1","2":"Usb0"}}`
	recorder := httptest.NewRecorder()
	deps.handleWebUIAuroraDrives(recorder, httptest.NewRequest(stdhttp.MethodPost, "/webui/aurora/drives", strings.NewReader(body)))
	if recorder.Code != stdhttp.StatusOK {
		t.Fatalf("drives POST status %d: %s", recorder.Code, recorder.Body.String())
	}

	if err := deps.storeAuroraCache(key, "192.0.2.10", "/Hdd1/Aurora", []byte("v2"), []byte("s2")); err != nil {
		t.Fatalf("second storeAuroraCache: %v", err)
	}
	meta, _ := deps.readAuroraCacheMeta(key)
	if meta.Drives["1"] != "Hdd1" || meta.Drives["2"] != "Usb0" {
		t.Errorf("drive map lost across refresh: %#v", meta.Drives)
	}
}

func TestSanitizeAuroraDrives(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]string
		want map[string]string
	}{
		{"valid", map[string]string{"1": "Hdd1", "2": "Usb0"}, map[string]string{"1": "Hdd1", "2": "Usb0"}},
		{"unknown drive dropped", map[string]string{"1": "Hdd1", "2": "../etc"}, map[string]string{"1": "Hdd1"}},
		{"non-numeric scan id dropped", map[string]string{"a": "Hdd1"}, nil},
		{"case tolerated", map[string]string{"3": "usb1"}, map[string]string{"3": "usb1"}},
		{"empty", map[string]string{}, nil},
		{"all invalid", map[string]string{"1": "rm -rf"}, nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := sanitizeAuroraDrives(testCase.in)
			if len(got) != len(testCase.want) {
				t.Fatalf("got %#v, want %#v", got, testCase.want)
			}
			for scanID, drive := range testCase.want {
				if got[scanID] != drive {
					t.Errorf("scan %s = %q, want %q", scanID, got[scanID], drive)
				}
			}
		})
	}
}

// A fresh cache must be served without any FTP call. FTPMgr is nil here, so
// any attempt to reach the console would panic - which is the point.
func TestAuroraLibraryServesFreshCacheWithoutFTP(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	key := auroraCacheKey("192.0.2.10", "/Hdd1/Aurora")
	content := []byte("content-db")
	settings := []byte("settings-db")
	if err := deps.storeAuroraCache(key, "192.0.2.10", "/Hdd1/Aurora", content, settings); err != nil {
		t.Fatalf("storeAuroraCache: %v", err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(stdhttp.MethodGet, "/webui/aurora/library?ip=192.0.2.10&root=/Hdd1/Aurora&max_age=300", nil)
	deps.handleWebUIAuroraLibrary(recorder, request)

	response := decodeAuroraResponse(t, recorder)
	if !response.OK || response.Source != "cache" {
		t.Fatalf("expected a cache hit, got %#v", response)
	}
	if response.Busy || response.Stale {
		t.Error("a fresh cache hit should be neither busy nor stale")
	}
	decoded, err := base64.StdEncoding.DecodeString(response.ContentDB)
	if err != nil || string(decoded) != string(content) {
		t.Errorf("content_db did not round-trip: %v", err)
	}
}

// With no cache and no console, the handler must report busy rather than
// blocking or panicking.
func TestAuroraLibraryWithoutCacheOrConsole(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(stdhttp.MethodGet, "/webui/aurora/library?ip=192.0.2.10&root=/Hdd1/Aurora&max_age=0", nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		deps.handleWebUIAuroraLibrary(recorder, request)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("handler blocked; a refresh must be bounded")
	}
}

// A stale cache must still be served when the refresh cannot get the lock.
// That is the whole point: the library loads during an upload.
func TestAuroraLibraryServesStaleCacheWhenRefreshBlocked(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	key := auroraCacheKey("192.0.2.10", "/Hdd1/Aurora")
	if err := deps.storeAuroraCache(key, "192.0.2.10", "/Hdd1/Aurora", []byte("stale-content"), []byte("stale-settings")); err != nil {
		t.Fatalf("storeAuroraCache: %v", err)
	}
	// Hold the refresh lock the way an in-flight refresh would.
	lock := auroraRefreshLock(key)
	lock.Lock()
	defer lock.Unlock()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(stdhttp.MethodGet, "/webui/aurora/library?ip=192.0.2.10&root=/Hdd1/Aurora&max_age=0", nil)
	deps.handleWebUIAuroraLibrary(recorder, request)

	response := decodeAuroraResponse(t, recorder)
	if !response.OK {
		t.Fatalf("expected stale data to be served, got %#v", response)
	}
	if !response.Stale || !response.Busy {
		t.Errorf("expected stale+busy flags, got stale=%v busy=%v", response.Stale, response.Busy)
	}
	decoded, _ := base64.StdEncoding.DecodeString(response.ContentDB)
	if string(decoded) != "stale-content" {
		t.Errorf("expected the cached database, got %q", decoded)
	}
}

func TestAuroraLibraryRejectsBadInput(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	cases := []struct {
		name  string
		query string
	}{
		{"no ip", "root=/Hdd1/Aurora"},
		{"bad ip", "ip=not-an-ip&root=/Hdd1/Aurora"},
		{"no root", "ip=192.0.2.10"},
		{"relative root", "ip=192.0.2.10&root=Hdd1/Aurora"},
		{"traversal", "ip=192.0.2.10&root=/Hdd1/../../etc"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			deps.handleWebUIAuroraLibrary(recorder, httptest.NewRequest(stdhttp.MethodGet, "/webui/aurora/library?"+testCase.query, nil))
			if recorder.Code != stdhttp.StatusBadRequest {
				t.Errorf("status %d, want 400", recorder.Code)
			}
		})
	}
}

func TestAuroraLibraryRejectsWrongMethod(t *testing.T) {
	deps := newAuroraCacheDeps(t)
	recorder := httptest.NewRecorder()
	deps.handleWebUIAuroraLibrary(recorder, httptest.NewRequest(stdhttp.MethodPost, "/webui/aurora/library?ip=192.0.2.10&root=/Hdd1/Aurora", nil))
	if recorder.Code != stdhttp.StatusMethodNotAllowed {
		t.Errorf("status %d, want 405", recorder.Code)
	}
}

// Guard the crash class that bit the settings endpoint: a Deps with no App.
func TestAuroraHandlersSurviveMissingApp(t *testing.T) {
	deps := &Deps{}
	recorder := httptest.NewRecorder()
	deps.handleWebUIAuroraLibrary(recorder, httptest.NewRequest(stdhttp.MethodGet, "/webui/aurora/library?ip=192.0.2.10&root=/Hdd1/Aurora", nil))
	if recorder.Code != stdhttp.StatusInternalServerError {
		t.Errorf("library status %d, want 500", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	body := `{"ip":"192.0.2.10","root":"/Hdd1/Aurora","drives":{"1":"Hdd1"}}`
	deps.handleWebUIAuroraDrives(recorder, httptest.NewRequest(stdhttp.MethodPost, "/webui/aurora/drives", strings.NewReader(body)))
	if recorder.Code != stdhttp.StatusInternalServerError {
		t.Errorf("drives status %d, want 500", recorder.Code)
	}
}
