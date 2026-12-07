package pipeline

import (
	"strconv"
	"time"

	"godsend/infrastructure/helpers"
	"godsend/infrastructure/transfer"
	"godsend/models"
)

// The complete* helpers report a finished upload through FTP.CompleteTransfer,
// which keeps the uploaded files for "Retry upload" instead of deleting them.
// Each builds the same record the matching failure branch hands to the
// pending-retry queue, so a resend goes through exactly the same upload code.

func completedJobID(gameName string) string {
	return helpers.SanitizeFilename(gameName) + "_" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func (s *Service) completeGOD(gameName, godDir, gameDir, titleID, mediaID, resolvedName string, xboxConn *models.XboxConnection) {
	s.FTP.CompleteTransfer(transfer.PendingFTPJob{
		ID: completedJobID(gameName), GameName: gameName, Type: "god",
		SourceDir: godDir, GameDir: gameDir, XboxIP: xboxConn.IP, Drive: xboxConn.Drive,
		TitleID: titleID, MediaID: mediaID, ResolvedName: resolvedName, CreatedAt: time.Now(),
	})
}

func (s *Service) completeXEX(gameName, xexDir, gameDir, folderName string, xboxConn *models.XboxConnection) {
	s.FTP.CompleteTransfer(transfer.PendingFTPJob{
		ID: completedJobID(gameName), GameName: gameName, Type: "xex",
		SourceDir: xexDir, GameDir: gameDir, XboxIP: xboxConn.IP, Drive: xboxConn.Drive,
		FolderName: folderName, CreatedAt: time.Now(),
	})
}

func (s *Service) completeContent(gameName, contentDir, titleID string, xboxConn *models.XboxConnection) {
	s.FTP.CompleteTransfer(transfer.PendingFTPJob{
		ID: completedJobID(gameName), GameName: gameName, Type: "content",
		SourceDir: contentDir, XboxIP: xboxConn.IP, Drive: xboxConn.Drive,
		TitleID: titleID, CreatedAt: time.Now(),
	})
}
