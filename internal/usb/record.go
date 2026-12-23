package usb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/semver"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Record is what the data pool notes about what ran on the server, for its
// next start: the stick can't say it while it is pulled out.
type Record struct {
	// Works is the image that proved itself last.
	Works string `json:"works,omitempty"`
	// Database is the version of Racksail that used the panel's database
	// last, which an older one can't read.
	Database string `json:"database,omitempty"`
	// Resume is the version whose database the panel gets back once the
	// server starts without someone picking an image in the stick's menu:
	// an image that is picked runs once, with a database of its own.
	Resume string `json:"resume,omitempty"`
	// Program is a Racksail that was updated without a restart. The server
	// runs it from the pool until the stick has an image with it.
	Program *Program `json:"program,omitempty"`
	// WentBack is the last image the server gave up on.
	WentBack *WentBack `json:"wentBack,omitempty"`
}

// Program is a Racksail that runs in the place of an image's own.
type Program struct {
	Version string `json:"version"`
	// Instead is the version of the image's own when it took over.
	Instead string `json:"instead"`
	// Proved says that it works.
	Proved bool `json:"proved"`
}

// standsIn reports whether the program runs in the place of the one in the
// image a server started: the one it took over from, or any that is older,
// since an update mustn't be undone by an image that waited on the stick
// for longer. Whoever picks an image in the stick's menu gets it as it was.
func (p Program) standsIn(st State) bool {
	own := RacksailVersion(st.Image)
	return !st.Chosen && (p.Instead == own || olderThan(own, p.Version))
}

// WentBack is an image the server doesn't run any more: one that didn't
// prove itself, or that someone went back from.
type WentBack struct {
	Image string `json:"image" doc:"The image the server went back from"`
	// Reason is why; empty for one that never got to say it.
	Reason string `json:"reason,omitempty" doc:"Why it did, if the image started far enough to say so"`
	// ByHand says that someone asked for it.
	ByHand bool `json:"byHand,omitempty" doc:"Whether someone asked for it"`
}

// Left reports whether someone went back from an image with a version of
// Racksail, which they don't want again without asking for it.
func (w *WentBack) Left(version string) bool {
	return w != nil && w.ByHand && RacksailVersion(w.Image) == version
}

// RecordFile is the record on the pool the server runs with. The folders
// beside it hold the programs and the panel's databases.
const (
	RecordFile    = DataDir + "/versions.json"
	programsName  = "programs"
	databasesName = "databases"
)

// programFile is the program every unit runs.
const programFile = "/usr/local/bin/racksail"

// ErrNewer says that the panel's database is from a newer Racksail than the
// one that runs.
var ErrNewer = errors.New("the server's data is from a newer Racksail")

// ReadRecord reads the record of the pool the server runs with; a new one
// has none.
func ReadRecord(ctx context.Context, files system.Files) (Record, error) {
	return readRecordIn(ctx, files, DataDir)
}

func readRecordIn(ctx context.Context, files system.Files, data string) (Record, error) {
	var r Record
	raw, err := files.ReadFile(ctx, path.Join(data, path.Base(RecordFile)), 1<<20)
	if errors.Is(err, system.ErrNotFound) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, fmt.Errorf("reading which versions ran: %w", err)
	}
	return r, nil
}

func writeRecord(ctx context.Context, files system.Files, r Record) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return files.WriteFile(ctx, RecordFile, append(raw, '\n'), 0o644, system.Owner{})
}

// note changes the record of the pool the server runs with.
func note(ctx context.Context, files system.Files, change func(*Record)) error {
	r, err := ReadRecord(ctx, files)
	if err != nil {
		return err
	}
	before, _ := json.Marshal(r)
	change(&r)
	if after, _ := json.Marshal(r); slices.Equal(before, after) {
		return nil
	}
	return writeRecord(ctx, files, r)
}

// settle has the Racksail that should run be the one that does, with a
// panel's database it can read, before either is used: the program a server
// was updated to without a restart takes the place of the image's, and the
// database of a server that went back to an earlier version is the one that
// version had.
func settle(ctx context.Context, sys *system.Backend, st *State, log func(string)) error {
	rec, err := ReadRecord(ctx, sys.Files)
	if err != nil {
		return err
	}
	if rec.Works != "" && rec.Works == st.Failed {
		return errNotTold
	}
	if st.Trial && rec.WentBack != nil && rec.WentBack.Image == st.Image {
		// The stick was away when this image's Racksail was rolled back.
		err := leaveTrial(ctx, sys, *st)
		if err == nil {
			return ErrStartAgain
		}
		// A stick that can't be written would only try it again.
		log("having the stick start the image before " + st.Image + ": " + err.Error())
	}
	before := rec
	if st.Failed != "" && (rec.WentBack == nil || rec.WentBack.Image != st.Failed) {
		rec.WentBack = &WentBack{Image: st.Failed}
	}
	version := RacksailVersion(st.Image)
	if p := rec.Program; p != nil && p.standsIn(*st) {
		if err := showProgram(ctx, sys, *p); err != nil {
			return err
		}
		log("Racksail " + p.Version + " runs from the data pool until the stick has it")
		version = p.Version
		if !p.Proved {
			if err := sys.Files.WriteFile(ctx, ProvingFile, nil, 0o644, system.Owner{}); err != nil {
				return err
			}
		}
	}
	if !st.Chosen {
		rec.Resume = ""
	}
	if rec.Database != "" && rec.Database != version {
		if st.Chosen && rec.Resume == "" {
			rec.Resume = rec.Database
		}
		back := version
		if !olderThan(version, rec.Database) {
			// A newer one takes over what is there, or what was before
			// someone picked another image.
			if back = before.Resume; st.Chosen || olderThan(version, back) {
				back = ""
			}
		}
		if err := switchDatabase(ctx, sys, rec.Database, back, log); err != nil {
			return err
		}
		if err := dropDatabases(ctx, sys, *st); err != nil {
			log("removing old copies of the panel's database: " + err.Error())
		}
	}
	if rec.Database = version; rec == before {
		return nil
	}
	return writeRecord(ctx, sys.Files, rec)
}

// errNotTold says that an image proved itself while the stick was pulled
// out, so GRUB took it for one that doesn't work.
var errNotTold = errors.New("the stick was away when its new image proved itself")

// ProvingFile is there while what the server runs, its image or its
// Racksail, hasn't proved itself.
const ProvingFile = RunDir + "/trial"

// The panel's database, which nothing has open while these move it.
const panelDatabase = system.StateDir + "/state.db"

// panelUser owns it.
const panelUser = "racksail"

// databaseOf is the folder with the database as a version of Racksail had it
// when another one took over.
func databaseOf(version string) string { return path.Join(DataDir, databasesName, version) }

// switchDatabase sets the panel's database aside as the one a version of
// Racksail had, since a newer one changes it to its liking, and gives the
// panel the one that back had, unless that is empty.
func switchDatabase(ctx context.Context, sys *system.Backend, was, back string, log func(string)) error {
	if _, err := sys.Files.Stat(ctx, panelDatabase); errors.Is(err, system.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if back != "" {
		if _, err := sys.Files.Stat(ctx, databaseOf(back)); errors.Is(err, system.ErrNotFound) {
			return fmt.Errorf("%w: it was used with %s last, and the stick starts %s", ErrNewer, was, back)
		} else if err != nil {
			return err
		}
	}
	if err := keepDatabase(ctx, sys, was, panelDatabase); err != nil {
		return fmt.Errorf("setting the panel's database aside: %w", err)
	}
	if back == "" {
		return nil
	}
	log(fmt.Sprintf("the panel has the settings it had with Racksail %s; those from %s are in %s", back, was, databaseOf(was)))
	if err := returnDatabase(ctx, sys, back); err != nil {
		return fmt.Errorf("putting the panel's database back: %w", err)
	}
	return nil
}

// olderThan reports whether a version of Racksail comes before another. A
// version nobody can read is taken for a new one.
func olderThan(a, b string) bool {
	va, err1 := semver.Parse(a)
	vb, err2 := semver.Parse(b)
	return err1 == nil && err2 == nil && va.Compare(vb) < 0
}

// keepDatabase sets a database aside as the one a version had.
func keepDatabase(ctx context.Context, sys *system.Backend, version, from string) error {
	dir := databaseOf(version)
	tmp := dir + half
	if err := sys.Files.Mkdir(ctx, path.Dir(dir), 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	if err := removeAll(ctx, sys.Files, tmp); err != nil {
		return err
	}
	if err := sys.Files.Mkdir(ctx, tmp, 0o700, system.Owner{}); err != nil {
		return err
	}
	// What was written last may only be in the log beside it.
	for _, suffix := range []string{"", "-wal"} {
		err := copyFile(ctx, sys.Files, from+suffix, path.Join(tmp, path.Base(panelDatabase)+suffix), 0o600, system.Owner{})
		if err != nil && (suffix == "" || !errors.Is(err, system.ErrNotFound)) {
			return err
		}
	}
	if err := removeAll(ctx, sys.Files, dir); err != nil {
		return err
	}
	return sys.Files.Rename(ctx, tmp, dir)
}

func removeAll(ctx context.Context, files system.Files, name string) error {
	if err := files.RemoveAll(ctx, name); err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return nil
}

// dropDatabases removes the databases of versions nobody can go back to:
// those of the images on the stick stay, and the newest.
func dropDatabases(ctx context.Context, sys *system.Backend, st State) error {
	list, err := sys.Files.ReadDir(ctx, path.Dir(databaseOf("x")))
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	slices.SortFunc(list, func(a, b system.FileInfo) int { return b.ModTime.Compare(a.ModTime) })
	for i, f := range list {
		if name := path.Base(f.Path); i == 0 || name == RacksailVersion(st.Image) || name == RacksailVersion(st.Previous) {
			continue
		}
		if err := removeAll(ctx, sys.Files, f.Path); err != nil {
			return err
		}
	}
	return nil
}

// returnDatabase gives the panel the database a version had.
func returnDatabase(ctx context.Context, sys *system.Backend, version string) error {
	// The log of the one that goes must not be read with the other.
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := removeAll(ctx, sys.Files, panelDatabase+suffix); err != nil {
			return err
		}
	}
	for _, suffix := range []string{"", "-wal"} {
		err := copyFile(ctx, sys.Files, path.Join(databaseOf(version), path.Base(panelDatabase)+suffix), panelDatabase+suffix, 0o640, system.Owner{User: panelUser, Group: panelUser})
		if err != nil && (suffix == "" || !errors.Is(err, system.ErrNotFound)) {
			return err
		}
	}
	return nil
}

func copyFile(ctx context.Context, files system.Files, from, to string, mode uint32, owner system.Owner) error {
	in, err := files.Open(ctx, from)
	if err != nil {
		return err
	}
	defer in.Close()
	return files.WriteFrom(ctx, to, in, fileMode(mode), owner)
}

func (p Program) path() string { return path.Join(DataDir, programsName, "racksail-"+p.Version) }

// showProgram puts a program on the pool in the place of the image's. It is
// mounted there, since a copy would take as much memory as it is large.
func showProgram(ctx context.Context, sys *system.Backend, p Program) error {
	if err := hideProgram(ctx, sys); err != nil {
		return err
	}
	// Mounts.Mount only takes folders.
	if _, err := run(ctx, sys, progMount, "-t", "none", "-o", "bind", "--", p.path(), programFile); err != nil {
		return fmt.Errorf("running Racksail %s from the data pool: %w", p.Version, err)
	}
	return nil
}

// hideProgram has the image's own program show again. What runs from the
// other goes on until it is restarted.
func hideProgram(ctx context.Context, sys *system.Backend) error {
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return err
	}
	for _, m := range mounts {
		if m.Target == programFile {
			if _, err := run(ctx, sys, progUmount, "--lazy", "--", programFile); err != nil {
				return err
			}
		}
	}
	return nil
}

// NewProgram is a Racksail to run in the place of the one that does.
type NewProgram struct {
	// File is the program, of the version given.
	File    string
	Version string
	// Database is a copy of the panel's database as the one that runs has
	// it, for a server that goes back to that one later. A server that goes
	// back now has none.
	Database string
	// Proved says that it ran on this server before. Any other has to prove
	// itself first, as ProveProgram says it did.
	Proved bool
}

// UseProgram puts another Racksail in the place of the one that runs, whose
// services have to be restarted for it.
func UseProgram(ctx context.Context, sys *system.Backend, n NewProgram) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok || st.Phase != PhaseReady {
		return ErrNoData
	}
	if _, err := semver.Parse(n.Version); err != nil {
		return err
	}
	rec, err := ReadRecord(ctx, sys.Files)
	if err != nil {
		return err
	}
	if n.Database != "" {
		was := rec.Database
		if was == "" {
			was = RacksailVersion(st.Image)
		}
		if err := keepDatabase(ctx, sys, was, n.Database); err != nil {
			return fmt.Errorf("setting the panel's database aside: %w", err)
		}
		if err := dropDatabases(ctx, sys, st); err != nil {
			return err
		}
	}
	p := Program{Version: n.Version, Instead: RacksailVersion(st.Image), Proved: n.Proved}
	rec.Database, rec.Resume, rec.Program = n.Version, "", &p
	if p.Version == p.Instead {
		rec.Program = nil
		if err := hideProgram(ctx, sys); err != nil {
			return err
		}
	} else {
		if err := mkdirAll(ctx, sys.Files, path.Dir(p.path())); err != nil {
			return err
		}
		if err := copyFile(ctx, sys.Files, n.File, p.path(), 0o755, system.Owner{}); err != nil {
			return fmt.Errorf("putting Racksail %s on the data pool: %w", n.Version, err)
		}
		if err := showProgram(ctx, sys, p); err != nil {
			return err
		}
	}
	if err := writeRecord(ctx, sys.Files, rec); err != nil {
		return err
	}
	return dropPrograms(ctx, sys, rec)
}

// ErrNoData says that a server keeps its own data in memory, or waits for
// the pool with it, so that nothing it is updated to would stay.
var ErrNoData = errors.New("the server has no pool with its own data")

// dropPrograms removes the programs the server doesn't run any more.
func dropPrograms(ctx context.Context, sys *system.Backend, rec Record) error {
	list, err := sys.Files.ReadDir(ctx, path.Join(DataDir, programsName))
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range list {
		if rec.Program != nil && f.Path == rec.Program.path() {
			continue
		}
		if err := sys.Files.RemoveAll(ctx, f.Path); err != nil {
			return err
		}
	}
	return nil
}

// ProveProgram says that the program UseProgram put in place works. The
// stick gets an image with it, for the next start.
func ProveProgram(ctx context.Context, sys *system.Backend) error {
	rec, err := ReadRecord(ctx, sys.Files)
	if err != nil {
		return err
	}
	if rec.Program != nil {
		p := *rec.Program
		p.Proved = true
		if err := wantAgain(ctx, sys, &rec, p.Version); err != nil {
			return err
		}
		rec.Program = &p
		if err := writeRecord(ctx, sys.Files, rec); err != nil {
			return err
		}
	}
	return removeAll(ctx, sys.Files, ProvingFile)
}

// wantAgain has the stick take a Racksail that RollBack kept off it, since
// someone installed that one once more.
func wantAgain(ctx context.Context, sys *system.Backend, rec *Record, version string) error {
	st, _, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	image, err := imageWith(ctx, sys.Files, st, version)
	if err != nil || rec.WentBack == nil || !rec.WentBack.ByHand || rec.WentBack.Image != image {
		return err
	}
	rec.WentBack = nil
	return removeAll(ctx, sys.Files, leaveImageFile)
}
