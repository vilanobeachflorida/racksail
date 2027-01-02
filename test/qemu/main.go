// Command qemu is the end-to-end harness. It installs Racksail on a virtual
// machine the way people do and tests the result.
//
// With -iso it boots the installer image with an answers file on a USB
// stick, lets the unattended install run until the installer reboots, boots
// the installed system, waits for the panel, checks that Racksail's own
// services idle within the memory budget, and runs the API and browser
// suites against it. With -pool it then makes a pool through the panel on a
// disk the install left empty, and backs a folder of it up and restores it.
//
// With -cloud-image it boots one of Debian's cloud images and sets it up the
// way people set up a server they already have: with -binary, a cloud-init
// seed converts it with racksail install --convert; with -deb, the harness
// installs the Debian package with apt. With -upgrade-from it installs an
// earlier release's package first, checks it, upgrades it to -deb and checks
// that the server came back on the new version with its state. A run with
// -deb then removes the package and installs it again, and checks that the
// server comes back as it was. Then it tests the server the same way. The
// consoles, the server's journal and the suites' output are saved in the work
// directory's logs, whatever happens, the panel never answering included.
//
// With -backups it backs a folder up after the suites, and restores it as it
// was, and the sites of an account with a quota too. One of them runs PHP and
// was deployed again since, and goes back to the release that was live.
//
// With -lose-server it instead gives the server a pool with a share, an app, a
// site and a database, and has it back itself up to the machine the harness
// runs on. Then the server loses the disk its system is on, and a new one that
// gets the pool's disk is made the old one again from that backup: with the
// data as it was backed up, and on the pool with what was written there since.
//
// With -kernel-errors it has the kernel log an error that can mean failing
// hardware, made up for the run, after the suites, and checks that the panel
// warns of it, in its inbox too, until the warning is dismissed.
//
// With -bans it has someone guess passwords at the panel after the suites,
// from a network of their own on the server, and checks that the firewall
// bans them and cuts off the connections they have open.
//
// With -usb-image it writes that image to a USB stick, starts the server
// from it, and takes it through what happens to such a server: its data
// moves to a pool, it restarts, its stick is pulled out, it starts from a
// spare stick and comes back on a new one, its pool is missing or lacks a
// disk, and its settings come back from a copy once the pool is lost. With
// -usb-update it is also updated to another image, gets one that doesn't
// work, and goes back to the first.
//
// With -usb-older that image is an earlier release's, and the server gets
// what people have by the time they update: disks that another system left,
// its own data on one of them, and two more with a parity disk. It is updated
// to the image of -usb-update, goes back and is updated again, and the files
// on the disks have to stay as they were. With -usb-media it then shares a
// folder of theirs where it is, and a media server without a domain plays
// from the share and opens at a port of the server.
// With -usb-release in place of -usb-update, a folder with the signed files
// of a release, the server finds that release on a mirror and installs it by
// itself, is sent back, installs it again and gets the image for its stick.
//
// With -app it tries an item of the catalog instead of running the suites: it
// adds a catalog that holds the item to the server's panel, makes what the
// item's install test names, installs the item as -app-from has it, upgrades
// it, uninstalls it, and installs and uninstalls it anew. What it installs
// must pass its health checks and keep running, and what has a use that the
// harness knows is used. An item that needs another server gets one, which
// runs beside the first. How it went is in the logs, in app.json.
//
// Some programs come with Racksail, such as the one that makes backups, and
// so do their new releases. To try one, the server is converted with the
// racksail that servers have now, -binary-from, and updated to -binary once
// the item of -app-from was used, which then has to go on as before.
//
//	go run ./test/qemu -iso dist/racksail-1.2.3-amd64.iso -firmware secureboot
//	go run ./test/qemu -iso dist/racksail-1.2.3-amd64.iso -disks 2 -answers test/fixtures/answers/install-mirror.yaml
//	go run ./test/qemu -cloud-image debian-13-genericcloud-amd64.qcow2 -binary bin/racksail-linux-amd64
//	go run ./test/qemu -cloud-image debian-13-genericcloud-amd64.qcow2 -binary bin/racksail-linux-amd64 -lose-server
//	go run ./test/qemu -cloud-image debian-13-genericcloud-amd64.qcow2 -deb dist/racksail_1.3.0_amd64.deb \
//		-upgrade-from racksail_1.2.4_amd64.deb -version 1.3.0
//	go run ./test/qemu -usb-image dist/racksail-1.2.3-amd64-usb.img.xz -usb-update dist/racksail-1.3.0-amd64-usb
//	go run ./test/qemu -usb-image racksail-1.2.4-amd64-usb.img.xz -usb-older -usb-release dist
//	go run ./test/qemu -usb-image racksail-1.2.4-amd64-usb.img.xz -usb-older -usb-media \
//		-usb-update dist/racksail-1.3.0-amd64-usb
//	go run ./test/qemu -cloud-image debian-13-genericcloud-amd64.qcow2 -binary bin/racksail-linux-amd64 \
//		-app build/updates/new/apps/jellyfin -app-from catalog/apps/jellyfin
//	go run ./test/qemu -cloud-image debian-13-genericcloud-amd64.qcow2 -binary bin/racksail-linux-amd64 \
//		-binary-from bin/before/racksail-linux-amd64 \
//		-app build/updates/new/runtimes/restic-trial -app-from build/updates/old/runtimes/restic-trial
//
// It needs QEMU, qemu-img, the UEFI firmware (ovmf, qemu-efi-aarch64),
// dosfstools, mtools and OpenSSH, for -usb-media smbclient and for
// -lose-server OpenSSH's server too, and runs fastest on Linux with KVM.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Config is one run of the harness.
type Config struct {
	ISO        string
	CloudImage string
	Binary     string
	Answers    string
	Convert    string
	Arch       string
	Firmware   string
	Accel      string
	CPUs       int
	MemoryMB   int
	Disks      int
	DiskBus    string
	DiskSizeGB int
	Code, Vars string
	Work       string
	Repo       string
	Suites     []string
	Version    string

	// MemoryBudget is how much memory, in MiB, Racksail's services may hold
	// once the server has set itself up and settled for Settle; 0 skips the
	// check.
	MemoryBudget int
	Settle       time.Duration

	// Pool makes a pool through the panel on the machine's last disk, which
	// the system must leave empty, of the type PoolType: btrfs, or zfs,
	// which the storage module installs first, from Debian's contrib, with
	// the kernel's headers its module is compiled against.
	Pool     bool
	PoolType string

	// SiteMail checks that a PHP site sends mail and that other machines
	// use the mail server, with the mail module on.
	SiteMail bool

	// Backups backs a folder up and restores it, and on Btrfs puts back what
	// a restore replaced, and does the same with the site of an account that
	// has a quota.
	Backups bool

	// LoseServer has the server back itself up to another machine, lose the
	// disk its system is on, and be restored whole on a new machine that gets
	// the disk of its pool.
	LoseServer bool

	// Parity makes a parity pool through the panel of the machine's last
	// three disks, which the system must leave empty, stops a sync on its
	// way for the pool's page to say how far it is, damages a file on one
	// of its data disks, and checks that SnapRAID finds the damage and the
	// pool's repair gives the file back, also with parity built from scratch
	// after SnapRAID's list of the pool's files was damaged on every disk.
	Parity bool

	// KernelErrors has the kernel log an error that can mean failing
	// hardware, and checks that the panel warns of it until the warning is
	// dismissed.
	KernelErrors bool

	// Bans has a guest on the server guess passwords at the panel, and
	// checks that the firewall bans it, open connections included.
	Bans bool

	// AssistantTerminal has the panel install the program assistant
	// terminals run from its vendor, whose terms that accepts, open it, and
	// remove it again.
	AssistantTerminal bool

	// Power opens the panel as a device does that trusts the server's own
	// certificate authority, restarts the server from the panel, and turns
	// it off there once everything else is done.
	Power bool

	// App is the folder of a catalog item to try, and AppFrom that of the
	// same item as people have it now, which is upgraded to it; next and
	// from are the items in them. With BinaryFrom, the racksail that servers
	// have now, it's Racksail that is updated, to Binary, and brings what is
	// new about the item.
	App, AppFrom string
	next, from   *item
	BinaryFrom   string
	// Second is set when trying the item takes another server.
	Second bool

	// USBImage is the image for USB sticks the server runs from, on a stick
	// of StickSizeGB, with its data on a pool of the type USBPool. USBUpdate
	// is the folder with the files of another image, which it is updated to.
	USBImage    string
	USBUpdate   string
	StickSizeGB int
	USBPool     string

	// USBOlder says that USBImage is an earlier release's. Its server gets
	// disks that another system left, whose files have to come through the
	// update, the way back and the next update as they were. With USBRelease,
	// the folder with a later release's signed files, the server finds that
	// one on a mirror and installs it by itself, in place of USBUpdate.
	// USBMedia has it share a folder of its disks where it is afterwards, and
	// a media server read it.
	USBOlder   bool
	USBRelease string
	USBMedia   bool

	// Deb is the Debian package the cloud image is set up with, and
	// UpgradeFrom an earlier release's package installed before it.
	Deb, UpgradeFrom string

	InstallTimeout, BootTimeout time.Duration
	Keep                        bool
}

func main() {
	log.SetFlags(log.Ltime)
	log.SetPrefix("harness: ")
	cfg, err := parseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg); err != nil {
		log.Printf("failed: %v", err)
		log.Printf("logs are in %s", filepath.Join(cfg.Work, "logs"))
		os.Exit(1)
	}
	log.Printf("passed; logs are in %s", filepath.Join(cfg.Work, "logs"))
}

func parseFlags(args []string) (Config, error) {
	var c Config
	var suites string
	flags := flag.NewFlagSet("qemu", flag.ContinueOnError)
	flags.StringVar(&c.ISO, "iso", "", "installer image to install from")
	flags.StringVar(&c.CloudImage, "cloud-image", "", "Debian 13 cloud image (qcow2) to convert, instead of -iso")
	flags.StringVar(&c.Binary, "binary", "", "racksail binary the cloud image is converted with")
	flags.StringVar(&c.Deb, "deb", "", "Debian package to install on the cloud image with apt, instead of -binary")
	flags.StringVar(&c.UpgradeFrom, "upgrade-from", "", "an earlier release's Debian package to install first and upgrade to -deb")
	flags.StringVar(&c.USBImage, "usb-image", "", "image for USB sticks to run the server from, instead of -iso or -cloud-image")
	flags.StringVar(&c.USBUpdate, "usb-update", "", "folder with the files of another image for USB sticks, to update the server to and to go back from")
	flags.BoolVar(&c.USBOlder, "usb-older", false, "the -usb-image is an earlier release's: the server gets disks that another system left, and has to keep what is on them when it is updated, goes back and is updated again")
	flags.StringVar(&c.USBRelease, "usb-release", "", "folder with a later release's signed files, which the server of an earlier release's -usb-image finds on a mirror and installs by itself, instead of -usb-update")
	flags.BoolVar(&c.USBMedia, "usb-media", false, "with -usb-older, share a folder of the server's disks where it is once it is updated, and have a media server read it that opens at a port of the server; needs smbclient")
	flags.IntVar(&c.StickSizeGB, "stick-size", 8, "size of the USB stick in GB")
	flags.StringVar(&c.USBPool, "usb-pool", "btrfs", "the pool a server that runs from a stick keeps its data on: btrfs, mdadm or zfs")
	flags.StringVar(&c.Answers, "answers", "test/fixtures/answers/install-single.yaml", "answers file for the ISO; the harness puts in its own SSH key and the machine's disks")
	flags.StringVar(&c.Convert, "convert-answers", "test/fixtures/answers/convert.yaml", "convert answers file for the cloud image")
	flags.StringVar(&c.Arch, "arch", "", "amd64 or arm64; taken from the image's name by default")
	flags.StringVar(&c.Firmware, "firmware", "uefi", "bios, uefi or secureboot")
	flags.StringVar(&c.Accel, "accel", "auto", "kvm, hvf, tcg, or auto to pick the fastest available")
	flags.IntVar(&c.CPUs, "cpus", 2, "virtual CPUs")
	flags.IntVar(&c.MemoryMB, "memory", 4096, "memory in MB")
	flags.IntVar(&c.Disks, "disks", 1, "number of disks")
	flags.StringVar(&c.DiskBus, "disk-bus", "virtio", "virtio, sata or nvme")
	flags.IntVar(&c.DiskSizeGB, "disk-size", 24, "size of each disk in GB")
	flags.StringVar(&c.Code, "firmware-code", "", "UEFI code image, instead of the one found on this machine")
	flags.StringVar(&c.Vars, "firmware-vars", "", "UEFI variables template, instead of the one found on this machine")
	flags.StringVar(&c.Work, "work", "build/e2e", "work directory for disks, keys and logs")
	flags.StringVar(&c.Repo, "repo", ".", "the repository, for the suites")
	flags.StringVar(&suites, "suites", "api,ui", "suites to run against the panel: api, ui, or none")
	flags.StringVar(&c.Version, "version", "", "version the panel must report; with -upgrade-from, the version -deb holds")
	flags.IntVar(&c.MemoryBudget, "memory-budget", 100, "MiB Racksail's services may hold once the server has settled, every module off; 0 skips the check")
	flags.DurationVar(&c.Settle, "settle", time.Minute, "how long the server settles, once it has set itself up, before its idle memory is measured")
	flags.BoolVar(&c.Pool, "pool", false, "after the suites, make a pool through the panel on the machine's last disk, which the system must leave empty, and with Btrfs back a folder that lies directly on it up and restore it, as -backups does")
	flags.StringVar(&c.PoolType, "pool-type", "btrfs", "the type of the pool -pool makes: btrfs, or zfs, which the storage module installs first")
	flags.BoolVar(&c.Parity, "parity", false, "after the suites, make a parity pool of the machine's last three disks, which the system must leave empty, check that its page says how far a sync is, damage a file on a data disk, and check that SnapRAID finds it and the pool's repair gives it back, also with parity built from scratch after SnapRAID's list of the files was damaged on every disk, that the pool goes on with one of its disks full, and that a folder of it comes back from a backup")
	flags.BoolVar(&c.SiteMail, "site-mail", false, "after the suites, turn mail and web hosting on and check that a PHP site sends mail from inside its sandbox, and that other machines send the server mail and read it there")
	flags.BoolVar(&c.Backups, "backups", false, "after the suites, back a folder up, lose it and restore it, and on Btrfs put back what a restore replaced: names, dates, owners and permissions, and what is in a subvolume, have to come back as they were; there an account with a quota is also held to it, and its sites backed up and restored")
	flags.BoolVar(&c.LoseServer, "lose-server", false, "instead of running the suites, have the server back itself up to this machine, with a pool, a share, an app, a site and a database, lose the disk its system is on, and restore it whole on a new machine that gets the pool's disk; needs -cloud-image and -binary, and OpenSSH's server here")
	flags.BoolVar(&c.KernelErrors, "kernel-errors", false, "after the suites, have the kernel log an error that can mean failing hardware, and check that the panel warns of it until the warning is dismissed")
	flags.BoolVar(&c.Bans, "bans", false, "after the suites, have a guest on the server guess passwords at the panel, and check that the firewall bans it and cuts off the connections it has open; needs Python on the server, which Debian's cloud image has")
	flags.BoolVar(&c.AssistantTerminal, "assistant-terminal", false, "after the suites, set up an assistant terminal, whose program its vendor publishes and whose terms that accepts, wait until the program offers to sign in, and remove the terminal")
	flags.BoolVar(&c.Power, "power", false, "after everything else, open the panel from a device that trusts the server's own certificate authority, restart the server from the panel, and turn it off there")
	flags.StringVar(&c.App, "app", "", "folder of a catalog item to try instead of running the suites, such as catalog/apps/jellyfin; the machine gets the memory and the disks it needs")
	flags.StringVar(&c.AppFrom, "app-from", "", "folder of the same item as people have it now, to upgrade to -app")
	flags.StringVar(&c.BinaryFrom, "binary-from", "", "the racksail that servers have now, for an item of a program that comes with it: the server is converted with this, and updated to -binary")
	flags.DurationVar(&c.InstallTimeout, "install-timeout", time.Hour, "how long the install may take")
	flags.DurationVar(&c.BootTimeout, "boot-timeout", 20*time.Minute, "how long the installed system may take to serve the panel")
	flags.BoolVar(&c.Keep, "keep", false, "keep the machine running after the suites, until interrupted")
	if err := flags.Parse(args); err != nil {
		return c, err
	}
	switch {
	case c.BinaryFrom != "" && (c.Binary == "" || c.AppFrom == ""):
		return c, errors.New("-binary-from needs -binary, the racksail to update to, and -app-from, the item to use before that")
	case c.USBImage != "" && (c.ISO != "" || c.CloudImage != "" || c.Binary != "" || c.Deb != "" || c.UpgradeFrom != "" || c.Pool || c.Parity || c.SiteMail || c.Backups || c.KernelErrors || c.Bans || c.AssistantTerminal || c.Power || c.App != ""):
		return c, errors.New("-usb-image brings the whole server and makes a pool of its own; it goes with none of -iso, -cloud-image, -binary, -deb, -upgrade-from, -pool, -parity, -site-mail, -backups, -kernel-errors, -bans, -assistant-terminal, -power and -app")
	case c.USBImage != "" && !slices.Contains([]string{"btrfs", "mdadm", "zfs"}, c.USBPool):
		return c, fmt.Errorf("-usb-pool is btrfs, mdadm or zfs, not %q", c.USBPool)
	case c.USBImage == "" && (c.USBUpdate != "" || c.USBRelease != "" || c.USBOlder || c.USBMedia):
		return c, errors.New("-usb-update, -usb-release, -usb-older and -usb-media need -usb-image, the image the server runs first")
	case c.USBUpdate != "" && c.USBRelease != "":
		return c, errors.New("-usb-update is an image to update to by hand, and -usb-release a release the server finds itself; give one of them")
	case c.USBOlder && c.USBUpdate == "" && c.USBRelease == "":
		return c, errors.New("-usb-older needs -usb-update or -usb-release, which the server is updated to")
	case c.USBRelease != "" && !c.USBOlder:
		return c, errors.New("-usb-release goes with -usb-older: only a release looks for later ones")
	case c.USBMedia && (!c.USBOlder || c.USBUpdate == ""):
		return c, errors.New("-usb-media goes with -usb-older and -usb-update")
	case c.USBOlder:
		// One with the server's data, two with media and one for their
		// parity. The system is in memory, and so is all that a home server
		// runs before it has its data.
		c.Disks, c.MemoryMB = 4, max(c.MemoryMB, 6144)
	case c.USBImage != "":
		// A mirror, which can lose a disk, and for ZFS another disk that has
		// the server's data until then.
		c.Disks = max(c.Disks, 2)
		if c.USBPool == "zfs" {
			c.Disks = max(c.Disks, 3)
		}
	case c.ISO == "" && c.CloudImage == "":
		return c, errors.New("give -iso, -cloud-image or -usb-image")
	case c.ISO != "" && c.CloudImage != "":
		return c, errors.New("give -iso or -cloud-image, not both")
	case c.ISO != "" && (c.Binary != "" || c.Deb != "" || c.UpgradeFrom != ""):
		return c, errors.New("-binary, -deb and -upgrade-from set up a cloud image; the ISO brings its own racksail")
	case c.CloudImage != "" && (c.Binary == "") == (c.Deb == ""):
		return c, errors.New("-cloud-image needs -binary, to convert the server with, or -deb, the Debian package to install")
	case c.Bans && c.CloudImage == "":
		return c, errors.New("-bans needs -cloud-image, whose Debian has the Python the check is written in")
	case c.UpgradeFrom != "" && c.Deb == "":
		return c, errors.New("-upgrade-from needs -deb, the package to upgrade to")
	case c.UpgradeFrom != "" && c.Version == "":
		return c, errors.New("-upgrade-from needs -version, the version -deb holds, which the panel must report after the upgrade")
	case c.Pool && c.Disks < 2:
		return c, errors.New("-pool needs a disk the system leaves empty; give the machine one more with -disks")
	case c.Parity && c.Pool:
		return c, errors.New("-parity makes a pool of the machine's last three disks, and -pool one of its last disk; give one of them")
	case c.Parity && c.Disks < 4:
		return c, errors.New("-parity needs three disks the system leaves empty; give the machine three more with -disks")
	case c.PoolType != "btrfs" && c.PoolType != "zfs":
		return c, fmt.Errorf("-pool-type is btrfs or zfs, not %q", c.PoolType)
	case c.PoolType != "btrfs" && !c.Pool:
		return c, errors.New("-pool-type goes with -pool, which makes the pool")
	case c.AppFrom != "" && c.App == "":
		return c, errors.New("-app-from needs -app, the item to upgrade to")
	case c.App != "" && (c.Pool || c.Parity):
		return c, errors.New("-app makes the pool an item needs itself; it doesn't go with -pool or -parity")
	case c.App != "" && (c.SiteMail || c.Backups || c.AssistantTerminal || c.Power):
		return c, errors.New("-app tries an item on a server of its own; it doesn't go with -site-mail, -backups, -assistant-terminal or -power")
	case c.Keep && c.Power:
		return c, errors.New("-power turns the server off, so there is nothing for -keep to keep running")
	case c.LoseServer && c.Binary == "":
		return c, errors.New("-lose-server needs -cloud-image and -binary, which both of its servers are set up with")
	case c.LoseServer && (c.Pool || c.Parity || c.SiteMail || c.Backups || c.KernelErrors || c.Bans || c.AssistantTerminal || c.Power || c.App != ""):
		return c, errors.New("-lose-server sets its servers up itself; it goes with none of -pool, -parity, -site-mail, -backups, -kernel-errors, -bans, -assistant-terminal, -power and -app")
	case c.LoseServer:
		// One with the system, which is lost, and one with a pool.
		c.Disks = max(c.Disks, 2)
	}
	if c.App != "" {
		// A trial is all such a run does, unless it is asked for more.
		set := map[string]bool{}
		flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
		if !set["suites"] {
			suites = "none"
		}
		if !set["memory-budget"] {
			c.MemoryBudget = 0
		}
		if err := c.readApp(); err != nil {
			return c, err
		}
		if c.Second && c.Binary == "" {
			return c, fmt.Errorf("%s needs a second server, which is set up with -cloud-image and -binary", c.next)
		}
		if c.BinaryFrom != "" && toolOf(c.next) == nil {
			return c, fmt.Errorf("-binary-from is for programs that come with Racksail, which %s isn't one of", c.next)
		}
	}
	if c.Arch == "" {
		c.Arch = ArchOf(filepath.Base(c.ISO + c.CloudImage + c.USBImage))
	}
	if c.Arch == "" {
		c.Arch = runtime.GOARCH
	}
	if suites != "none" {
		c.Suites = strings.Split(suites, ",")
	}
	if c.Accel == "auto" {
		c.Accel = PickAccel(runtime.GOOS, runtime.GOARCH, c.Arch, kvmUsable())
	}
	return c, nil
}

// kvmUsable reports whether this user can open /dev/kvm.
func kvmUsable() bool {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// workMarker marks a work directory as the harness's, which it may empty
// at the start of the next run.
const workMarker = ".racksail-e2e"

// prepareWork empties the work directory of an earlier run, and refuses to
// touch a directory the harness didn't make.
func prepareWork(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) > 0 {
		if _, err := os.Stat(filepath.Join(dir, workMarker)); err != nil {
			return fmt.Errorf("%s isn't empty and isn't a work directory of the harness; choose another with -work", dir)
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, workMarker), nil, 0o644)
}

// checkInputs checks that the files the run starts from exist, before it
// spends minutes booting a machine that can't get them.
func checkInputs(c Config) error {
	inputs := []struct{ flag, file string }{
		{"-iso", c.ISO}, {"-cloud-image", c.CloudImage}, {"-binary", c.Binary}, {"-binary-from", c.BinaryFrom}, {"-deb", c.Deb},
		{"-upgrade-from", c.UpgradeFrom}, {"-usb-image", c.USBImage},
	}
	var errs []error
	if c.USBUpdate != "" {
		inputs = append(inputs, struct{ flag, file string }{"-usb-update", filepath.Join(c.USBUpdate, usb.ManifestFile)})
	}
	if c.USBRelease != "" {
		inputs = append(inputs, struct{ flag, file string }{"-usb-release", filepath.Join(c.USBRelease, updates.ManifestFile)})
	}
	for _, in := range inputs {
		if in.file == "" {
			continue
		}
		if info, err := os.Stat(in.file); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", in.flag, err))
		} else if !info.Mode().IsRegular() {
			errs = append(errs, fmt.Errorf("%s: %s isn't a file", in.flag, in.file))
		}
	}
	return errors.Join(errs...)
}

func run(ctx context.Context, c Config) error {
	if err := checkInputs(c); err != nil {
		return err
	}
	if err := prepareWork(c.Work); err != nil {
		return err
	}
	logs := filepath.Join(c.Work, "logs")
	m, err := newMachine(c, c.Work)
	if err != nil {
		return err
	}
	key := filepath.Join(c.Work, "id_ed25519")
	pub, err := SSHKey(ctx, key)
	if err != nil {
		return err
	}
	log.Printf("%s machine, %s firmware, %s, %d %s disks", m.Arch, m.Firmware, m.Accel, len(m.Disks), m.DiskBus)
	if c.USBImage != "" {
		return runUSB(ctx, c, m, key, pub)
	}
	if c.LoseServer {
		return runLost(ctx, c, m, key, pub)
	}

	var media Media
	var files string
	// The cloud image's seed creates one account; the ISO creates the one its
	// answers file names.
	user := cloudUser
	if c.ISO != "" {
		if user, err = install(ctx, c, m, pub); err != nil {
			return err
		}
	} else {
		if err := cloudDisks(ctx, c, m); err != nil {
			return err
		}
		var stopServer func()
		if files, stopServer, err = serveFiles(c); err != nil {
			return err
		}
		defer stopServer()
		if media.Seed, err = cloudSeed(ctx, c, place{name: cloudName, work: c.Work, logs: logs}, files, pub); err != nil {
			return err
		}
	}

	m.SerialLog = filepath.Join(logs, "boot-serial.log")
	m.Hub = c.Second
	if c.SiteMail {
		m.Forwards = map[int]int{}
		for _, port := range mailPorts {
			m.Forwards[port] = 0
		}
	}
	log.Print("booting the server")
	vm, err := start(ctx, &m, media, filepath.Join(logs, "qemu-boot.txt"))
	if err != nil {
		return err
	}
	defer vm.stop()
	ctx, over := vm.while(ctx)
	defer over()
	var second *cloudServer
	if c.Second {
		if second, err = bootSecond(ctx, c, files, key, pub); err != nil {
			return err
		}
		defer second.stop(ctx)
		both, over := second.vm.while(ctx)
		defer over()
		ctx = both
	}

	panel := m.panel()
	ssh := SSH{Key: key, Port: m.SSHPort, User: user}
	collectLogs := func() {
		select {
		case <-vm.done:
			return
		default:
		}
		if err := ssh.CollectLogs(context.WithoutCancel(ctx), logs); err != nil {
			log.Printf("collecting logs: %v", err)
		}
	}
	bootCtx, cancel := context.WithTimeout(ctx, c.BootTimeout)
	defer cancel()
	sshReady := false
	if c.Deb != "" {
		// Debian boots as it comes, and the package sets it up: the
		// earlier release's first when the run tests an upgrade.
		if err := ssh.Wait(bootCtx, 5*time.Second); err != nil {
			return fmt.Errorf("%w\nlast console lines:\n%s", err, tail(m.SerialLog, 30))
		}
		sshReady = true
		defer collectLogs()
		first, name := c.Deb, packageName
		if c.UpgradeFrom != "" {
			first, name = c.UpgradeFrom, earlierName
		}
		log.Printf("installing %s", filepath.Base(first))
		if err := InstallPackage(bootCtx, ssh, files+"/"+name, filepath.Join(logs, "apt-install.txt")); err != nil {
			return err
		}
	}
	panelErr := WaitForPanel(bootCtx, panel, 5*time.Second)
	var errs []error
	if !sshReady {
		// The server's diagnostics matter most when the panel never
		// answered, so they're collected then too.
		if err := waitForSSH(ctx, bootCtx, ssh, panelErr != nil); err != nil {
			errs = append(errs, err)
		} else {
			sshReady = true
			defer collectLogs()
		}
	}
	if panelErr != nil {
		return errors.Join(append([]error{fmt.Errorf("%w\nlast console lines:\n%s", panelErr, tail(m.SerialLog, 30))}, errs...)...)
	}
	log.Printf("the panel answers at %s", panel)
	// The installed system boots with the firmware's variables the installer
	// image booted with. Secure Boot on there means the firmware enforced it
	// all along, so the image's own boot chain passed its checks too: the
	// install couldn't have run otherwise. (The image boots quietly, so its
	// kernel doesn't print the state on the serial console.)
	if sshReady && c.Firmware == "secureboot" {
		on, err := ssh.SecureBootOn(ctx)
		switch {
		case err != nil:
			errs = append(errs, err)
		case !on:
			errs = append(errs, errors.New("the installed system didn't boot with Secure Boot on"))
		default:
			log.Print("the installer image and the installed system booted with Secure Boot on")
		}
	}
	// A server the image installed shows Racksail's status on its screen in
	// place of a login prompt from its first boot, and a login prompt on the
	// serial console it was installed over.
	if sshReady && c.ISO != "" {
		if err := checkConsole(ctx, ssh, logs, consoleWithin, 5*time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	if c.ISO != "" {
		if err := checkSerialLogin(ctx, m.SerialLog, consoleWithin, 2*time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	if c.UpgradeFrom != "" {
		if err := upgrade(ctx, ssh, panel, files+"/"+packageName, c.Version, c.BootTimeout, logs); err != nil {
			// The suites would only test the earlier release.
			return errors.Join(append(errs, err)...)
		}
	}
	if c.Deb != "" {
		if err := reinstall(ctx, ssh, panel, files+"/"+packageName, c.BootTimeout, logs); err != nil {
			return errors.Join(append(errs, err)...)
		}
	}
	// The panel answers before a new server has set itself up, which an
	// idle server and the suites need done.
	setUp := true
	if sshReady && (c.MemoryBudget > 0 || len(c.Suites) > 0 || c.Pool || c.Parity || c.SiteMail || c.Backups || c.KernelErrors || c.Bans || c.AssistantTerminal || c.Power || c.App != "") {
		wait, cancel := context.WithTimeout(ctx, c.BootTimeout)
		err := WaitForSetUp(wait, ssh, 5*time.Second)
		cancel()
		if err != nil {
			errs = append(errs, err)
			setUp = false
		} else {
			log.Print("the server has set itself up")
		}
	}
	if sshReady {
		if err := checkVersion(ctx, ssh, c.Version); err != nil {
			errs = append(errs, err)
		}
	}
	// Before the suites, which leave the panel busier than an idle server,
	// and once the services run nothing but themselves.
	if sshReady && setUp && c.MemoryBudget > 0 {
		wait, cancel := context.WithTimeout(ctx, c.BootTimeout)
		err := WaitForQuiet(wait, ssh, "/sys/fs/cgroup", 5*time.Second, 3)
		cancel()
		if err == nil {
			err = checkIdleMemory(ctx, ssh, "/sys/fs/cgroup", "/", c.Settle, memorySamples, memoryEvery, c.MemoryBudget, logs)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if len(c.Suites) > 0 {
		log.Printf("running the %s suites", strings.Join(c.Suites, " and "))
		patience := 1
		if c.Accel == "tcg" {
			// An emulated machine takes many times as long over everything.
			patience = 4
		}
		if err := RunSuites(ctx, c.Repo, panel, logs, c.Suites, patience); err != nil {
			errs = append(errs, err)
		}
	}
	// After the suites, which test a panel nobody has signed in to yet.
	password := filepath.Join(c.Work, "panel-password")
	if c.Pool && sshReady && setUp {
		if err := checkPool(ctx, ssh, panel, DiskSerial(len(m.Disks)-1), c.PoolType, password, c.BootTimeout, 2*time.Second); err != nil {
			errs = append(errs, err)
		} else if c.PoolType == "btrfs" {
			if err := checkPoolBackups(ctx, ssh, panel, password, c.BootTimeout, 2*time.Second); err != nil {
				errs = append(errs, fmt.Errorf("backing a folder of the pool up and restoring it: %w", err))
			}
		}
	}
	if c.Parity && sshReady && setUp {
		n := len(m.Disks)
		disks := [3]string{DiskSerial(n - 3), DiskSerial(n - 2), DiskSerial(n - 1)}
		if err := checkParity(ctx, ssh, panel, disks, password, c.BootTimeout, 2*time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	if c.SiteMail && sshReady && setUp {
		if err := checkSiteMail(ctx, ssh, panel, m.dial, password, c.BootTimeout, 2*time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Backups && sshReady && setUp {
		if err := checkBackups(ctx, ssh, panel, password, c.BootTimeout, 2*time.Second); err != nil {
			errs = append(errs, fmt.Errorf("backing a folder up and restoring it: %w", err))
		}
	}
	if c.KernelErrors && sshReady && setUp {
		if err := checkKernelErrors(ctx, ssh, panel, password, c.BootTimeout, 5*time.Second, kernelSettle); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Bans && sshReady && setUp {
		if err := checkBans(ctx, ssh, c.BootTimeout); err != nil {
			errs = append(errs, err)
		}
	}
	if c.App != "" && sshReady && setUp {
		on := trialServers{host: &host{ssh: ssh, url: panel}}
		if c.BinaryFrom != "" {
			on.newer = files + "/" + newerName
		}
		if second != nil {
			second.newer = on.newer
			on.other, on.hub = &second.host, fmt.Sprintf("10.0.2.2:%d", m.HubPort)
			wait, cancel := context.WithTimeout(ctx, c.BootTimeout)
			err := second.ready(wait)
			cancel()
			if err != nil {
				return errors.Join(append(errs, err)...)
			}
		}
		times := trialTimes{settle: time.Minute, every: 2 * time.Second, patience: 5 * time.Minute, engine: "/run/docker.sock"}
		if err := tryApp(ctx, c, on, DiskSerial(len(m.Disks)-1), password, logs, times); err != nil {
			errs = append(errs, err)
		}
	}
	if c.AssistantTerminal && sshReady && setUp {
		if err := checkAssistantTerminal(ctx, ssh, panel, password, logs, c.BootTimeout, 2*time.Second, 5*time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	// Last, since the server is off then. Its logs are collected before.
	if c.Power && sshReady && setUp {
		collectLogs()
		if err := checkPower(ctx, ssh, panel, password, vm.done, c.BootTimeout, 2*time.Second); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Keep && exists(password) {
		log.Printf("the panel's admin is %s, with the password in %s", user, password)
	}
	if c.Keep {
		log.Printf("the machine keeps running: ssh -i %s -p %d %s@127.0.0.1, panel at %s; interrupt to stop it", key, m.SSHPort, user, panel)
		<-ctx.Done()
	}
	return errors.Join(errs...)
}

// sshGrace is how long SSH may take once the panel has failed to answer in
// the time the boot had, so the server's journal can still say why.
const sshGrace = 2 * time.Minute

// consoleWithin is how long the first console may take to show the status
// screen once the panel answers.
const consoleWithin = 2 * time.Minute

// waitForSSH waits for the server to accept the harness's key within the
// boot's time, or, when the panel never answered and that time is spent,
// for sshGrace more.
func waitForSSH(ctx, bootCtx context.Context, s SSH, panelFailed bool) error {
	wait := bootCtx
	if panelFailed {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, sshGrace)
		defer cancel()
	}
	return s.Wait(wait, 5*time.Second)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// install runs the unattended install from the ISO, which ends when the
// installer reboots the machine. It returns the account the answers file
// creates, which the harness signs in as.
func install(ctx context.Context, c Config, m Machine, sshKey string) (string, error) {
	for _, d := range m.Disks {
		if err := Disk(ctx, d, "", c.DiskSizeGB); err != nil {
			return "", err
		}
	}
	template, err := os.ReadFile(c.Answers)
	if err != nil {
		return "", err
	}
	answers, err := RenderAnswers(template, sshKey, m.DevicePaths())
	if err != nil {
		return "", err
	}
	a, err := installer.ParseAnswers(answers)
	if err != nil {
		return "", err
	}
	logs := filepath.Join(c.Work, "logs")
	if err := os.WriteFile(filepath.Join(logs, "answers.yaml"), answers, 0o644); err != nil {
		return "", err
	}
	stick := filepath.Join(c.Work, "answers.img")
	if err := FATImage(ctx, stick, "RACKSAIL", map[string][]byte{"answers.yaml": answers}); err != nil {
		return "", err
	}

	m.SerialLog = filepath.Join(logs, "install-serial.log")
	log.Printf("installing from %s", c.ISO)
	installCtx, cancel := context.WithTimeout(ctx, c.InstallTimeout)
	defer cancel()
	vm, err := start(installCtx, &m, Media{ISO: c.ISO, Answers: stick, NoReboot: true}, filepath.Join(logs, "qemu-install.txt"))
	if err != nil {
		return "", err
	}
	// An installer waiting for someone to press Enter would otherwise hold
	// the run until the install's time is up.
	stopped := watchSerial(installCtx, m.SerialLog, installStopped, 2*time.Second)
	select {
	case <-vm.done:
	case line := <-stopped:
		vm.stop()
		saveInstallLog(ctx, stick, logs)
		return "", fmt.Errorf("the installer stopped: %s\nlast console lines:\n%s", line, tail(m.SerialLog, 40))
	}
	if err := vm.wait(); err != nil {
		saveInstallLog(ctx, stick, logs)
		if installCtx.Err() != nil {
			return "", fmt.Errorf("the install didn't finish within %s\nlast console lines:\n%s", c.InstallTimeout, tail(m.SerialLog, 40))
		}
		return "", fmt.Errorf("QEMU stopped during the install: %w\n%s", err, tail(filepath.Join(logs, "qemu-install.txt"), 20))
	}
	log.Print("the installer finished and rebooted")
	return a.Account.Username, nil
}

// newMachine is a machine as a run has it, with its disks and its copy of the
// firmware's variables in a directory.
func newMachine(c Config, work string) (Machine, error) {
	m := Machine{Arch: c.Arch, Firmware: c.Firmware, Accel: c.Accel, CPUs: c.CPUs, MemoryMB: c.MemoryMB, DiskBus: c.DiskBus}
	if c.Firmware != "bios" {
		code, vars := c.Code, c.Vars
		if code == "" || vars == "" {
			var err error
			if code, vars, err = FindFirmware(c.Arch, c.Firmware, exists); err != nil {
				return m, err
			}
		}
		m.FirmwareCode = code
		m.FirmwareVars = filepath.Join(work, "vars.fd")
		if err := copyFile(vars, m.FirmwareVars); err != nil {
			return m, fmt.Errorf("copying the UEFI variables: %w", err)
		}
	}
	for i := range c.Disks {
		m.Disks = append(m.Disks, filepath.Join(work, fmt.Sprintf("disk%d.qcow2", i)))
	}
	return m, m.Check()
}

// The host name of a server that starts from a cloud image, as the convert
// answers have it, and the account its seed creates.
const (
	cloudName = "racksail-cloud"
	cloudUser = "admin"
)

// cloudDisks makes a machine's disks: the first is the cloud image to begin
// with, and the others are empty.
func cloudDisks(ctx context.Context, c Config, m Machine) error {
	base := c.CloudImage
	for _, d := range m.Disks {
		if err := Disk(ctx, d, base, c.DiskSizeGB); err != nil {
			return err
		}
		base = ""
	}
	return nil
}

// The names the harness serves the run's files under.
const (
	binaryName  = "racksail"
	newerName   = "racksail-newer"
	packageName = "racksail.deb"
	earlierName = "racksail-earlier.deb"
)

// serveFiles serves the run's racksail binaries or Debian packages to its
// servers, and returns the address they download them from: QEMU's user
// network shows the host's loopback interface to the guest as 10.0.2.2.
func serveFiles(c Config) (string, func(), error) {
	files := map[string]string{binaryName: c.Binary, packageName: c.Deb, earlierName: c.UpgradeFrom}
	if c.BinaryFrom != "" {
		files[binaryName], files[newerName] = c.BinaryFrom, c.Binary
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	mux := http.NewServeMux()
	for name, file := range files {
		if file == "" {
			continue
		}
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFile(w, r, file)
		})
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
	return fmt.Sprintf("http://10.0.2.2:%d", l.Addr().(*net.TCPAddr).Port), func() { srv.Close() }, nil
}

// place is what a server that starts from a cloud image is called, and where
// the run has its files and what it logs.
type place struct{ name, work, logs string }

// cloudSeed builds the cloud-init seed of a server: an admin who signs in
// with the harness's key and, with -binary, the conversion of the server with
// the racksail that is served at files.
func cloudSeed(ctx context.Context, c Config, p place, files, sshKey string) (string, error) {
	u := UserData{Hostname: p.name, SSHKey: sshKey}
	if c.Binary != "" {
		answers, err := os.ReadFile(c.Convert)
		if err != nil {
			return "", err
		}
		u.BinaryURL, u.Answers = files+"/"+binaryName, strings.ReplaceAll(string(answers), cloudName, p.name)
	}
	userData, err := RenderUserData(u)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(p.logs, "user-data.yaml"), userData, 0o644); err != nil {
		return "", err
	}
	seed := filepath.Join(p.work, "seed.img")
	return seed, FATImage(ctx, seed, "CIDATA", map[string][]byte{"user-data": userData, "meta-data": MetaData(p.name)})
}

// vm is a running QEMU. done is closed once it has exited, with err set.
type vm struct {
	cmd  *exec.Cmd
	out  *os.File
	done chan struct{}
	err  error
}

// start finds the machine's ports and starts it.
func start(ctx context.Context, m *Machine, media Media, output string) (*vm, error) {
	if err := m.findPorts(); err != nil {
		return nil, err
	}
	return startArgs(ctx, m.Binary(), m.Args(media), output)
}

// findPorts finds ports on 127.0.0.1 nothing listens on, for QEMU to forward.
// They're free only until someone asks for a port, so this comes right before
// the machine starts: found any earlier, one could go to the harness's own
// file server.
func (m *Machine) findPorts() error {
	ports := []*int{&m.PanelPort, &m.SSHPort}
	if m.Hub {
		ports = append(ports, &m.HubPort)
	}
	forwards := map[int]*int{}
	for port := range m.Forwards {
		forwards[port] = new(int)
		ports = append(ports, forwards[port])
	}
	for _, port := range ports {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		// Held until all are found, so they differ.
		defer l.Close()
		*port = l.Addr().(*net.TCPAddr).Port
	}
	for port, from := range forwards {
		m.Forwards[port] = *from
	}
	return nil
}

func startArgs(ctx context.Context, binary string, args []string, output string) (*vm, error) {
	out, err := os.Create(output)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(out, "%s %s\n\n", binary, strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdout = out
	cmd.Stderr = out
	// QEMU gets a moment to close its files when the harness is stopped.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	if err := cmd.Start(); err != nil {
		out.Close()
		return nil, fmt.Errorf("starting %s: %w", binary, err)
	}
	v := &vm{cmd: cmd, out: out, done: make(chan struct{})}
	go func() {
		v.err = cmd.Wait()
		out.Close()
		close(v.done)
	}()
	return v, nil
}

// while returns a context that ends when QEMU does, with what QEMU said, so
// that nothing waits for a server that is gone.
func (v *vm) while(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		select {
		case <-v.done:
			err := v.err
			if err == nil {
				err = errors.New("the server turned itself off")
			}
			cancel(fmt.Errorf("QEMU stopped: %w\n%s", err, tail(v.out.Name(), 10)))
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(nil) }
}

func (v *vm) wait() error {
	<-v.done
	return v.err
}

func (v *vm) stop() {
	select {
	case <-v.done:
		return
	default:
	}
	v.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-v.done:
	case <-time.After(15 * time.Second):
		v.cmd.Process.Kill()
		<-v.done
	}
}
