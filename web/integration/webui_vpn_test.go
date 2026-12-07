package http

import (
	"bufio"
	"encoding/json"
	"net"
	stdhttp "net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// fakeVPNHelper answers one connection per call with the given lines and
// reports the request it received.
func fakeVPNHelper(t *testing.T, reply []string) (string, chan map[string]any) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "vpn.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	seen := make(chan map[string]any, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadBytes('\n')
				var got map[string]any
				json.Unmarshal(line, &got)
				seen <- got
				for _, l := range reply {
					c.Write([]byte(l + "\n"))
				}
			}(conn)
		}
	}()
	return socket, seen
}

func TestVPNInfoReportsNotInstalledWhenSocketMissing(t *testing.T) {
	t.Setenv("GODSEND_VPN_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	rec := httptest.NewRecorder()
	(&Deps{}).handleWebUIVPN(rec, httptest.NewRequest("GET", "/webui/vpn", nil))
	if !strings.Contains(rec.Body.String(), `"installed":false`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestVPNInfoRelaysHelperAnswer(t *testing.T) {
	socket, seen := fakeVPNHelper(t, []string{`{"type":"result","installed":true,"username":"p1","region":"ca_toronto","regions":[]}`})
	t.Setenv("GODSEND_VPN_SOCKET", socket)
	rec := httptest.NewRecorder()
	(&Deps{}).handleWebUIVPN(rec, httptest.NewRequest("GET", "/webui/vpn", nil))
	var body map[string]any
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body["username"] != "p1" || body["type"] != nil {
		t.Fatalf("body = %v", body)
	}
	if got := <-seen; got["cmd"] != "info" {
		t.Fatalf("helper got %v", got)
	}
}

func TestVPNApplyForwardsCredentialsAndCollectsLog(t *testing.T) {
	socket, seen := fakeVPNHelper(t, []string{
		`{"type":"log","message":"Checking your PIA login"}`,
		`{"type":"result","ok":true,"region_name":"CA Toronto"}`,
	})
	t.Setenv("GODSEND_VPN_SOCKET", socket)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/webui/vpn/apply", strings.NewReader(`{"username":"p1","password":"s3cret","region":"ca_toronto"}`))
	(&Deps{}).handleWebUIVPNApply(rec, req)
	var body map[string]any
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body["ok"] != true || len(body["log"].([]any)) != 1 {
		t.Fatalf("body = %v", body)
	}
	if strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatal("password was echoed back to the browser")
	}
	got := <-seen
	if got["cmd"] != "apply" || got["password"] != "s3cret" || got["region"] != "ca_toronto" {
		t.Fatalf("helper got %v", got)
	}
}

func TestVPNApplyRejectsBadInputAndMissingHelper(t *testing.T) {
	t.Setenv("GODSEND_VPN_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	rec := httptest.NewRecorder()
	(&Deps{}).handleWebUIVPNApply(rec, httptest.NewRequest("GET", "/webui/vpn/apply", nil))
	if rec.Code != stdhttp.StatusMethodNotAllowed {
		t.Fatalf("GET code = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	(&Deps{}).handleWebUIVPNApply(rec, httptest.NewRequest("POST", "/webui/vpn/apply", strings.NewReader("nope")))
	if rec.Code != stdhttp.StatusBadRequest {
		t.Fatalf("bad JSON code = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	(&Deps{}).handleWebUIVPNApply(rec, httptest.NewRequest("POST", "/webui/vpn/apply", strings.NewReader(`{"username":"p1"}`)))
	if rec.Code != stdhttp.StatusServiceUnavailable {
		t.Fatalf("missing helper code = %d", rec.Code)
	}
}
