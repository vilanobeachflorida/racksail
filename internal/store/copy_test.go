package store

import (
	"context"
	"path/filepath"
	"testing"
)

// A copy of the database is taken while a write transaction is open: it
// waits for nothing, holds what was committed, and the transaction goes on
// and commits afterwards.
func TestCopyTo(t *testing.T) {
	ctx := context.Background()
	w := newAtomicWorld(t)
	if err := w.note(ctx, "committed"); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "copy.db")
	err := w.db.Atomic(ctx, func(ctx context.Context) error {
		if err := w.note(ctx, "uncommitted"); err != nil {
			return err
		}
		return w.db.CopyTo(context.Background(), dest)
	})
	if err != nil {
		t.Fatalf("copying while a transaction is open: %v", err)
	}
	if n := w.notes(t); n != 2 {
		t.Errorf("the transaction committed %d notes, not 2", n)
	}
	copied, err := OpenDB(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	var n int
	if err := copied.Reader().QueryRow(`SELECT count(*) FROM notes`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the copy holds %d notes, %v; only the committed one belongs in it", n, err)
	}
	if err := w.db.CopyTo(ctx, dest); err == nil {
		t.Error("a copy over a file that exists was taken")
	}
	if err := w.db.CopyTo(ctx, "copy.db"); err == nil {
		t.Error("a copy to a relative path was taken")
	}
}
