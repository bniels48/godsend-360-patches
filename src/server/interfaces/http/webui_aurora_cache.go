package http

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	stdhttp "net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"godsend/infrastructure/transfer"
)

// Aurora library cache.
//
// Loading the Aurora library means pulling content.db and settings.db off the
// console over FTP. That is one FTP session, and FTP sessions to a console are
// serialized by a per-IP semaphore, because Aurora's FTP server mishandles
// concurrent data channels. So every browser that opens the library page
// queues behind every other browser - and behind any running upload, which can
// hold the lock for tens of minutes. The page just times out.
//
// This cache makes the fetch a server concern instead of a per-browser one:
// one FTP read is shared by every client, and a client with a warm cache needs
// no FTP at all, so the library still loads while a transfer is in flight.
//
// The databases are cached as opaque blobs and parsed by the browser exactly
// as before. Caching bytes rather than parsed rows keeps the console's
// existing sql.js path untouched and keeps a SQLite driver out of the server,
// which still builds with CGO_ENABLED=0.

const (
	// auroraCacheDefaultMaxAge is how old a cached copy may be before a client
	// that did not ask for a specific freshness triggers a refresh.
	auroraCacheDefaultMaxAge = 90 * time.Second

	// auroraCacheLockWait is how long a refresh waits for the per-IP FTP
	// semaphore before giving up and serving what is already cached. Short on
	// purpose: a refresh is never worth making the page hang.
	auroraCacheLockWait = 6 * time.Second

	// auroraCacheMaxBlob caps a single cached database. Aurora's databases are
	// a few MB at most; anything far past that is a sign of a bad read.
	auroraCacheMaxBlob = 64 << 20
)

// auroraCacheMeta is the JSON sidecar stored next to the cached databases.
type auroraCacheMeta struct {
	IP         string            `json:"ip"`
	Root       string            `json:"root"`
	CachedAt   int64             `json:"cached_at"`
	ContentLen int               `json:"content_len"`
	SettingLen int               `json:"settings_len"`
	Drives     map[string]string `json:"drives,omitempty"`
	DrivesAt   int64             `json:"drives_at,omitempty"`
}

// auroraCacheResponse is what the console receives.
type auroraCacheResponse struct {
	OK         bool              `json:"ok"`
	Source     string            `json:"source,omitempty"` // "cache" or "live"
	Busy       bool              `json:"busy,omitempty"`   // FTP lock unavailable
	Stale      bool              `json:"stale,omitempty"`  // served past max_age
	CachedAt   int64             `json:"cached_at,omitempty"`
	AgeSeconds int64             `json:"age_seconds"`
	ContentDB  string            `json:"content_db,omitempty"`  // base64
	SettingsDB string            `json:"settings_db,omitempty"` // base64
	Drives     map[string]string `json:"drives,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// auroraRefreshLocks serializes refreshes per cache key. A caller that finds
// the lock held does not queue for it; it serves the cached copy instead. One
// refresh in flight is enough, and a browser waiting on another browser's
// refresh is the exact problem this cache exists to remove.
var auroraRefreshLocks sync.Map // map[string]*sync.Mutex

func auroraRefreshLock(key string) *sync.Mutex {
	if v, ok := auroraRefreshLocks.Load(key); ok {
		return v.(*sync.Mutex)
	}
	actual, _ := auroraRefreshLocks.LoadOrStore(key, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

// auroraCacheKey is a stable filename-safe key for an (ip, root) pair.
func auroraCacheKey(ip, root string) string {
	sum := sha256.Sum256([]byte(ip + "\x00" + normalizeAuroraCacheRoot(root)))
	return hex.EncodeToString(sum[:16])
}

// normalizeAuroraCacheRoot folds the spellings of an Aurora root that mean the
// same directory, so /Hdd1/Aurora_USB and \Hdd1\Aurora_USB/ share one entry.
func normalizeAuroraCacheRoot(root string) string {
	r := strings.ReplaceAll(strings.TrimSpace(root), "\\", "/")
	for strings.HasSuffix(r, "/") && len(r) > 1 {
		r = strings.TrimSuffix(r, "/")
	}
	return r
}

func (d *Deps) auroraCacheDir() string {
	return filepath.Join(d.App.ToolsDir, "webui-aurora-cache")
}

func (d *Deps) auroraCachePaths(key string) (meta, content, settings string) {
	dir := d.auroraCacheDir()
	return filepath.Join(dir, key+".json"),
		filepath.Join(dir, key+"-content.db"),
		filepath.Join(dir, key+"-settings.db")
}

func (d *Deps) readAuroraCacheMeta(key string) (auroraCacheMeta, bool) {
	if d.App == nil || d.App.ToolsDir == "" {
		return auroraCacheMeta{}, false
	}
	metaPath, _, _ := d.auroraCachePaths(key)
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return auroraCacheMeta{}, false
	}
	var meta auroraCacheMeta
	if json.Unmarshal(raw, &meta) != nil {
		return auroraCacheMeta{}, false
	}
	return meta, true
}

// writeAuroraCacheFile writes atomically so a reader never sees a torn blob.
func writeAuroraCacheFile(dir, finalPath string, data []byte) error {
	temp, err := os.CreateTemp(dir, ".aurora-cache-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		os.Remove(tempName)
		return err
	}
	if err := temp.Close(); err != nil {
		os.Remove(tempName)
		return err
	}
	if err := os.Rename(tempName, finalPath); err != nil {
		os.Remove(tempName)
		return err
	}
	return nil
}

// storeAuroraCache persists both databases and the metadata sidecar. Existing
// drive-map data for the key is preserved: the drive map is resolved by a
// separate, more expensive probe and does not change when the databases do.
func (d *Deps) storeAuroraCache(key, ip, root string, contentDB, settingsDB []byte) error {
	dir := d.auroraCacheDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	metaPath, contentPath, settingsPath := d.auroraCachePaths(key)
	if err := writeAuroraCacheFile(dir, contentPath, contentDB); err != nil {
		return err
	}
	if err := writeAuroraCacheFile(dir, settingsPath, settingsDB); err != nil {
		return err
	}
	meta := auroraCacheMeta{
		IP:         ip,
		Root:       normalizeAuroraCacheRoot(root),
		CachedAt:   time.Now().Unix(),
		ContentLen: len(contentDB),
		SettingLen: len(settingsDB),
	}
	if previous, ok := d.readAuroraCacheMeta(key); ok {
		meta.Drives = previous.Drives
		meta.DrivesAt = previous.DrivesAt
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeAuroraCacheFile(dir, metaPath, raw)
}

// loadAuroraCacheBlobs reads the cached databases back. A metadata entry whose
// blobs are missing or truncated is treated as a cache miss rather than
// serving a half-written database to sql.js.
func (d *Deps) loadAuroraCacheBlobs(key string, meta auroraCacheMeta) ([]byte, []byte, bool) {
	_, contentPath, settingsPath := d.auroraCachePaths(key)
	contentDB, err := os.ReadFile(contentPath)
	if err != nil || len(contentDB) != meta.ContentLen || len(contentDB) == 0 {
		return nil, nil, false
	}
	settingsDB, err := os.ReadFile(settingsPath)
	if err != nil || len(settingsDB) != meta.SettingLen || len(settingsDB) == 0 {
		return nil, nil, false
	}
	return contentDB, settingsDB, true
}

// fetchAuroraDatabases pulls both databases in one FTP session, with a bounded
// wait for the per-IP lock. Returns the raw bytes, or an error if the lock was
// unavailable or either read failed.
func (d *Deps) fetchAuroraDatabases(ip, root string, lockWait time.Duration) ([]byte, []byte, error) {
	dir := path.Join(normalizeAuroraCacheRoot(root), "Data", "Databases")
	ops := []transfer.BatchOp{
		{Op: "download_base64", Path: path.Join(dir, "content.db")},
		{Op: "download_base64", Path: path.Join(dir, "settings.db")},
	}
	results, err := d.FTPMgr.BatchTry(ip, ops, lockWait)
	if err != nil {
		return nil, nil, err
	}
	contentDB, err := auroraBlobFromResult(results, 0, "content.db")
	if err != nil {
		return nil, nil, err
	}
	settingsDB, err := auroraBlobFromResult(results, 1, "settings.db")
	if err != nil {
		return nil, nil, err
	}
	return contentDB, settingsDB, nil
}

func auroraBlobFromResult(results []transfer.BatchResult, index int, name string) ([]byte, error) {
	if index >= len(results) {
		return nil, &auroraCacheError{"missing FTP result for " + name}
	}
	result := results[index]
	if !result.OK {
		message := result.Error
		if message == "" {
			message = "FTP error"
		}
		return nil, &auroraCacheError{name + ": " + message}
	}
	encoded, ok := result.Data.(string)
	if !ok || encoded == "" {
		return nil, &auroraCacheError{name + ": empty response"}
	}
	if len(encoded) > auroraCacheMaxBlob {
		return nil, &auroraCacheError{name + ": response too large"}
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, &auroraCacheError{name + ": " + err.Error()}
	}
	if len(decoded) == 0 {
		return nil, &auroraCacheError{name + ": empty database"}
	}
	return decoded, nil
}

type auroraCacheError struct{ message string }

func (e *auroraCacheError) Error() string { return e.message }

// GET /webui/aurora/library?ip=&root=&max_age=<seconds>&force=1
//
// Always answers from the cache when one exists. A refresh is attempted when
// the cached copy is older than max_age, and a refresh that cannot get the FTP
// lock in time leaves the cached copy in place and reports busy=true, so the
// page shows real data with an age next to it rather than an error.
func (d *Deps) handleWebUIAuroraLibrary(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method != stdhttp.MethodGet {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "GET required")
		return
	}
	query := r.URL.Query()
	ip := strings.TrimSpace(query.Get("ip"))
	root := strings.TrimSpace(query.Get("root"))
	if net.ParseIP(ip) == nil || !validWebUIAuroraRoot(normalizeAuroraCacheRoot(root)) {
		jsonError(w, stdhttp.StatusBadRequest, "valid ip and absolute root required")
		return
	}
	if d.App == nil || d.App.ToolsDir == "" {
		jsonError(w, 500, "server data folder is not configured")
		return
	}

	maxAge := auroraCacheDefaultMaxAge
	if raw := query.Get("max_age"); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
			maxAge = time.Duration(seconds) * time.Second
		}
	}
	force := query.Get("force") == "1"

	key := auroraCacheKey(ip, root)
	meta, hasMeta := d.readAuroraCacheMeta(key)
	var cachedContent, cachedSettings []byte
	hasCache := false
	if hasMeta {
		cachedContent, cachedSettings, hasCache = d.loadAuroraCacheBlobs(key, meta)
	}
	age := time.Duration(0)
	if hasCache {
		age = time.Since(time.Unix(meta.CachedAt, 0))
	}

	// Fresh enough: answer without touching FTP at all.
	if hasCache && !force && age < maxAge {
		writeAuroraCacheResponse(w, auroraCacheResponse{
			OK: true, Source: "cache", CachedAt: meta.CachedAt,
			AgeSeconds: int64(age.Seconds()), Drives: meta.Drives,
		}, cachedContent, cachedSettings)
		return
	}

	// Refresh, unless another request is already doing it.
	lock := auroraRefreshLock(key)
	if !lock.TryLock() {
		if hasCache {
			writeAuroraCacheResponse(w, auroraCacheResponse{
				OK: true, Source: "cache", Stale: true, Busy: true, CachedAt: meta.CachedAt,
				AgeSeconds: int64(age.Seconds()), Drives: meta.Drives,
			}, cachedContent, cachedSettings)
			return
		}
		writeAuroraCacheResponse(w, auroraCacheResponse{
			OK: false, Busy: true, Error: "a library refresh is already running",
		}, nil, nil)
		return
	}
	defer lock.Unlock()

	// Another request may have refreshed while we waited for the lock.
	if refreshed, ok := d.readAuroraCacheMeta(key); ok && refreshed.CachedAt > meta.CachedAt {
		if content, settings, ok := d.loadAuroraCacheBlobs(key, refreshed); ok {
			writeAuroraCacheResponse(w, auroraCacheResponse{
				OK: true, Source: "cache", CachedAt: refreshed.CachedAt,
				AgeSeconds: int64(time.Since(time.Unix(refreshed.CachedAt, 0)).Seconds()),
				Drives:     refreshed.Drives,
			}, content, settings)
			return
		}
	}

	contentDB, settingsDB, err := d.fetchAuroraDatabases(ip, root, auroraCacheLockWait)
	if err != nil {
		// The console is busy or unreachable. Cached data beats an error.
		if hasCache {
			writeAuroraCacheResponse(w, auroraCacheResponse{
				OK: true, Source: "cache", Stale: true, Busy: true, CachedAt: meta.CachedAt,
				AgeSeconds: int64(age.Seconds()), Drives: meta.Drives, Error: err.Error(),
			}, cachedContent, cachedSettings)
			return
		}
		writeAuroraCacheResponse(w, auroraCacheResponse{
			OK: false, Busy: true, Error: err.Error(),
		}, nil, nil)
		return
	}

	if err := d.storeAuroraCache(key, ip, root, contentDB, settingsDB); err != nil && d.App != nil {
		// A cache that cannot be written is not a reason to fail the request;
		// the client still gets the data it asked for.
		d.App.Logf("AURORA CACHE: could not store %s: %v", key, err)
	}
	stored, _ := d.readAuroraCacheMeta(key)
	writeAuroraCacheResponse(w, auroraCacheResponse{
		OK: true, Source: "live", CachedAt: time.Now().Unix(),
		AgeSeconds: 0, Drives: stored.Drives,
	}, contentDB, settingsDB)
}

func writeAuroraCacheResponse(w stdhttp.ResponseWriter, response auroraCacheResponse, contentDB, settingsDB []byte) {
	if len(contentDB) > 0 {
		response.ContentDB = base64.StdEncoding.EncodeToString(contentDB)
	}
	if len(settingsDB) > 0 {
		response.SettingsDB = base64.StdEncoding.EncodeToString(settingsDB)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// POST /webui/aurora/drives  { "ip": "...", "root": "...", "drives": {"1": "Hdd1"} }
//
// Resolving which drive each Aurora scan path lives on costs a long run of
// cd/pwd operations across every candidate drive. The answer changes only when
// drives are added or removed, so the console stores what it resolved and
// every later page load - in any browser - reads it back for free.
func (d *Deps) handleWebUIAuroraDrives(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method != stdhttp.MethodPost {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		IP     string            `json:"ip"`
		Root   string            `json:"root"`
		Drives map[string]string `json:"drives"`
	}
	if err := json.NewDecoder(stdhttp.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		jsonError(w, stdhttp.StatusBadRequest, "invalid request body")
		return
	}
	if net.ParseIP(req.IP) == nil || !validWebUIAuroraRoot(normalizeAuroraCacheRoot(req.Root)) {
		jsonError(w, stdhttp.StatusBadRequest, "valid ip and absolute root required")
		return
	}
	if d.App == nil || d.App.ToolsDir == "" {
		jsonError(w, 500, "server data folder is not configured")
		return
	}
	key := auroraCacheKey(req.IP, req.Root)
	meta, ok := d.readAuroraCacheMeta(key)
	if !ok {
		meta = auroraCacheMeta{IP: req.IP, Root: normalizeAuroraCacheRoot(req.Root)}
	}
	meta.Drives = sanitizeAuroraDrives(req.Drives)
	meta.DrivesAt = time.Now().Unix()
	raw, err := json.Marshal(meta)
	if err != nil {
		jsonError(w, 500, err.Error())
		return
	}
	dir := d.auroraCacheDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		jsonError(w, 500, err.Error())
		return
	}
	metaPath, _, _ := d.auroraCachePaths(key)
	if err := writeAuroraCacheFile(dir, metaPath, raw); err != nil {
		jsonError(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "drives": meta.Drives})
}

// sanitizeAuroraDrives keeps only plausible Aurora drive names, so a bad or
// hostile client cannot write arbitrary strings into a file the console later
// uses to build FTP paths.
func sanitizeAuroraDrives(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	allowed := map[string]bool{"hdd1": true, "usb0": true, "usb1": true, "usb2": true, "hddx": true}
	out := make(map[string]string, len(in))
	for scanID, drive := range in {
		if _, err := strconv.Atoi(scanID); err != nil {
			continue
		}
		if allowed[strings.ToLower(strings.TrimSpace(drive))] {
			out[scanID] = strings.TrimSpace(drive)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
