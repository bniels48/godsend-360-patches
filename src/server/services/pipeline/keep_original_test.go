package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"godsend/app"
)

func TestKeepOriginalOnlyWhenRequested(t *testing.T) {
	root := t.TempDir()
	a := &app.App{DownloadsDir: filepath.Join(root, "Downloads")}
	s := &Service{App: a}
	src := filepath.Join(root, "Temp", "game_digi.zip")
	os.MkdirAll(filepath.Dir(src), 0755)
	os.WriteFile(src, []byte("archive"), 0644)

	s.keepOriginal("Game", src, "Game (USA).zip")
	if _, err := os.Stat(filepath.Join(a.DownloadsDir, "Game (USA).zip")); err == nil {
		t.Fatal("copy made without being asked")
	}

	a.KeepOriginalMap.Store("Game", true)
	s.keepOriginal("Game", src, "Game (USA).zip")
	kept := filepath.Join(a.DownloadsDir, "Game (USA).zip")
	if data, err := os.ReadFile(kept); err != nil || string(data) != "archive" {
		t.Fatalf("kept copy: %v %q", err, data)
	}
	os.Remove(src) // the pipeline deletes its working copy; the kept one must survive
	if _, err := os.Stat(kept); err != nil {
		t.Fatal("kept copy vanished with the working file")
	}

	// A second run replaces the earlier copy and leaves no .part file behind.
	os.WriteFile(src, []byte("new"), 0644)
	s.keepOriginal("Game", src, "Game (USA).zip")
	if data, _ := os.ReadFile(kept); string(data) != "new" {
		t.Fatalf("not replaced: %q", data)
	}
	entries, _ := os.ReadDir(a.DownloadsDir)
	if len(entries) != 1 {
		t.Fatalf("leftovers: %v", entries)
	}
}
