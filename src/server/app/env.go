// env.go - settings read from the environment: IA credentials, Debrid, MCP; archive.org request headers.
package app

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// MCPEnabledFromEnv reports whether the MCP bridge should be served. It is on by
// default; only GODSEND_MCP_ENABLED=0/false/off/no turns it off.
func MCPEnabledFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GODSEND_MCP_ENABLED"))) {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// LoadIAAuthFromEnv reads optional Internet Archive credentials and download settings.
func (a *App) LoadIAAuthFromEnv() {
	v := strings.TrimSpace(os.Getenv("GODSEND_IA_COOKIE"))
	if len(v) > 7 && strings.EqualFold(v[:7], "cookie:") {
		v = strings.TrimSpace(v[7:])
	}
	v = strings.ReplaceAll(strings.ReplaceAll(v, "\r", ""), "\n", "")
	a.IACookieHeader = strings.TrimSpace(v)

	aa := strings.TrimSpace(os.Getenv("GODSEND_IA_AUTHORIZATION"))
	if len(aa) > 14 && strings.EqualFold(aa[:14], "authorization:") {
		aa = strings.TrimSpace(aa[14:])
	}
	a.IAAuthorizationHeader = strings.TrimSpace(aa)

	a.IADownloadMaxParallel = IAParallelMaxDefault
	if v := strings.TrimSpace(os.Getenv("GODSEND_IA_MAX_CONNECTIONS")); v != "" {
		if c, err := strconv.Atoi(v); err == nil {
			a.IADownloadMaxParallel = ClampIAParallel(c)
		}
	} else if v := strings.TrimSpace(os.Getenv("GODSEND_IA_CONCURRENCY")); v != "" {
		if c, err := strconv.Atoi(v); err == nil {
			a.IADownloadMaxParallel = ClampIAParallel(c)
		}
	}

	// Shared IA HTTP client: forwards auth headers across redirects.
	a.IAHTTPClient = &http.Client{
		Timeout: 0,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			if len(via) > 0 {
				for key, vals := range via[0].Header {
					if _, set := req.Header[key]; !set {
						req.Header[key] = vals
					}
				}
			}
			return nil
		},
	}

	if a.IACookieHeader != "" {
		a.Logf("[INFO] Internet Archive: Cookie header set (%d chars)", len(a.IACookieHeader))
	}
	if a.IAAuthorizationHeader != "" {
		a.Logf("[INFO] Internet Archive: Authorization header set (%d chars)", len(a.IAAuthorizationHeader))
	}
	a.Logf("[INFO] Internet Archive: chunked HTTP downloads (max %d parallel range requests)", a.IADownloadMaxParallel)
}

// LoadDebridFromEnv reads optional Real-Debrid / TorBox credentials. Only the
// selected provider's key is used; downloads fall back to the native torrent/IA
// source whenever Debrid is unset, unconfigured, or not ready in time.
func (a *App) LoadDebridFromEnv() {
	a.DebridProvider = strings.ToLower(strings.TrimSpace(os.Getenv("GODSEND_DEBRID_PROVIDER")))
	a.RealDebridKey = strings.TrimSpace(os.Getenv("GODSEND_REALDEBRID_KEY"))
	a.TorBoxKey = strings.TrimSpace(os.Getenv("GODSEND_TORBOX_KEY"))
	switch a.DebridProvider {
	case "realdebrid":
		if a.RealDebridKey != "" {
			a.Logf("[INFO] Debrid: Real-Debrid active (key %d chars) - torrents accelerated", len(a.RealDebridKey))
		} else {
			a.Logf("[WARN] Debrid: provider is real-debrid but no key set - using native downloads")
		}
	case "torbox":
		if a.TorBoxKey != "" {
			a.Logf("[INFO] Debrid: TorBox active (key %d chars) - torrents + IA accelerated", len(a.TorBoxKey))
		} else {
			a.Logf("[WARN] Debrid: provider is torbox but no key set - using native downloads")
		}
	}
}

// ApplyArchiveOrgHeaders adds session/auth headers for archive.org HTTP requests.
// The IA session Cookie / Authorization are ONLY attached to archive.org hosts so
// they never leak to a Debrid CDN or other third party when the chunked downloader
// is reused for non-IA URLs. The generic User-Agent is always safe to set.
func (a *App) ApplyArchiveOrgHeaders(req *http.Request) {
	// Label-suffix match so the IA Cookie/Authorization can't leak to a lookalike
	// host (e.g. evilarchive.org or archive.org.attacker.com).
	if req.URL != nil && isArchiveOrgHost(req.URL.Host) {
		if a.IACookieHeader != "" {
			req.Header.Set("Cookie", a.IACookieHeader)
		}
		if a.IAAuthorizationHeader != "" {
			req.Header.Set("Authorization", a.IAAuthorizationHeader)
		}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
}

func isArchiveOrgHost(host string) bool {
	// strip port
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	return host == "archive.org" || strings.HasSuffix(host, ".archive.org")
}
