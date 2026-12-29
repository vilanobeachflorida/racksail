package linux

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Runner runs external programs. Run is system.Exec; Stream connects the
// program's standard input and output to readers and writers, for commands
// that move large amounts of data such as btrfs send.
type Runner interface {
	system.Exec
	Stream(ctx context.Context, cmd system.Command, stdin io.Reader, stdout io.Writer) error
}

// waitingRunner is a runner that leaves no unit behind that a command it
// runs waits for.
type waitingRunner struct {
	Runner
	units system.Units
}

// Run implements system.Exec.
func (r waitingRunner) Run(ctx context.Context, cmd system.Command) (system.Output, error) {
	return system.RunWaiting(ctx, r.units, cmd, r.Runner.Run)
}

// Options are the dependencies of the Linux adapters.
type Options struct {
	// Root is where the machine's filesystem is; "/" on a real server.
	Root string
	// Runner runs external programs.
	Runner Runner
	// Systemd controls units.
	Systemd Systemd
	// HTTP downloads vendor archives.
	HTTP *http.Client
	// Resolver looks names up for probes; Go's own resolver, reading the
	// machine's resolv.conf, when nil.
	Resolver *net.Resolver
}

// Program paths. They are fixed: the agent never looks programs up in PATH.
const (
	progUseradd     = "/usr/sbin/useradd"
	progUsermod     = "/usr/sbin/usermod"
	progUserdel     = "/usr/sbin/userdel"
	progGroupadd    = "/usr/sbin/groupadd"
	progGroupdel    = "/usr/sbin/groupdel"
	progGpasswd     = "/usr/bin/gpasswd"
	progAptGet      = "/usr/bin/apt-get"
	progAptCache    = "/usr/bin/apt-cache"
	progAptMark     = "/usr/bin/apt-mark"
	progDpkgQuery   = "/usr/bin/dpkg-query"
	progTar         = "/usr/bin/tar"
	progBtrfs       = "/usr/bin/btrfs"
	progMount       = "/usr/bin/mount"
	progUmount      = "/usr/bin/umount"
	progLsblk       = "/usr/bin/lsblk"
	progSmartctl    = "/usr/sbin/smartctl"
	progWipefs      = "/usr/sbin/wipefs"
	progSgdisk      = "/usr/sbin/sgdisk"
	progNft         = "/usr/sbin/nft"
	progNetworkctl  = "/usr/bin/networkctl"
	progHostnamectl = "/usr/bin/hostnamectl"
	progHostname    = "/usr/bin/hostname"
	progDetectVirt  = "/usr/bin/systemd-detect-virt"
	progChattr      = "/usr/bin/chattr"
	progUdevadm     = "/usr/bin/udevadm"
	progMkfsBtrfs   = "/usr/sbin/mkfs.btrfs"
	progMkfsExt4    = "/usr/sbin/mkfs.ext4"
	progMkfsXfs     = "/usr/sbin/mkfs.xfs"
	progMkfsVfat    = "/usr/sbin/mkfs.vfat"
	progMkswap      = "/usr/sbin/mkswap"
	progSystemctl   = "/usr/bin/systemctl"
	progIP          = "/usr/bin/ip"
	progLoginctl    = "/usr/bin/loginctl"
)

// NewWith builds a backend from explicit dependencies.
func NewWith(opts Options) *system.Backend {
	if opts.Root == "" {
		opts.Root = "/"
	}
	if opts.HTTP == nil {
		opts.HTTP = http.DefaultClient
	}
	h := &host{root: opts.Root, run: opts.Runner, http: opts.HTTP}
	files := &files{h}
	unitsAdapter := &units{h: h, systemd: opts.Systemd}
	if opts.Systemd != nil {
		h.run = waitingRunner{Runner: opts.Runner, units: unitsAdapter}
	}
	probe := newProbe(opts.Resolver)
	probe.h = h
	return &system.Backend{
		Name:      "linux",
		Facts:     &facts{h},
		Users:     &users{h},
		Files:     files,
		Units:     unitsAdapter,
		Packages:  &packages{h: h},
		Btrfs:     &btrfs{h: h, kernel: kernelSubvolumes{}},
		Mounts:    &mounts{h},
		Disks:     &disks{h},
		RAID:      &raid{h},
		ZFS:       &zfsAdapter{h},
		Crypt:     &crypt{h},
		Tasks:     &tasks{h},
		Firewall:  &firewall{h},
		Network:   &network{h},
		Sysctl:    &sysctl{h},
		Processes: &processes{h},
		Certs:     system.NewCertStore(files, system.CertsDir),
		Journal:   &journal{h},
		Metrics:   &metrics{h: h, systemd: opts.Systemd},
		Exec:      h.run,
		Virt:      newVirt(h),
		Probe:     probe,
		// The engines are reached over their own sockets.
		Containers: newContainers(h, unitsAdapter),
		Pins:       &pins{h},
		Logins:     &logins{h: h, units: unitsAdapter},
		Terminals:  &terminals{h: h, start: startConsole},
		Edge:       newEdgeAdmin(h),
	}
}

// host is what every adapter shares.
type host struct {
	root string
	run  Runner
	http *http.Client
}

// path maps an absolute machine path into the root.
func (h *host) path(p string) string {
	return filepath.Join(h.root, filepath.FromSlash(filepath.Clean("/"+p)))
}

// exec runs a program and returns its standard output.
func (h *host) exec(ctx context.Context, prog string, args ...string) ([]byte, error) {
	out, err := h.run.Run(ctx, system.Command{Path: prog, Args: args})
	return out.Stdout, err
}

// execInput runs a program with data on its standard input.
func (h *host) execInput(ctx context.Context, stdin []byte, prog string, args ...string) ([]byte, error) {
	out, err := h.run.Run(ctx, system.Command{Path: prog, Args: args, Stdin: stdin})
	return out.Stdout, err
}

// settle waits until udev has taken in what the last command did to a
// device. lsblk tells what a device holds from what udev knows, and udev
// looks only once the command closes the device: read right after a mkfs,
// the new filesystem isn't there yet.
func (h *host) settle(ctx context.Context) error {
	_, err := h.exec(ctx, progUdevadm, "settle")
	return err
}
