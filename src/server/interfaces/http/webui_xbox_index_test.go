package http

import (
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"godsend/app"
	"godsend/models"
)

// quietXboxIndexQueue clears the queue and claims the worker slot, so tests
// exercise queue bookkeeping without spawning a worker that would try to
// reach a console that is not there.
func quietXboxIndexQueue(t *testing.T) {
	t.Helper()
	xboxIndexQueue.Lock()
	xboxIndexQueue.pending = map[xboxIndexWork]time.Time{}
	xboxIndexQueue.scanning = map[xboxIndexWork]bool{}
	xboxIndexQueue.started = true
	xboxIndexQueue.Unlock()
	t.Cleanup(func() {
		xboxIndexQueue.Lock()
		xboxIndexQueue.pending = map[xboxIndexWork]time.Time{}
		xboxIndexQueue.scanning = map[xboxIndexWork]bool{}
		xboxIndexQueue.started = false
		xboxIndexQueue.Unlock()
	})
}

func newXboxIndexDeps(t *testing.T) *Deps {
	t.Helper()
	return &Deps{App: &app.App{ToolsDir: t.TempDir()}}
}

func sampleReport(titleID string) *models.InstalledContentReport {
	return &models.InstalledContentReport{
		TitleID:      titleID,
		DLCs:         []models.ContentItem{{TitleID: titleID, ContentType: "00000002", DisplayName: "Some DLC", FileName: "dlc01"}},
		TitleUpdates: []models.ContentItem{{TitleID: titleID, ContentType: "000b0000", DisplayName: "Title Update v1", FileName: "tu01", Active: true}},
	}
}

func TestNormalizeXboxDrive(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "Hdd1:"},
		{"Hdd1", "Hdd1:"},
		{"Hdd1:", "Hdd1:"},
		{" Usb0 ", "Usb0:"},
	}
	for _, testCase := range cases {
		if got := normalizeXboxDrive(testCase.in); got != testCase.want {
			t.Errorf("normalizeXboxDrive(%q) = %q, want %q", testCase.in, got, testCase.want)
		}
	}
}

func TestValidTitleID(t *testing.T) {
	valid := []string{"4D5307E6", "44500807", "00000000", "FFFFFFFF"}
	for _, id := range valid {
		if !validTitleID(id) {
			t.Errorf("validTitleID(%q) = false, want true", id)
		}
	}
	invalid := []string{"", "4D5307E", "4D5307E66", "4d5307e6", "GGGGGGGG", "4D53 7E6", "../../etc"}
	for _, id := range invalid {
		if validTitleID(id) {
			t.Errorf("validTitleID(%q) = true, want false", id)
		}
	}
}

// Each console, drive and title needs its own file, or a scan of one drive
// would overwrite another's results.
func TestXboxIndexFileNameSeparatesScope(t *testing.T) {
	base := xboxIndexFileName("192.0.2.10", "Hdd1:", "4D5307E6")
	for _, other := range []struct{ ip, drive, title string }{
		{"192.0.2.11", "Hdd1:", "4D5307E6"},
		{"192.0.2.10", "Usb0:", "4D5307E6"},
		{"192.0.2.10", "Hdd1:", "44500807"},
	} {
		if xboxIndexFileName(other.ip, other.drive, other.title) == base {
			t.Errorf("%v collided with the base scope", other)
		}
	}
	// Drive spellings that mean the same drive must share a file.
	if xboxIndexFileName("192.0.2.10", "Hdd1", "4D5307E6") != base {
		t.Error("Hdd1 and Hdd1: must share one entry")
	}
	if xboxIndexFileName("192.0.2.10", "Hdd1:", "4d5307e6") != base {
		t.Error("title id case must not create a second entry")
	}
}

func TestXboxIndexRoundTrip(t *testing.T) {
	deps := newXboxIndexDeps(t)
	entry := xboxIndexEntry{
		IP: "192.0.2.10", Drive: "Hdd1:", TitleID: "4D5307E6",
		ScannedAt: time.Now().Unix(), Report: sampleReport("4D5307E6"),
	}
	if err := deps.writeXboxIndexEntry(entry); err != nil {
		t.Fatalf("writeXboxIndexEntry: %v", err)
	}
	got, ok := deps.readXboxIndexEntry("192.0.2.10", "Hdd1", "4d5307e6")
	if !ok {
		t.Fatal("expected to read the entry back under an equivalent spelling")
	}
	if got.Report == nil || len(got.Report.DLCs) != 1 || len(got.Report.TitleUpdates) != 1 {
		t.Fatalf("report did not round-trip: %#v", got.Report)
	}
	if got.Report.TitleUpdates[0].FileName != "tu01" {
		t.Errorf("title update file name = %q, want tu01", got.Report.TitleUpdates[0].FileName)
	}
}

// The whole point: a read is answered from the index with no FTP. FTPMgr and
// FTP are nil here, so any attempt to reach the console would panic.
func TestXboxContentServesIndexWithoutFTP(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)
	if err := deps.writeXboxIndexEntry(xboxIndexEntry{
		IP: "192.0.2.10", Drive: "Hdd1:", TitleID: "4D5307E6",
		ScannedAt: time.Now().Unix(), Report: sampleReport("4D5307E6"),
	}); err != nil {
		t.Fatalf("seed index: %v", err)
	}

	recorder := httptest.NewRecorder()
	deps.handleWebUIXboxContent(recorder, httptest.NewRequest(stdhttp.MethodGet,
		"/webui/xbox/content?ip=192.0.2.10&drive=Hdd1:&title_id=4D5307E6&max_age=3600", nil))

	if recorder.Code != stdhttp.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var response xboxIndexResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !response.OK || !response.Known || response.Stale {
		t.Fatalf("expected a fresh known entry, got %#v", response)
	}
	if response.Report == nil || len(response.Report.TitleUpdates) != 1 {
		t.Fatal("expected the stored report to be served")
	}
	// A fresh read must not queue work.
	if queued, _ := xboxIndexQueueState(xboxIndexWork{IP: "192.0.2.10", Drive: "Hdd1:", TitleID: "4D5307E6"}); queued {
		t.Error("a fresh entry should not have queued a rescan")
	}
}

// An unknown title answers immediately and queues the scan rather than
// blocking the request on the console.
func TestXboxContentQueuesUnknownTitle(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)

	recorder := httptest.NewRecorder()
	deps.handleWebUIXboxContent(recorder, httptest.NewRequest(stdhttp.MethodGet,
		"/webui/xbox/content?ip=192.0.2.10&drive=Hdd1:&title_id=4D5307E6", nil))

	var response xboxIndexResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !response.OK || response.Known {
		t.Fatalf("expected ok and not-known, got %#v", response)
	}
	if !response.Queued {
		t.Error("an unknown title must queue a scan")
	}
}

// A stale entry is still served, and a refresh is queued behind it.
func TestXboxContentServesStaleAndQueues(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)
	if err := deps.writeXboxIndexEntry(xboxIndexEntry{
		IP: "192.0.2.10", Drive: "Hdd1:", TitleID: "4D5307E6",
		ScannedAt: time.Now().Add(-2 * time.Hour).Unix(), Report: sampleReport("4D5307E6"),
	}); err != nil {
		t.Fatalf("seed index: %v", err)
	}

	recorder := httptest.NewRecorder()
	deps.handleWebUIXboxContent(recorder, httptest.NewRequest(stdhttp.MethodGet,
		"/webui/xbox/content?ip=192.0.2.10&drive=Hdd1:&title_id=4D5307E6&max_age=60", nil))

	var response xboxIndexResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !response.Known || !response.Stale || response.Report == nil {
		t.Fatalf("stale data must still be served, got %#v", response)
	}
	if !response.Queued {
		t.Error("a stale entry must queue a refresh")
	}
}

func TestXboxContentRejectsBadInput(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)
	cases := []struct{ name, query string }{
		{"no ip", "title_id=4D5307E6"},
		{"bad ip", "ip=nope&title_id=4D5307E6"},
		{"no title", "ip=192.0.2.10"},
		{"short title", "ip=192.0.2.10&title_id=4D53"},
		{"traversal title", "ip=192.0.2.10&title_id=../../et"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			deps.handleWebUIXboxContent(recorder, httptest.NewRequest(stdhttp.MethodGet, "/webui/xbox/content?"+testCase.query, nil))
			if recorder.Code != stdhttp.StatusBadRequest {
				t.Errorf("status %d, want 400", recorder.Code)
			}
		})
	}
}

// Queueing the same title twice is one unit of work, so a burst of uploads
// for one game does not mean a burst of scans.
func TestEnqueueXboxIndexScanCoalesces(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)

	deps.enqueueXboxIndexScan("192.0.2.10", "Hdd1:", "4D5307E6", 0)
	deps.enqueueXboxIndexScan("192.0.2.10", "Hdd1", "4d5307e6", 0)
	deps.enqueueXboxIndexScan("192.0.2.10", "Hdd1:", "44500807", 0)

	xboxIndexQueue.Lock()
	pending := len(xboxIndexQueue.pending)
	xboxIndexQueue.Unlock()
	if pending != 2 {
		t.Errorf("pending = %d, want 2 (the duplicate should collapse)", pending)
	}
}

func TestEnqueueXboxIndexScanIgnoresGarbage(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)

	deps.enqueueXboxIndexScan("not-an-ip", "Hdd1:", "4D5307E6", 0)
	deps.enqueueXboxIndexScan("192.0.2.10", "Hdd1:", "nope", 0)

	xboxIndexQueue.Lock()
	pending := len(xboxIndexQueue.pending)
	xboxIndexQueue.Unlock()
	if pending != 0 {
		t.Errorf("pending = %d, want 0", pending)
	}
}

// Work with a future due time must not be handed out yet; that is what makes
// the retry backoff real rather than a busy loop.
func TestTakeXboxIndexWorkRespectsDueTime(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)

	deps.enqueueXboxIndexScan("192.0.2.10", "Hdd1:", "4D5307E6", time.Hour)
	if _, ok := takeXboxIndexWork(); ok {
		t.Fatal("work due in an hour must not be taken now")
	}

	deps.enqueueXboxIndexScan("192.0.2.10", "Hdd1:", "44500807", 0)
	work, ok := takeXboxIndexWork()
	if !ok {
		t.Fatal("due work should be available")
	}
	if work.TitleID != "44500807" {
		t.Errorf("took %s, want the due item 44500807", work.TitleID)
	}
	finishXboxIndexWork(work)
}

func TestXboxContentRefreshQueuesLibrary(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)

	body := `{"ip":"192.0.2.10","drive":"Hdd1:","title_ids":["4D5307E6","44500807","4D5307E6","bogus"]}`
	recorder := httptest.NewRecorder()
	deps.handleWebUIXboxContentRefresh(recorder, httptest.NewRequest(stdhttp.MethodPost, "/webui/xbox/content/refresh", strings.NewReader(body)))

	if recorder.Code != stdhttp.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		OK     bool `json:"ok"`
		Queued int  `json:"queued"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !response.OK || response.Queued != 2 {
		t.Errorf("queued = %d, want 2 (duplicate and invalid dropped)", response.Queued)
	}
}

func TestXboxContentRefreshRejectsEmpty(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := newXboxIndexDeps(t)
	recorder := httptest.NewRecorder()
	deps.handleWebUIXboxContentRefresh(recorder, httptest.NewRequest(stdhttp.MethodPost,
		"/webui/xbox/content/refresh", strings.NewReader(`{"ip":"192.0.2.10","title_ids":[]}`)))
	if recorder.Code != stdhttp.StatusBadRequest {
		t.Errorf("status %d, want 400", recorder.Code)
	}
}

// Same crash class as the settings endpoint: a Deps with no App must answer,
// not panic.
func TestXboxIndexHandlersSurviveMissingApp(t *testing.T) {
	quietXboxIndexQueue(t)
	deps := &Deps{}
	recorder := httptest.NewRecorder()
	deps.handleWebUIXboxContent(recorder, httptest.NewRequest(stdhttp.MethodGet,
		"/webui/xbox/content?ip=192.0.2.10&title_id=4D5307E6", nil))
	if recorder.Code != stdhttp.StatusInternalServerError {
		t.Errorf("content status %d, want 500", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	deps.handleWebUIXboxContentRefresh(recorder, httptest.NewRequest(stdhttp.MethodPost,
		"/webui/xbox/content/refresh", strings.NewReader(`{"ip":"192.0.2.10","title_ids":["4D5307E6"]}`)))
	if recorder.Code != stdhttp.StatusInternalServerError {
		t.Errorf("refresh status %d, want 500", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	deps.handleWebUIXboxDiscover(recorder, httptest.NewRequest(stdhttp.MethodGet,
		"/webui/xbox/discover?ip=192.0.2.10&title_id=4D5307E6", nil))
	if recorder.Code != stdhttp.StatusInternalServerError {
		t.Errorf("discover status %d, want 500", recorder.Code)
	}
}

// A scan cannot run without the FTP service, and must report failure so the
// work is retried rather than recorded as an empty result.
func TestScanXboxIndexTitleNeedsServices(t *testing.T) {
	deps := newXboxIndexDeps(t)
	if deps.scanXboxIndexTitle(xboxIndexWork{IP: "192.0.2.10", Drive: "Hdd1:", TitleID: "4D5307E6"}) {
		t.Error("scan without an FTP service must report failure, not success")
	}
	if _, ok := deps.readXboxIndexEntry("192.0.2.10", "Hdd1:", "4D5307E6"); ok {
		t.Error("a failed scan must not write an empty entry over good data")
	}
}
