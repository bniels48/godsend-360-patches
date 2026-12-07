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

// ftpRetryAfter is the same for FTP, which is down whenever Aurora is not
// the running title. A refused connection is instant, so this is short: it
// only spares a burst of reads one failed dial each.
const ftpRetryAfter = 15 * time.Second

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
	ftpRetry  time.Time // FTP is skipped until then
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

func (c *console) ftpUsable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().After(c.ftpRetry)
}

func (c *console) markFTP(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok {
		c.ftpRetry = time.Time{}
	} else {
		c.ftpRetry = time.Now().Add(ftpRetryAfter)
	}
}

// ErrBusy is returned when no slot freed up within the allowed wait.
var ErrBusy = errors.New("console busy")

// Open returns a session for the purpose. wait bounds how long to wait for a
// slot: 0 means as long as it takes, except for Background, where 0 means
// not at all. Close the session to release the slot.
//
// Routing (transport "auto"):
//   - Transfer prefers xbdm, which works on any dash; FTP if xbdm is busy
//     and FTP is free, or if xbdm cannot connect.
//   - Read/Background prefer FTP while Aurora serves it, keeping xbdm free
//     for transfers, and use xbdm when FTP is busy or down.
//
// Either way, when nothing is free right now Open waits for whichever slot
// frees first. A protocol that fails to connect is skipped for a while
// (xbdmRetryAfter, ftpRetryAfter) so a dead one does not slow every call.
func (b *Broker) Open(ip string, p Purpose, wait time.Duration) (FS, error) {
	c := b.console(ip)
	transport := NormalizeTransport(b.cfg.Transport())
	pinned := transport != TransportAuto
	xbdmOK := transport != TransportFTP && (pinned || c.xbdmUsable())
	ftpOK := transport != TransportXbdm && (pinned || c.ftpUsable())
	w := waitFor(p, wait)

	first, second := "ftp", "xbdm"
	if p == Transfer {
		first, second = "xbdm", "ftp"
	}
	usable := map[string]bool{"xbdm": xbdmOK, "ftp": ftpOK}
	slots := map[string]chan struct{}{"xbdm": c.xbdm, "ftp": c.ftp}

	var errs []string
	tried := map[string]bool{}
	try := func(name string) FS {
		tried[name] = true
		fs, err := b.dial(name, ip)
		if name == "xbdm" {
			c.markXbdm(err == nil)
		} else {
			c.markFTP(err == nil)
		}
		if err == nil {
			return &session{FS: fs, slot: slots[name]}
		}
		release(slots[name])
		errs = append(errs, fmt.Sprintf("%s: %v", name, err))
		return nil
	}

	// Free right now, in order of preference.
	for _, name := range []string{first, second} {
		if usable[name] && tryAcquire(slots[name]) {
			if fs := try(name); fs != nil {
				return fs, nil
			}
		}
	}
	// Otherwise wait for whatever is left untried.
	for {
		var candidates []string
		for _, name := range []string{first, second} {
			if usable[name] && !tried[name] {
				candidates = append(candidates, name)
			}
		}
		if len(candidates) == 0 {
			break
		}
		var name string
		var ok bool
		if len(candidates) == 2 {
			name, _, ok = acquireEither(slots[candidates[0]], slots[candidates[1]], candidates[0], candidates[1], w)
		} else {
			name, ok = candidates[0], acquire(slots[candidates[0]], w)
		}
		if !ok {
			return nil, fmt.Errorf("%w: no free session on %s", ErrBusy, ip)
		}
		if fs := try(name); fs != nil {
			return fs, nil
		}
	}

	if len(errs) == 0 {
		return nil, fmt.Errorf("cannot reach %s: every transport failed recently, retrying shortly (transport=%s)", ip, transport)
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

// acquireEither takes whichever of two slots frees first (a, then b, if
// both are free). wait: 0 forever, <0 not at all.
func acquireEither(a, b chan struct{}, aName, bName string, wait time.Duration) (string, chan struct{}, bool) {
	if tryAcquire(a) {
		return aName, a, true
	}
	if tryAcquire(b) {
		return bName, b, true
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
	case a <- struct{}{}:
		return aName, a, true
	case b <- struct{}{}:
		return bName, b, true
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

// Unwrap returns the backend session, for optional capabilities.
func (s *session) Unwrap() FS { return s.FS }

func (s *session) Close() error {
	var err error
	s.once.Do(func() {
		err = s.FS.Close()
		release(s.slot)
	})
	return err
}
