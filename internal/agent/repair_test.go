package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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

// A pool's parity is given up by removing SnapRAID's list of its files from
// every disk, with a note that lasts until a sync came to its end. The
// parity files stay, and so does the parity while a run of the pool's works
// on it, a disk isn't there or is being rebuilt from it.
func TestResetParity(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files, units := m.Backend().Files, m.Backend().Units
	mountParityDisks(t, c)
	install(t, c, "snapraid")
	reset := func(check bool) (Result, error) {
		return ResetParity.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{Check: check})
	}
	if _, err := reset(false); !errors.Is(err, ErrNotFound) {
		t.Errorf("a pool with no parity: %v", err)
	}
	parityFile := "/mnt/racksail/media.parity1/snapraid.parity"
	lists := []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"}
	parity := ParityInput{
		Pool: "media", Parity: []string{parityFile}, Content: lists,
		Data: []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}, {Name: "disk2", Dir: "/mnt/racksail/media.disk2"}},
		Sync: system.Schedule{Every: "daily"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}
	if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := reset(false); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "/mnt/racksail/media.disk2 isn't mounted") {
		t.Errorf("without one of the disks: %v", err)
	}
	parity.Data = parity.Data[:1]
	if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil {
		t.Fatal(err)
	}

	note := func(name string) string { return system.SnapraidNotesDir("media") + "/" + name }
	there := func(file string) bool {
		_, err := files.Stat(ctx, file)
		return err == nil
	}
	write := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if err := files.WriteFile(ctx, name, []byte("{}"), 0o600, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	status := func() ParityReport {
		t.Helper()
		r, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	says := func(report string) {
		m.SetProgram("/usr/bin/snapraid", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
			if report == "" {
				t.Error("asked SnapRAID, which can't read its list")
			}
			return system.Output{Stdout: []byte(report)}, nil
		})
	}
	const synced = "Loading state from content files...\nNo sync is in progress.\n0% of the array is not scrubbed.\nNo error detected.\n"
	says(synced)
	old := []string{note(system.SnapraidUnreadableNote), note(system.SnapraidDamageNote), note(system.SnapraidRepairNote)}
	write(append(append([]string{parityFile}, lists...), old[1:]...)...)
	if r := status(); !r.Built || !r.Synced || r.Unreadable || r.Building {
		t.Fatalf("before: %+v", r)
	}

	// The note the runs leave when SnapRAID can't read its list says so
	// without asking SnapRAID again.
	write(old[0])
	says("")
	if r := status(); !r.Unreadable || r.Built || r.Synced {
		t.Errorf("with a list that can't be read: %+v", r)
	}
	if err := files.Remove(ctx, old[0]); err != nil {
		t.Fatal(err)
	}
	says(statusBeforeFirstSync)

	// A disk that is being rebuilt has its files in the parity alone, which
	// a list that can't be read doesn't give back either.
	if _, err := HoldForRebuild.Call(ctx, c, RebuildInput{Pool: "media", Disk: "disk1"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := reset(false); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "disk1 of the pool media is being rebuilt") {
		t.Errorf("while a disk is rebuilt: %v", err)
	}
	write(old[0])

	res, err := reset(true)
	if err != nil || !res.Changed {
		t.Fatalf("the preview: %+v, %v", res, err)
	}
	for _, file := range lists {
		if !slices.Contains(res.Effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: file}) || !there(file) {
			t.Errorf("the preview of %s: %+v", file, res.Effects)
		}
	}
	if there(note(system.SnapraidBuildNote)) || !there(old[0]) {
		t.Error("the preview changed the notes")
	}

	// A list that is a link isn't SnapRAID's.
	if err := errors.Join(files.Remove(ctx, lists[1]), files.Symlink(ctx, parityFile, lists[1])); err != nil {
		t.Fatal(err)
	}
	if _, err := reset(false); !errors.Is(err, ErrInvalidInput) || !there(lists[0]) {
		t.Errorf("with a link for a list: %v", err)
	}
	if err := files.Remove(ctx, lists[1]); err != nil {
		t.Fatal(err)
	}

	// None of the pool's runs may work with the parity meanwhile.
	for _, run := range []string{system.SnapraidUnitName("media", "sync", "service"), system.SnapraidUnitName("media", "scrub", "service"),
		system.PoolTaskUnit("media", "repair", ""), system.PoolTaskUnit("media", "fix", "disk1")} {
		if err := units.WriteUnit(ctx, run, []byte("[Service]\nType=exec\nExecStart=/usr/bin/sleep infinity\n")); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(units.DaemonReload(ctx), units.Start(ctx, run)); err != nil {
			t.Fatal(err)
		}
		if _, err := reset(false); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), run) || !there(lists[0]) {
			t.Errorf("while %s runs: %v", run, err)
		}
		if err := units.Stop(ctx, run); err != nil {
			t.Fatal(err)
		}
	}

	if res, err := reset(false); err != nil || !res.Changed {
		t.Fatalf("giving the parity up: %+v, %v", res, err)
	}
	for _, file := range append(old, append(lists, system.SnapraidRebuildPath("media"))...) {
		if there(file) {
			t.Errorf("%s is still there", file)
		}
	}
	if !there(parityFile) {
		t.Error("removed the parity file, which the sync writes over")
	}
	if r := status(); !r.Building || r.Built || r.Unreadable || len(r.Rebuilding) > 0 {
		t.Errorf("once given up: %+v", r)
	}
	// Asked for again before the sync came to its end, it starts over.
	if _, err := reset(false); err != nil {
		t.Errorf("giving it up again: %v", err)
	}
	// The sync that comes to its end takes the note away; should it not
	// get to that, SnapRAID says the parity covers every file.
	says(synced)
	write(lists...)
	if r := status(); r.Building || !r.Built {
		t.Errorf("once a sync covered every file: %+v", r)
	}
}

// systemd forgets when the server restarts that a pool's last sync failed. The
// sync's own note doesn't, so the pool isn't taken for one whose parity is
// fine, until a sync comes to its end or the parity is given up.
func TestAFailedSyncIsKnownAfterARestart(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	mountParityDisks(t, c)
	install(t, c, "snapraid")
	lists := []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"}
	if _, err := EnsureParity.Call(ctx, c, ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"}, Content: lists,
		Data: []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
		Sync: system.Schedule{Every: "daily"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	m.SetProgram("/usr/bin/snapraid", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("No sync is in progress.\n0% of the array is not scrubbed.\nNo error detected.\n")}, nil
	})
	status := func() ParityReport {
		t.Helper()
		r, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := status(); r.Sync != "idle" || r.Full {
		t.Fatalf("before a sync failed: %+v", r)
	}
	note := system.SnapraidNotesDir("media") + "/" + system.SnapraidFailedNote
	for _, exit := range []int{1, system.SnapraidNoRoom} {
		data, err := system.FormatSnapraidNote(system.SnapraidFailure{Exit: exit})
		if err != nil {
			t.Fatal(err)
		}
		if err := files.WriteFile(ctx, note, data, 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if r := status(); r.Sync != "failed" || r.Full != (exit == system.SnapraidNoRoom) {
			t.Errorf("after a sync that ended with %d: %+v", exit, r)
		}
	}
	if _, err := ResetParity.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := status(); r.Sync != "idle" || r.Full {
		t.Errorf("once the parity was given up: %+v", r)
	}
}

// While one of a pool's runs goes on, what it noted of how far it is goes
// along: not what one that was killed left, nor what is no progress.
func TestParityStatusProgress(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	m := sim.New(sim.Options{Hostname: "agent-test", Clock: func() time.Time { return now }})
	c := NewLocalRuntime(NewRuntime(m.Backend(), RuntimeOptions{Clock: func() time.Time { return now }}))
	files := m.Backend().Files
	if err := makeParityNotes(ctx, &Env{System: m.Backend()}, "media"); err != nil {
		t.Fatal(err)
	}
	note := func(says string) {
		t.Helper()
		if err := files.WriteFile(ctx, system.SnapraidNotesDir("media")+"/"+system.SnapraidProgressNote, []byte(says), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	status := func() *system.SnapraidProgress {
		t.Helper()
		r, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r.Progress
	}
	note(`{"run":"sync","percent":12,"minutesLeft":1471}`)
	if p := status(); p != nil {
		t.Errorf("with no run going on: %+v", p)
	}
	unit := system.SnapraidUnitName("media", "sync", "service")
	units := m.Backend().Units
	if err := errors.Join(units.WriteUnit(ctx, unit, []byte("[Service]\nExecStart=/usr/bin/sleep 9\n")), units.DaemonReload(ctx), units.Start(ctx, unit)); err != nil {
		t.Fatal(err)
	}
	if p := status(); p == nil || *p != (system.SnapraidProgress{Run: "sync", Percent: 12, MinutesLeft: 1471}) {
		t.Errorf("while the sync runs: %+v", p)
	}
	for _, says := range []string{"", "{}", `{"run":"sync","percent":101}`, `{"run":"sync","percent":-1}`, `{"run":"sync","percent":3,"minutesLeft":-2}`, `{"run":"status","percent":3}`, `[12]`} {
		note(says)
		if p := status(); p != nil {
			t.Errorf("%q taken for progress: %+v", says, p)
		}
	}
	note(`{"run":"check","percent":100}`)
	if p := status(); p == nil || p.Run != "check" || p.Percent != 100 || p.MinutesLeft != 0 {
		t.Errorf("while the damaged blocks are checked: %+v", p)
	}
	now = now.Add(progressCounts + time.Second)
	if p := status(); p != nil {
		t.Errorf("long after the run said anything: %+v", p)
	}
}
