package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A repair needs every disk of the pool mounted. It binds them and the
// directory its pool's runs note what they found in, which EnsureParity
// makes; the note of the last repair goes as it starts, so whoever follows
// it knows it ended once the note is back.
func TestParityRepair(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	mountParityDisks(t, c)
	install(t, c, "snapraid")
	parity := ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"},
		Data:    []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}, {Name: "disk2", Dir: "/mnt/racksail/media.disk2"}},
		Sync:    system.Schedule{Every: "daily"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}
	repair := func(check bool) (Result, error) {
		return StartPoolTask.Call(ctx, c, PoolTaskInput{Pool: "media", Task: "repair"}, CallOptions{Check: check})
	}
	if _, err := repair(false); !errors.Is(err, ErrNotFound) {
		t.Errorf("a repair of a pool with no parity: %v", err)
	}
	if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if info, err := files.Stat(ctx, system.SnapraidNotesDir("media")); err != nil || !info.IsDir() {
		t.Fatalf("the notes' directory: %+v, %v", info, err)
	}
	if _, err := repair(false); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "/mnt/racksail/media.disk2") {
		t.Errorf("a repair without one of the disks: %v", err)
	}
	parity.Data = parity.Data[:1]
	if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil {
		t.Fatal(err)
	}

	note := system.SnapraidNotesDir("media") + "/" + system.SnapraidRepairNote
	old, _ := system.FormatSnapraidNote(system.SnapraidRepair{Fixed: 4})
	if err := files.WriteFile(ctx, note, old, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	res, err := repair(true)
	if err != nil || !slices.Contains(res.Effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: note}) {
		t.Errorf("the preview of a repair: %+v, %v", res, err)
	}
	if _, err := files.Stat(ctx, note); err != nil {
		t.Errorf("the preview took the note away: %v", err)
	}

	gone := false
	m.SetProgram(system.PackagedRacksail, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		_, err := m.Backend().Files.Stat(ctx, note)
		gone = errors.Is(err, system.ErrNotFound)
		return system.Output{}, nil
	})
	if _, err := repair(false); err != nil {
		t.Fatal(err)
	}
	if !gone {
		t.Error("the repair started with the last one's note")
	}
	unit, err := m.Backend().Units.ReadUnit(ctx, system.PoolTaskUnit("media", "repair", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := unitDirective(unit, "ExecStart"); got != system.PackagedRacksail+" parity-run --lock media -- repair" {
		t.Errorf("the repair runs %q", got)
	}
	notes := system.SnapraidNotesDir("media")
	if where, err := readConfinedView(t, files, unit).resolve(ctx, notes); err != nil || where != notes || !strings.Contains(string(unit), "\nBindPaths=-"+notes+"\n") {
		t.Errorf("the repair writes its notes in %q, %v:\n%s", where, err, unit)
	}

	damage, _ := system.FormatSnapraidNote(system.SnapraidDamage{Blocks: 1, Files: system.SnapraidFiles{Files: []system.SnapraidFile{{Disk: "disk1", Path: "film.mkv"}}, Count: 1}})
	if err := files.WriteFile(ctx, system.SnapraidNotesDir("media")+"/"+system.SnapraidDamageNote, damage, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	rep, _ := system.FormatSnapraidNote(system.SnapraidRepair{Fixed: 1, Unrecoverable: system.SnapraidFiles{Files: []system.SnapraidFile{{Disk: "disk1", Path: "show.mkv"}}, Count: 1}})
	if err := files.WriteFile(ctx, note, rep, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	report, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
	if err != nil || report.Repair != "idle" || report.Damaged == nil || report.Damaged.Files.Files[0].Path != "film.mkv" ||
		report.Repaired == nil || report.Repaired.Unrecoverable.Count != 1 {
		t.Fatalf("after the repair: %+v, %v", report, err)
	}
	// A note that says what can't be is left out until a run writes it
	// again.
	if err := files.WriteFile(ctx, system.SnapraidNotesDir("media")+"/"+system.SnapraidDamageNote, []byte(`{"files":{"files":[{"disk":"../x","path":"a"}],"count":1}}`), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if report, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{}); err != nil || report.Damaged != nil || report.Repaired == nil {
		t.Errorf("with a note that can't be read: %+v, %v", report, err)
	}

	if _, err := RemovePoolServices.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, system.SnapraidNotesDir("media")); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the pool's notes are left: %v", err)
	}
	if st, err := m.Backend().Units.Status(ctx, system.PoolTaskUnit("media", "repair", "")); err != nil || st.LoadState != "not-found" {
		t.Errorf("the repair's service is left: %+v, %v", st, err)
	}
}
