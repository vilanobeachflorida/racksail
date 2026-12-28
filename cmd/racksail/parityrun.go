package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// newParityRunCommand is what the services that sync, scrub, rebuild and
// repair a parity pool run, as root and confined to the pool's disks.
func newParityRunCommand() *cobra.Command {
	var lock bool
	cmd := &cobra.Command{
		Use:   "parity-run [--lock] POOL -- sync|scrub [OPTION]... | fix -d DISK | repair",
		Short: "Sync, scrub, rebuild or repair a parity pool",
		Long: "Runs SnapRAID for the services that bring a parity pool's parity up to date, check its data against it, rebuild its disks and repair what was found damaged. " +
			"SnapRAID ends with an error when a file changed or went while it ran, such as one that was being downloaded. This command " +
			"names such files and ends well: the next sync brings their parity up to date. Whatever else goes wrong is an error. " +
			"While SnapRAID goes through the pool's data, this command notes for the agent how far it is and how long the rest takes, and says so every five percent. " +
			"A sync or a scrub that marks blocks bad, as damaged, goes on to check which files hold them, which it notes for the agent. " +
			"A repair rewrites the blocks marked bad from parity, in the files that didn't change since the last sync, renaming those the parity can't give back " +
			"with .unrecoverable added to their names, checks those blocks again, and notes what it repaired, what it couldn't and which files are still damaged. " +
			fmt.Sprintf("A run that is told to stop saves how far it got, which the next one goes on from, and ends with %d, ", system.SnapraidStopped) +
			"as does a rebuild told to stop, which SnapRAID ends as if it had finished. While the agent notes that one of the pool's disks is " +
			fmt.Sprintf("being rebuilt, a sync, a scrub or a repair ends with %d at once: a sync would give up the parity of the files not rebuilt yet. ", system.SnapraidStopped) +
			fmt.Sprintf("A rebuild or a repair that came to its end without rebuilding or repairing all ends with %d: SnapRAID renamed the files it couldn't give back. ", system.SnapraidPartial) +
			fmt.Sprintf("A sync whose parity disks have no room for the parity of all the files ends with %d. ", system.SnapraidNoRoom) +
			"When SnapRAID's list of the pool's files, of which every disk of the pool keeps a copy, is damaged on the disk it reads it from, " +
			"the command removes that copy and runs SnapRAID again with one that is whole, from which SnapRAID writes the others anew. " +
			fmt.Sprintf("When no copy can be read, it removes none and ends with %d: the parity gives nothing back until it is built from scratch. ", system.SnapraidUnreadable) +
			"With --lock it first takes the pool's lock, which the pool's other runs and its mover take in turn, waiting for the one that holds it.",
		Example: "  racksail parity-run --lock media -- sync",
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pool, what := args[0], args[1:]
			run, err := parityCommand(pool, what)
			if err != nil {
				return err
			}
			stderr := cmd.ErrOrStderr()
			if lock {
				unlock, err := lockPool(cmd.Context(), system.SnapraidLockPath(pool), stderr)
				if err != nil {
					return err
				}
				defer unlock()
			}
			at := parityPlaces{snapraid: run.Path, config: system.SnapraidConfigPath(pool), rebuild: system.SnapraidRebuildPath(pool), notes: system.SnapraidNotesDir(pool)}
			return runParity(pool, what, at, cmd.OutOrStdout(), stderr)
		},
	}
	cmd.Flags().BoolVar(&lock, "lock", false, "take the pool's lock first, waiting for the run that holds it")
	return cmd
}

// parityCommand checks what a run is asked to do, and is the command it
// runs SnapRAID with first.
func parityCommand(pool string, what []string) (system.Command, error) {
	if len(what) == 1 && what[0] == "repair" {
		what = []string{"fix", "-e"}
	}
	return system.SnapraidRun(pool, what)
}

// parityPlaces are where a run finds SnapRAID and the pool's configuration
// of it, the agent's note of the pool's disks being rebuilt, and the
// directory it notes what it found in. The paths the configuration names
// are below root, which only tests set.
type parityPlaces struct {
	snapraid, config, rebuild, notes, root string
}

// runParity runs what a pool's service asked for.
func runParity(pool string, what []string, at parityPlaces, stdout, stderr io.Writer) error {
	fix, repair := what[0] == "fix", len(what) == 1 && what[0] == "repair"
	if !fix {
		disks, err := readRebuild(at.rebuild)
		if err != nil {
			return err
		}
		if len(disks) > 0 {
			fmt.Fprintf(stderr, "Not running: the pool's disk %s is being rebuilt from parity. Parity is brought up to date once it is.\n", strings.Join(disks, ", "))
			return exitError{code: system.SnapraidStopped}
		}
	}
	notes := notesDir{dir: at.notes, log: stderr}
	runner := snapraidRunner(pool, at, notes, stdout, stderr)
	if repair {
		return repairPool(runner, notes, stderr, time.Now)
	}
	said, err := runSnapraid(runner, what, stderr)
	if !fix && !said.Stopped && said.Bad() > 0 {
		noteDamage(runner, notes, said.Bad(), stderr, time.Now())
	}
	if what[0] == "sync" {
		var exit exitError
		switch {
		case err == nil:
			notes.remove(system.SnapraidBuildNote)
			notes.remove(system.SnapraidFailedNote)
		case errors.As(err, &exit) && exit.code == system.SnapraidStopped:
			// One told to stop says nothing new of the one before it.
		default:
			notes.write(system.SnapraidFailedNote, system.SnapraidFailure{Exit: max(1, exit.code)})
		}
	}
	return err
}

// lockPool takes a pool's lock, waiting for the run that holds it to end.
// A run told to stop meanwhile ends at once: systemd tells this program
// alone, the first of its run's own processes, which flock(1) would leave
// waiting, as the first process of a namespace with no handler of its own.
func lockPool(ctx context.Context, lock string, stderr io.Writer) (func(), error) {
	f, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	waiting := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, fmt.Errorf("locking %s: %w", lock, err)
		}
		if !waiting {
			fmt.Fprintln(stderr, "Waiting for the pool's run before this one to end.")
			waiting = true
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			fmt.Fprintln(stderr, "Told to stop before it started.")
			return nil, exitError{code: system.SnapraidStopped}
		case <-time.After(time.Second):
		}
	}
}

// readRebuild reads which of a pool's disks the agent notes are being
// rebuilt, none when it notes nothing.
func readRebuild(file string) ([]string, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return system.SnapraidHeld(system.ParseSnapraidRebuild(data)), nil
}

// runSnapraid runs a sync, a scrub or a fix to its end, and tells what
// its log said. Stopping the service tells SnapRAID as well, which saves
// what it did before it ends, so nothing here kills it or leaves before it.
func runSnapraid(run system.SnapraidRunner, what []string, stderr io.Writer) (system.SnapraidLog, error) {
	fix := what[0] == "fix"
	said, code, err := run(what)
	if err != nil {
		return said, err
	}
	failed := code != 0
	switch {
	case failed && said.Unreadable:
		fmt.Fprintln(stderr, unreadableList)
		return said, exitError{code: system.SnapraidUnreadable}
	case fix && said.Stopped:
		// A fix that is told to stop ends well, as if it had rebuilt all.
		fmt.Fprintln(stderr, "The rebuild stopped before its end. The next one goes on with what isn't rebuilt yet.")
		return said, exitError{code: system.SnapraidStopped}
	case fix && failed && said.Exit == "unrecoverable":
		fmt.Fprintf(stderr, "The rebuild came to its end, but the parity couldn't give back %d blocks. "+
			"The files they belong to now end in .unrecoverable.\n", said.Unrecoverable)
		return said, exitError{code: system.SnapraidPartial}
	case failed && !fix && code > 0 && said.NoRoom():
		more := ""
		if said.MissingParity > 0 {
			more = fmt.Sprintf(": it takes %.1f GB more than they hold", float64(said.MissingParity)/1e9)
		}
		fmt.Fprintf(stderr, "The parity disks have no room for the parity of all the files%s. Use larger parity disks, move files off the fullest data disk, or leave files such as disk images out of parity in the pool's settings.\n", more)
		return said, exitError{code: system.SnapraidNoRoom}
	case failed && (fix || code < 0 || !said.OnlyChanges()):
		return said, exitError{code: max(1, code)}
	case failed:
		fmt.Fprintf(stderr, "Nothing else went wrong. The next sync takes up the %d blocks of the files that changed.\n", said.Changed)
	}
	if said.Stopped {
		return said, exitError{code: system.SnapraidStopped}
	}
	return said, nil
}

// unreadableList says what it takes when SnapRAID can't read its list of
// the pool's files on any disk.
const unreadableList = "SnapRAID can't read its list of the pool's files on any of the pool's disks, so the parity can't be used or brought up to date. " +
	"Build it from scratch on the pool's page."

// execSnapraid runs SnapRAID to its end, passing on its output and what is
// worth keeping of its log, and tells what the log said and the exit
// status, -1 when a signal ended it. How far it is goes to progress in
// place of its output. It fails only when SnapRAID couldn't be run, or its
// log read when it ended well.
func execSnapraid(c system.Command, progress func(system.SnapraidProgress), stdout, stderr io.Writer) (system.SnapraidLog, int, error) {
	run := exec.Command(c.Path, c.Args...)
	output := &system.SnapraidOutput{To: stdout, Progress: progress}
	run.Stdout = output
	log, err := run.StderrPipe()
	if err != nil {
		return system.SnapraidLog{}, 0, err
	}
	if err := run.Start(); err != nil {
		return system.SnapraidLog{}, 0, err
	}
	said, readErr := system.ReadSnapraidLog(log, stderr)
	err = run.Wait()
	output.Flush()
	var exit *exec.ExitError
	switch {
	case err != nil && !errors.As(err, &exit):
		return said, 0, err
	case err != nil:
		return said, exit.ExitCode(), nil
	}
	return said, 0, readErr
}

// snapraidRunner runs SnapRAID on a pool as execSnapraid does, and goes on
// with another copy of SnapRAID's list of the pool's files when the one it
// reads is damaged. It notes when there is none SnapRAID can read, until a
// run can.
func snapraidRunner(pool string, at parityPlaces, notes notesDir, stdout, stderr io.Writer) system.SnapraidRunner {
	run := system.OnWholeContent(func(args []string) (system.SnapraidLog, int, error) {
		c, err := system.SnapraidRun(pool, args)
		if err != nil {
			return system.SnapraidLog{}, 0, err
		}
		c.Path = at.snapraid
		far := &progressTeller{notes: notes, run: args[0], stdout: stdout, now: time.Now}
		far.done()
		defer far.done()
		return execSnapraid(c, far.tell, stdout, stderr)
	}, func() (int, bool, error) {
		data, err := os.ReadFile(at.config)
		if err != nil {
			return 0, false, err
		}
		config, err := system.ParseSnapraidConfig(pool, data)
		if err != nil {
			return 0, false, err
		}
		whole := func(file string) (bool, error) { return wholeContent(filepath.Join(at.root, file)) }
		remove := func(file string) error { return os.Remove(filepath.Join(at.root, file)) }
		return system.SkipDamagedContent(config.Content, whole, remove, stderr)
	}, stderr)
	return func(args []string) (system.SnapraidLog, int, error) {
		said, code, err := run(args)
		switch {
		case err != nil:
		case said.Unreadable:
			notes.mark(system.SnapraidUnreadableNote)
		case code == 0 || said.Finished || said.Exit != "":
			notes.remove(system.SnapraidUnreadableNote)
		}
		return said, code, err
	}
}

// wholeContent reads one of a pool's content files, which is at the top of
// one of its disks, and reports whether it is as SnapRAID wrote it. A link
// or anything else that isn't a file is none.
func wholeContent(file string) (bool, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false, err
	}
	return system.SnapraidContentWhole(f)
}

// noteDamage checks which files hold the blocks a sync or a scrub marked
// bad, and notes them for the agent, which shows them on the pool's page.
func noteDamage(run system.SnapraidRunner, notes notesDir, bad int, stderr io.Writer, now time.Time) {
	fmt.Fprintf(stderr, "SnapRAID marked %s bad. Checking which files hold them.\n", counted(bad, "block", "blocks"))
	damage, err := system.CheckSnapraidDamage(run, now)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "Checking which files hold them failed: %v\n", err)
	case damage == nil:
		fmt.Fprintln(stderr, "Checking which files hold them didn't come to its end. The next scrub checks again.")
	default:
		notes.write(system.SnapraidDamageNote, *damage)
		fmt.Fprintf(stderr, "%s damaged blocks. The pool's page lists them, and repairs them from parity.\n", counted(damage.Files.Count, "file holds", "files hold"))
	}
}

// repairPool repairs the pool's damaged blocks, and notes how that went
// and which files are still damaged. It ends as a rebuild does: with
// SnapraidStopped when told to stop, which the next repair goes on from,
// and with SnapraidPartial when it came to its end without repairing all.
// One that can't read SnapRAID's list of the pool's files ends with
// SnapraidUnreadable, as any other run does.
func repairPool(run system.SnapraidRunner, notes notesDir, stderr io.Writer, now func() time.Time) error {
	unreadable := false
	rep, damage, err := system.RepairSnapraid(func(args []string) (system.SnapraidLog, int, error) {
		said, code, err := run(args)
		unreadable = unreadable || said.Unreadable
		return said, code, err
	}, now)
	if err != nil {
		fmt.Fprintln(stderr, err)
	}
	notes.write(system.SnapraidRepairNote, rep)
	if damage != nil {
		notes.write(system.SnapraidDamageNote, *damage)
	}
	switch {
	case unreadable:
		fmt.Fprintln(stderr, unreadableList)
		return exitError{code: system.SnapraidUnreadable}
	case rep.Stopped:
		fmt.Fprintln(stderr, "The repair stopped before its end. The next one goes on with what isn't repaired yet.")
	case rep.Failed != "":
		fmt.Fprintln(stderr, rep.Failed+".")
	default:
		fmt.Fprintf(stderr, "The repair came to its end. It rewrote %s from parity and repaired %s. %s, and now end in .unrecoverable. The check after it found %s still damaged.\n",
			counted(rep.Fixed, "block", "blocks"), counted(rep.Recovered.Count, "file", "files"), counted(rep.Unrecoverable.Count, "file couldn't be repaired", "files couldn't be repaired"),
			counted(rep.Left, "block", "blocks"))
	}
	if code := rep.Exit(); code != 0 {
		return exitError{code: code}
	}
	return nil
}

const (
	// noteProgressEvery is how often a run notes how far it is, and
	// sayProgressEvery how often it says so at most, when it got
	// sayProgressPercent further.
	noteProgressEvery  = 20 * time.Second
	sayProgressEvery   = time.Minute
	sayProgressPercent = 5
)

// progressTeller tells how far a run is: the agent, with a note, and
// whoever reads the journal, with a line now and then.
type progressTeller struct {
	notes  notesDir
	run    string
	stdout io.Writer
	now    func() time.Time

	began, noted, said time.Time
	percent            int
}

// tell takes what SnapRAID says each second. A note that can't be written,
// as in a service an earlier release wrote, is only missed on the pool's
// page, so nothing is said of it.
func (t *progressTeller) tell(p system.SnapraidProgress) {
	now := t.now()
	if t.began.IsZero() {
		t.began = now
	}
	p.Run, p.MinutesLeft = t.run, usualLeft(p, now.Sub(t.began))
	if t.noted.IsZero() || now.Sub(t.noted) >= noteProgressEvery {
		t.noted = now
		_ = t.notes.put(system.SnapraidProgressNote, p)
	}
	switch {
	case p.MinutesLeft == 0 || now.Sub(t.began) < sayProgressEvery:
		// A run that ends soon says enough when it does.
	case t.said.IsZero() || p.Percent >= t.percent+sayProgressPercent && now.Sub(t.said) >= sayProgressEvery:
		t.said, t.percent = now, p.Percent
		fmt.Fprintf(t.stdout, "%d%% done, %s.\n", p.Percent, p.Left())
	}
}

// usualLeft is how many minutes the rest of a run takes that has gone on for
// that long. SnapRAID reckons it from the last minute or two alone, so while
// something else keeps the disks busy that comes to weeks. What the run took
// for its work so far says more then.
func usualLeft(p system.SnapraidProgress, took time.Duration) int {
	if p.Percent < 2 || took < 10*time.Minute {
		return p.MinutesLeft
	}
	usual := int(took.Minutes()) * (100 - p.Percent) / p.Percent
	if p.MinutesLeft > max(3*usual, 5) {
		return usual
	}
	return p.MinutesLeft
}

// done takes the note away, as what it says is over.
func (t *progressTeller) done() {
	_ = os.Remove(filepath.Join(t.notes.dir, system.SnapraidProgressNote))
}

// notesDir is where a run notes what it found, for the agent.
type notesDir struct {
	dir string
	log io.Writer
}

// write replaces a note. A run whose service doesn't let it write there, as
// one an earlier release wrote, goes on without the note.
func (n notesDir) write(name string, note any) { n.failed(n.put(name, note)) }

// put replaces a note through a file beside it, so the agent never reads
// half of one.
func (n notesDir) put(name string, note any) error {
	data, err := system.FormatSnapraidNote(note)
	if err != nil {
		return err
	}
	tmp := filepath.Join(n.dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(n.dir, name)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// mark leaves a note that says something by being there.
func (n notesDir) mark(name string) {
	n.failed(os.WriteFile(filepath.Join(n.dir, name), nil, 0o600))
}

// remove takes a note away, if it is there.
func (n notesDir) remove(name string) {
	if err := os.Remove(filepath.Join(n.dir, name)); !errors.Is(err, fs.ErrNotExist) {
		n.failed(err)
	}
}

func (n notesDir) failed(err error) {
	if err != nil {
		fmt.Fprintf(n.log, "Couldn't note what the run found for the panel: %v\n", err)
	}
}

// counted says how many of something there are, such as 1 block or 2
// blocks.
func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
