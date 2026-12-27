package system

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// What a repair of a parity pool runs, in turn. fix -e rewrites the
// blocks a sync or a scrub marked bad from parity, in the files that
// didn't change since the last sync, and renames those whose blocks the
// parity can't give back. scrub -p bad checks the marked blocks again,
// which takes the mark off those that are whole now. check -e -a then
// reads the files that hold the blocks still marked, without the parity,
// and names those that are damaged; it changes nothing.
var (
	snapraidFixBad   = []string{"fix", "-e"}
	snapraidRescrub  = []string{"scrub", "-p", "bad"}
	snapraidCheckBad = []string{"check", "-e", "-a"}
)

// snapraidFilesKept is how many files of each list a note keeps.
const snapraidFilesKept = 100

// SnapraidFile is a file of a parity pool, by the data disk it is on.
type SnapraidFile struct {
	Disk string `json:"disk" doc:"The data disk the file is on, by its name in the pool, such as disk1"`
	Path string `json:"path" doc:"Where the file is on that disk, from the disk's top"`
}

// SnapraidFiles are files SnapRAID named: the first of them, and how many
// it named in all.
type SnapraidFiles struct {
	Files []SnapraidFile `json:"files,omitempty" maxItems:"100" doc:"The files, the first 100 of them"`
	Count int            `json:"count" minimum:"0" doc:"How many there are in all"`
}

func (f *SnapraidFiles) add(file SnapraidFile) {
	if len(f.Files) < snapraidFilesKept {
		f.Files = append(f.Files, file)
	}
	f.Count++
}

// without leaves out the files of other, as those a fix renamed, which a
// check after it finds gone under their old names.
func (f SnapraidFiles) without(other SnapraidFiles) SnapraidFiles {
	var out SnapraidFiles
	gone := 0
	for _, file := range f.Files {
		if slices.Contains(other.Files, file) {
			gone++
			continue
		}
		out.Files = append(out.Files, file)
	}
	out.Count = max(len(out.Files), f.Count-gone)
	return out
}

func (f SnapraidFiles) check() error {
	if len(f.Files) > snapraidFilesKept || f.Count < len(f.Files) {
		return fmt.Errorf("%d files named of %d: %w", len(f.Files), f.Count, ErrInvalid)
	}
	for _, file := range f.Files {
		if !SnapraidDiskName(file.Disk) || file.Path == "" || len(file.Path) > 4096 {
			return fmt.Errorf("file %q on %q: %w", file.Path, file.Disk, ErrInvalid)
		}
	}
	return nil
}

// SnapraidDamage is what the latest check of a parity pool's blocks
// marked bad found: the files that hold such blocks and no longer match
// what their parity was worked out from. Blocks of the parity, blocks that
// read back whole and blocks of files that changed since the last sync are
// in none of them.
type SnapraidDamage struct {
	Checked time.Time     `json:"checked" doc:"When the blocks marked bad were checked"`
	Blocks  int           `json:"blocks" minimum:"0" doc:"How many damaged blocks the check found in the files"`
	Files   SnapraidFiles `json:"files" doc:"The files that hold damaged blocks"`
}

// SnapraidRepair is how the latest repair of a parity pool's damaged
// blocks went.
type SnapraidRepair struct {
	Finished time.Time `json:"finished" doc:"When it ended"`
	Fixed    int       `json:"fixed" minimum:"0" doc:"How many blocks it rewrote from parity, of files or of the parity itself"`
	// Recovered are the files the fix repaired, and Unrecoverable those
	// whose blocks the parity couldn't give back, which it renamed.
	Recovered     SnapraidFiles `json:"recovered" doc:"The files it repaired"`
	Unrecoverable SnapraidFiles `json:"unrecoverable" doc:"The files whose damaged blocks the parity couldn't give back, which it renamed with .unrecoverable added to their names"`
	// Left are the blocks the scrub after the fix still found damaged.
	Left    int    `json:"left" minimum:"0" doc:"How many blocks the check after it still found damaged"`
	Stopped bool   `json:"stopped,omitempty" doc:"Whether it was told to stop before its end, as when the server shuts down"`
	Failed  string `json:"failed,omitempty" doc:"What went wrong, when it couldn't come to its end"`
}

// Exit is what racksail parity-run ends a repair with: SnapraidStopped
// when it was told to stop, which the next repair goes on from, 1 when it
// failed, and SnapraidPartial when it came to its end without repairing
// all, as a rebuild does.
func (r SnapraidRepair) Exit() int {
	switch {
	case r.Stopped:
		return SnapraidStopped
	case r.Failed != "":
		return 1
	case r.Unrecoverable.Count > 0 || r.Left > 0:
		return SnapraidPartial
	}
	return 0
}

// SnapraidNotesDir is where a parity pool's runs note what they found, for
// the agent to read: which files hold damaged blocks, how the last repair
// went, and whether SnapRAID's list of the pool's files can be read at all.
// It is the only place of the agent's own that they write.
func SnapraidNotesDir(pool string) string { return ParityStateDir + "/" + pool }

// The notes in SnapraidNotesDir.
const (
	SnapraidDamageNote = "damage.json"
	SnapraidRepairNote = "repair.json"
	// SnapraidFailedNote is there while the pool's last sync failed, and
	// says how, as a SnapraidFailure: systemd knows that only until the
	// server restarts. The next sync that comes to its end takes it away.
	SnapraidFailedNote = "failed.json"
)

// SnapraidFailure is how a pool's last sync failed.
type SnapraidFailure struct {
	// Exit is the status it ended with, such as SnapraidNoRoom.
	Exit int `json:"exit"`
}

// snapraidNotesBinding lets a run of racksail parity-run write its pool's
// notes. A directory that isn't there, as before the agent made it, leaves
// the run without the notes rather than failing it.
func snapraidNotesBinding(pool string) string {
	return "BindPaths=-" + SnapraidNotesDir(pool) + "\n"
}

// FormatSnapraidNote writes a note as the agent reads it.
func FormatSnapraidNote(note any) ([]byte, error) {
	data, err := json.Marshal(note)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// ParseSnapraidDamage reads the note of which files hold damaged blocks.
func ParseSnapraidDamage(data []byte) (SnapraidDamage, error) {
	var d SnapraidDamage
	if err := json.Unmarshal(data, &d); err != nil {
		return SnapraidDamage{}, fmt.Errorf("the note of damaged files: %w", err)
	}
	if d.Blocks < 0 {
		return SnapraidDamage{}, fmt.Errorf("%d damaged blocks: %w", d.Blocks, ErrInvalid)
	}
	return d, d.Files.check()
}

// ParseSnapraidRepair reads the note of how the last repair went.
func ParseSnapraidRepair(data []byte) (SnapraidRepair, error) {
	var r SnapraidRepair
	if err := json.Unmarshal(data, &r); err != nil {
		return SnapraidRepair{}, fmt.Errorf("the note of the last repair: %w", err)
	}
	if r.Fixed < 0 || r.Left < 0 || len(r.Failed) > 1024 {
		return SnapraidRepair{}, fmt.Errorf("the note of the last repair: %w", ErrInvalid)
	}
	if err := r.Recovered.check(); err != nil {
		return SnapraidRepair{}, err
	}
	return r, r.Unrecoverable.check()
}

// SnapraidRunner runs SnapRAID on a pool with the arguments given, as
// racksail parity-run does, and reports what its log said, as
// ReadSnapraidLog reads it, and its exit status, -1 when a signal ended it.
// It fails only when SnapRAID couldn't be run at all.
type SnapraidRunner func(args []string) (SnapraidLog, int, error)

// CheckSnapraidDamage asks SnapRAID which files hold the blocks of a pool
// that are marked bad: check -e -a reads those of them that didn't change
// since the last sync, whole, without the parity. It reports nil when the
// check didn't come to its end.
func CheckSnapraidDamage(run SnapraidRunner, now time.Time) (*SnapraidDamage, error) {
	said, _, err := run(snapraidCheckBad)
	if err != nil || said.Stopped || said.Exit == "" {
		return nil, err
	}
	return &SnapraidDamage{Checked: now.UTC(), Blocks: said.Found, Files: said.Damaged}, nil
}

// RepairSnapraid repairs the blocks of a pool that a sync or a scrub
// marked bad. The fix rewrites them from parity, in the files that didn't
// change since the last sync, and renames those whose blocks the parity
// can't give back, adding .unrecoverable to their names. It changes
// nothing of what SnapRAID knows of the blocks, so they stay marked until
// the scrub after it finds them whole. What is still damaged then is
// checked for the files that hold it. It reports how the repair went, and
// the files still damaged, nil when it didn't get as far as knowing.
func RepairSnapraid(run SnapraidRunner, now func() time.Time) (SnapraidRepair, *SnapraidDamage, error) {
	var rep SnapraidRepair
	end := func(failed string, err error) (SnapraidRepair, *SnapraidDamage, error) {
		rep.Finished, rep.Failed = now().UTC(), failed
		return rep, nil, err
	}
	fix, _, err := run(snapraidFixBad)
	if err != nil {
		return end("SnapRAID couldn't be started to repair the damaged blocks", err)
	}
	rep.Fixed, rep.Recovered, rep.Unrecoverable = fix.Fixed, fix.Recovered, fix.Lost
	switch {
	case fix.Unreadable:
		return end("SnapRAID can't read its list of the pool's files on any of the pool's disks", nil)
	case fix.Stopped:
		rep.Stopped = true
		return end("", nil)
	case fix.Exit == "":
		return end("SnapRAID's repair of the damaged blocks didn't come to its end", nil)
	}
	scrub, _, err := run(snapraidRescrub)
	if err != nil {
		return end("SnapRAID couldn't be started to check the repaired blocks", err)
	}
	switch {
	case scrub.Stopped:
		rep.Stopped = true
		return end("", nil)
	case scrub.Exit == "":
		return end("SnapRAID's check of the repaired blocks didn't come to its end", nil)
	}
	rep.Left, rep.Finished = scrub.Bad(), now().UTC()
	if rep.Left == 0 {
		return rep, &SnapraidDamage{Checked: rep.Finished}, nil
	}
	damage, err := CheckSnapraidDamage(run, rep.Finished)
	if damage != nil {
		damage.Files = damage.Files.without(rep.Unrecoverable)
	}
	return rep, damage, err
}
