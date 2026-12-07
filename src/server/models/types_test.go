package models

import "testing"

func TestXboxConnectionPushes(t *testing.T) {
	var nilConn *XboxConnection
	if nilConn.Pushes() {
		t.Fatal("nil connection pushes")
	}
	if !(&XboxConnection{Mode: "ftp"}).Pushes() || (&XboxConnection{Mode: "http"}).Pushes() {
		t.Fatal("Pushes misreports mode")
	}
}
