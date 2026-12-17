package main

import (
	"errors"
	"fmt"
	"io"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// newParityRunCommand is what the services that sync and scrub a parity
// pool run, as root and confined to the pool's disks.
func newParityRunCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "parity-run POOL -- sync|scrub [OPTION]...",
		Short: "Sync or scrub a parity pool",
		Long: "Runs SnapRAID for the services that bring a parity pool's parity up to date and check its data against it. " +
			"SnapRAID ends with an error when a file changed or went while it ran, such as one that was being downloaded. This command " +
			"names such files and ends well: the next sync brings their parity up to date. Whatever else goes wrong is an error. " +
			fmt.Sprintf("A run that is told to stop saves how far it got, which the next one goes on from, and ends with %d.", system.SnapraidStopped),
		Example: "  racksail parity-run media -- sync",
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			run, err := system.SnapraidRun(args[0], args[1:])
			if err != nil {
				return err
			}
			return runSnapraid(run, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

// runSnapraid runs a sync or a scrub to its end. Stopping the service tells
// SnapRAID as well, which saves what it did before it ends, so nothing here
// kills it or leaves before it.
func runSnapraid(c system.Command, stdout, stderr io.Writer) error {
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
	case err != nil && (exit.ExitCode() < 0 || !said.OnlyChanges()):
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
