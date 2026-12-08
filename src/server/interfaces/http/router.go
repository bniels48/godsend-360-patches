// router.go - HTTP route registration.
package http

import (
	stdhttp "net/http"
)

// NewRouter builds the HTTP mux with all handlers registered.
func (d *Deps) NewRouter() *stdhttp.ServeMux {
	mux := stdhttp.NewServeMux()

	// RXEA asset endpoints
	mux.HandleFunc("/rxea/decode", d.wrap(d.handleRXEADecode))
	mux.HandleFunc("/rxea/encode", d.wrap(d.handleRXEAEncode))
	mux.HandleFunc("/rxea/encode-multi", d.wrap(d.handleRXEAEncodeMulti))

	// Core game endpoints
	mux.HandleFunc("/browse", d.wrap(d.handleBrowse))
	mux.HandleFunc("/cache-status", d.wrap(d.handleCacheStatus))
	mux.HandleFunc("/cache-refresh", d.wrap(d.handleCacheRefresh))
	mux.HandleFunc("/trigger", d.wrap(d.handleTrigger))
	mux.HandleFunc("/status", d.wrap(d.handleStatus))
	mux.HandleFunc("/queue", d.wrap(d.handleQueue))
	mux.HandleFunc("/queue/remove", d.wrap(d.handleQueueRemove))
	mux.HandleFunc("/debug", d.wrap(d.handleDebug))
	mux.HandleFunc("/register", d.wrap(d.handleRegister))
	mux.HandleFunc("/disc-info", d.wrap(d.handleDiscInfo))
	mux.HandleFunc("/files/", d.wrap(d.handleFileServe))

	// Content / DLC / Title Update endpoints
	mux.HandleFunc("/content/discover", d.wrap(d.handleContentDiscover))
	mux.HandleFunc("/content/tu", d.wrap(d.handleContentTitleUpdates))
	mux.HandleFunc("/content/installed", d.wrap(d.handleContentInstalled))
	mux.HandleFunc("/content/queue", d.wrap(d.handleContentQueue))
	mux.HandleFunc("/content/sources", d.wrap(d.handleContentSources))
	mux.HandleFunc("/content/set-active", d.wrap(d.handleContentSetActive))

	// Data management
	mux.HandleFunc("/data/status", d.wrap(d.handleDataStatus))
	mux.HandleFunc("/data/clear", d.wrap(d.handleDataClear))

	// Save game endpoints
	mux.HandleFunc("/saves/discover", d.wrap(d.handleSavesDiscover))
	mux.HandleFunc("/saves/list", d.wrap(d.handleSavesList))
	mux.HandleFunc("/saves/download", d.wrap(d.handleSavesDownload))
	mux.HandleFunc("/saves/delete", d.wrap(d.handleSavesDelete))
	mux.HandleFunc("/saves/copy", d.wrap(d.handleSavesCopy))
	mux.HandleFunc("/saves/backup-all", d.wrap(d.handleSavesBackupAll))
	mux.HandleFunc("/saves/keyvault-status", d.wrap(d.handleSavesKeyvaultStatus))
	mux.HandleFunc("/launchini/list", d.wrap(d.handleLaunchINIList))
	mux.HandleFunc("/launchini/file", d.wrap(d.handleLaunchINIFile))
	mux.HandleFunc("/launchini/save", d.wrap(d.handleLaunchINISave))
	mux.HandleFunc("/launchini/apply", d.wrap(d.handleLaunchINIApply))
	mux.HandleFunc("/launchini/delete", d.wrap(d.handleLaunchINIDelete))

	// Server config
	mux.HandleFunc("/config", d.wrap(d.handleServerConfig))

	// Toolbox endpoints (ISO conversion)
	mux.HandleFunc("/tools/probe-iso", d.wrap(d.handleToolsProbeISO))
	mux.HandleFunc("/tools/iso2god", d.wrap(d.handleToolsISO2GOD))
	mux.HandleFunc("/tools/iso2xex", d.wrap(d.handleToolsISO2XEX))

	// FTP Manager - synchronous utility operations
	mux.HandleFunc("/ftp/ping", d.wrap(d.handleFTPPing))
	mux.HandleFunc("/ftp/list", d.wrap(d.handleFTPList))
	mux.HandleFunc("/ftp/mkdir", d.wrap(d.handleFTPMkdir))
	mux.HandleFunc("/ftp/delete", d.wrap(d.handleFTPDelete))
	mux.HandleFunc("/ftp/rename", d.wrap(d.handleFTPRename))
	mux.HandleFunc("/ftp/size", d.wrap(d.handleFTPSize))
	mux.HandleFunc("/ftp/download-file", d.wrap(d.handleFTPDownloadFile))
	mux.HandleFunc("/ftp/upload-file", d.wrap(d.handleFTPUploadFile))
	mux.HandleFunc("/ftp/test", d.wrap(d.handleFTPTest))
	mux.HandleFunc("/ftp/drives", d.wrap(d.handleFTPDrives))
	mux.HandleFunc("/ftp/batch", d.wrap(d.handleFTPBatch))

	// FTP Manager - async trackable operations
	mux.HandleFunc("/ftp/upload", d.wrap(d.handleFTPUpload))
	mux.HandleFunc("/ftp/copy", d.wrap(d.handleFTPCopy))
	mux.HandleFunc("/ftp/move-game", d.wrap(d.handleFTPMoveGame))
	mux.HandleFunc("/ftp/upload-scripts", d.wrap(d.handleFTPUploadScripts))

	// FTP Manager - job management
	mux.HandleFunc("/ftp/jobs", d.wrap(d.handleFTPJobs))
	mux.HandleFunc("/ftp/jobs/remove", d.wrap(d.handleFTPJobRemove))

	// MCP bridge onto every route above; on by default, GODSEND_MCP_ENABLED=0 disables.
	if d.App != nil && d.App.MCPEnabled {
		mux.HandleFunc("/mcp", d.wrap(d.handleMCP(mux)))
	}

	mux.HandleFunc("/webui/logs", d.wrap(d.handleWebUILogs))
	mux.HandleFunc("/webui/artwork/sync", d.wrap(d.handleWebUIArtworkSync))
	mux.HandleFunc("/webui/artwork/config", d.wrap(d.handleWebUIArtworkConfig))
	mux.HandleFunc("/webui/artwork/thumbnail", d.wrap(d.handleWebUIThumbnail))
	mux.HandleFunc("/webui/upload-file", d.wrap(d.handleWebUIUpload))
	mux.HandleFunc("/webui/download-file", d.wrap(d.handleWebUIDownload))
	mux.HandleFunc("/webui/archive", d.wrap(d.handleWebUIArchive))
	mux.HandleFunc("/webui/rom-systems", d.wrap(d.handleWebUIRomSystems))
	mux.HandleFunc("/webui/paths", d.wrap(d.handleWebUIPaths))
	mux.HandleFunc("/webui/artwork/search", d.wrap(d.handleWebUIArtworkSearch))
	mux.HandleFunc("/webui/unity-archive/title", d.wrap(d.handleWebUIUnityArchive))
	mux.HandleFunc("/webui/unity-archive/cover", d.wrap(d.handleWebUIUnityArchive))
	mux.HandleFunc("/webui/unity-archive/icon", d.wrap(d.handleWebUIUnityArchive))
	mux.HandleFunc("/webui/upload-iso", d.wrap(d.handleWebUIUploadISO))
	mux.HandleFunc("/webui/import-iso", d.wrap(d.handleWebUIImportISO))
	mux.HandleFunc("/webui/queue/state", d.wrap(d.handleWebUIQueueState))
	mux.HandleFunc("/webui/queue/action", d.wrap(d.handleWebUIQueueAction))
	mux.HandleFunc("/webui/settings", d.wrap(d.handleWebUISettings))
	mux.HandleFunc("/webui/aurora/library", d.wrap(d.handleWebUIAuroraLibrary))
	mux.HandleFunc("/webui/aurora/drives", d.wrap(d.handleWebUIAuroraDrives))
	mux.HandleFunc("/webui/xbox/content", d.wrap(d.handleWebUIXboxContent))
	mux.HandleFunc("/webui/xbox/content/refresh", d.wrap(d.handleWebUIXboxContentRefresh))
	mux.HandleFunc("/webui/xbox/discover", d.wrap(d.handleWebUIXboxDiscover))
	mux.HandleFunc("/webui/retained", d.wrap(d.handleWebUIRetained))
	mux.HandleFunc("/webui/retry-upload", d.wrap(d.handleWebUIRetryUpload))
	mux.HandleFunc("/webui/ia/login", d.wrap(d.handleWebUIIALogin))
	mux.HandleFunc("/webui/vpn", d.wrap(d.handleWebUIVPN))
	mux.HandleFunc("/webui/vpn/apply", d.wrap(d.handleWebUIVPNApply))
	d.installWebUIHooks()
	registerWebUI(mux)
	return mux
}
