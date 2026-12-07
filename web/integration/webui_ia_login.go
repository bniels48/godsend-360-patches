package http

import (
	"encoding/json"
	"fmt"
	"io"
	stdhttp "net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Sign in to the Internet Archive with an email and password.
//
// Downloads need the account's cookie and S3-style keys. Instead of asking for
// those by hand, the server exchanges the email and password for them at
// archive.org's own login endpoint (the one the official `ia configure` tool
// uses), saves the result like the manual fields did, and forgets the
// password. The password is never stored, logged or sent back to the browser.

var iaLoginURL = "https://archive.org/services/xauthn/?op=login"

type iaLoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type iaLoginResponse struct {
	Success bool `json:"success"`
	Values  struct {
		Reason  string            `json:"reason"`
		Cookies map[string]string `json:"cookies"`
		S3      struct {
			Access string `json:"access"`
			Secret string `json:"secret"`
		} `json:"s3"`
	} `json:"values"`
}

func iaLoginReason(reason string) string {
	switch reason {
	case "account_not_found":
		return "The Internet Archive has no account with that email."
	case "account_bad_password":
		return "The Internet Archive rejected that password."
	case "account_locked":
		return "That Internet Archive account is locked."
	case "":
		return "The Internet Archive refused the sign-in."
	}
	return "The Internet Archive refused the sign-in (" + reason + ")."
}

// iaFetchCredentials returns the cookie header and authorization header value.
func iaFetchCredentials(email, password string) (cookie, authorization string, err error) {
	form := url.Values{"email": {email}, "password": {password}}
	client := &stdhttp.Client{Timeout: 25 * time.Second}
	resp, err := client.PostForm(iaLoginURL, form)
	if err != nil {
		return "", "", fmt.Errorf("could not reach the Internet Archive: check the VPN and try again")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed iaLoginResponse
	if json.Unmarshal(body, &parsed) != nil {
		return "", "", fmt.Errorf("the Internet Archive sent an unexpected reply (HTTP %d)", resp.StatusCode)
	}
	if !parsed.Success {
		return "", "", fmt.Errorf("%s", iaLoginReason(parsed.Values.Reason))
	}
	names := make([]string, 0, len(parsed.Values.Cookies))
	for name := range parsed.Values.Cookies {
		names = append(names, name)
	}
	sort.Strings(names)
	var parts []string
	for _, name := range names {
		if value := parsed.Values.Cookies[name]; validIAHeaderValue(name+value, 4096) && !strings.ContainsAny(name+value, ";\r\n") {
			parts = append(parts, name+"="+value)
		}
	}
	cookie = strings.Join(parts, "; ")
	if access, secret := parsed.Values.S3.Access, parsed.Values.S3.Secret; access != "" && secret != "" {
		authorization = "LOW " + access + ":" + secret
		if !validIAHeaderValue(authorization, 1024) {
			authorization = ""
		}
	}
	if cookie == "" && authorization == "" {
		return "", "", fmt.Errorf("signed in, but the Internet Archive returned no credentials")
	}
	return cookie, authorization, nil
}

func (d *Deps) handleWebUIIALogin(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != stdhttp.MethodPost {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "POST required")
		return
	}
	var req iaLoginRequest
	if err := json.NewDecoder(stdhttp.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		jsonError(w, stdhttp.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Email = strings.TrimSpace(req.Email)
	if req.Email == "" || req.Password == "" || len(req.Email) > 254 || len(req.Password) > 256 {
		jsonError(w, stdhttp.StatusBadRequest, "Enter your Internet Archive email and password.")
		return
	}
	cookie, authorization, err := iaFetchCredentials(req.Email, req.Password)
	req.Password = ""
	if err != nil {
		jsonError(w, stdhttp.StatusUnauthorized, err.Error())
		return
	}
	settings := d.readWebUISettings()
	settings.IACookie = cookie
	settings.IAAuthorization = authorization
	if err := d.writeWebUISettings(settings); err != nil {
		jsonError(w, 500, err.Error())
		return
	}
	d.applyIAAuth(cookie, authorization)
	if d.App != nil {
		d.App.Logf("WEBUI: signed in to the Internet Archive (credentials saved)")
	}
	json.NewEncoder(w).Encode(settings.view())
}
