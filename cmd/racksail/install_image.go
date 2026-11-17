package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// errNoAnswers explains how to give the installer its answers when it found
// none.
var errNoAnswers = errors.New("no answers file was found. Put answers.yaml at the root of a USB stick labelled " +
	installer.AnswersLabel + ", or add " + installer.AnswersParam + "=https://… to the kernel command line; " +
	"https://vilanobeachflorida.github.io/racksail/install/unattended/ shows the file")

// findImageAnswers looks for the answers of an unattended install where the
// installer image's documentation says to leave them. With wait, it looks
// again each time the person at the console presses Enter, such as after
// plugging in the USB stick, rather than exiting for the console to start
// it again at once.
func findImageAnswers(cmd *cobra.Command, b *system.Backend, wait bool) ([]byte, error) {
	for {
		data, err := lookForAnswers(cmd, b)
		if !errors.Is(err, errNoAnswers) || !wait {
			return data, err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Racksail's installer: %v.\n", err)
		if !waitForEnter(cmd, "Press Enter to look for the answers again.") {
			return nil, err
		}
	}
}

func lookForAnswers(cmd *cobra.Command, b *system.Backend) ([]byte, error) {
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

// installerLock is held by the installer that is installing. The image runs
// the installer on its screen and on every serial console, and only one of
// them may change the disks.
const installerLock = "/run/racksail/installer.lock"

// lockInstaller waits until no other console's installer is installing.
func lockInstaller(out io.Writer) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(installerLock), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(installerLock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintln(out, "The installer is running on another console. This one shows how it went once it's done.")
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			f.Close()
			return nil, err
		}
	}
	return func() { f.Close() }, nil
}

// waitForEnter asks the person at the console to press Enter, and reports
// whether they did: false when nobody can, as when the installer runs
// without a terminal.
func waitForEnter(cmd *cobra.Command, prompt string) bool {
	fmt.Fprintln(cmd.OutOrStdout(), prompt)
	_, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	return err == nil
}

// installed says the install is done and restarts the machine, at once when
// the answers say to, or when the person at the console presses Enter.
func installed(cmd *cobra.Command, b *system.Backend, a *installer.Answers, simulated bool) error {
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "Racksail is installed. Remove the installer's USB stick or disc; after the reboot, the server's screen shows the panel's address.")
	if a.Mode == installer.ModeRestore {
		fmt.Fprintln(out, "Once the panel starts and its Backups module is on, it restores the old server from its backup; the setup wizard shows how far it got.")
	}
	switch {
	case simulated && a.Reboot:
		fmt.Fprintln(out, "The server would reboot now.")
		return nil
	case simulated:
		return nil
	case !a.Reboot && !waitForEnter(cmd, "Press Enter to restart the server."):
		return nil
	}
	_, err := b.Exec.Run(cmd.Context(), system.Command{Path: "/usr/bin/systemctl", Args: []string{"reboot"}})
	return err
}

// imageInstall carries out the install an answers file describes, on the
// installer image or on the simulated one, or shows its plan with dryRun.
// When it fails, the log goes to a USB stick if one is plugged in, and the
// person at the console can try again.
func imageInstall(cmd *cobra.Command, b *system.Backend, a *installer.Answers, source string, simulated, dryRun bool) error {
	ctx := cmd.Context()
	if !simulated && !dryRun {
		unlock, err := lockInstaller(cmd.OutOrStdout())
		if err != nil {
			return err
		}
		defer unlock()
	}
	if !dryRun && installer.Installed(ctx, b.Files) {
		return installed(cmd, b, a, simulated)
	}
	var log bytes.Buffer
	out := io.MultiWriter(cmd.OutOrStdout(), &log)
	fail := func(err error) error {
		fmt.Fprintf(&log, "error: %v\n", err)
		if dryRun {
			// A dry run changes nothing, the USB stick included.
			return err
		}
		if dev, exportErr := installer.ExportLog(ctx, b, log.Bytes()); exportErr == nil {
			fmt.Fprintf(cmd.OutOrStdout(), "The log is on %s as %s.\n", dev, installer.LogFile)
		}
		return err
	}
	ifaces, err := b.Network.Interfaces(ctx)
	if err != nil {
		return fail(err)
	}
	if err := installer.PinUplink(a, ifaces); err != nil {
		return fail(err)
	}
	if err := installer.ImportGitHubKeys(ctx, b.Packages, a); err != nil {
		return fail(err)
	}
	disks, err := b.Disks.List(ctx)
	if err != nil {
		return fail(err)
	}
	_, efi := b.Files.Stat(ctx, "/sys/firmware/efi")
	opts := installer.Options{Arch: runtime.GOARCH, UEFI: efi == nil, Source: source}
	if installer.ImageVariant(ctx, b.Files) == "firmware" {
		facts, err := b.Facts.Facts(ctx)
		if err != nil {
			return fail(err)
		}
		opts.Firmware = installer.FirmwarePackages(facts)
	}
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
	client := agent.NewLocal(b, nil)
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			// The disks have changed since the first plan, so the new one
			// erases what the failed attempt left on them.
			if disks, err = b.Disks.List(ctx); err != nil {
				return fail(err)
			}
			if steps, err = installer.InstallSteps(a, disks, opts); err != nil {
				return fail(err)
			}
		}
		fmt.Fprintf(out, "%s %s as %s.\n", verb, strings.Join(a.Disks.Devices, " and "), name)
		err = installer.RunSteps(ctx, client, steps, func(i int, s installer.Step) {
			fmt.Fprintf(out, "[%d/%d] %s\n", i+1, len(steps), s.Title)
		})
		if err == nil {
			break
		}
		fmt.Fprintln(out, installer.Explain(err))
		// The new system is unmounted so the disks can be partitioned
		// again, and trying again starts from the top.
		if releaseErr := installer.ReleaseTarget(ctx, client); releaseErr != nil {
			fmt.Fprintf(out, "Unmounting the new system didn't work either: %v\n", releaseErr)
		}
		if err := fail(err); !waitForEnter(cmd, "Press Enter to try again.") {
			return err
		}
	}
	if err := installer.MarkInstalled(ctx, b.Files); err != nil {
		return err
	}
	return installed(cmd, b, a, simulated)
}
