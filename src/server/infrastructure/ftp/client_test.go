package ftp

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestGodDestPath(t *testing.T) {
	cases := []struct {
		name, drive, custom, folderID, titleID, want string
	}{
		{"default GOD folder keeps the descriptive name",
			"Hdd1:", "", "Blur", "41560845", "/Hdd1/GOD/Blur - 41560845"},
		{"drive without a trailing colon",
			"Hdd1", "", "Blur", "41560845", "/Hdd1/GOD/Blur - 41560845"},
		{"content tree uses the bare title id",
			"Hdd1:", "Content/0000000000000000", "Blur", "41560845",
			"/Hdd1/Content/0000000000000000/41560845"},
		{"backslashes and stray slashes are normalised",
			"Hdd1:", "\\Content\\0000000000000000\\", "Blur", "41560845",
			"/Hdd1/Content/0000000000000000/41560845"},
		{"custom path that is not the content tree still uses the title id",
			"Usb0:", "MyGames", "Blur", "41560845", "/Usb0/MyGames/41560845"},
		{"missing resolved name falls back without breaking the layout",
			"Hdd1:", "", "Title", "41560845", "/Hdd1/GOD/Title - 41560845"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := godDestPath(c.drive, c.custom, c.folderID, c.titleID); got != c.want {
				t.Errorf("godDestPath(%q, %q, %q, %q)\n  got  %q\n  want %q",
					c.drive, c.custom, c.folderID, c.titleID, got, c.want)
			}
		})
	}
}

// recordingConn is a net.Conn that never actually moves bytes; it records the
// write deadlines set on it so the wrapper's behaviour can be asserted without
// waiting on a real socket.
type recordingConn struct {
	net.Conn
	deadlines  []time.Time
	writes     int
	failSetter bool
}

func (c *recordingConn) Write(b []byte) (int, error) { c.writes++; return len(b), nil }
func (c *recordingConn) SetWriteDeadline(t time.Time) error {
	if c.failSetter {
		return errors.New("deadlines unsupported")
	}
	c.deadlines = append(c.deadlines, t)
	return nil
}

// Every write must be bounded, then the bound cleared, so a wedged data
// channel cannot park a goroutine holding the per-IP FTP semaphore.
func TestDeadlineConnBoundsEveryWrite(t *testing.T) {
	recorder := &recordingConn{}
	wrapped := deadlineConn{recorder}

	before := time.Now()
	n, err := wrapped.Write([]byte("some payload"))
	after := time.Now()

	if err != nil || n != len("some payload") {
		t.Fatalf("Write returned (%d, %v), want (%d, nil)", n, err, len("some payload"))
	}
	if len(recorder.deadlines) != 2 {
		t.Fatalf("got %d SetWriteDeadline calls, want 2 (set then clear)", len(recorder.deadlines))
	}
	deadline := recorder.deadlines[0]
	if deadline.Before(before.Add(FTPWriteDeadline)) || deadline.After(after.Add(FTPWriteDeadline)) {
		t.Errorf("deadline %v is not now+FTPWriteDeadline", deadline)
	}
	if !recorder.deadlines[1].IsZero() {
		t.Errorf("second call should clear the deadline, got %v", recorder.deadlines[1])
	}
}

// A connection that cannot take a deadline must still be writable rather than
// failing the transfer outright.
func TestDeadlineConnFallsBackWhenDeadlineUnsupported(t *testing.T) {
	recorder := &recordingConn{failSetter: true}
	wrapped := deadlineConn{recorder}

	n, err := wrapped.Write([]byte("payload"))
	if err != nil || n != len("payload") {
		t.Fatalf("Write returned (%d, %v), want (%d, nil)", n, err, len("payload"))
	}
	if recorder.writes != 1 {
		t.Errorf("underlying Write called %d times, want 1", recorder.writes)
	}
}

// A real socket whose peer stops reading must fail rather than block forever.
func TestDeadlineConnUnblocksWedgedWrite(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback listener available: %v", err)
	}
	defer listener.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		c, acceptErr := listener.Accept()
		if acceptErr == nil {
			accepted <- c
		}
	}()

	client, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Skipf("no loopback dial available: %v", err)
	}
	defer client.Close()
	server := <-accepted
	defer server.Close()
	// The server never reads, so the client's buffers fill and the write
	// blocks - the same shape as a console with a zero receive window.

	wrapped := deadlineConn{client}
	// Use a short deadline directly so the test does not wait a full minute.
	_ = client.SetWriteDeadline(time.Now().Add(750 * time.Millisecond))

	done := make(chan error, 1)
	go func() {
		payload := make([]byte, 1<<20)
		for {
			if _, writeErr := wrapped.Conn.Write(payload); writeErr != nil {
				done <- writeErr
				return
			}
		}
	}()

	select {
	case writeErr := <-done:
		var netErr net.Error
		if !errors.As(writeErr, &netErr) || !netErr.Timeout() {
			t.Fatalf("got %v, want a timeout error", writeErr)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("write never returned; a wedged socket must not block forever")
	}
}
