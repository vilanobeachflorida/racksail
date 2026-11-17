package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPromote restores the database from the replica between stopping and
// starting the panel, keeping the server's own database aside, and puts
// that back when the restore fails.
func TestPromote(t *testing.T) {
	dir := t.TempDir()
	replica := filepath.Join(dir, "replica")
	litestream := filepath.Join(dir, "litestream")
	database := filepath.Join(dir, "state", "state.db")
	for _, d := range []string{replica, filepath.Dir(database)} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{litestream, database, database + "-wal"} {
		if err := os.WriteFile(f, []byte("own"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 16, 23, 0, 0, 0, time.UTC)
	var ran []string
	run := func(ctx context.Context, name string, args ...string) error {
		ran = append(ran, filepath.Base(name)+" "+strings.Join(args, " "))
		if filepath.Base(name) == "litestream" {
			return os.WriteFile(database, []byte("restored"), 0o600)
		}
		return nil
	}
	var out bytes.Buffer
	p := promotion{Database: database, Replica: replica, Litestream: litestream, Run: run, Now: now}
	if err := promote(t.Context(), &out, p); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"systemctl stop racksail-panel.service",
		"litestream restore -o " + database + " file://" + replica,
		"systemctl start racksail-panel.service",
	}
	if !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if b, _ := os.ReadFile(database); string(b) != "restored" {
		t.Errorf("the database holds %q, want the restored one", b)
	}
	kept := database + ".before-promote-20261116T230000Z"
	for _, f := range []string{kept, kept + "-wal"} {
		if b, err := os.ReadFile(f); err != nil || string(b) != "own" {
			t.Errorf("%s: %q, %v; want the server's own database kept", f, b, err)
		}
	}

	// A failed restore gives the server its own database back.
	if err := os.WriteFile(database, []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran = nil
	p.Now = now.Add(time.Hour)
	p.Run = func(ctx context.Context, name string, args ...string) error {
		ran = append(ran, filepath.Base(name))
		if filepath.Base(name) == "litestream" {
			return errors.New("no snapshots")
		}
		return nil
	}
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "no snapshots") {
		t.Fatalf("a failed restore: %v", err)
	}
	if b, _ := os.ReadFile(database); string(b) != "own" {
		t.Errorf("after a failed restore the database holds %q, want the server's own", b)
	}
	if want := []string{"systemctl", "litestream"}; !slices.Equal(ran, want) {
		t.Errorf("after a failed restore ran %q, want %q: the panel stays stopped", ran, want)
	}

	// A server without the replica isn't the standby.
	p.Replica = filepath.Join(dir, "missing")
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "no replica") {
		t.Errorf("without a replica: %v", err)
	}
}
