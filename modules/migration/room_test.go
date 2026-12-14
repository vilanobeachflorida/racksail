package migration

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

func TestToCopy(t *testing.T) {
	sizes := map[string]int64{"site:a.test files": 5000, "database:a dump": 300, "mailbox:jo@a.test mail": 100}
	transfers := []hooks.ImportTransfer{
		{Item: "site:a.test", Data: "files"}, {Item: "database:a", Data: "dump"}, {Item: "mailbox:jo@a.test", Data: "mail"},
	}
	if n := toCopy(sizes, transfers, nil); n != 5400 {
		t.Errorf("a first copy brings %d", n)
	}
	// What earlier copies staged is there already; a failed copy brought
	// nothing, and data that shrank brings nothing.
	staged := []TransferState{
		{Item: "site:a.test", Data: "files", SizeBytes: 4000},
		{Item: "database:a", Data: "dump", SizeBytes: 300, Error: "the dump failed"},
		{Item: "mailbox:jo@a.test", Data: "mail", SizeBytes: 900},
	}
	if n := toCopy(sizes, transfers, staged); n != 1300 {
		t.Errorf("a copy again brings %d", n)
	}
	// A transfer that brings more than its data's size, as a share's copy
	// keeping what an app left out would have brought, counts that; one
	// that says less counts the data's size.
	transfers = []hooks.ImportTransfer{{Item: "share:media", Data: "files", SizeBytes: 7000}, {Item: "site:a.test", Data: "files", SizeBytes: 10}}
	if n := toCopy(map[string]int64{"share:media files": 1000, "site:a.test files": 5000}, transfers, nil); n != 12000 {
		t.Errorf("transfers bringing more or less than their data count %d", n)
	}
}

func TestRoomFits(t *testing.T) {
	r := room{free: 2 << 30, kept: 1 << 30, ok: true}
	if err := r.fits(2<<30, ErrNoRoomToCopy); err != nil {
		t.Errorf("what fits is refused: %v", err)
	}
	err := r.fits(3<<30+512<<20, ErrNoRoomToCopy)
	if !ErrNoRoomToCopy.Is(err) || !strings.Contains(err.Error(), "about 3.5 GiB") || !strings.Contains(err.Error(), "room for 2 GiB") ||
		!strings.Contains(err.Error(), "keeps 1 GiB free") {
		t.Errorf("err = %v", err)
	}
	if err := (room{}).fits(1<<60, ErrNoRoomToCopy); err != nil {
		t.Errorf("a server that can't tell its room refuses: %v", err)
	}
	for n, want := range map[int64]string{0: "0 bytes", 1023: "1023 bytes", 1536: "1.5 KiB", 5 << 20: "5 MiB", 3 << 40: "3 TiB"} {
		if got := sizeText(n); got != want {
			t.Errorf("sizeText(%d) = %q, want %q", n, got, want)
		}
	}
}

// A copy is given what the disk has free, however many TiB that is, as a
// share of media or a VM's disk image can take more than an extraction
// may write; a server that can't tell gives no limit a disk could reach.
func TestRoomForCopies(t *testing.T) {
	for _, c := range []struct {
		r    room
		want int64
	}{
		{room{free: 2 << 30, ok: true}, 2 << 30},
		{room{free: 12 << 40, ok: true}, 12 << 40},
		{room{free: 0, ok: true}, 1},
		{room{}, remote.MaxCopyBytes},
	} {
		if got := c.r.forCopies(); got != c.want {
			t.Errorf("%+v gives copies %d, want %d", c.r, got, c.want)
		}
	}
	if got := (room{free: 12 << 40, ok: true}).forCopies(); got <= remote.MaxExtractBytes {
		t.Errorf("12 TiB free gives copies %d", got)
	}
}

// Copies that don't fit on the disk, with what the server keeps free,
// stop before anything is copied.
func TestCopiesNeedRoom(t *testing.T) {
	f := newFlow(t, "192.0.2.104")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	if err := f.m.setStatus(ctx, id, func(st *MigrationStatus) {
		for i := range st.Inventory.Accounts {
			for j, it := range st.Inventory.Accounts[i].Items {
				if it.Key == "site:example.com" {
					st.Inventory.Accounts[i].Items[j].Data[0].SizeBytes = 1 << 50
				}
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionSync}}})
	f.Settle(t)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" })
	if !strings.Contains(mig.Status.Failed, "The copies need about 1 PiB") || mig.Status.Stage != StageScanned {
		t.Fatalf("after copies that don't fit: %s, %q", mig.Status.Stage, mig.Status.Failed)
	}
	if f.exists(t, stagedPath(t, mig, "database:acme_wp", "dump")) {
		t.Error("something was copied")
	}
}
