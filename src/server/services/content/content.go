// content.go - the DLC / title update service. See scan, activate, discover
// and queue for its parts.
package content

import (
	"godsend/app"
	"godsend/infrastructure/torrent"
	"godsend/infrastructure/transfer"
)

// Service handles DLC/TU discovery, scanning, and queueing.
type Service struct {
	App     *app.App
	FTP     *transfer.Service
	Torrent *torrent.Service
}
