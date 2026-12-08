// Package launchini manages DashLaunch's launch.ini on a console.
//
// Profiles are ordinary launch.ini files kept in Hdd:\launch_ini\ (for
// example NXE_Mode.ini). Applying one copies it over Hdd:\launch.ini and
// stamps a comment on the first line so the next visit knows which profile is
// live:
//
//	; godsend-profile: NXE_Mode.ini
//
// A profile may also carry a directive that switches the ReLive theme, which
// lives in a different file (Hdd:\ReLive.ini), so one profile can change the
// whole look of the console:
//
//	; godsend-relive-theme: NXE
//
// DashLaunch only reads launch.ini at boot, so every change takes effect
// after a full power off and on.
package launchini

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"godsend/infrastructure/xboxfs"
)

// Console paths, written the way Aurora's FTP root shows them.
const (
	Dir       = "/Hdd1/launch_ini"
	Live      = "/Hdd1/launch.ini"
	Backup    = "/Hdd1/launch.ini.bak"
	ReLiveINI = "/Hdd1/ReLive.ini"
	ThemesDir = "/Hdd1/Themes"
)

// MaxSize bounds a profile. The stock launch.ini is about 13 KB.
const MaxSize = 256 << 10

var (
	// ErrBadName means the profile name is not a plain *.ini file name.
	ErrBadName = errors.New("profile names are letters, digits, spaces and . _ - ( ) +, ending in .ini")
	// ErrExists means a profile with that name is already there.
	ErrExists = errors.New("a profile with that name already exists")
	// ErrNotFound means no such profile.
	ErrNotFound = errors.New("profile not found")
	// ErrBadContent means the text is not a usable launch.ini.
	ErrBadContent = errors.New("not a usable launch.ini")
)

var (
	nameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _().+-]{0,59}\.[iI][nN][iI]$`)
	markerRe = regexp.MustCompile(`(?im)^\x{FEFF}?;[ \t]*godsend-profile:[ \t]*(.*?)[ \t]*\r?$`)
	themeRe  = regexp.MustCompile(`(?im)^;[ \t]*godsend-relive-theme:[ \t]*([A-Za-z0-9_.-]+)[ \t]*\r?$`)
	reliveRe = regexp.MustCompile(`(?im)^(Default Theme[ \t]*=[ \t]*)(.*?)(\r?)$`)
	bom      = []byte{0xEF, 0xBB, 0xBF}
)

// Service reads and writes launch.ini files on consoles.
type Service struct {
	// Open starts a console session. Production wiring uses the broker.
	Open func(ip string) (xboxfs.FS, error)
}

// New returns a Service that opens sessions through broker.
func New(broker *xboxfs.Broker) *Service {
	return &Service{Open: func(ip string) (xboxfs.FS, error) {
		return broker.OpenRetry(ip, xboxfs.Read)
	}}
}

// Profile is one file in launch_ini.
type Profile struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// State is what the manager page shows.
type State struct {
	// FolderExists is false until the first profile is saved.
	FolderExists bool      `json:"folder_exists"`
	Profiles     []Profile `json:"profiles"`
	// Applied is the profile named in launch.ini's comment, empty when the
	// file was never applied from a profile (or was edited by hand).
	Applied string `json:"applied"`
	// LiveExists is false when the console has no launch.ini at all.
	LiveExists bool `json:"live_exists"`
	// Theme is ReLive's current theme, empty when unknown.
	Theme string `json:"theme"`
}

// ApplyResult reports what Apply changed.
type ApplyResult struct {
	Applied      string   `json:"applied"`
	Theme        string   `json:"theme,omitempty"`
	ThemeChanged bool     `json:"theme_changed"`
	Warnings     []string `json:"warnings,omitempty"`
}

// ValidName reports whether name is an acceptable profile file name.
func ValidName(name string) bool {
	return nameRe.MatchString(name) && !strings.EqualFold(name, "launch.ini")
}

// Normalize turns user text into launch.ini bytes: UTF-8 BOM, CRLF line
// endings, a trailing newline, and (when profile is not empty) the tracking
// comment as the first line. Any older tracking comment is dropped.
func Normalize(text, profile string) ([]byte, error) {
	if len(text) > MaxSize {
		return nil, fmt.Errorf("%w: larger than %d KB", ErrBadContent, MaxSize>>10)
	}
	if strings.IndexByte(text, 0) >= 0 || !utf8.ValidString(text) {
		return nil, fmt.Errorf("%w: contains binary data", ErrBadContent)
	}
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	for _, l := range lines {
		if !markerRe.MatchString(l) {
			kept = append(kept, l)
		}
	}
	body := strings.TrimRight(strings.Join(kept, "\r\n"), "\r\n")
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("%w: it is empty", ErrBadContent)
	}
	if profile != "" {
		body = "; godsend-profile: " + profile + "\r\n" + body
	}
	return append(append([]byte{}, bom...), []byte(body+"\r\n")...), nil
}

// AppliedName extracts the profile named in launch.ini's tracking comment.
func AppliedName(data []byte) string {
	m := markerRe.FindSubmatch(data)
	if m == nil {
		return ""
	}
	return string(m[1])
}

// ReLiveTheme returns the theme a profile asks for, if any.
func ReLiveTheme(data []byte) string {
	m := themeRe.FindSubmatch(data)
	if m == nil {
		return ""
	}
	return string(m[1])
}

func (s *Service) session(ip string) (xboxfs.FS, error) {
	if s.Open == nil {
		return nil, errors.New("launch.ini service has no console connection")
	}
	return s.Open(ip)
}

func exists(fs xboxfs.FS, p string) (bool, error) {
	_, err := fs.Size(p)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, xboxfs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// List returns the profiles, which one is applied, and the ReLive theme.
func (s *Service) List(ip string) (State, error) {
	fs, err := s.session(ip)
	if err != nil {
		return State{}, err
	}
	defer fs.Close()

	st := State{Profiles: []Profile{}}
	entries, err := fs.List(Dir)
	switch {
	case err == nil:
		st.FolderExists = true
		for _, e := range entries {
			if e.Dir || !strings.HasSuffix(strings.ToLower(e.Name), ".ini") {
				continue
			}
			st.Profiles = append(st.Profiles, Profile{Name: e.Name, Size: e.Size, Modified: e.Modified})
		}
		sort.Slice(st.Profiles, func(i, j int) bool {
			return strings.ToLower(st.Profiles[i].Name) < strings.ToLower(st.Profiles[j].Name)
		})
	case errors.Is(err, xboxfs.ErrNotExist):
	default:
		return State{}, err
	}

	if head, err := fs.ReadHead(Live, 4096); err == nil {
		st.LiveExists = true
		st.Applied = AppliedName(head)
	} else if !errors.Is(err, xboxfs.ErrNotExist) {
		return State{}, err
	}
	if data, err := xboxfs.ReadFile(fs, ReLiveINI); err == nil {
		if m := reliveRe.FindSubmatch(data); m != nil {
			st.Theme = strings.TrimSpace(string(m[2]))
		}
	}
	return st, nil
}

// Read returns a profile's text, without the BOM.
func (s *Service) Read(ip, name string) (string, error) {
	if !ValidName(name) {
		return "", ErrBadName
	}
	return s.read(ip, xboxfs.Join(Dir, name))
}

// ReadLive returns the console's current launch.ini.
func (s *Service) ReadLive(ip string) (string, error) { return s.read(ip, Live) }

func (s *Service) read(ip, p string) (string, error) {
	fs, err := s.session(ip)
	if err != nil {
		return "", err
	}
	defer fs.Close()
	data, err := xboxfs.ReadFile(fs, p)
	if errors.Is(err, xboxfs.ErrNotExist) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(string(data), "\xef\xbb\xbf"), nil
}

// Save writes a profile. With overwrite false an existing name is refused.
func (s *Service) Save(ip, name, text string, overwrite bool) error {
	if !ValidName(name) {
		return ErrBadName
	}
	data, err := Normalize(text, "")
	if err != nil {
		return err
	}
	fs, err := s.session(ip)
	if err != nil {
		return err
	}
	defer fs.Close()
	p := xboxfs.Join(Dir, name)
	if !overwrite {
		if ok, err := exists(fs, p); err != nil {
			return err
		} else if ok {
			return ErrExists
		}
	}
	if err := xboxfs.MkdirAll(fs, Dir); err != nil {
		return err
	}
	return writeVerified(fs, p, data)
}

// Delete removes a profile.
func (s *Service) Delete(ip, name string) error {
	if !ValidName(name) {
		return ErrBadName
	}
	fs, err := s.session(ip)
	if err != nil {
		return err
	}
	defer fs.Close()
	err = fs.Remove(xboxfs.Join(Dir, name))
	if errors.Is(err, xboxfs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// SaveLive replaces the console's launch.ini with hand-edited text. The old
// file is kept as launch.ini.bak. The tracking comment is left as typed, so
// an edit keeps its profile name until the user removes it.
func (s *Service) SaveLive(ip, text string) error {
	data, err := Normalize(text, "")
	if err != nil {
		return err
	}
	// Normalize drops the tracking comment; put the typed one back.
	if m := markerRe.FindString(text); m != "" {
		data = append(append(append([]byte{}, bom...), []byte(strings.TrimRight(strings.TrimPrefix(m, "\xef\xbb\xbf"), "\r\n")+"\r\n")...), data[len(bom):]...)
	}
	fs, err := s.session(ip)
	if err != nil {
		return err
	}
	defer fs.Close()
	return replaceLive(fs, data)
}

// Apply makes a profile the console's launch.ini.
func (s *Service) Apply(ip, name string) (ApplyResult, error) {
	if !ValidName(name) {
		return ApplyResult{}, ErrBadName
	}
	fs, err := s.session(ip)
	if err != nil {
		return ApplyResult{}, err
	}
	defer fs.Close()

	raw, err := xboxfs.ReadFile(fs, xboxfs.Join(Dir, name))
	if errors.Is(err, xboxfs.ErrNotExist) {
		return ApplyResult{}, ErrNotFound
	}
	if err != nil {
		return ApplyResult{}, err
	}
	data, err := Normalize(string(raw), name)
	if err != nil {
		return ApplyResult{}, err
	}
	if err := replaceLive(fs, data); err != nil {
		return ApplyResult{}, err
	}
	res := ApplyResult{Applied: name}
	if theme := ReLiveTheme(data); theme != "" {
		res.Theme = theme
		res.ThemeChanged, res.Warnings = setTheme(fs, theme)
	}
	return res, nil
}

// replaceLive swaps in new launch.ini bytes. A damaged launch.ini would keep
// the console from loading its plugins, so the old file is saved first, the
// new one is read back, and the old one is restored if they differ.
func replaceLive(fs xboxfs.FS, data []byte) error {
	old, err := xboxfs.ReadFile(fs, Live)
	hadOld := err == nil
	if err != nil && !errors.Is(err, xboxfs.ErrNotExist) {
		return err
	}
	if hadOld {
		if err := writeVerified(fs, Backup, old); err != nil {
			return fmt.Errorf("could not back up launch.ini: %w", err)
		}
	}
	if err := writeVerified(fs, Live, data); err != nil {
		if hadOld {
			if rerr := xboxfs.WriteFile(fs, Live, old); rerr != nil {
				return fmt.Errorf("%w (and restoring the old launch.ini failed: %v)", err, rerr)
			}
		}
		return err
	}
	return nil
}

func writeVerified(fs xboxfs.FS, p string, data []byte) error {
	if err := xboxfs.WriteFile(fs, p, data); err != nil {
		return err
	}
	back, err := xboxfs.ReadFile(fs, p)
	if err != nil {
		return err
	}
	if !bytes.Equal(back, data) {
		return fmt.Errorf("%s did not read back the same after writing", p)
	}
	return nil
}

// setTheme points ReLive at a theme. Problems are warnings, not failures:
// the launch.ini change has already succeeded.
func setTheme(fs xboxfs.FS, theme string) (changed bool, warnings []string) {
	if entries, err := fs.List(ThemesDir); err == nil {
		found := false
		for _, e := range entries {
			if e.Dir && strings.EqualFold(e.Name, theme) {
				found = true
			}
		}
		if !found {
			return false, []string{fmt.Sprintf("ReLive theme %q is not in Hdd:\\Themes, so the theme was left alone", theme)}
		}
	}
	cur, err := xboxfs.ReadFile(fs, ReLiveINI)
	if err != nil {
		return false, []string{"ReLive.ini was not found, so the theme was left alone"}
	}
	m := reliveRe.FindSubmatchIndex(cur)
	if m == nil {
		return false, []string{"ReLive.ini has no Default Theme line, so the theme was left alone"}
	}
	if strings.TrimSpace(string(cur[m[4]:m[5]])) == theme {
		return false, nil
	}
	next := append(append(append([]byte{}, cur[:m[4]]...), theme...), cur[m[5]:]...)
	if err := writeVerified(fs, ReLiveINI, next); err != nil {
		return false, []string{"could not update ReLive.ini: " + err.Error()}
	}
	return true, nil
}
