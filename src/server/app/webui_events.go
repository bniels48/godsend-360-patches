package app

import "sync"

// WebUILog is one line emitted through App.Logf.
type WebUILog struct {
	ID   uint64 `json:"id"`
	Line string `json:"line"`
}

var webUIEvents struct {
	sync.RWMutex
	logs       []WebUILog
	nextID     uint64
	ftpOnReady []func(gameName, titleID, xboxIP string)
}

// AppendWebUILog keeps a bounded, process-local history for the embedded UI.
func AppendWebUILog(line string) {
	webUIEvents.Lock()
	defer webUIEvents.Unlock()
	webUIEvents.nextID++
	webUIEvents.logs = append(webUIEvents.logs, WebUILog{ID: webUIEvents.nextID, Line: line})
	if len(webUIEvents.logs) > 500 {
		webUIEvents.logs = append([]WebUILog(nil), webUIEvents.logs[len(webUIEvents.logs)-500:]...)
	}
}

func RecentWebUILogs(after uint64) []WebUILog {
	webUIEvents.RLock()
	defer webUIEvents.RUnlock()
	result := make([]WebUILog, 0, len(webUIEvents.logs))
	for _, entry := range webUIEvents.logs {
		if entry.ID > after {
			result = append(result, entry)
		}
	}
	return result
}

// AddWebUIFTPCompleteHook registers post-transfer automation. Hooks accumulate
// rather than replace: artwork sync and the installed-content index both need
// to know when a transfer lands, and a setter would silently drop whichever
// registered first.
func AddWebUIFTPCompleteHook(hook func(gameName, titleID, xboxIP string)) {
	if hook == nil {
		return
	}
	webUIEvents.Lock()
	webUIEvents.ftpOnReady = append(webUIEvents.ftpOnReady, hook)
	webUIEvents.Unlock()
}

func NotifyWebUIFTPComplete(gameName, titleID, xboxIP string) {
	webUIEvents.RLock()
	hooks := make([]func(string, string, string), len(webUIEvents.ftpOnReady))
	copy(hooks, webUIEvents.ftpOnReady)
	webUIEvents.RUnlock()
	for _, hook := range hooks {
		// One failing hook must not stop the others, and must not take down
		// the transfer goroutine that is reporting completion.
		func() {
			defer func() { _ = recover() }()
			hook(gameName, titleID, xboxIP)
		}()
	}
}
