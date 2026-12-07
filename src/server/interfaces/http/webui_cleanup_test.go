package http

import (
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"godsend/app"
	"godsend/infrastructure/transfer"
	"godsend/models"
)

func newCleanupDeps(t *testing.T) *Deps {
	t.Helper()
	t.Setenv("GODSEND_RETAIN_GB", "")
	completedAt.Range(func(k, _ interface{}) bool { completedAt.Delete(k); return true })
	d := &Deps{App: &app.App{ToolsDir: t.TempDir()}, FTP: &transfer.Service{}}
	d.FTP.App = d.App
	return d
}

func finishJob(d *Deps, game string, ago time.Duration, state string) {
	d.App.JobQueue.Store(game, models.GameStatus{State: state, Message: "FTP Transfer Complete!"})
	completedAt.Store(game, time.Now().Add(-ago))
}

func queued(d *Deps, game string) bool {
	_, ok := d.App.JobQueue.Load(game)
	return ok
}

// Never set must mean never delete - a zero value here would wipe everything.
func TestCleanupDefaultsToNever(t *testing.T) {
	d := newCleanupDeps(t)
	if got := d.readWebUISettings().cleanupMinutes(); got != -1 {
		t.Fatalf("unset delay = %d, want -1", got)
	}
	finishJob(d, "Old Game", 48*time.Hour, "Ready")
	d.sweepFinishedJobs(time.Now())
	if !queued(d, "Old Game") {
		t.Error("with no setting, nothing should be removed")
	}
}

func TestCleanupSettingValidation(t *testing.T) {
	d := newCleanupDeps(t)
	for body, want := range map[string]int{
		`{"completed_cleanup_minutes":-2}`:     400,
		`{"completed_cleanup_minutes":525601}`: 400,
		`{"completed_cleanup_minutes":-1}`:     200,
		`{"completed_cleanup_minutes":0}`:      200,
		`{"completed_cleanup_minutes":30}`:     200,
	} {
		rec := httptest.NewRecorder()
		d.handleWebUISettings(rec, httptest.NewRequest(stdhttp.MethodPost, "/webui/settings", strings.NewReader(body)))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", body, rec.Code, want)
		}
	}
	if !strings.Contains(postSettings(t, d, `{"completed_cleanup_minutes":0}`).Body.String(), `"completed_cleanup_minutes":0`) {
		t.Error("an explicit 0 must persist as 0, not be dropped as unset")
	}
}

func TestCleanupRemovesOnlyExpiredFinishedJobs(t *testing.T) {
	d := newCleanupDeps(t)
	postSettings(t, d, `{"completed_cleanup_minutes":5}`)
	finishJob(d, "Expired", 10*time.Minute, "Ready")
	finishJob(d, "Recent", 1*time.Minute, "Ready")
	finishJob(d, "Queued Again", 10*time.Minute, "Processing")

	d.sweepFinishedJobs(time.Now())

	if queued(d, "Expired") {
		t.Error("a job past the delay should be removed")
	}
	if !queued(d, "Recent") {
		t.Error("a job inside the delay should stay")
	}
	if !queued(d, "Queued Again") {
		t.Error("a job that is running again must never be removed")
	}
}

// Removing the row also deletes the files kept for Retry upload.
func TestCleanupDeletesKeptFiles(t *testing.T) {
	d := newCleanupDeps(t)
	src := d.App.ToolsDir + "/Temp/x"
	os.MkdirAll(src, 0755)
	os.WriteFile(src+"/f", []byte("data"), 0644)
	d.FTP.CompleteTransfer(transfer.PendingFTPJob{GameName: "Kept", Type: "content", SourceDir: src})
	if _, ok := d.FTP.LoadCompletedUpload("Kept"); !ok {
		t.Fatal("precondition: upload should be kept")
	}
	d.removeFinishedJob("Kept")
	if _, ok := d.FTP.LoadCompletedUpload("Kept"); ok {
		t.Error("kept files should be deleted with the row")
	}
}
