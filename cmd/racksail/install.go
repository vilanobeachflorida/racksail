package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func newInstallCommand() *cobra.Command {
	var answersPath, binary string
	var dryRun, simulated, convert, defaults bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install Racksail from the installer image, or turn this Debian 13 server into a Racksail server",
		Long: "On the Racksail installer image, racksail install looks for an answers file (see " +
			"spec/schemas/answers.schema.json) on a USB stick labelled RACKSAIL or at the URL of the racksail.answers " +
			"kernel parameter and carries it out unattended; without one it shows the terminal installer, which can " +
			"also install from a browser, restore a server from its backup or rescue an installed one. The install " +
			"and restore modes erase disks, so they run only from the image. On a running Debian 13 system, the " +
			"convert mode sets up Racksail's users, directories, defaults and services; --convert does that without an answers " +
			"file. --defaults applies only Racksail's kernel, network and clock defaults, as converting does, which the " +
			"Debian package has it do when it is first installed. --dry-run shows the plan without changing anything; " +
			"--sim carries it out on a simulated server, or a simulated installer image, where the terminal installer runs too.",
		Example: "  racksail install --convert --dry-run\n  sudo racksail install --convert\n" +
			"  sudo racksail install --answers answers.yaml\n  racksail install --sim --answers install.yaml\n" +
			"  racksail install --sim",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if defaults {
				if convert || answersPath != "" {
					return errors.New(installer.TerminalWords().Say("installer.install.defaults_alone"))
				}
				return carryOut(cmd, installer.DefaultSteps(), plannedDefaults, simulated, dryRun)
			}
			var data []byte
			var err error
			var image *system.Backend
			if !convert && answersPath == "" {
				if image, err = installerImage(cmd, simulated); err != nil {
					return err
				}
			}
			switch {
			case answersPath == "" && convert:
				data = []byte("format: 1\nmode: convert\n")
			case answersPath == "" && image != nil:
				data, err = lookForAnswers(cmd, image)
				switch {
				case errors.Is(err, errNoAnswers) && interactive(cmd) && !dryRun:
					source := binary
					if source == "" {
						source = installer.ImageSource
					}
					return terminalInstall(cmd, image, source, simulated)
				case err != nil && !errors.Is(err, errNoAnswers):
					// Answers that are there but can't be read or fetched
					// are looked for again too, once someone has read why.
					return holdOnImage(cmd, !dryRun, err)
				}
			case answersPath == "":
				return errors.New(installer.TerminalWords().Say("installer.install.no_answers"))
			case answersPath == "-":
				data, err = io.ReadAll(cmd.InOrStdin())
			default:
				data, err = os.ReadFile(answersPath)
			}
			if err != nil {
				return err
			}
			// Answers the image found by itself are looked for again each
			// time it starts the installer, which it does as soon as the
			// installer exits.
			found := answersPath == "" && image != nil && !dryRun
			a, err := installer.ParseAnswers(data)
			if err != nil {
				return holdOnImage(cmd, found, err)
			}
			if convert && a.Mode != installer.ModeConvert {
				return errors.New(installer.TerminalWords().Say("installer.install.convert_mode", "mode", a.Mode))
			}
			if a.Mode != installer.ModeConvert {
				if image == nil {
					if image, err = installerImage(cmd, simulated); err != nil {
						return err
					}
				}
				if image == nil {
					return errors.New(installer.TerminalWords().Say("installer.install.image_only", "mode", a.Mode))
				}
				source := binary
				if source == "" {
					source = installer.ImageSource
				}
				return holdOnImage(cmd, found, imageInstall(cmd, image, a, source, simulated, dryRun))
			}
			if binary == "" && simulated {
				// The simulated server has Racksail where its package puts it.
				binary = "/usr/bin/racksail"
			}
			if binary == "" {
				if binary, err = os.Executable(); err != nil {
					return err
				}
				if binary, err = filepath.EvalSymlinks(binary); err != nil {
					return err
				}
			}
			steps, err := installer.ConvertSteps(a, binary)
			if err != nil {
				return err
			}
			return carryOut(cmd, steps, plannedConversion, simulated, dryRun)
		},
	}
	cmd.Flags().StringVar(&answersPath, "answers", "", "answers file, or - to read it from standard input")
	cmd.Flags().BoolVar(&convert, "convert", false, "set up this running Debian 13 system as it is; an answers file is then optional")
	cmd.Flags().BoolVar(&defaults, "defaults", false, "apply only Racksail's kernel, network and clock defaults to this running system")
	cmd.Flags().StringVar(&binary, "binary", "", "path the services run racksail from; this executable by default")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the plan without changing anything")
	cmd.Flags().BoolVar(&simulated, "sim", false, "carry out the plan on a simulated server")
	return cmd
}

// planned is what a plan on a running system does, as the words that
// introduce its dry run and the refusal to run it without root say it.
type planned struct{ would, root string }

var (
	plannedConversion = planned{would: "installer.install.would.convert", root: "converting this server"}
	plannedDefaults   = planned{would: "installer.install.would.defaults", root: "applying the defaults"}
)

// carryOut runs steps on this running system, or on a simulated server
// with simulated, or with dryRun shows what doing them would change.
func carryOut(cmd *cobra.Command, steps []installer.Step, plan planned, simulated, dryRun bool) error {
	out := cmd.OutOrStdout()
	say := installer.TerminalWords()
	if dryRun {
		fmt.Fprintln(out, say.Say(plan.would))
		for i, s := range steps {
			fmt.Fprintf(out, "%d. %s\n", i+1, installer.StepTitle(say, s.Title))
			effects, err := agent.PlannedEffects(s.Ops)
			if err != nil {
				return err
			}
			for _, e := range effects {
				fmt.Fprintf(out, "   %s %s %s\n", e.Type, e.Action, e.Target)
			}
		}
		return nil
	}
	var backend *system.Backend
	if simulated {
		backend = sim.New(sim.Options{}).Backend()
	} else {
		if err := requireRoot(plan.root); err != nil {
			return err
		}
		var err error
		if backend, err = linux.New(cmd.Context()); err != nil {
			return err
		}
	}
	// Each operation's log line would land between the steps the person
	// follows, so only what went wrong is shown.
	quiet := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelWarn}))
	client := agent.NewLocal(backend, quiet)
	return installer.Convert(cmd.Context(), client, steps, func(i int, s installer.Step) {
		fmt.Fprintf(out, "[%d/%d] %s\n", i+1, len(steps), installer.StepTitle(say, s.Title))
	})
}

// simulatedImage makes the installer image --sim runs on; tests plug a USB
// stick into theirs here.
var simulatedImage = installer.SimulatedImage

// installerImage returns the backend of the installer image this runs on,
// the simulated one with --sim, or nil off the image.
func installerImage(cmd *cobra.Command, simulated bool) (*system.Backend, error) {
	if simulated {
		m, err := simulatedImage()
		if err != nil {
			return nil, err
		}
		return m.Backend(), nil
	}
	if runtime.GOOS != "linux" {
		return nil, nil
	}
	b, err := linux.New(cmd.Context())
	if err != nil {
		return nil, err
	}
	if !installer.OnImage(cmd.Context(), b.Files) {
		return nil, nil
	}
	if err := requireRoot("installing"); err != nil {
		return nil, err
	}
	return b, nil
}

// holdOnImage keeps why an install the image started from its own answers
// failed, or why it couldn't get them, on the screen until someone presses
// Enter. The image starts the installer again the moment it exits, which
// would scroll the reason away and fail the same way every second, until
// systemd gave up starting it.
func holdOnImage(cmd *cobra.Command, found bool, err error) error {
	if err == nil || !found || !interactive(cmd) || errors.Is(err, context.Canceled) {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "racksail: %v\n", err)
	waitForEnter(cmd, cmd.OutOrStdout(), installer.TerminalWords().Say("installer.image.fix_answers"))
	return nil
}
