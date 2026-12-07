// activate.go - title update activation (one active TU per title) and the post-transfer hook.
package content

import (
	"fmt"
	"strings"

	"godsend/app"
	"godsend/infrastructure/transfer"
	"godsend/infrastructure/xboxfs"
)

// SetTUActive activates or deactivates a single TU file under
// /{drive}/Content/0000000000000000/{TitleID}/{ContentType}/.
//
// Activation strategy: a bare filename is "active"; a `<name>.disabled`
// filename is "inactive". When activating, every other non-disabled sibling
// in the same folder is renamed to `.disabled` so only one TU is active.
func (s *Service) SetTUActive(xboxIP, drive, titleID, contentType, fileName string, setActive bool) error {
	conn, err := s.FTP.Broker.OpenRetry(xboxIP, xboxfs.Read)
	if err != nil {
		return err
	}
	defer func() { conn.Close() }()
	if err := s.setTUActiveWithConn(conn, drive, titleID, contentType, fileName, setActive); err == nil {
		return nil
	}
	// One retry on a fresh session (Aurora FTP stalls).
	conn.Close()
	retry, rerr := s.FTP.Broker.OpenRetry(xboxIP, xboxfs.Read)
	if rerr != nil {
		conn = closedSession{}
		return rerr
	}
	conn = retry
	return s.setTUActiveWithConn(conn, drive, titleID, contentType, fileName, setActive)
}

// closedSession stands in for a session that could not be reopened, so a
// deferred Close stays safe.
type closedSession struct{ xboxfs.FS }

func (closedSession) Close() error { return nil }

// setTUActiveWithConn is the core of SetTUActive on an already-open session.
// The upload paths use it directly: they already hold a session, and opening
// another for the same console could wait on the slot they hold.
// RegisterFTPHooks installs content-specific behaviour on the FTP layer so a
// retried install behaves like a first-attempt one. Without it a title update
// that only succeeded on retry would leave its older siblings active too.
// Call once at startup.
func RegisterFTPHooks(a *app.App) {
	transfer.ContentPostTransferHook = func(conn xboxfs.FS, drive, titleID, contentType, fileName string) error {
		if !isTUContentType(contentType) {
			return nil
		}
		svc := &Service{App: a}
		return svc.setTUActiveWithConn(conn, drive, titleID, contentType, fileName, true)
	}
}

func (s *Service) setTUActiveWithConn(conn xboxfs.FS, drive, titleID, contentType, fileName string, setActive bool) error {
	driveClean := strings.TrimSuffix(drive, ":")
	folder := fmt.Sprintf("/%s/Content/0000000000000000/%s/%s",
		driveClean, strings.ToUpper(titleID), strings.ToLower(contentType))
	at := func(name string) string { return joinFtpPath(folder, name) }

	bare := strings.TrimSuffix(fileName, ".disabled")
	disabled := bare + ".disabled"

	if setActive {
		// Rename the target back to bare if it's currently disabled.
		// (Ignore not-found - the user may have clicked twice.)
		_ = conn.Rename(at(disabled), at(bare))

		// Deactivate every other active TU file in this folder.
		entries, err := conn.List(folder)
		if err != nil {
			s.App.Logf("CONTENT SET-ACTIVE: list %s: %v", folder, err)
			return err
		}
		for _, e := range entries {
			if e.Dir || strings.EqualFold(e.Name, bare) {
				continue
			}
			lower := strings.ToLower(e.Name)
			if strings.HasSuffix(lower, ".disabled") || strings.HasPrefix(lower, ".godsend") {
				continue
			}
			if rerr := conn.Rename(at(e.Name), at(e.Name+".disabled")); rerr != nil {
				s.App.Logf("CONTENT SET-ACTIVE: failed to disable sibling %s: %v", e.Name, rerr)
			} else {
				s.App.Logf("CONTENT SET-ACTIVE: disabled sibling %s", e.Name)
			}
		}
		s.App.Logf("CONTENT SET-ACTIVE: activated %s in %s", bare, folder)
		return nil
	}

	// Deactivating: rename bare → .disabled.
	if err := conn.Rename(at(bare), at(disabled)); err != nil {
		return fmt.Errorf("rename to disabled failed: %v", err)
	}
	s.App.Logf("CONTENT SET-ACTIVE: deactivated %s in %s", bare, folder)
	return nil
}
