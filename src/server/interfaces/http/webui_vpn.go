package http

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	stdhttp "net/http"
	"os"
	"time"
)

// VPN settings panel.
//
// The web UI never touches WireGuard itself. It talks to godsend-vpn, a small
// root-owned helper installed on the container, over a Unix socket that only
// the godsend group can open. The helper logs in to Private Internet Access,
// writes a fresh /etc/wireguard/pia.conf and restarts the tunnel. This file is
// only the bridge: it forwards one JSON request and relays the answer.
//
// The PIA password passes through here exactly once, in memory. It is never
// logged, stored or returned to the browser.

const (
	defaultVPNSocket = "/run/godsend-vpn.sock"
	vpnInfoTimeout   = 40 * time.Second
	vpnApplyTimeout  = 4 * time.Minute
	vpnMaxLogLines   = 40
)

func vpnSocketPath() string {
	if p := os.Getenv("GODSEND_VPN_SOCKET"); p != "" {
		return p
	}
	return defaultVPNSocket
}

type vpnApplyRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Region   string `json:"region"`
	Force    bool   `json:"force"`
}

// vpnExchange sends one request line and returns the final "result" object
// plus any progress lines that came before it.
func vpnExchange(socket string, request map[string]any, timeout time.Duration) (map[string]any, []string, error) {
	conn, err := net.DialTimeout("unix", socket, 3*time.Second)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(timeout))
	line, err := json.Marshal(request)
	if err != nil {
		return nil, nil, err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return nil, nil, err
	}
	var logs []string
	reader := bufio.NewReaderSize(conn, 1<<20)
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 {
			var msg map[string]any
			if json.Unmarshal(raw, &msg) == nil {
				switch msg["type"] {
				case "log":
					if text, ok := msg["message"].(string); ok && len(logs) < vpnMaxLogLines {
						logs = append(logs, text)
					}
				case "result":
					return msg, logs, nil
				}
			}
		}
		if err != nil {
			return nil, logs, err
		}
	}
}

func (d *Deps) handleWebUIVPN(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != stdhttp.MethodGet {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "GET required")
		return
	}
	result, _, err := vpnExchange(vpnSocketPath(), map[string]any{"cmd": "info"}, vpnInfoTimeout)
	if err != nil || result == nil {
		// Helper not installed (or not running): the panel hides itself.
		json.NewEncoder(w).Encode(map[string]any{"installed": false})
		return
	}
	delete(result, "type")
	json.NewEncoder(w).Encode(result)
}

func (d *Deps) handleWebUIVPNApply(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != stdhttp.MethodPost {
		jsonError(w, stdhttp.StatusMethodNotAllowed, "POST required")
		return
	}
	var req vpnApplyRequest
	if err := json.NewDecoder(stdhttp.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		jsonError(w, stdhttp.StatusBadRequest, "invalid JSON body")
		return
	}
	result, logs, err := vpnExchange(vpnSocketPath(), map[string]any{
		"cmd":      "apply",
		"username": req.Username,
		"password": req.Password,
		"region":   req.Region,
		"force":    req.Force,
	}, vpnApplyTimeout)
	req.Password = ""
	if err != nil || result == nil {
		if errors.Is(err, os.ErrNotExist) {
			jsonError(w, stdhttp.StatusServiceUnavailable, "The VPN helper is not installed on this server.")
			return
		}
		jsonError(w, stdhttp.StatusBadGateway, "The VPN helper did not answer. Check the tunnel with: systemctl status wg-quick@pia")
		return
	}
	delete(result, "type")
	result["log"] = logs
	json.NewEncoder(w).Encode(result)
}
