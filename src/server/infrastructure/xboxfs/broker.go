package xboxfs

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Purpose says what a session is for, which decides the protocol and how
// long Open may wait for a free slot.
type Purpose int

const (
	// Read is interactive or pipeline work that must happen: browsing,
	// content scans, small marker writes. Waits for whichever protocol frees
	// up first.
	Read Purpose = iota
	// Transfer is bulk writing (installing a game). Prefers xbdm, which works
	// on any dash, and leaves FTP free for reads while it runs.
	Transfer
	// Background is opportunistic work (periodic refresh, prefetch) that
	// should skip a tick rather than queue behind a long transfer.
	Background
)

// Transport choices, stored in settings / GODSEND_XBOX_TRANSPORT.
const (
	TransportAuto = "auto" // xbdm for transfers, either for reads, fall back freely
	TransportFTP  = "ftp"  // Aurora FTP only (the original behaviour)
	TransportXbdm = "xbdm" // debug monitor only
)

// NormalizeTransport maps user input to a known transport, defaulting to auto.
func NormalizeTransport(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case TransportFTP:
		return TransportFTP
	case TransportXbdm:
		return TransportXbdm
	}
	return TransportAuto
}

// xbdmRetryAfter is how long a console whose xbdm did not answer is left
// alone before xbdm is tried again. A console without the plugin refuses the
// port instantly, but one whose slot is held by another client (Neighborhood
// left open on a PC) costs the full handshake timeout per attempt.
const xbdmRetryAfter = 60 * time.Second

// Config is how the Broker reads settings. Functions are called on every
// Open so changes in the web UI apply without a restart.
type Config struct {
	Transport func() string
	FTPUser   func() string
	FTPPass   func() string
	XbdmPort  int
	Logf      func(format string, args ...interface{})

	// Dial hooks, replaceable in tests.
	DialFTP  func(ip, user, pass string) (FS, error)
	DialXbdm func(ip string, port int) (FS, error)
}

// Broker hands out sessions, one per protocol per console at a time.
//
// Aurora's FTP server mishandles concurrent data channels (PASV collisions)
// and xbdm serves a single client, so each protocol gets a one-slot
// semaphore per console. The two protocols are independent: an xbdm
// transfer and an FTP listing can run side by side, which is the point.
type Broker struct {
	cfg      Config
	consoles sync.Map // ip -> *console
}

type console struct {
	ftp  chan struct{}
	xbdm chan struct{}

	mu        sync.Mutex
	xbdmRetry time.Time // xbdm is skipped until then
}

// NewBroker builds a Broker. Missing hooks get the real dialers.
func NewBroker(cfg Config) *Broker {
	if cfg.DialFTP == nil {
		cfg.DialFTP = DialFTP
	}
	if cfg.DialXbdm == nil {
		cfg.DialXbdm = DialXbdm
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...interface{}) {}
	}
	if cfg.Transport == nil {
		cfg.Transport = func() string { return TransportAuto }
	}
	if cfg.FTPUser == nil {
		cfg.FTPUser = func() string { return "xboxftp" }
	}
	if cfg.FTPPass == nil {
		cfg.FTPPass = func() string { return "xboxftp" }
	}
	return &Broker{cfg: cfg}
}

func (b *Broker) console(ip string) *console {
	if v, ok := b.consoles.Load(ip); ok {
		return v.(*console)
	}
	c := &console{ftp: make(chan struct{}, 1), xbdm: make(chan struct{}, 1)}
	v, _ := b.consoles.LoadOrStore(ip, c)
	return v.(*console)
}

func (c *console) xbdmUsable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().After(c.xbdmRetry)
}

func (c *console) markXbdm(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok {
		c.xbdmRetry = time.Time{}
	} else {
		c.xbdmRetry = time.Now().Add(xbdmRetryAfter)
	}
}

// ErrBusy is returned when no slot freed up within the allowed wait.
var ErrBusy = errors.New("console busy")

// Open returns a session for the purpose. wait bounds how long to wait for a
// slot: 0 means as long as it takes, except for Background, where 0 means
// not at all. Close the session to release the slot.
//
// Routing (transport "auto"):
//   - Transfer: xbdm, waiting behind any other transfer; FTP if xbdm is down.
//   - Read/Background: whichever of xbdm and FTP is free first, so reads keep
//     flowing over FTP while an xbdm transfer runs; the other if the first
//     cannot connect.
func (b *Broker) Open(ip string, p Purpose, wait time.Duration) (FS, error) {
	c := b.console(ip)
	transport := NormalizeTransport(b.cfg.Transport())
	xbdmOK := transport != TransportFTP && (transport == TransportXbdm || c.xbdmUsable())
	ftpOK := transport != TransportXbdm
	w := waitFor(p, wait)

	var errs []string
	try := func(name string, slot chan struct{}) FS {
		fs, err := b.dial(name, ip)
		if name == "xbdm" {
			c.markXbdm(err == nil)
		}
		if err == nil {
			return &session{FS: fs, slot: slot}
		}
		release(slot)
		errs = append(errs, fmt.Sprintf("%s: %v", name, err))
		return nil
	}
	busy := func(what string) error { return fmt.Errorf("%w: %s on %s", ErrBusy, what, ip) }

	switch {
	case p == Transfer && xbdmOK:
		if acquire(c.xbdm, w) {
			if fs := try("xbdm", c.xbdm); fs != nil {
				return fs, nil
			}
		} else if !ftpOK {
			return nil, busy("xbdm")
		}
		if ftpOK {
			if !acquire(c.ftp, w) {
				return nil, busy("ftp")
			}
			if fs := try("ftp", c.ftp); fs != nil {
				return fs, nil
			}
		}

	case xbdmOK && ftpOK:
		name, slot, ok := acquireEither(c.xbdm, c.ftp, w)
		if !ok {
			return nil, busy("xbdm and ftp")
		}
		if fs := try(name, slot); fs != nil {
			return fs, nil
		}
		other, otherSlot := "ftp", c.ftp
		if name == "ftp" {
			other, otherSlot = "xbdm", c.xbdm
		}
		if other == "ftp" || c.xbdmUsable() {
			if acquire(otherSlot, w) {
				if fs := try(other, otherSlot); fs != nil {
					return fs, nil
				}
			}
		}

	case xbdmOK:
		if !acquire(c.xbdm, w) {
			return nil, busy("xbdm")
		}
		if fs := try("xbdm", c.xbdm); fs != nil {
			return fs, nil
		}

	case ftpOK:
		if !acquire(c.ftp, w) {
			return nil, busy("ftp")
		}
		if fs := try("ftp", c.ftp); fs != nil {
			return fs, nil
		}
	}

	if len(errs) == 0 {
		return nil, fmt.Errorf("cannot reach %s: xbdm skipped after a recent failure and FTP is disabled (transport=%s)", ip, transport)
	}
	return nil, fmt.Errorf("cannot reach %s: %s", ip, strings.Join(errs, "; "))
}

// OpenRetry is Open for work that must not give up on a transient failure
// (a console mid-reboot, a title launching): it retries a few times.
func (b *Broker) OpenRetry(ip string, p Purpose) (FS, error) {
	const attempts = 3
	var last error
	for i := 1; i <= attempts; i++ {
		fs, err := b.Open(ip, p, 0)
		if err == nil {
			return fs, nil
		}
		last = err
		if i < attempts {
			b.cfg.Logf("XBOX: attempt %d/%d failed (%v), retrying...", i, attempts, err)
			time.Sleep(2 * time.Second)
		}
	}
	return nil, fmt.Errorf("failed after %d attempts: %v", attempts, last)
}

func (b *Broker) dial(name, ip string) (FS, error) {
	if name == "xbdm" {
		return b.cfg.DialXbdm(ip, b.cfg.XbdmPort)
	}
	return b.cfg.DialFTP(ip, b.cfg.FTPUser(), b.cfg.FTPPass())
}

func waitFor(p Purpose, wait time.Duration) time.Duration {
	if p == Background && wait == 0 {
		return -1 // no wait at all
	}
	return wait
}

func tryAcquire(slot chan struct{}) bool {
	select {
	case slot <- struct{}{}:
		return true
	default:
		return false
	}
}

// acquire takes slot, waiting up to wait (0 = forever, <0 = not at all).
func acquire(slot chan struct{}, wait time.Duration) bool {
	if wait < 0 {
		return tryAcquire(slot)
	}
	if wait == 0 {
		slot <- struct{}{}
		return true
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case slot <- struct{}{}:
		return true
	case <-t.C:
		return false
	}
}

func acquireEither(xbdmSlot, ftpSlot chan struct{}, wait time.Duration) (string, chan struct{}, bool) {
	if tryAcquire(xbdmSlot) {
		return "xbdm", xbdmSlot, true
	}
	if tryAcquire(ftpSlot) {
		return "ftp", ftpSlot, true
	}
	if wait < 0 {
		return "", nil, false
	}
	var timeout <-chan time.Time
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case xbdmSlot <- struct{}{}:
		return "xbdm", xbdmSlot, true
	case ftpSlot <- struct{}{}:
		return "ftp", ftpSlot, true
	case <-timeout:
		return "", nil, false
	}
}

func release(slot chan struct{}) {
	select {
	case <-slot:
	default:
	}
}

// session releases its slot exactly once on Close.
type session struct {
	FS
	slot chan struct{}
	once sync.Once
}

func (s *session) Close() error {
	var err error
	s.once.Do(func() {
		err = s.FS.Close()
		release(s.slot)
	})
	return err
}
