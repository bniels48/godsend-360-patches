package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"godsend/app"
)

func newRetentionService(t *testing.T) *Service {
	t.Helper()
	return &Service{App: &app.App{ToolsDir: t.TempDir()}}
}

func makeSource(t *testing.T, root, name string, size int) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload"), []byte(strings.Repeat("x", size)), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A finished upload keeps its files and a record, and drops its Ready folder.
func TestCompleteTransferKeepsUpload(t *testing.T) {
	t.Setenv("GODSEND_RETAIN_GB", "")
	s := newRetentionService(t)
	src := makeSource(t, s.App.ToolsDir, "Temp/Game_MGOD", 1000)
	ready := makeSource(t, s.App.ToolsDir, "Ready/Game", 10)

	s.CompleteTransfer(PendingFTPJob{GameName: "Some Game", Type: "god", SourceDir: src, GameDir: ready, XboxIP: "192.0.2.10", TitleID: "4D5307E6"})

	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("source should have been moved, not left in place")
	}
	if _, err := os.Stat(ready); !os.IsNotExist(err) {
		t.Error("Ready folder should be removed")
	}
	record, ok := s.LoadCompletedUpload("Some Game")
	if !ok {
		t.Fatal("expected a kept upload")
	}
	if record.SizeBytes != 1000 || record.Job.Type != "god" || record.Job.TitleID != "4D5307E6" {
		t.Errorf("record = %+v", record)
	}
	if data, err := os.ReadFile(filepath.Join(record.Job.SourceDir, "payload")); err != nil || len(data) != 1000 {
		t.Errorf("kept payload unreadable: %v", err)
	}
}

// GODSEND_RETAIN_GB=0 restores delete-on-success.
func TestCompleteTransferRetentionDisabled(t *testing.T) {
	t.Setenv("GODSEND_RETAIN_GB", "0")
	s := newRetentionService(t)
	src := makeSource(t, s.App.ToolsDir, "Temp/G_MGOD", 100)
	ready := makeSource(t, s.App.ToolsDir, "Ready/G", 10)
	s.CompleteTransfer(PendingFTPJob{GameName: "G", Type: "god", SourceDir: src, GameDir: ready})
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("source should be deleted when retention is off")
	}
	if _, ok := s.LoadCompletedUpload("G"); ok {
		t.Error("nothing should be kept when retention is off")
	}
}

// Completing the same job again replaces the older copy rather than piling up.
func TestCompleteTransferReplacesOlderCopy(t *testing.T) {
	t.Setenv("GODSEND_RETAIN_GB", "")
	s := newRetentionService(t)
	s.CompleteTransfer(PendingFTPJob{GameName: "G", Type: "content", SourceDir: makeSource(t, s.App.ToolsDir, "a", 10)})
	s.CompleteTransfer(PendingFTPJob{GameName: "G", Type: "content", SourceDir: makeSource(t, s.App.ToolsDir, "b", 20)})
	list := s.ListCompletedUploads()
	if len(list) != 1 || list[0].SizeBytes != 20 {
		t.Fatalf("expected one record of the newer copy, got %+v", list)
	}
}

// Over the limit, the oldest kept uploads go first.
func TestEvictCompletedDropsOldestFirst(t *testing.T) {
	t.Setenv("GODSEND_RETAIN_GB", "")
	s := newRetentionService(t)
	for _, name := range []string{"Old", "Middle", "New"} {
		s.CompleteTransfer(PendingFTPJob{GameName: name, Type: "content", SourceDir: makeSource(t, s.App.ToolsDir, name, 100)})
		time.Sleep(10 * time.Millisecond)
	}
	s.evictCompleted(250) // room for two of the three
	var names []string
	for _, r := range s.ListCompletedUploads() {
		names = append(names, r.Job.GameName)
	}
	if strings.Join(names, ",") != "New,Middle" {
		t.Errorf("kept %v, want [New Middle]", names)
	}
}

// A record whose files have gone is not offered for resending.
func TestCompletedUploadWithMissingFilesIsIgnored(t *testing.T) {
	t.Setenv("GODSEND_RETAIN_GB", "")
	s := newRetentionService(t)
	s.CompleteTransfer(PendingFTPJob{GameName: "G", Type: "content", SourceDir: makeSource(t, s.App.ToolsDir, "g", 10)})
	record, _ := s.LoadCompletedUpload("G")
	os.RemoveAll(record.Job.SourceDir)
	if _, ok := s.LoadCompletedUpload("G"); ok {
		t.Error("a record without files should not load")
	}
	if len(s.ListCompletedUploads()) != 0 {
		t.Error("a record without files should not be listed")
	}
	if err := s.ResendCompletedUpload("G", ""); err == nil {
		t.Error("resending without files should fail")
	}
}
