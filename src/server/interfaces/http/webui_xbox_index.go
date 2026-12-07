package http

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	stdhttp "net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"godsend/app"
	"godsend/infrastructure/xboxfs"
	"godsend/models"
	"godsend/services/content"
)

// Installed-content index.
//
// Listing what is installed for a title means walking the console's Content
// tree over FTP, and FTP to a console is serialized by a per-IP semaphore. A
// transfer holds that semaphore for as long as it runs, so the DLC and
// updates panel used to time out during an upload - and queueing a title
// update meant waiting for the transfer to finish.
//
// This index keeps the result of each scan on disk so reads never touch the
// console. Scans are the only thing that talks to FTP, they run on one
// background worker, and a scan that cannot get the lock is queued rather than
// dropped. The index is re-confirmed against the console after every upload,
// so what it reports is what is actually on the drive rather than what we
// assume we put there.
//
// The scan itself is the upstream ScanInstalledContent: it already handles
// package headers, GODsend markers, and the `.disabled` convention for
// toggling title updates. Caching its output keeps one implementation of that
// logic rather than two that can disagree.

const (
	// xboxIndexDefaultMaxAge is how old an entry may be before a read asks
	// for a background refresh. Reads are still answered from cache.
	xboxIndexDefaultMaxAge = 10 * time.Minute

	// xboxIndexRetryInterval is how long the worker waits before retrying
	// work that was queued because the console was busy.
	xboxIndexRetryInterval = 30 * time.Second

	// xboxIndexProbeWait is the bounded wait used to decide whether the
	// console is free. Short: this is a readiness check, not the scan.
	xboxIndexProbeWait = 3 * time.Second

	// xboxIndexMaxQueue caps the pending set so a pathological caller cannot
	// grow it without bound.
	xboxIndexMaxQueue = 512
)

// xboxIndexEntry is one title's cached scan result.
type xboxIndexEntry struct {
	IP        string                         `json:"ip"`
	Drive     string                         `json:"drive"`
	TitleID   string                         `json:"title_id"`
	ScannedAt int64                          `json:"scanned_at"`
	Report    *models.InstalledContentReport `json:"report"`
}

// xboxIndexWork identifies one unit of scan work.
type xboxIndexWork struct {
	IP      string
	Drive   string
	TitleID string
}

// xboxIndexQueue is the pending scan set. A title queued twice is one entry,
// so a burst of uploads for the same game collapses into a single rescan.
var xboxIndexQueue = struct {
	sync.Mutex
	pending map[xboxIndexWork]time.Time // value: earliest time to attempt
	started bool
	// scanning marks work currently being scanned, so a read can say
	// "refreshing" rather than "queued".
	scanning map[xboxIndexWork]bool
}{pending: map[xboxIndexWork]time.Time{}, scanning: map[xboxIndexWork]bool{}}

func normalizeXboxDrive(drive string) string {
	d := strings.TrimSpace(drive)
	if d == "" {
		return "Hdd1:"
	}
	if !strings.HasSuffix(d, ":") {
		d += ":"
	}
	return d
}

func normalizeTitleID(titleID string) string {
	return strings.ToUpper(strings.TrimSpace(titleID))
}

func validTitleID(titleID string) bool {
	if len(titleID) != 8 {
		return false
	}
	for _, r := range titleID {
		isDigit := r >= '0' && r <= '9'
		isUpperHex := r >= 'A' && r <= 'F'
		if !isDigit && !isUpperHex {
			return false
		}
	}
	return true
}

func (d *Deps) xboxIndexDir() string {
	return filepath.Join(d.App.ToolsDir, "webui-xbox-index")
}

func xboxIndexFileName(ip, drive, titleID string) string {
	sum := sha256.Sum256([]byte(ip + "\x00" + normalizeXboxDrive(drive)))
	return hex.EncodeToString(sum[:8]) + "-" + normalizeTitleID(titleID) + ".json"
}

func (d *Deps) xboxIndexPath(ip, drive, titleID string) string {
	return filepath.Join(d.xboxIndexDir(), xboxIndexFileName(ip, drive, titleID))
}

func (d *Deps) readXboxIndexEntry(ip, drive, titleID string) (xboxIndexEntry, bool) {
	if d.App == nil || d.App.ToolsDir == "" {
		return xboxIndexEntry{}, false
	}
	raw, err := os.ReadFile(d.xboxIndexPath(ip, drive, titleID))
	if err != nil {
		return xboxIndexEntry{}, false
	}
	var entry xboxIndexEntry
	if json.Unmarshal(raw, &entry) != nil || entry.Report == nil {
		return xboxIndexEntry{}, false
	}
	return entry, true
}

func (d *Deps) writeXboxIndexEntry(entry xboxIndexEntry) error {
	dir := d.xboxIndexDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return writeAuroraCacheFile(dir, d.xboxIndexPath(entry.IP, entry.Drive, entry.TitleID), raw)
}

// enqueueXboxIndexScan adds work to the pending set and makes sure the worker
// is running. Safe to call from anywhere, including a hot path: it never
// touches the network and never blocks on FTP.
func (d *Deps) enqueueXboxIndexScan(ip, drive, titleID string, delay time.Duration) {
	titleID = normalizeTitleID(titleID)
	if net.ParseIP(ip) == nil || !validTitleID(titleID) {
		return
	}
	work := xboxIndexWork{IP: ip, Drive: normalizeXboxDrive(drive), TitleID: titleID}

	xboxIndexQueue.Lock()
	if len(xboxIndexQueue.pending) >= xboxIndexMaxQueue {
		if _, already := xboxIndexQueue.pending[work]; !already {
			xboxIndexQueue.Unlock()
			return
		}
	}
	due := time.Now().Add(delay)
	if existing, ok := xboxIndexQueue.pending[work]; !ok || due.Before(existing) {
		xboxIndexQueue.pending[work] = due
	}
	start := !xboxIndexQueue.started
	if start {
		xboxIndexQueue.started = true
	}
	xboxIndexQueue.Unlock()

	if start {
		go d.runXboxIndexWorker()
	}
}

func xboxIndexQueueState(work xboxIndexWork) (queued, scanning bool) {
	xboxIndexQueue.Lock()
	defer xboxIndexQueue.Unlock()
	_, queued = xboxIndexQueue.pending[work]
	scanning = xboxIndexQueue.scanning[work]
	return queued, scanning
}

// takeXboxIndexWork pops one due item, or reports that nothing is ready.
func takeXboxIndexWork() (xboxIndexWork, bool) {
	xboxIndexQueue.Lock()
	defer xboxIndexQueue.Unlock()
	now := time.Now()
	// Deterministic order so a queue that cannot drain still makes progress
	// across different titles rather than retrying one forever.
	keys := make([]xboxIndexWork, 0, len(xboxIndexQueue.pending))
	for work, due := range xboxIndexQueue.pending {
		if !due.After(now) {
			keys = append(keys, work)
		}
	}
	if len(keys) == 0 {
		if len(xboxIndexQueue.pending) == 0 {
			xboxIndexQueue.started = false
		}
		return xboxIndexWork{}, false
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].IP != keys[j].IP {
			return keys[i].IP < keys[j].IP
		}
		if keys[i].Drive != keys[j].Drive {
			return keys[i].Drive < keys[j].Drive
		}
		return keys[i].TitleID < keys[j].TitleID
	})
	work := keys[0]
	delete(xboxIndexQueue.pending, work)
	xboxIndexQueue.scanning[work] = true
	return work, true
}

func finishXboxIndexWork(work xboxIndexWork) {
	xboxIndexQueue.Lock()
	delete(xboxIndexQueue.scanning, work)
	xboxIndexQueue.Unlock()
}

// runXboxIndexWorker drains the pending set one scan at a time. One worker,
// one scan: the console serializes FTP anyway, and running scans in parallel
// would only pile goroutines up behind the same semaphore.
func (d *Deps) runXboxIndexWorker() {
	defer func() {
		// A panic in a scan must not take the worker down permanently.
		if recovered := recover(); recovered != nil {
			if d.App != nil {
				d.App.Logf("XBOX INDEX: worker recovered from panic: %v", recovered)
			}
			xboxIndexQueue.Lock()
			xboxIndexQueue.started = false
			restart := len(xboxIndexQueue.pending) > 0
			xboxIndexQueue.Unlock()
			if restart {
				go d.runXboxIndexWorker()
			}
		}
	}()

	for {
		work, ok := takeXboxIndexWork()
		if !ok {
			xboxIndexQueue.Lock()
			empty := len(xboxIndexQueue.pending) == 0
			if empty {
				xboxIndexQueue.started = false
			}
			xboxIndexQueue.Unlock()
			if empty {
				return
			}
			time.Sleep(time.Second)
			continue
		}

		if !d.scanXboxIndexTitle(work) {
			// Console busy or unreachable: put it back, due later.
			finishXboxIndexWork(work)
			d.enqueueXboxIndexScan(work.IP, work.Drive, work.TitleID, xboxIndexRetryInterval)
			time.Sleep(time.Second)
			continue
		}
		finishXboxIndexWork(work)
		// A small gap between scans. Aurora's FTP server is known to stall
		// when data channels are opened back to back.
		time.Sleep(300 * time.Millisecond)
	}
}

// scanXboxIndexTitle re-reads one title from the console and stores the
// result. Returns false when the console was busy or unreachable, which means
// the work should be retried rather than recorded as empty.
func (d *Deps) scanXboxIndexTitle(work xboxIndexWork) bool {
	if d.App == nil || d.FTP == nil || d.Pipeline == nil {
		return false
	}
	// Readiness probe: if every way into the console is held (a transfer on
	// xbdm and something else on FTP), do not queue behind it. The scan
	// itself waits for a session, so checking first is what keeps a scan
	// from parking on a multi-minute upload.
	probe, err := d.FTP.Broker.Open(work.IP, xboxfs.Background, xboxIndexProbeWait)
	if err != nil {
		return false
	}
	probe.Close()

	contentSvc := &content.Service{App: d.App, FTP: d.FTP, Torrent: d.Pipeline.Torrent}
	report, err := contentSvc.ScanInstalledContent(work.IP, work.Drive, work.TitleID)
	if err != nil || report == nil {
		d.App.Logf("XBOX INDEX: scan failed for %s on %s: %v", work.TitleID, work.Drive, err)
		return false
	}
	entry := xboxIndexEntry{
		IP:        work.IP,
		Drive:     work.Drive,
		TitleID:   work.TitleID,
		ScannedAt: time.Now().Unix(),
		Report:    report,
	}
	if err := d.writeXboxIndexEntry(entry); err != nil {
		d.App.Logf("XBOX INDEX: could not store %s: %v", work.TitleID, err)
		return true // The scan worked; only the cache write failed.
	}
	d.App.Logf("XBOX INDEX: confirmed %s on %s (%d DLC, %d updates)",
		work.TitleID, work.Drive, len(report.DLCs), len(report.TitleUpdates))
	return true
}

// InstallXboxIndexHooks wires the index into transfer completion so the stored
// view is re-confirmed against the console after anything is written to it.
func (d *Deps) InstallXboxIndexHooks() {
	app.AddWebUIFTPCompleteHook(func(_, titleID, xboxIP string) {
		if titleID == "" || xboxIP == "" {
			return
		}
		drive := d.App.DefaultXboxDrive
		if drive == "" {
			drive = "Hdd1:"
		}
		// A short delay lets the console settle after the transfer closes
		// before we read the directory back.
		d.enqueueXboxIndexScan(xboxIP, drive, titleID, 5*time.Second)
	})
}

type xboxIndexResponse struct {
	OK         bool                           `json:"ok"`
	TitleID    string                         `json:"title_id"`
	Drive      string                         `json:"drive"`
	Report     *models.InstalledContentReport `json:"report,omitempty"`
	ScannedAt  int64                          `json:"scanned_at,omitempty"`
	AgeSeconds int64                          `json:"age_seconds"`
	Known      bool                           `json:"known"`    // we have scanned this title before
	Stale      bool                           `json:"stale"`    // older than max_age
	Queued     bool                           `json:"queued"`   // a refresh is waiting on the console
	Scanning   bool                           `json:"scanning"` // a refresh is running now
}

// GET /webui/xbox/content?ip=&drive=&title_id=&max_age=<seconds>&refresh=1
//
// Always answers from the index and never waits on FTP, so the DLC and
// updates panel opens at the same speed during a transfer as it does idle. A
// stale or missing entry queues a background scan and says so.
func (d *Deps) handleWebUIXboxContent(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method != stdhttp.MethodGet {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "GET required")
		return
	}
	if d.App == nil || d.App.ToolsDir == "" {
		jsonError(w, 500, "server data folder is not configured")
		return
	}
	query := r.URL.Query()
	ip := strings.TrimSpace(query.Get("ip"))
	titleID := normalizeTitleID(query.Get("title_id"))
	drive := normalizeXboxDrive(query.Get("drive"))
	if net.ParseIP(ip) == nil || !validTitleID(titleID) {
		jsonError(w, stdhttp.StatusBadRequest, "valid ip and 8-character title_id required")
		return
	}
	maxAge := xboxIndexDefaultMaxAge
	if raw := query.Get("max_age"); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
			maxAge = time.Duration(seconds) * time.Second
		}
	}

	entry, known := d.readXboxIndexEntry(ip, drive, titleID)
	response := xboxIndexResponse{OK: true, TitleID: titleID, Drive: drive, Known: known}
	if known {
		age := time.Since(time.Unix(entry.ScannedAt, 0))
		response.Report = entry.Report
		response.ScannedAt = entry.ScannedAt
		response.AgeSeconds = int64(age.Seconds())
		response.Stale = age > maxAge
	}

	if !known || response.Stale || query.Get("refresh") == "1" {
		d.enqueueXboxIndexScan(ip, drive, titleID, 0)
	}
	work := xboxIndexWork{IP: ip, Drive: drive, TitleID: titleID}
	response.Queued, response.Scanning = xboxIndexQueueState(work)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

type xboxDiscoverResponse struct {
	OK       bool                    `json:"ok"`
	Manifest *models.ContentManifest `json:"manifest,omitempty"`
	Index    xboxIndexResponse       `json:"index"`
}

// GET /webui/xbox/discover?ip=&drive=&title_id=&game_name=&max_age=&refresh=1
//
// The DLC and updates panel in one call: what is installed comes from the
// index, what is available comes from the catalog. Neither half touches the
// console's FTP lock, so the panel opens during a transfer - which is also
// when someone is most likely to be queueing the next thing.
func (d *Deps) handleWebUIXboxDiscover(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method != stdhttp.MethodGet {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "GET required")
		return
	}
	if d.App == nil || d.App.ToolsDir == "" || d.Pipeline == nil {
		jsonError(w, 500, "server is not fully configured")
		return
	}
	query := r.URL.Query()
	ip := strings.TrimSpace(query.Get("ip"))
	titleID := normalizeTitleID(query.Get("title_id"))
	gameName := strings.TrimSpace(query.Get("game_name"))
	drive := normalizeXboxDrive(query.Get("drive"))
	if net.ParseIP(ip) == nil || !validTitleID(titleID) {
		jsonError(w, stdhttp.StatusBadRequest, "valid ip and 8-character title_id required")
		return
	}
	maxAge := xboxIndexDefaultMaxAge
	if raw := query.Get("max_age"); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
			maxAge = time.Duration(seconds) * time.Second
		}
	}

	entry, known := d.readXboxIndexEntry(ip, drive, titleID)
	index := xboxIndexResponse{OK: true, TitleID: titleID, Drive: drive, Known: known}
	var installed *models.InstalledContentReport
	if known {
		age := time.Since(time.Unix(entry.ScannedAt, 0))
		installed = entry.Report
		index.ScannedAt = entry.ScannedAt
		index.AgeSeconds = int64(age.Seconds())
		index.Stale = age > maxAge
	}
	if !known || index.Stale || query.Get("refresh") == "1" {
		d.enqueueXboxIndexScan(ip, drive, titleID, 0)
	}
	index.Queued, index.Scanning = xboxIndexQueueState(xboxIndexWork{IP: ip, Drive: drive, TitleID: titleID})

	contentSvc := &content.Service{App: d.App, FTP: d.FTP, Torrent: d.Pipeline.Torrent}
	manifest, err := contentSvc.DiscoverDLCWithInstalled(titleID, gameName, installed)
	if err != nil {
		// The catalog is a network lookup and can fail on its own. What is
		// installed is still worth showing, so answer with that rather than
		// failing the whole panel.
		d.App.Logf("XBOX DISCOVER: catalog lookup failed for %s: %v", titleID, err)
		manifest = &models.ContentManifest{TitleID: titleID, GameName: gameName}
		if installed != nil {
			manifest.DLCs = installed.DLCs
			manifest.TitleUpdates = installed.TitleUpdates
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(xboxDiscoverResponse{OK: true, Manifest: manifest, Index: index})
}

// POST /webui/xbox/content/refresh  { "ip": "...", "drive": "...", "title_ids": ["4D5307E6", ...] }
//
// Queues a re-confirmation of one title or of a whole library. Returns
// immediately: the work is done by the background worker, which waits for the
// console to be free rather than competing with a transfer.
func (d *Deps) handleWebUIXboxContentRefresh(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if r.Method != stdhttp.MethodPost {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "POST required")
		return
	}
	if d.App == nil || d.App.ToolsDir == "" {
		jsonError(w, 500, "server data folder is not configured")
		return
	}
	var req struct {
		IP       string   `json:"ip"`
		Drive    string   `json:"drive"`
		TitleID  string   `json:"title_id"`
		TitleIDs []string `json:"title_ids"`
	}
	if err := json.NewDecoder(stdhttp.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		jsonError(w, stdhttp.StatusBadRequest, "invalid request body")
		return
	}
	if net.ParseIP(req.IP) == nil {
		jsonError(w, stdhttp.StatusBadRequest, "valid ip required")
		return
	}
	drive := normalizeXboxDrive(req.Drive)

	wanted := req.TitleIDs
	if req.TitleID != "" {
		wanted = append(wanted, req.TitleID)
	}
	queued := 0
	seen := map[string]bool{}
	for _, raw := range wanted {
		titleID := normalizeTitleID(raw)
		if !validTitleID(titleID) || seen[titleID] {
			continue
		}
		seen[titleID] = true
		// Stagger a bulk refresh so a whole library does not arrive as one
		// burst of data-channel opens.
		d.enqueueXboxIndexScan(req.IP, drive, titleID, time.Duration(queued)*500*time.Millisecond)
		queued++
	}
	if queued == 0 {
		jsonError(w, stdhttp.StatusBadRequest, "no valid title_id values supplied")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "queued": queued, "drive": drive})
}
