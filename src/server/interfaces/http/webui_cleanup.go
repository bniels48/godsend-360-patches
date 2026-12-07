package http

import (
	"sync"
	"time"

	"godsend/app"
	"godsend/models"
)

// Finished-upload cleanup.
//
// After a configurable delay, a finished upload's row leaves the job queue and
// the files kept for "Retry upload" are deleted with it. The two go together:
// the retry button lives on that row, so once it is gone the files cannot be
// reached from the UI anyway. -1 never removes anything (kept files are still
// capped by GODSEND_RETAIN_GB); 0 removes it as soon as the upload finishes.

// completedAt tracks when each job last finished, for rows that have no kept
// files to carry their own timestamp. Process-local: the queue itself does not
// survive a restart either.
var completedAt sync.Map // map[string]time.Time

const cleanupSweepInterval = 30 * time.Second

func (d *Deps) installCompletedCleanup() {
	app.AddWebUIFTPCompleteHook(func(gameName, _, _ string) {
		completedAt.Store(gameName, time.Now())
		// 0 means immediately, not "within the next sweep".
		if d.readWebUISettings().cleanupMinutes() == 0 {
			d.removeFinishedJob(gameName)
		}
	})
	go func() {
		for {
			time.Sleep(cleanupSweepInterval)
			d.sweepFinishedJobs(time.Now())
		}
	}()
}

// removeFinishedJob drops a finished job's queue row and kept files. A row
// that is no longer "Ready" - because the same game was queued again - is left
// alone, so a cleanup never hides a job that is running.
func (d *Deps) removeFinishedJob(gameName string) {
	if d.App == nil {
		return
	}
	if v, ok := d.App.JobQueue.Load(gameName); ok {
		if status, isStatus := v.(models.GameStatus); isStatus && status.State != "Ready" {
			return
		}
		d.App.JobQueue.Delete(gameName)
	}
	if d.FTP != nil {
		d.FTP.DeleteCompletedUpload(gameName)
	}
	completedAt.Delete(gameName)
	d.App.Logf("CLEANUP: removed finished job %q", gameName)
}

func (d *Deps) sweepFinishedJobs(now time.Time) {
	if d.App == nil {
		return
	}
	minutes := d.readWebUISettings().cleanupMinutes()
	if minutes < 0 {
		return
	}
	cutoff := now.Add(-time.Duration(minutes) * time.Minute)
	due := map[string]bool{}
	completedAt.Range(func(k, v interface{}) bool {
		if !v.(time.Time).After(cutoff) {
			due[k.(string)] = true
		}
		return true
	})
	// Kept files remember their own completion time, so a delay longer than
	// the server's uptime still expires them after a restart.
	if d.FTP != nil {
		for _, record := range d.FTP.ListCompletedUploads() {
			if !record.CompletedAt.After(cutoff) {
				due[record.Job.GameName] = true
			}
		}
	}
	for game := range due {
		d.removeFinishedJob(game)
	}
}
