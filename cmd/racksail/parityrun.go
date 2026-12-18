package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// newParityRunCommand is what the services that sync, scrub and rebuild a
// parity pool run, as root and confined to the pool's disks.
func newParityRunCommand() *cobra.Command {
	var lock bool
	cmd := &cobra.Command{
		Use:   "parity-run [--lock] POOL -- sync|scrub [OPTION]... | fix -d DISK",
		Short: "Sync, scrub or rebuild a parity pool",
		Long: "Runs SnapRAID for the services that bring a parity pool's parity up to date, check its data against it and rebuild its disks. " +
			"SnapRAID ends with an error when a file changed or went while it ran, such as one that was being downloaded. This command " +
			"names such files and ends well: the next sync brings their parity up to date. Whatever else goes wrong is an error. " +
			fmt.Sprintf("A run that is told to stop saves how far it got, which the next one goes on from, and ends with %d, ", system.SnapraidStopped) +
			"as does a rebuild told to stop, which SnapRAID ends as if it had finished. While the agent notes that one of the pool's disks is " +
			fmt.Sprintf("being rebuilt, a sync or a scrub ends with %d at once: a sync would give up the parity of the files not rebuilt yet. ", system.SnapraidStopped) +
			fmt.Sprintf("A rebuild that came to its end without rebuilding all ends with %d: SnapRAID renamed the files it couldn't give back. ", system.SnapraidPartial) +
			fmt.Sprintf("A sync whose parity disks have no room for the parity of all the files ends with %d. ", system.SnapraidNoRoom) +
			"With --lock it first takes the pool's lock, which the pool's other runs and its mover take in turn, waiting for the one that holds it.",
		Example: "  racksail parity-run --lock media -- sync",
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			run, err := system.SnapraidRun(args[0], args[1:])
			if err != nil {
				return err
			}
			stderr := cmd.ErrOrStderr()
			if lock {
				unlock, err := lockPool(cmd.Context(), system.SnapraidLockPath(args[0]), stderr)
				if err != nil {
					return err
				}
				defer unlock()
			}
			fix := args[1] == "fix"
			if !fix {
				disks, err := readRebuild(system.SnapraidRebuildPath(args[0]))
				if err != nil {
					return err
				}
				if len(disks) > 0 {
					fmt.Fprintf(stderr, "Not running: the pool's disk %s is being rebuilt from parity. Parity is brought up to date once it is.\n", strings.Join(disks, ", "))
					return exitError{code: system.SnapraidStopped}
				}
			}
			return runSnapraid(run, fix, cmd.OutOrStdout(), stderr)
		},
	}
	cmd.Flags().BoolVar(&lock, "lock", false, "take the pool's lock first, waiting for the run that holds it")
	return cmd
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

// runSnapraid runs a sync, a scrub or a fix to its end. Stopping the
// service tells SnapRAID as well, which saves what it did before it ends,
// so nothing here kills it or leaves before it.
func runSnapraid(c system.Command, fix bool, stdout, stderr io.Writer) error {
	run := exec.Command(c.Path, c.Args...)
	run.Stdout = stdout
	log, err := run.StderrPipe()
	if err != nil {
		return err
	}
	if err := run.Start(); err != nil {
		return err
	}
	said, readErr := system.ReadSnapraidLog(log, stderr)
	err = run.Wait()
	var exit *exec.ExitError
	switch {
	case err != nil && !errors.As(err, &exit):
		return err
	case fix && said.Stopped:
		// A fix that is told to stop ends well, as if it had rebuilt all.
		fmt.Fprintln(stderr, "The rebuild stopped before its end. The next one goes on with what isn't rebuilt yet.")
		return exitError{code: system.SnapraidStopped}
	case fix && err != nil && said.Exit == "unrecoverable":
		fmt.Fprintf(stderr, "The rebuild came to its end, but the parity couldn't give back %d blocks. "+
			"The files they belong to now end in .unrecoverable.\n", said.Unrecoverable)
		return exitError{code: system.SnapraidPartial}
	case err != nil && !fix && exit.ExitCode() > 0 && said.NoRoom():
		more := ""
		if said.MissingParity > 0 {
			more = fmt.Sprintf(": it takes %.1f GB more than they hold", float64(said.MissingParity)/1e9)
		}
		fmt.Fprintf(stderr, "The parity disks have no room for the parity of all the files%s. Use larger parity disks, move files off the fullest data disk, or leave files such as disk images out of parity in the pool's settings.\n", more)
		return exitError{code: system.SnapraidNoRoom}
	case err != nil && (fix || exit.ExitCode() < 0 || !said.OnlyChanges()):
		return exitError{code: max(1, exit.ExitCode())}
	case err != nil:
		fmt.Fprintf(stderr, "Nothing else went wrong. The next sync takes up the %d blocks of the files that changed.\n", said.Changed)
	case readErr != nil:
		return readErr
	}
	if said.Stopped {
		return exitError{code: system.SnapraidStopped}
	}
	return nil
}
