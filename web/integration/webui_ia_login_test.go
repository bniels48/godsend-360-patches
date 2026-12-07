package http

import (
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fakeIA(t *testing.T, reply string) {
	t.Helper()
	var gotEmail, gotPassword string
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		r.ParseForm()
		gotEmail, gotPassword = r.PostForm.Get("email"), r.PostForm.Get("password")
		w.Write([]byte(reply))
	}))
	old := iaLoginURL
	iaLoginURL = server.URL
	t.Cleanup(func() { iaLoginURL = old; server.Close() })
	_ = gotEmail
	_ = gotPassword
}

func TestIAFetchCredentialsBuildsCookieAndAuthorization(t *testing.T) {
	fakeIA(t, `{"success":true,"values":{"cookies":{"logged-in-user":"me%40x.com","logged-in-sig":"abc123"},"s3":{"access":"AK","secret":"SK"}}}`)
	cookie, auth, err := iaFetchCredentials("me@x.com", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if cookie != "logged-in-sig=abc123; logged-in-user=me%40x.com" || auth != "LOW AK:SK" {
		t.Fatalf("cookie=%q auth=%q", cookie, auth)
	}
}

func TestIAFetchCredentialsFailures(t *testing.T) {
	fakeIA(t, `{"success":false,"values":{"reason":"account_bad_password"}}`)
	if _, _, err := iaFetchCredentials("me@x.com", "bad"); err == nil || !strings.Contains(err.Error(), "rejected that password") {
		t.Fatalf("err = %v", err)
	}
	fakeIA(t, `{"success":true,"values":{}}`)
	if _, _, err := iaFetchCredentials("me@x.com", "pw"); err == nil {
		t.Fatal("empty credentials should be an error")
	}
	fakeIA(t, `<html>`)
	if _, _, err := iaFetchCredentials("me@x.com", "pw"); err == nil {
		t.Fatal("garbage reply should be an error")
	}
}

func TestIALoginHandlerValidatesAndNeverEchoesPassword(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Deps{}).handleWebUIIALogin(rec, httptest.NewRequest("POST", "/webui/ia/login", strings.NewReader(`{"email":"","password":""}`)))
	if rec.Code != stdhttp.StatusBadRequest {
		t.Fatalf("code = %d", rec.Code)
	}
	fakeIA(t, `{"success":false,"values":{"reason":"account_not_found"}}`)
	rec = httptest.NewRecorder()
	(&Deps{}).handleWebUIIALogin(rec, httptest.NewRequest("POST", "/webui/ia/login", strings.NewReader(`{"email":"a@b.c","password":"hunter2"}`)))
	if rec.Code != stdhttp.StatusUnauthorized || strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	json.Unmarshal(rec.Body.Bytes(), &body)
	if !strings.Contains(rec.Body.String(), "no account") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}
