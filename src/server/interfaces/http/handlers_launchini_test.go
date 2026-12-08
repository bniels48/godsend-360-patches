package http

import (
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"godsend/app"
	"godsend/infrastructure/xboxfs"
	"godsend/infrastructure/xboxfs/xboxfstest"
	"godsend/services/launchini"
)

func launchINIDeps(t *testing.T, mem *xboxfstest.Mem) *Deps {
	t.Helper()
	return &Deps{
		App: &app.App{ToolsDir: t.TempDir()},
		LaunchINI: &launchini.Service{Open: func(string) (xboxfs.FS, error) {
			return mem.Session("xbdm"), nil
		}},
	}
}

func launchINICall(t *testing.T, h stdhttp.HandlerFunc, method, url, body string) (int, map[string]interface{}) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestLaunchINIHandlersRoundTrip(t *testing.T) {
	mem := xboxfstest.New("Hdd1")
	mem.Put("/Hdd1/launch.ini", []byte("\xef\xbb\xbf[Plugins]\r\nliveblock = true\r\n"))
	d := launchINIDeps(t, mem)

	if code, _ := launchINICall(t, d.handleLaunchINIList, "GET", "/launchini/list", ""); code != 400 {
		t.Fatalf("list without ip = %d", code)
	}
	code, out := launchINICall(t, d.handleLaunchINISave, "POST", "/launchini/save",
		`{"ip":"1.2.3.4","name":"Kids_Mode.ini","content":"liveblock = true"}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("save = %d %v", code, out)
	}
	if code, _ = launchINICall(t, d.handleLaunchINISave, "POST", "/launchini/save",
		`{"ip":"1.2.3.4","name":"Kids_Mode.ini","content":"liveblock = false"}`); code != 409 {
		t.Fatalf("duplicate save = %d, want 409", code)
	}
	if code, _ = launchINICall(t, d.handleLaunchINISave, "POST", "/launchini/save",
		`{"ip":"1.2.3.4","name":"../x.ini","content":"a = 1"}`); code != 400 {
		t.Fatalf("bad name = %d, want 400", code)
	}

	code, out = launchINICall(t, d.handleLaunchINIApply, "POST", "/launchini/apply", `{"ip":"1.2.3.4","name":"Kids_Mode.ini"}`)
	if code != 200 || out["applied"] != "Kids_Mode.ini" {
		t.Fatalf("apply = %d %v", code, out)
	}
	code, out = launchINICall(t, d.handleLaunchINIList, "GET", "/launchini/list?ip=1.2.3.4", "")
	if code != 200 || out["applied"] != "Kids_Mode.ini" || out["folder_exists"] != true {
		t.Fatalf("list = %d %v", code, out)
	}
	code, out = launchINICall(t, d.handleLaunchINIFile, "GET", "/launchini/file?ip=1.2.3.4", "")
	if code != 200 || !strings.Contains(out["content"].(string), "godsend-profile: Kids_Mode.ini") {
		t.Fatalf("live file = %d %v", code, out)
	}
	if code, _ = launchINICall(t, d.handleLaunchINIFile, "GET", "/launchini/file?ip=1.2.3.4&name=Nope.ini", ""); code != 404 {
		t.Fatalf("missing file = %d, want 404", code)
	}
	if code, _ = launchINICall(t, d.handleLaunchINIDelete, "POST", "/launchini/delete", `{"ip":"1.2.3.4","name":"Kids_Mode.ini"}`); code != 200 {
		t.Fatalf("delete = %d", code)
	}
	if code, _ = launchINICall(t, d.handleLaunchINIDelete, "POST", "/launchini/delete", `{"ip":"1.2.3.4","name":"Kids_Mode.ini"}`); code != 404 {
		t.Fatalf("second delete = %d, want 404", code)
	}
	if code, _ = launchINICall(t, d.handleLaunchINIApply, "GET", "/launchini/apply", ""); code != 405 {
		t.Fatalf("GET apply = %d, want 405", code)
	}
}
