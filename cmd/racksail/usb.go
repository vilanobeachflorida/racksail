package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// newUSBCommand has what a server that runs from a USB stick runs by
// itself, and what builds the stick's image.
func newUSBCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "usb",
		Short: "Run from a USB stick instead of a system disk",
		Long: "Has the commands behind a server that runs from a USB stick (decision R6). The server runs start, keep, guard and move by itself, " +
			"the build of the stick's image runs layer, image and stick, and update is for images of your own. The panel does everything else a person needs.",
	}
	cmd.AddCommand(newUSBStartCommand(), newUSBKeepCommand(), newUSBGuardCommand(), newUSBMoveCommand(), newUSBLayerCommand(), newUSBImageCommand(), newUSBStickCommand(), newUSBUpdateCommand())
	return cmd
}

// usbBackend reaches the machine without systemd, which isn't there to ask
// early in a start and while an image is built.
func usbBackend() *system.Backend {
	return linux.NewWith(linux.Options{Root: "/", Runner: &linux.OSRunner{Accounts: linux.AccountIDs("/")}})
}

func newUSBStartCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Put the data of a server that runs from a stick in place",
		Long: "Runs early in the start of a server that runs from a USB stick, before any service: it brings the data pool up, puts the folders " +
			"on it in their places and gives the server its users. Without the pool it leaves that to the panel to say.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.usb_start"); err != nil {
				return err
			}
			cmdline, err := os.ReadFile("/proc/cmdline")
			if err != nil {
				return err
			}
			out, sys := cmd.OutOrStdout(), usbBackend()
			st, err := usb.Start(cmd.Context(), sys, string(cmdline), usb.PoolWait, func(s string) { fmt.Fprintln(out, s) })
			fmt.Fprintf(out, "image %s: %s\n", st.Image, st.Phase)
			if errors.Is(err, usb.ErrStartAgain) {
				fmt.Fprintln(out, err)
				return restart(cmd.Context(), sys)
			}
			if err != nil || st.Phase != usb.PhaseReady {
				return err
			}
			// The agent would report every file it wrote to the memory of the
			// last start as missing. That is no reason not to start.
			if err := agent.ForgetGone(cmd.Context(), sys.Files, system.AgentStateDir); err != nil {
				fmt.Fprintln(out, "clearing the agent's list of what it wrote before:", err)
			}
			return nil
		},
	}
}

// restart has systemd restart the server once what asks for it is done.
func restart(ctx context.Context, sys *system.Backend) error {
	_, err := sys.Exec.Run(ctx, system.Command{Path: "/usr/bin/systemctl", Args: []string{"--no-block", "reboot"}})
	return err
}

func newUSBGuardCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "guard",
		Short: "Go back from an image or a release that doesn't work",
		Long: "Runs on a server that runs from a USB stick fifteen minutes after it started into a new image, or into a Racksail it was updated to " +
			"just before. Unless that has proved itself by then, the server goes back: to the image before with a restart, or to the Racksail before.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.usb_guard"); err != nil {
				return err
			}
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			sys, err := linux.New(ctx)
			if err != nil {
				return err
			}
			// A guard that fails restarts the server, which is right for an
			// image whose start went wrong.
			st, ok, err := usb.ReadState(ctx, sys.Files)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("the server's start didn't get to its data")
			}
			if !st.Trial {
				// A restart would only bring the same Racksail back.
				if _, err := updates.Guard(ctx, sys, false); err != nil {
					fmt.Fprintln(out, "going back to the Racksail before:", err)
				}
				return nil
			}
			fmt.Fprintf(out, "image %s didn't prove itself within %s, so the server starts %s again\n", st.Image, usb.TrialTime, st.Previous)
			if err := usb.RejectImage(ctx, sys, fmt.Sprintf("it didn't prove itself within %d minutes", int(usb.TrialTime.Minutes()))); err != nil {
				fmt.Fprintln(out, "noting why on the data pool:", err)
			}
			return restart(ctx, sys)
		},
	}
}

func newUSBKeepCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "keep",
		Short: "Write what changed to the server's USB stick",
		Long: "Runs on a server that runs from a USB stick when its users or its basic settings change, such as its name, network or SSH keys, and when " +
			"Racksail was updated: it writes them to the data pool, and to the stick if that lacks them. With the stick pulled out they wait until it is back.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.usb_keep"); err != nil {
				return err
			}
			err := usb.Keep(cmd.Context(), usbBackend())
			if errors.Is(err, usb.ErrNoStick) {
				fmt.Fprintln(cmd.OutOrStdout(), "the settings wait until the USB stick is back")
				return nil
			}
			return err
		},
	}
}

func newUSBMoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "move",
		Short: "Move the server's data to the pool chosen in the panel",
		Long: "Runs on a server that runs from a USB stick once someone chose in the panel where its data goes, with every service stopped: " +
			"it copies the data there and notes the pool in the stick's settings, and the server restarts. When that fails, the data stays " +
			"where it was and the services start again.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.usb_move"); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			return usb.Move(cmd.Context(), usbBackend(), func(s string) { fmt.Fprintln(out, s) })
		},
	}
}

func newUSBLayerCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "layer DIR",
		Short:   "Write the Racksail layer of the USB image",
		Long:    "Writes this program and everything else an install puts on a server's system disk into a folder, for the USB image's Racksail layer.",
		Example: "  racksail usb layer build/usb/racksail",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			files, links, err := installer.StickLayer()
			if err != nil {
				return err
			}
			dir := args[0]
			for _, f := range files {
				if err := writeLayerFile(filepath.Join(dir, f.Path), f.Content, os.FileMode(f.Mode)); err != nil {
					return err
				}
			}
			for name, target := range links {
				name = filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					return err
				}
				if err := os.Symlink(target, name); err != nil {
					return err
				}
			}
			return copySelf(filepath.Join(dir, installer.InstalledBinary))
		},
	}
}

func writeLayerFile(name string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(name, data, mode); err != nil {
		return err
	}
	// The umask has no say in what the image holds.
	return os.Chmod(name, mode)
}

// copySelf copies the running program.
func copySelf(to string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close(), os.Chmod(to, 0o755))
}

func newUSBImageCommand() *cobra.Command {
	var version, kernel string
	var built int64
	cmd := &cobra.Command{
		Use:   "image DIR",
		Short: "Describe the files of a USB image",
		Long: "Names the layers of a USB image after their checksums and writes the image's description beside them. The folder holds " +
			"vmlinuz, initrd, headers with the packages of the kernel's headers, debian.squashfs, racksail.squashfs and, for the image with non-free " +
			"firmware, firmware.squashfs.",
		Example: "  racksail usb image --version 1.2.3+20261215 --kernel 6.12.57+deb13-amd64 build/usb/image",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			image, err := usb.Describe(cmd.Context(), usbBackend().Files, dir, version, kernel, time.Unix(built, 0))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "image %s: %d MB\n", image.Version, image.Size()/1e6)
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "Racksail's version, a plus sign and the day the Debian system was built")
	cmd.Flags().StringVar(&kernel, "kernel", "", "the release of the image's kernel")
	cmd.Flags().Int64Var(&built, "built", time.Now().Unix(), "when the Debian system was built, in seconds since 1970")
	return cmd
}

func newUSBStickCommand() *cobra.Command {
	var from string
	var size int64
	cmd := &cobra.Command{
		Use:   "stick DISK",
		Short: "Write a USB image to a stick or a file",
		Long: "Writes an image that racksail usb image described to a whole disk, which starts on machines with UEFI, Secure Boot included, " +
			"and with BIOS. Everything on the disk is lost. It takes GRUB and shim from the system it runs on. For a file it writes what any " +
			"image writer puts on a stick, up to the last byte in use.",
		Example: "  racksail usb stick --image build/usb/image --size 3584 racksail-usb.img",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.usb_stick"); err != nil {
				return err
			}
			dir, err := filepath.Abs(from)
			if err != nil {
				return err
			}
			sys := usbBackend()
			image, err := usb.ReadImage(cmd.Context(), sys.Files, dir)
			if err != nil {
				return err
			}
			stick := usb.NewStick{Disk: args[0], Image: image, From: []string{dir}, SizeBytes: size << 20}
			if strings.HasPrefix(args[0], "/dev/") {
				_, err = usb.Make(cmd.Context(), sys, stick)
				return err
			}
			return makeStickFile(cmd.Context(), sys, stick)
		},
	}
	cmd.Flags().StringVar(&from, "image", "", "the folder with the image")
	cmd.Flags().Int64Var(&size, "size", 0, "the size of the stick's file system in MiB; the whole disk when 0")
	return cmd
}

func newUSBUpdateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "update DIR",
		Short: "Put an image of your own on this server's stick",
		Long: "Writes an image that racksail usb image described to the stick this server runs from, beside the one it runs. The next start " +
			"tries it, and the server goes back by itself if it doesn't work. Images from Racksail's releases come through the panel, which " +
			"checks their signatures.",
		Example: "  racksail usb update build/usb/image",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.usb_update"); err != nil {
				return err
			}
			dir, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			sys := usbBackend()
			image, err := usb.ReadImage(cmd.Context(), sys.Files, dir)
			if err != nil {
				return err
			}
			say := func(line string) { fmt.Fprintln(cmd.OutOrStdout(), line) }
			if err := usb.Offer(cmd.Context(), sys, image, dir, say); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "the next start tries the image %s\n", image.Version)
			return nil
		},
	}
}

const progLosetup = "/usr/sbin/losetup"

// makeStickFile makes a stick in a file, through a loop device.
func makeStickFile(ctx context.Context, sys *system.Backend, stick usb.NewStick) (err error) {
	if stick.SizeBytes < usb.LeastStick {
		return fmt.Errorf("a stick in a file needs a --size of %d MiB or more", usb.LeastStick>>20)
	}
	name, err := filepath.Abs(stick.Disk)
	if err != nil {
		return err
	}
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	defer f.Close()
	// Its partitions start 2 MiB in, and their table is at the end again.
	whole := stick.SizeBytes + 3<<20
	if err := f.Truncate(whole); err != nil {
		return err
	}
	out, err := sys.Exec.Run(ctx, system.Command{Path: progLosetup, Args: []string{"--find", "--show", "--partscan", "--", name}})
	if err != nil {
		return err
	}
	stick.Disk = strings.TrimSpace(string(out.Stdout))
	_, err = usb.Make(ctx, sys, stick)
	if _, derr := sys.Exec.Run(context.WithoutCancel(ctx), system.Command{Path: progLosetup, Args: []string{"--detach", stick.Disk}}); err != nil || derr != nil {
		return errors.Join(err, derr)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	end, err := lastData(f, whole)
	if err != nil {
		return err
	}
	return f.Truncate(end)
}

// lastData finds where what a stick's file holds ends, so that nobody has
// to write the empty rest to a stick. The copy of the partition table at
// the very end goes with it: it belongs at the end of the stick, wherever
// that is, and nothing needs it.
func lastData(f *os.File, size int64) (int64, error) {
	var end int64
	for at := int64(0); ; {
		data, err := unix.Seek(int(f.Fd()), at, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) || err == nil && data >= size-1<<20 {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("finding the end of %s: %w", f.Name(), err)
		}
		if at, err = unix.Seek(int(f.Fd()), data, unix.SEEK_HOLE); err != nil {
			return 0, fmt.Errorf("finding the end of %s: %w", f.Name(), err)
		}
		end = at
	}
	// Image writers work in whole megabytes at best.
	return min((end+1<<20-1)&^(1<<20-1), size), nil
}
