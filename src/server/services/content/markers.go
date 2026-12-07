// markers.go - .godsend.json breadcrumbs that tie installed packages to their source.
package content

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"godsend/infrastructure/xboxfs"
	"godsend/models"
)

// contentMarker is the JSON shape written to .godsend.json on the Xbox
// so the scanner can map an installed file back to its source metadata.
type contentMarker struct {
	FileName     string `json:"file_name"`
	DisplayName  string `json:"display_name"`
	Source       string `json:"source"`
	SourceURL    string `json:"source_url,omitempty"`
	Size         int64  `json:"size"`
	DownloadedAt string `json:"downloaded_at"`
}

const godsendMarkerName = ".godsend.json"

// writeContentMarker creates or updates the .godsend.json marker in the
// Xbox content directory so ScanInstalledContent can recover rich metadata.
func (s *Service) writeContentMarker(conn xboxfs.FS, basePath string, item models.ContentItem) error {
	markerPath := joinFtpPath(basePath, godsendMarkerName)
	var existing []contentMarker
	if data, err := s.readFile(conn, markerPath); err == nil {
		_ = json.Unmarshal(data, &existing)
	}

	// Replace any existing entry for the same file_name + source, otherwise append.
	found := false
	for i := range existing {
		if strings.EqualFold(existing[i].FileName, item.FileName) &&
			strings.EqualFold(existing[i].Source, item.Source) {
			existing[i].DisplayName = item.DisplayName
			existing[i].SourceURL = item.SourceURL
			existing[i].Size = item.Size
			existing[i].DownloadedAt = time.Now().UTC().Format(time.RFC3339)
			found = true
			break
		}
	}
	if !found {
		existing = append(existing, contentMarker{
			FileName:     item.FileName,
			DisplayName:  item.DisplayName,
			Source:       item.Source,
			SourceURL:    item.SourceURL,
			Size:         item.Size,
			DownloadedAt: time.Now().UTC().Format(time.RFC3339),
		})
	}

	data, err := json.Marshal(existing)
	if err != nil {
		return err
	}
	if err := xboxfs.WriteFile(conn, markerPath, data); err != nil {
		return err
	}
	// A shifted Aurora session (see xboxfs ftp Open) once stored this marker
	// empty and the package as JSON. Verifying catches anything that still
	// shifts a session.
	if got, err := conn.Size(markerPath); err == nil && got != int64(len(data)) {
		return fmt.Errorf("console reports %d bytes for %s, expected %d", got, markerPath, len(data))
	}
	return nil
}
