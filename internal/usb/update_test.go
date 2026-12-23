package usb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// updated is a server with a pool that runs from its stick, whose panel's
// database says so.
func updated(t *testing.T) *machine {
	t.Helper()
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.withStick()
	m.plug("")
	m.write(panelDatabase, "as 1.2.3 had it")
	m, st := m.powerOn()
	if st.Phase != PhaseReady || st.Image != "1.2.3+20261215" || st.Trial || st.Previous != "" || !st.Has(LayerRacksail) || st.Has(LayerZFS) {
		t.Fatalf("the server starts as %+v", st)
	}
	return m
}

// powerOn starts the server as GRUB and the boot script do. What was in its
// memory is gone: it is another machine, with the pool, the stick and the
// panel's data of the one before.
func (m *machine) powerOn() (*machine, State) {
	m.t.Helper()
	next, st, err := m.tryPowerOn()
	if err != nil {
		m.t.Fatal(err)
	}
	return next, st
}

func (m *machine) tryPowerOn() (*machine, State, error) {
	m.t.Helper()
	return m.startImage("")
}

// startImage starts the server into the image someone picks in the stick's
// menu, or the one GRUB does when that is empty.
func (m *machine) startImage(picked string) (*machine, State, error) {
	m.t.Helper()
	next := newServer(m.t, &Config{Admin: "admin", Pool: btrfsPool()})
	next.write("/etc/passwd", next.read("/etc/passwd")+fmt.Sprintf("racksail:x:%d:%d::/var/lib/racksail:/usr/sbin/nologin\n", os.Getuid(), os.Getgid()))
	next.write("/etc/group", next.read("/etc/group")+fmt.Sprintf("racksail:x:%d:\n", os.Getgid()))
	for _, f := range efiFiles {
		next.write(f.from, "Debian's "+filepath.Base(f.from))
	}
	next.write(programFile, "the image's program")
	pool := m.path(PoolDir)
	if m.mounted[PoolDir] == "" {
		pool = m.path(poolDevice)
	}
	next.plug(pool)
	if err := errors.Join(os.Rename(m.path(testDevice), next.path(testDevice)), os.RemoveAll(next.path(system.StateDir)),
		os.Rename(m.path(system.StateDir), next.path(system.StateDir))); err != nil {
		m.t.Fatal(err)
	}
	choice, err := ParseChoice([]byte(next.read(testDevice + "/" + ChoiceFile)))
	if err != nil {
		m.t.Fatal(err)
	}
	image, trial := choice.Start(ParseTrial([]byte(next.read(testDevice + "/" + TrialFile))))
	env, err := trial.Render()
	if err != nil {
		m.t.Fatal(err)
	}
	if picked != "" {
		image = picked
	}
	next.write(testDevice+"/"+TrialFile, string(env))
	next.write(startedTrial, string(env))
	next.write(startedChoice, next.read(testDevice+"/"+ChoiceFile))
	next.write(startedLayers, next.read(testDevice+"/images/"+image+"/layers"))
	st, err := Start(m.t.Context(), next.sys, strings.ReplaceAll(testCmdline, "1.2.3+20261215", image), time.Second, func(string) {})
	return next, st, err
}

func (m *machine) stick() (*Stick, OnStick) {
	m.t.Helper()
	s, err := Open(m.sys, testUUID)
	if err != nil {
		m.t.Fatal(err)
	}
	on, err := s.Read(m.t.Context())
	if err != nil {
		m.t.Fatal(err)
	}
	return s, on
}

// images returns an image of the stick, and what else is on it.
func (m *machine) images(version string) (Image, OnStick) {
	m.t.Helper()
	_, on := m.stick()
	i, ok := on.Image(version)
	if !ok {
		m.t.Fatalf("the stick lacks %s: %+v", version, on.Images)
	}
	return i, on
}

// newImage puts an image on the stick for the next start.
func (m *machine) newImage(version string) {
	m.t.Helper()
	i := download(m.t, m, "/srv/next", version, "debian fixed", "racksail "+RacksailVersion(version))
	s, _ := m.stick()
	if err := s.PutImage(m.t.Context(), i, "/srv/next"); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) there(p string) bool {
	_, err := os.Stat(m.path(p))
	return err == nil
}

func TestNewImageProvesItself(t *testing.T) {
	m := updated(t)
	m.newImage("1.3.0+20261222")
	m, st := m.powerOn()
	if st.Phase != PhaseReady || st.Image != "1.3.0+20261222" || !st.Trial || st.Previous != "1.2.3+20261215" || !m.there(ProvingFile) {
		t.Fatalf("the new image starts as %+v", st)
	}
	// The panel of the new version may change its database as it likes.
	if got := m.read(databaseOf("1.2.3") + "/state.db"); got != "as 1.2.3 had it" {
		t.Errorf("the database before the update is kept as %q", got)
	}
	m.write(panelDatabase, "as 1.3.0 has it")
	if err := ProveImage(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if _, on := m.stick(); on.Choice != (Choice{Image: "1.3.0+20261222", Previous: "1.2.3+20261215"}) || on.Trial != (Trial{}) {
		t.Errorf("the stick starts %+v, %+v", on.Choice, on.Trial)
	}
	if st, _, err := ReadState(t.Context(), m.sys.Files); err != nil || st.Trial || m.there(ProvingFile) || m.there(keepImageFile) {
		t.Errorf("after proving itself the server is %+v, %v", st, err)
	}

	m, st = m.powerOn()
	if st.Image != "1.3.0+20261222" || st.Trial || st.Previous != "1.2.3+20261215" || st.Failed != "" || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("the next start is %+v with the database %q", st, m.read(panelDatabase))
	}

	// Going back by hand brings the panel's settings from before along.
	if image, err := GoBack(t.Context(), m.sys); err != nil || image != "1.2.3+20261215" {
		t.Fatalf("going back to %s: %v", image, err)
	}
	m, st = m.powerOn()
	if st.Phase != PhaseReady || st.Image != "1.2.3+20261215" || st.Trial || st.Previous != "1.3.0+20261222" || m.read(panelDatabase) != "as 1.2.3 had it" {
		t.Errorf("after going back the server is %+v with the database %q", st, m.read(panelDatabase))
	}
	if got := m.read(databaseOf("1.3.0") + "/state.db"); got != "as 1.3.0 has it" {
		t.Errorf("the newer database is kept as %q", got)
	}
	if rec, err := ReadRecord(t.Context(), m.sys.Files); err != nil || rec.Works != "1.2.3+20261215" || rec.Database != "1.2.3" || rec.WentBack == nil || rec.WentBack.Image != "1.3.0+20261222" {
		t.Errorf("the pool notes %+v, %v", rec, err)
	}
}

func TestNewImageFails(t *testing.T) {
	m := updated(t)
	m.newImage("1.3.0+20261222")
	m, _ = m.powerOn()
	m.write(panelDatabase, "as 1.3.0 left it")
	m.write(panelDatabase+"-wal", "more of 1.3.0")
	if err := NoteProblem(t.Context(), m.sys.Files, "no network interface is up"); err != nil {
		t.Fatal(err)
	}
	if err := RejectImage(t.Context(), m.sys, "it didn't prove itself within 15 minutes"); err != nil {
		t.Fatal(err)
	}
	m, st := m.powerOn()
	if st.Phase != PhaseReady || st.Image != "1.2.3+20261215" || st.Trial || st.Failed != "1.3.0+20261222" || m.there(ProvingFile) {
		t.Errorf("after a failed image the server is %+v", st)
	}
	if got := m.read(panelDatabase); got != "as 1.2.3 had it" || m.there(panelDatabase+"-wal") {
		t.Errorf("the panel's database is %q, with a log from the other: %v", got, m.there(panelDatabase+"-wal"))
	}
	if rec, err := ReadRecord(t.Context(), m.sys.Files); err != nil || rec.WentBack == nil || rec.WentBack.Reason != "it didn't prove itself within 15 minutes: no network interface is up" {
		t.Errorf("the pool notes %+v, %v", rec, err)
	}
	// A new Debian under the same Racksail has no say in the database.
	m.newImage("1.2.3+20261230")
	m, st = m.powerOn()
	m.write(panelDatabase, "changed since")
	if !st.Trial || st.Image != "1.2.3+20261230" {
		t.Fatalf("the next image starts as %+v", st)
	}
	if m, st = m.powerOn(); st.Image != "1.2.3+20261215" || m.read(panelDatabase) != "changed since" {
		t.Errorf("after a failed Debian the server is %+v with the database %q", st, m.read(panelDatabase))
	}
}

// An image that proved itself while the stick was pulled out looks to GRUB
// like one that failed.
func TestNewImageProvesItselfWithoutTheStick(t *testing.T) {
	m := updated(t)
	m.newImage("1.3.0+20261222")
	m, _ = m.powerOn()
	m.write(panelDatabase, "as 1.3.0 has it")
	away := filepath.Join(t.TempDir(), "stick")
	if err := os.Rename(m.path(testDevice), away); err != nil {
		t.Fatal(err)
	}
	if err := ProveImage(t.Context(), m.sys); !errors.Is(err, ErrNoStick) {
		t.Fatalf("without the stick: %v", err)
	}
	if !Pending(t.Context(), m.sys.Files) {
		t.Error("nothing waits for the stick")
	}
	if err := os.Rename(away, m.path(testDevice)); err != nil {
		t.Fatal(err)
	}
	off := m
	// Nobody told it before the server was turned off.
	m, st, err := off.tryPowerOn()
	if !errors.Is(err, ErrStartAgain) || st.Phase != PhaseWaiting || st.Image != "1.2.3+20261215" {
		t.Fatalf("the image before starts as %+v, %v", st, err)
	}
	if got := m.read(panelDatabase); got != "as 1.3.0 has it" {
		t.Errorf("the panel's database is %q", got)
	}
	m, st = m.powerOn()
	if st.Phase != PhaseReady || st.Image != "1.3.0+20261222" || st.Trial || st.Previous != "1.2.3+20261215" || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("then the server is %+v with the database %q", st, m.read(panelDatabase))
	}
}

// Keep tells the stick once it is back while the server runs.
func TestKeepTellsTheStick(t *testing.T) {
	m := updated(t)
	m.newImage("1.3.0+20261222")
	m, _ = m.powerOn()
	away := filepath.Join(t.TempDir(), "stick")
	if err := os.Rename(m.path(testDevice), away); err != nil {
		t.Fatal(err)
	}
	if err := ProveImage(t.Context(), m.sys); !errors.Is(err, ErrNoStick) {
		t.Fatalf("without the stick: %v", err)
	}
	if err := os.Rename(away, m.path(testDevice)); err != nil {
		t.Fatal(err)
	}
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if _, on := m.stick(); on.Choice.Image != "1.3.0+20261222" || on.Trial != (Trial{}) || Pending(t.Context(), m.sys.Files) {
		t.Errorf("the stick starts %+v, %+v", on.Choice, on.Trial)
	}
}

// A stick made of an old download must not bring an old panel to new data.
func TestStartWithNewerData(t *testing.T) {
	m := updated(t)
	if err := writeRecord(t.Context(), m.sys.Files, Record{Database: "1.5.0"}); err != nil {
		t.Fatal(err)
	}
	m, st, err := m.tryPowerOn()
	if !errors.Is(err, ErrNewer) || st.Phase != PhaseWaiting || !strings.Contains(st.Problem, "1.5.0") {
		t.Errorf("started as %+v, %v", st, err)
	}
	if got := m.read(panelDatabase); got != "as 1.2.3 had it" {
		t.Errorf("the panel's database is %q", got)
	}
}

func TestUpdateWithoutARestart(t *testing.T) {
	m := updated(t)
	m.write("/srv/racksail", "the program of 1.3.0")
	m.write("/srv/before.db", "a copy from before 1.3.0")
	if err := UseProgram(t.Context(), m.sys, NewProgram{File: "/srv/racksail", Version: "1.3.0", Database: "/srv/before.db"}); err != nil {
		t.Fatal(err)
	}
	program := Program{Version: "1.3.0"}.path()
	shown := "/usr/bin/mount -t none -o bind -- " + program + " " + programFile
	if m.read(program) != "the program of 1.3.0" || !slices.Contains(m.ran, shown) {
		t.Errorf("the new program runs otherwise:\n%s", strings.Join(m.ran, "\n"))
	}
	m.write(panelDatabase, "as 1.3.0 has it")

	// The stick doesn't get it before it has proved itself.
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if _, on := m.stick(); on.Trial != (Trial{}) {
		t.Errorf("the stick tries %+v", on.Trial)
	}
	// A start in the meantime uses it, and gives it time to do so.
	m, st := m.powerOn()
	if st.Phase != PhaseReady || st.Trial || !m.there(ProvingFile) || !slices.Contains(m.ran, shown) || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("after a restart the server is %+v:\n%s", st, strings.Join(m.ran, "\n"))
	}
	if err := ProveProgram(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	m.reply = func(line string) (string, error) {
		if f := strings.Fields(line); f[0] == progMksquashfs {
			m.write(f[2], "the packed racksail 1.3.0")
		}
		return "", nil
	}
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	_, on := m.stick()
	i, ok := on.Image("1.3.0+20261215")
	if l, _ := i.Layer(LayerRacksail); !ok || on.Trial != (Trial{Trying: "1.3.0+20261215"}) || on.Choice.Image != "1.2.3+20261215" || l.SHA256 != sum("the packed racksail 1.3.0") {
		t.Errorf("the stick tries %+v, and has %+v", on.Trial, on.Images)
	}
	if next, needed, err := Next(t.Context(), m.sys.Files); err != nil || next != "1.3.0+20261215" || needed || m.there(ProvingFile) {
		t.Errorf("the next start tries %q, needed %v, %v", next, needed, err)
	}
	m, st = m.powerOn()
	if st.Image != "1.3.0+20261215" || !st.Trial || slices.Contains(m.ran, shown) || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("the image with the new program starts as %+v:\n%s", st, strings.Join(m.ran, "\n"))
	}
	if err := ProveImage(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if rec, err := ReadRecord(t.Context(), m.sys.Files); err != nil || rec.Program != nil || m.there(program) {
		t.Errorf("the pool still has the program: %+v, %v", rec, err)
	}
	// Going back is to the image before as it was.
	if _, err := GoBack(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if m, st = m.powerOn(); st.Image != "1.2.3+20261215" || m.read(panelDatabase) != "a copy from before 1.3.0" {
		t.Errorf("after going back the server is %+v with the database %q", st, m.read(panelDatabase))
	}
}

// updateTo updates a server without a restart to a Racksail that works, as
// the agent does.
func (m *machine) updateTo(version string) {
	m.t.Helper()
	m.reply = func(line string) (string, error) {
		if f := strings.Fields(line); f[0] == progMksquashfs {
			m.write(f[2], "the packed racksail "+version)
		}
		return "", nil
	}
	m.write("/srv/racksail", "the program of "+version)
	m.write("/srv/before.db", m.read(panelDatabase))
	if err := UseProgram(m.t.Context(), m.sys, NewProgram{File: "/srv/racksail", Version: version, Database: "/srv/before.db"}); err != nil {
		m.t.Fatal(err)
	}
	m.write(panelDatabase, "as "+version+" has it")
	if err := ProveProgram(m.t.Context(), m.sys); err != nil {
		m.t.Fatal(err)
	}
}

// guard puts the Racksail from before the update in place again, as that
// one does itself.
func (m *machine) guard(version string) {
	m.t.Helper()
	m.write("/srv/previous", "the program of "+version)
	m.write(panelDatabase, "as "+version+" had it")
	if err := UseProgram(m.t.Context(), m.sys, NewProgram{File: "/srv/previous", Version: version, Proved: true}); err != nil {
		m.t.Fatal(err)
	}
}

// The stick has a Racksail soon after the server was updated to it, and must
// not bring it back after it was rolled back.
func TestRollBack(t *testing.T) {
	m := updated(t)
	keep := func() {
		t.Helper()
		if err := Keep(t.Context(), m.sys); err != nil {
			t.Fatal(err)
		}
	}
	m.updateTo("1.3.0")
	keep()
	if _, on := m.images("1.3.0+20261215"); on.Trial != (Trial{Trying: "1.3.0+20261215"}) {
		t.Fatalf("the stick tries %+v", on.Trial)
	}
	if err := RollBack(t.Context(), m.sys, "1.3.0"); err != nil {
		t.Fatal(err)
	}
	// The stick is told at once, and stays so while the Racksail that goes
	// still runs.
	for range 2 {
		_, on := m.stick()
		if _, ok := on.Image("1.3.0+20261215"); ok || on.Trial != (Trial{}) || on.Choice != (Choice{Image: "1.2.3+20261215"}) {
			t.Errorf("the stick starts %+v and tries %+v of %+v", on.Choice, on.Trial, on.Images)
		}
		if next, _, err := Next(t.Context(), m.sys.Files); err != nil || next != "" {
			t.Errorf("the next start tries %q, %v", next, err)
		}
		keep()
	}
	m.guard("1.2.3")
	keep()
	m, st := m.powerOn()
	if st.Phase != PhaseReady || st.Image != "1.2.3+20261215" || st.Trial || st.Failed != "" || m.read(panelDatabase) != "as 1.2.3 had it" {
		t.Errorf("after a restart the server is %+v with the database %q", st, m.read(panelDatabase))
	}
	if rec, err := ReadRecord(t.Context(), m.sys.Files); err != nil || rec.Program != nil || rec.WentBack == nil || *rec.WentBack != (WentBack{Image: "1.3.0+20261215", ByHand: true}) {
		t.Errorf("the pool notes %+v, %v", rec, err)
	}

	// Someone installs it once more, and the stick gets it after all.
	m.updateTo("1.3.0")
	keep()
	if _, on := m.images("1.3.0+20261215"); on.Trial != (Trial{Trying: "1.3.0+20261215"}) {
		t.Errorf("the stick tries %+v", on.Trial)
	}
	if m, st = m.powerOn(); st.Image != "1.3.0+20261215" || !st.Trial || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("after a restart the server is %+v with the database %q", st, m.read(panelDatabase))
	}
	if err := ProveImage(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}

	// The image that runs has it by now, so the one before comes from the
	// pool from now on, and the stick has nothing to unlearn.
	if err := RollBack(t.Context(), m.sys, "1.3.0"); err != nil {
		t.Fatal(err)
	}
	m.guard("1.2.3")
	keep()
	if rec, err := ReadRecord(t.Context(), m.sys.Files); err != nil || rec.WentBack != nil || rec.Program == nil || rec.Program.Version != "1.2.3" {
		t.Errorf("the pool notes %+v, %v", rec, err)
	}
	program := Program{Version: "1.2.3"}.path()
	if m, st = m.powerOn(); st.Image != "1.3.0+20261215" || !slices.Contains(m.ran, "/usr/bin/mount -t none -o bind -- "+program+" "+programFile) || m.read(panelDatabase) != "as 1.2.3 had it" {
		t.Errorf("after a restart the server is %+v with the database %q:\n%s", st, m.read(panelDatabase), strings.Join(m.ran, "\n"))
	}
}

// A stick that was away when the update was rolled back hears of it once it
// is back, or at the next start.
func TestRollBackWithoutTheStick(t *testing.T) {
	for _, running := range []bool{true, false} {
		m := updated(t)
		m.updateTo("1.3.0")
		if err := Keep(t.Context(), m.sys); err != nil {
			t.Fatal(err)
		}
		away := filepath.Join(t.TempDir(), "stick")
		if err := os.Rename(m.path(testDevice), away); err != nil {
			t.Fatal(err)
		}
		if err := RollBack(t.Context(), m.sys, "1.3.0"); !errors.Is(err, ErrNoStick) {
			t.Fatalf("without the stick: %v", err)
		}
		m.guard("1.2.3")
		if err := Keep(t.Context(), m.sys); !errors.Is(err, ErrNoStick) || !Pending(t.Context(), m.sys.Files) {
			t.Errorf("nothing waits for the stick: %v", err)
		}
		if err := os.Rename(away, m.path(testDevice)); err != nil {
			t.Fatal(err)
		}
		if running {
			if err := Keep(t.Context(), m.sys); err != nil {
				t.Fatal(err)
			}
			if _, on := m.stick(); on.Trial != (Trial{}) || Pending(t.Context(), m.sys.Files) {
				t.Errorf("the stick tries %+v", on.Trial)
			}
			if next, _, err := Next(t.Context(), m.sys.Files); err != nil || next != "" {
				t.Errorf("the next start tries %q, %v", next, err)
			}
		} else {
			off := m
			var st State
			var err error
			if m, st, err = off.tryPowerOn(); !errors.Is(err, ErrStartAgain) || st.Phase != PhaseWaiting || st.Image != "1.3.0+20261215" {
				t.Fatalf("the image that was rolled back starts as %+v, %v", st, err)
			}
		}
		m, st := m.powerOn()
		if st.Phase != PhaseReady || st.Image != "1.2.3+20261215" || st.Trial || st.Failed != "" || m.read(panelDatabase) != "as 1.2.3 had it" {
			t.Errorf("then the server is %+v with the database %q", st, m.read(panelDatabase))
		}
	}
}

// Whoever asks for the very image that was rolled back gets it, even when
// the stick has only just come back.
func TestRollBackThenAskForTheImage(t *testing.T) {
	m := updated(t)
	m.updateTo("1.3.0")
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	away := filepath.Join(t.TempDir(), "stick")
	if err := os.Rename(m.path(testDevice), away); err != nil {
		t.Fatal(err)
	}
	if err := RollBack(t.Context(), m.sys, "1.3.0"); !errors.Is(err, ErrNoStick) {
		t.Fatalf("without the stick: %v", err)
	}
	m.guard("1.2.3")
	if err := os.Rename(away, m.path(testDevice)); err != nil {
		t.Fatal(err)
	}
	i := download(t, m, "/srv/next", "1.3.0+20261215", "debian", "racksail 1.3.0")
	if err := Offer(t.Context(), m.sys, i, "/srv/next", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if _, on := m.images("1.3.0+20261215"); on.Trial != (Trial{Trying: "1.3.0+20261215"}) {
		t.Errorf("the stick tries %+v", on.Trial)
	}
	if m, st := m.powerOn(); st.Phase != PhaseReady || st.Image != "1.3.0+20261215" || !st.Trial {
		t.Errorf("after a restart the server is %+v, with %+v", st, m.ran)
	}
}

// Packing a Racksail for the stick takes a while, in which someone may roll
// it back.
func TestRollBackWhileTheStickGetsIt(t *testing.T) {
	m := updated(t)
	m.updateTo("1.3.0")
	packs := m.reply
	m.reply = func(line string) (string, error) {
		if strings.Fields(line)[0] == progMksquashfs {
			if err := RollBack(t.Context(), m.sys, "1.3.0"); err != nil {
				t.Error(err)
			}
		}
		return packs(line)
	}
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	_, on := m.stick()
	if _, ok := on.Image("1.3.0+20261215"); ok || on.Trial != (Trial{}) {
		t.Errorf("the stick tries %+v, and has %+v", on.Trial, on.Images)
	}
	if next, _, err := Next(t.Context(), m.sys.Files); err != nil || next != "" {
		t.Errorf("the next start tries %q, %v", next, err)
	}
}

// A server that can't use its data has no other Racksail to go back to, and
// must not restart over and over.
func TestProgramOfAFailedStart(t *testing.T) {
	m := updated(t)
	m.write("/srv/racksail", "the program of 1.3.0")
	if err := UseProgram(t.Context(), m.sys, NewProgram{File: "/srv/racksail", Version: "1.3.0"}); err != nil {
		t.Fatal(err)
	}
	if err := note(t.Context(), m.sys.Files, func(r *Record) { r.Database = "1.5.0" }); err != nil {
		t.Fatal(err)
	}
	m, st, err := m.tryPowerOn()
	if !errors.Is(err, ErrNewer) || st.Phase != PhaseWaiting {
		t.Fatalf("started as %+v, %v", st, err)
	}
	if m.there(ProvingFile) {
		t.Error("the server would restart to get rid of a Racksail it doesn't run")
	}
}

// An image that waited on the stick while the server was updated without a
// restart gets the newer Racksail, and keeps its newer Debian.
func TestUpdateWhileAnImageWaits(t *testing.T) {
	m := updated(t)
	m.newImage("1.2.3+20261222")
	waiting, _ := m.images("1.2.3+20261222")
	m.write("/srv/racksail", "the program of 1.3.0")
	if err := UseProgram(t.Context(), m.sys, NewProgram{File: "/srv/racksail", Version: "1.3.0", Proved: true}); err != nil {
		t.Fatal(err)
	}
	m.reply = func(line string) (string, error) {
		if f := strings.Fields(line); f[0] == progMksquashfs {
			m.write(f[2], "the packed racksail 1.3.0")
		}
		return "", nil
	}
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	got, on := m.images("1.3.0+20261222")
	was, _ := waiting.Layer(LayerDebian)
	if debian, _ := got.Layer(LayerDebian); on.Trial != (Trial{Trying: "1.3.0+20261222"}) || debian != was {
		t.Errorf("the stick tries %+v, with %+v", on.Trial, got)
	}
	// One with a Racksail that is newer still goes first as it is.
	m.newImage("1.4.0+20261229")
	if err := Keep(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if _, on := m.stick(); on.Trial != (Trial{Trying: "1.4.0+20261229"}) {
		t.Errorf("the stick tries %+v", on.Trial)
	}
}

// Whoever picks the image before in the stick's menu gets it as it was, once.
func TestImagePickedByHand(t *testing.T) {
	m := updated(t)
	m.newImage("1.3.0+20261222")
	m, _ = m.powerOn()
	m.write(panelDatabase, "as 1.3.0 has it")
	if err := ProveImage(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	m, st, err := m.startImage("1.2.3+20261215")
	if err != nil || st.Phase != PhaseReady || !st.Chosen || st.Trial || st.Previous != "1.3.0+20261222" || m.read(panelDatabase) != "as 1.2.3 had it" {
		t.Errorf("the image that was picked starts as %+v with the database %q, %v", st, m.read(panelDatabase), err)
	}
	m.write(panelDatabase, "changed by 1.2.3")
	m, st = m.powerOn()
	if st.Image != "1.3.0+20261222" || st.Chosen || st.Trial || st.Failed != "" || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("the start after that is %+v with the database %q", st, m.read(panelDatabase))
	}

	// Unless someone decides to stay with it.
	if m, _, err = m.startImage("1.2.3+20261215"); err != nil {
		t.Fatal(err)
	}
	if got := m.read(panelDatabase); got != "changed by 1.2.3" {
		t.Errorf("the image that was picked again has the database %q", got)
	}
	if err := Stay(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	if st, _, err := ReadState(t.Context(), m.sys.Files); err != nil || st.Chosen || st.Previous != "1.3.0+20261222" {
		t.Errorf("the server that stays is %+v, %v", st, err)
	}
	m, st = m.powerOn()
	if st.Image != "1.2.3+20261215" || st.Chosen || st.Previous != "1.3.0+20261222" || m.read(panelDatabase) != "changed by 1.2.3" {
		t.Errorf("the server didn't stay: %+v with the database %q", st, m.read(panelDatabase))
	}
	// The next update goes on from there.
	m.newImage("1.4.0+20261229")
	if m, st = m.powerOn(); !st.Trial || m.read(panelDatabase) != "changed by 1.2.3" {
		t.Errorf("the next update starts as %+v with the database %q", st, m.read(panelDatabase))
	}
}

// An update that starts after someone looked at the image before goes on
// from the settings the server had, not from those of that look.
func TestUpdateAfterAnImagePickedByHand(t *testing.T) {
	m := updated(t)
	m.newImage("1.3.0+20261222")
	m, _ = m.powerOn()
	m.write(panelDatabase, "as 1.3.0 has it")
	if err := ProveImage(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	m, _, err := m.startImage("1.2.3+20261215")
	if err != nil {
		t.Fatal(err)
	}
	m.newImage("1.4.0+20261229")
	m, st := m.powerOn()
	if st.Image != "1.4.0+20261229" || !st.Trial || st.Previous != "1.3.0+20261222" || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("the update starts as %+v with the database %q", st, m.read(panelDatabase))
	}
	m.write(panelDatabase, "as 1.4.0 has it")
	if m, st = m.powerOn(); st.Image != "1.3.0+20261222" || m.read(panelDatabase) != "as 1.3.0 has it" {
		t.Errorf("after it failed the server is %+v with the database %q", st, m.read(panelDatabase))
	}
}

func TestOffer(t *testing.T) {
	m := updated(t)
	offer := func(version string) error {
		return Offer(t.Context(), m.sys, download(t, m, "/srv/offer", version, "debian fixed", "racksail "+RacksailVersion(version)), "/srv/offer", func(string) {})
	}
	if err := note(t.Context(), m.sys.Files, func(r *Record) { r.WentBack = &WentBack{Image: "1.3.0+20261222"} }); err != nil {
		t.Fatal(err)
	}
	if err := offer("1.3.0+20261222"); err != nil {
		t.Fatal(err)
	}
	rec, err := ReadRecord(t.Context(), m.sys.Files)
	if next, needed, nerr := Next(t.Context(), m.sys.Files); err != nil || nerr != nil || next != "1.3.0+20261222" || !needed || rec.WentBack != nil {
		t.Errorf("the next start tries %q, needed %v, and the pool notes %+v", next, needed, rec)
	}
	m, _ = m.powerOn()
	if err := offer("1.4.0+20261229"); err == nil || !strings.Contains(err.Error(), "still trying") {
		t.Errorf("an image took the place of the one that is tried: %v", err)
	}
	m = newServer(t, nil)
	if err := offer("1.3.0+20261222"); !errors.Is(err, ErrNoData) {
		t.Errorf("a server without a pool takes an image: %v", err)
	}
}
