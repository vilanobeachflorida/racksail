//go:build linux

package installer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatchDirWakesForFilesLeftThere(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dir := t.TempDir()
	changes, err := watchDir(ctx, dir)
	if err != nil || changes == nil {
		t.Fatalf("watch = %v, %v", changes, err)
	}
	woken := func(what string) {
		t.Helper()
		select {
		case <-changes:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s didn't wake the watch", what)
		}
	}
	// A file renamed into place, as both sides leave theirs.
	tmp := filepath.Join(dir, ".x.tmp")
	if err := os.WriteFile(tmp, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	woken("writing the temporary file")
	if err := os.Rename(tmp, filepath.Join(dir, "x.request")); err != nil {
		t.Fatal(err)
	}
	woken("the rename")
	cancel()
	select {
	case _, ok := <-changes:
		for ok {
			_, ok = <-changes
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watch didn't end with its context")
	}
}
