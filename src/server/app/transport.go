package app

import (
	"os"
	"strings"
)

// XboxTransportFromEnv reports whether GODSEND_XBOX_TRANSPORT pinned the
// transport. A pinned value is never overwritten by a saved web UI setting.
func (a *App) XboxTransportFromEnv() bool {
	return strings.TrimSpace(os.Getenv("GODSEND_XBOX_TRANSPORT")) != ""
}

// XboxTransport returns how the backend reaches consoles: "auto" (xbdm for
// transfers, either protocol for reads), "ftp" (Aurora only) or "xbdm"
// (debug monitor only). infrastructure/xboxfs interprets the value.
func (a *App) XboxTransport() string {
	if v := strings.TrimSpace(os.Getenv("GODSEND_XBOX_TRANSPORT")); v != "" {
		return strings.ToLower(v)
	}
	if v, ok := a.xboxTransport.Load().(string); ok && v != "" {
		return v
	}
	return "auto"
}

// SetXboxTransport changes the transport at runtime (from the web UI).
func (a *App) SetXboxTransport(v string) {
	a.xboxTransport.Store(strings.ToLower(strings.TrimSpace(v)))
}
