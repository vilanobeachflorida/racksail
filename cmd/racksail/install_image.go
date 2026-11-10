package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// errNoAnswers explains how to give the installer its answers when it found
// none.
var errNoAnswers = errors.New("no answers file was found. Put answers.yaml at the root of a USB stick labelled " +
	installer.AnswersLabel + ", or add " + installer.AnswersParam + "=https://… to the kernel command line, then start the installer again; " +
	"https://vilanobeachflorida.github.io/racksail/install/unattended/ shows the file")

// findImageAnswers looks for the answers of an unattended install where the
// installer image's documentation says to leave them.
func findImageAnswers(cmd *cobra.Command, b *system.Backend) ([]byte, error) {
	ctx := cmd.Context()
	cmdline, err := b.Files.ReadFile(ctx, "/proc/cmdline", 64<<10)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	data, source, err := installer.FindAnswers(ctx, b, string(cmdline))
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, errNoAnswers
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Using the answers from %s.\n", source)
	return data, nil
}

// imageInstall carries out the install an answers file describes, on the
// installer image or on the simulated one, or shows its plan with dryRun.
// When it fails, the log goes to a USB stick if one is plugged in.
func imageInstall(cmd *cobra.Command, b *system.Backend, a *installer.Answers, source string, simulated, dryRun bool) error {
	ctx := cmd.Context()
	var log bytes.Buffer
	out := io.MultiWriter(cmd.OutOrStdout(), &log)
	fail := func(err error) error {
		fmt.Fprintf(&log, "error: %v\n", err)
		if dev, exportErr := installer.ExportLog(ctx, b, log.Bytes()); exportErr == nil {
			fmt.Fprintf(cmd.OutOrStdout(), "The log is on %s as %s.\n", dev, installer.LogFile)
		}
		return err
	}
	if a.Mode == installer.ModeRestore {
		return errors.New("the restore mode restores through the panel's backups, so install with mode: install and restore from Backups once the panel is up")
	}
	if err := installer.ImportGitHubKeys(ctx, b.Packages, a); err != nil {
		return fail(err)
	}
	disks, err := b.Disks.List(ctx)
	if err != nil {
		return fail(err)
	}
	_, efi := b.Files.Stat(ctx, "/sys/firmware/efi")
	opts := installer.Options{Arch: runtime.GOARCH, UEFI: efi == nil, Source: source, Firmware: installer.ImageVariant(ctx, b.Files) == "firmware"}
	steps, err := installer.InstallSteps(a, disks, opts)
	if err != nil {
		return fail(err)
	}
	if dryRun {
		fmt.Fprintln(cmd.OutOrStdout(), "Installing would:")
		for i, s := range steps {
			fmt.Fprintf(cmd.OutOrStdout(), "%d. %s\n", i+1, s.Title)
			effects, err := agent.PlannedEffects(s.Ops)
			if err != nil {
				return err
			}
			for _, e := range effects {
				fmt.Fprintf(cmd.OutOrStdout(), "   %s %s %s\n", e.Type, e.Action, e.Target)
			}
		}
		return nil
	}
	name := a.Hostname
	if name == "" {
		name = "racksail"
	}
	verb := "Installing Racksail on"
	if a.Disks.KeepData {
		verb = "Reinstalling Racksail, keeping its data, on"
	}
	fmt.Fprintf(out, "%s %s as %s.\n", verb, strings.Join(a.Disks.Devices, " and "), name)
	err = installer.RunSteps(ctx, agent.NewLocal(b, nil), steps, func(i int, s installer.Step) {
		fmt.Fprintf(out, "[%d/%d] %s\n", i+1, len(steps), s.Title)
	})
	if err != nil {
		fmt.Fprintln(out, installer.Explain(err))
		return fail(err)
	}
	fmt.Fprintln(out, "Racksail is installed. Remove the installer's USB stick or disc; after the reboot, the server's screen shows the panel's address.")
	switch {
	case !a.Reboot:
		return nil
	case simulated:
		fmt.Fprintln(out, "The server would reboot now.")
		return nil
	}
	_, err = b.Exec.Run(ctx, system.Command{Path: "/usr/bin/systemctl", Args: []string{"reboot"}})
	return err
}
