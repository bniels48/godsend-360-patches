package http

import (
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"godsend/app"
	"godsend/infrastructure/transfer"
)

func TestRetryUploadRejectsBadInput(t *testing.T) {
	d := &Deps{App: &app.App{ToolsDir: t.TempDir()}, FTP: &transfer.Service{}}
	d.FTP.App = d.App
	for _, body := range []string{`{}`, `{"game":""}`, `{"game":"G","ip":"nope"}`, `not json`} {
		rec := httptest.NewRecorder()
		d.handleWebUIRetryUpload(rec, httptest.NewRequest(stdhttp.MethodPost, "/webui/retry-upload", strings.NewReader(body)))
		if rec.Code != stdhttp.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	d.handleWebUIRetryUpload(rec, httptest.NewRequest(stdhttp.MethodPost, "/webui/retry-upload", strings.NewReader(`{"game":"Nothing kept"}`)))
	if rec.Code != stdhttp.StatusNotFound {
		t.Errorf("unknown game: status %d, want 404", rec.Code)
	}
}

func TestRetainedListsKeptUploadsWithoutPaths(t *testing.T) {
	t.Setenv("GODSEND_RETAIN_GB", "")
	d := &Deps{App: &app.App{ToolsDir: t.TempDir()}, FTP: &transfer.Service{}}
	d.FTP.App = d.App
	src := d.App.ToolsDir + "/Temp/x"
	if err := mkdirWithFile(src); err != nil {
		t.Fatal(err)
	}
	d.FTP.CompleteTransfer(transfer.PendingFTPJob{GameName: "Halo 3", Type: "god", SourceDir: src, TitleID: "4D5307E6"})

	rec := httptest.NewRecorder()
	d.handleWebUIRetained(rec, httptest.NewRequest(stdhttp.MethodGet, "/webui/retained", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `"game":"Halo 3"`) || !strings.Contains(body, `"title_id":"4D5307E6"`) {
		t.Errorf("kept upload not listed: %s", body)
	}
	if strings.Contains(body, d.App.ToolsDir) || strings.Contains(body, "source_dir") {
		t.Errorf("server paths leaked to the browser: %s", body)
	}
}

func mkdirWithFile(dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return os.WriteFile(dir+"/f", []byte("data"), 0644)
}
