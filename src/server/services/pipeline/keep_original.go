package pipeline

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"godsend/infrastructure/helpers"
)

// keepOriginal saves a copy of a game's downloaded archive in the Downloads
// folder when the request asked for it. It hard-links where it can (the copy
// then costs no space or time) and copies otherwise. A failure is logged and
// never stops the install. name is the file name to keep it under.
func (s *Service) keepOriginal(gameName, archivePath, name string) {
	if _, ok := s.App.KeepOriginalMap.Load(gameName); !ok {
		return
	}
	if err := s.copyToDownloads(archivePath, name); err != nil {
		s.App.Logf("DOWNLOADS [%s]: could not keep a copy: %v", gameName, err)
		return
	}
	s.App.Logf("DOWNLOADS [%s]: kept original %s in %s", gameName, name, s.App.DownloadsDir)
}

func (s *Service) copyToDownloads(src, name string) error {
	if s.App.DownloadsDir == "" {
		return fmt.Errorf("no Downloads folder is configured")
	}
	name = helpers.SanitizeFilename(filepath.Base(name))
	if name == "" {
		name = helpers.SanitizeFilename(filepath.Base(src))
	}
	if err := os.MkdirAll(s.App.DownloadsDir, 0755); err != nil {
		return err
	}
	dest := filepath.Join(s.App.DownloadsDir, name)
	if same, _ := sameFile(src, dest); same {
		return nil
	}
	tmp := dest + ".part"
	os.Remove(tmp)
	if err := os.Link(src, tmp); err != nil {
		in, openErr := os.Open(src)
		if openErr != nil {
			return openErr
		}
		defer in.Close()
		out, createErr := os.Create(tmp)
		if createErr != nil {
			return createErr
		}
		_, copyErr := io.Copy(out, in)
		if closeErr := out.Close(); copyErr == nil {
			copyErr = closeErr
		}
		if copyErr != nil {
			os.Remove(tmp)
			return copyErr
		}
	}
	os.Remove(dest)
	return os.Rename(tmp, dest)
}

func sameFile(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(ai, bi), nil
}
