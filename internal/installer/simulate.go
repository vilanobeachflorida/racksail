package installer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// ImageSource is where the installer image keeps its racksail executable,
// which an install copies onto the new system.
const ImageSource = "/usr/local/bin/racksail"

// simulatedCmdline is the kernel command line of the simulated installer
// image: that of the real image's first boot menu entry on amd64.
const simulatedCmdline = "BOOT_IMAGE=/live/vmlinuz boot=live quiet splash console=ttyS0,115200n8 console=tty0"

// SimulatedImage is a simulated machine booted from the installer image,
// with two empty 64 GB disks to install on and a network that reaches
// Debian, for trying the installer and testing it on any machine.
func SimulatedImage() (*sim.Machine, error) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "racksail-installer"})
	// The image runs the installer's programs: mmdebstrap lays out a small
	// Debian system, and the programs run inside it through chroot change
	// its files the way the real ones would. They are the image's own, so
	// they leave other simulated servers' programs, such as the builder's
	// mmdebstrap, alone.
	m.SetProgram("/usr/bin/mmdebstrap", simMmdebstrap)
	m.SetProgram("/usr/sbin/chroot", simChroot)
	m.SetProgram("/usr/bin/systemd-tmpfiles", simTmpfiles)
	f := m.Backend().Files
	release := "NAME=\"Racksail installer\"\nVERSION=\"0.0.0-dev\"\nVARIANT_ID=standard\nARCHITECTURE=amd64\n"
	if err := simWrite(ctx, f, ReleaseFile, []byte(release), 0o644); err != nil {
		return nil, err
	}
	if err := simWrite(ctx, f, ImageSource, []byte("racksail binary"), 0o755); err != nil {
		return nil, err
	}
	// It was started from the boot menu's first entry, on the screen and the
	// serial console, which the servers it installs keep.
	if err := simWrite(ctx, f, "/proc/cmdline", []byte(simulatedCmdline+"\n"), 0o444); err != nil {
		return nil, err
	}
	// Its network reaches Debian's own mirror.
	m.SetDownload(Mirrors[0]+"/dists/"+Suite+"/InRelease", []byte("Origin: Debian\nSuite: stable\nCodename: "+Suite+"\n"))
	for i, name := range []string{"vda", "vdb"} {
		serial := fmt.Sprintf("SIM%04d", i+1)
		d := system.Disk{
			Name: name, Path: "/dev/" + name, ByID: "/dev/disk/by-id/virtio-" + serial, Model: "SIM VIRTIO",
			Serial: serial, SizeBytes: 64 * 1000 * 1000 * 1000, Transport: "virtio",
		}
		if err := m.AddDisk(d); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func simWrite(ctx context.Context, f system.Files, p string, data []byte, mode fs.FileMode) error {
	if err := mkdirAll(ctx, f, path.Dir(p)); err != nil {
		return err
	}
	return f.WriteFile(ctx, p, data, mode, system.Owner{})
}

func simMmdebstrap(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	i := slices.Index(cmd.Args, "--")
	if i < 0 || len(cmd.Args) < i+3 {
		return system.Output{ExitCode: 1, Stderr: []byte("mmdebstrap: no suite and target given\n")}, nil
	}
	suite, root := cmd.Args[i+1], cmd.Args[i+2]
	arch := "amd64"
	for _, a := range cmd.Args {
		if v, ok := strings.CutPrefix(a, "--architectures="); ok {
			arch = v
		}
	}
	f := m.Backend().Files
	var sources strings.Builder
	for _, s := range cmd.Args[i+3:] {
		sources.WriteString(s + "\n")
	}
	files := map[string]string{
		"/etc/os-release":            "PRETTY_NAME=\"Debian GNU/Linux 13 (" + suite + ")\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nVERSION_CODENAME=" + suite + "\nID=debian\n",
		"/etc/debian_version":        "13.0\n",
		"/etc/passwd":                "root:x:0:0:root:/root:/bin/bash\nnobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n",
		"/etc/group":                 "root:x:0:\nadm:x:4:\nsudo:x:27:\nsystemd-journal:x:999:\nnogroup:x:65534:\n",
		"/etc/apt/sources.list":      sources.String(),
		"/boot/vmlinuz-6.12-" + arch: "",
	}
	for p, content := range files {
		if err := simWrite(ctx, f, path.Join(root, p), []byte(content), 0o644); err != nil {
			return system.Output{}, err
		}
	}
	for _, dir := range []string{"/root", "/home", "/usr/bin", "/usr/sbin", "/usr/lib", "/dev", "/proc", "/sys"} {
		if err := mkdirAll(ctx, f, path.Join(root, dir)); err != nil {
			return system.Output{}, err
		}
	}
	return system.Output{}, nil
}

// simJoinGroups adds a user to groups of /etc/group, as useradd --groups
// does.
func simJoinGroups(ctx context.Context, f system.Files, root, name string, groups []string) error {
	p := path.Join(root, "/etc/group")
	cur, err := f.ReadFile(ctx, p, 0)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(cur), "\n"), "\n")
	for i, line := range lines {
		fields := strings.Split(line, ":")
		if len(fields) != 4 || !slices.Contains(groups, fields[0]) {
			continue
		}
		members := strings.FieldsFunc(fields[3], func(r rune) bool { return r == ',' })
		if !slices.Contains(members, name) {
			members = append(members, name)
		}
		fields[3] = strings.Join(members, ",")
		lines[i] = strings.Join(fields, ":")
	}
	return f.WriteFile(ctx, p, []byte(strings.Join(lines, "\n")+"\n"), 0o644, system.Owner{})
}

// simSetShadow sets a user's password hash in /etc/shadow, as useradd and
// usermod --password do.
func simSetShadow(ctx context.Context, f system.Files, root, name, hash string) error {
	p := path.Join(root, "/etc/shadow")
	cur, err := f.ReadFile(ctx, p, 0)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	var lines []string
	for line := range strings.SplitSeq(strings.TrimRight(string(cur), "\n"), "\n") {
		if line != "" && !strings.HasPrefix(line, name+":") {
			lines = append(lines, line)
		}
	}
	lines = append(lines, name+":"+hash+":20000:0:99999:7:::")
	return f.WriteFile(ctx, p, []byte(strings.Join(lines, "\n")+"\n"), 0o640, system.Owner{})
}

func simAppendPasswd(ctx context.Context, f system.Files, root, name, home, shell string) error {
	p := path.Join(root, "/etc/passwd")
	cur, err := f.ReadFile(ctx, p, 0)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(cur), "\n") {
		if strings.HasPrefix(line, name+":") {
			return nil
		}
	}
	uid := 1000 + strings.Count(string(cur), "\n")
	line := fmt.Sprintf("%s:x:%d:%d::%s:%s\n", name, uid, uid, home, shell)
	return f.WriteFile(ctx, p, append(cur, line...), 0o644, system.Owner{})
}

// simTmpfiles makes the directories Racksail's tmpfiles.d file names in the
// system --root names, as systemd-tmpfiles --create does.
func simTmpfiles(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	root := ""
	for _, a := range cmd.Args {
		if r, ok := strings.CutPrefix(a, "--root="); ok {
			root = r
		}
	}
	if root == "" || !slices.Contains(cmd.Args, "--create") {
		return system.Output{ExitCode: 1, Stderr: []byte("systemd-tmpfiles: the simulation only creates what --root= names\n")}, nil
	}
	f := m.Backend().Files
	conf, err := f.ReadFile(ctx, path.Join(root, "/usr/lib/tmpfiles.d/racksail.conf"), 0)
	if err != nil {
		return system.Output{}, err
	}
	for line := range strings.SplitSeq(string(conf), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "d" {
			if err := mkdirAll(ctx, f, path.Join(root, fields[1])); err != nil {
				return system.Output{}, err
			}
		}
	}
	return system.Output{}, nil
}

func simChroot(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) < 2 {
		return system.Output{ExitCode: 125, Stderr: []byte("chroot: missing operand\n")}, nil
	}
	root, prog, args := cmd.Args[0], cmd.Args[1], cmd.Args[2:]
	f := m.Backend().Files
	if _, err := f.Stat(ctx, path.Join(root, "/etc/os-release")); err != nil {
		return system.Output{ExitCode: 127, Stderr: []byte("chroot: failed to run command '" + prog + "': No such file or directory\n")}, nil
	}
	operands := args
	if i := slices.Index(args, "--"); i >= 0 {
		operands = args[i+1:]
	}
	switch prog {
	case "/usr/bin/systemd-sysusers":
		conf, err := f.ReadFile(ctx, path.Join(root, "/usr/lib/sysusers.d/racksail.conf"), 0)
		if err != nil {
			return system.Output{}, err
		}
		for line := range strings.SplitSeq(string(conf), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 5 && fields[0] == "u" {
				if err := simAppendPasswd(ctx, f, root, fields[1], fields[len(fields)-2], fields[len(fields)-1]); err != nil {
					return system.Output{}, err
				}
			}
		}
	case "/usr/bin/systemd-tmpfiles":
		// As Debian 13's does in a chroot without /proc.
		return system.Output{ExitCode: 1, Stderr: []byte("/proc/ is not mounted, but required for successful operation of systemd-tmpfiles. " +
			"Please mount /proc/. Alternatively, consider using the --root= or --image= switches.\n")}, nil
	case "/usr/sbin/useradd":
		if len(operands) != 1 {
			return system.Output{ExitCode: 2, Stderr: []byte("useradd: give one user\n")}, nil
		}
		name := operands[0]
		if err := simAppendPasswd(ctx, f, root, name, "/home/"+name, "/bin/bash"); err != nil {
			return system.Output{}, err
		}
		if err := mkdirAll(ctx, f, path.Join(root, "/home", name)); err != nil {
			return system.Output{}, err
		}
		if i := slices.Index(args, "--groups"); i >= 0 && i+1 < len(args) {
			if err := simJoinGroups(ctx, f, root, name, strings.Split(args[i+1], ",")); err != nil {
				return system.Output{}, err
			}
		}
		if i := slices.Index(args, "--password"); i >= 0 && i+1 < len(args) {
			if err := simSetShadow(ctx, f, root, name, args[i+1]); err != nil {
				return system.Output{}, err
			}
		}
	case "/usr/sbin/usermod":
		i := slices.Index(args, "--password")
		if i < 0 || i+1 >= len(args) || len(operands) != 1 {
			return system.Output{ExitCode: 2, Stderr: []byte("usermod: give --password and one user\n")}, nil
		}
		passwd, err := f.ReadFile(ctx, path.Join(root, "/etc/passwd"), 0)
		if err != nil {
			return system.Output{}, err
		}
		if !strings.Contains("\n"+string(passwd), "\n"+operands[0]+":") {
			return system.Output{ExitCode: 6, Stderr: []byte("usermod: user '" + operands[0] + "' does not exist\n")}, nil
		}
		if err := simSetShadow(ctx, f, root, operands[0], args[i+1]); err != nil {
			return system.Output{}, err
		}
	case "/usr/bin/chown":
	case "/usr/sbin/locale-gen":
		if _, err := f.Stat(ctx, path.Join(root, "/etc/locale.gen")); err != nil {
			return system.Output{ExitCode: 1, Stderr: []byte("locale-gen: no /etc/locale.gen\n")}, nil
		}
	case "/usr/bin/systemctl":
		for _, unit := range operands {
			link := path.Join(root, system.UnitDir, "multi-user.target.wants", unit)
			if err := mkdirAll(ctx, f, path.Dir(link)); err != nil {
				return system.Output{}, err
			}
			if _, err := f.Stat(ctx, link); err != nil {
				if err := f.Symlink(ctx, path.Join(system.UnitDir, unit), link); err != nil {
					return system.Output{}, err
				}
			}
		}
	case "/usr/sbin/grub-install":
		efiDir, platform := "", ""
		removable := false
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--efi-directory="); ok {
				efiDir = v
			}
			if v, ok := strings.CutPrefix(a, "--target="); ok {
				platform = v
			}
			removable = removable || a == "--removable"
		}
		out := path.Join(root, "/boot/grub/i386-pc/core.img")
		if platform != "i386-pc" {
			out = path.Join(root, efiDir, "EFI/debian/shimx64.efi")
			if removable {
				out = path.Join(root, efiDir, "EFI/BOOT/BOOTX64.EFI")
			}
		}
		if err := simWrite(ctx, f, out, []byte(platform+"\n"), 0o644); err != nil {
			return system.Output{}, err
		}
	case "/usr/sbin/update-initramfs":
		if err := simWrite(ctx, f, path.Join(root, "/boot/initrd.img-6.12"), []byte("initramfs\n"), 0o644); err != nil {
			return system.Output{}, err
		}
	case "/usr/sbin/update-grub":
		if err := simWrite(ctx, f, path.Join(root, "/boot/grub/grub.cfg"), []byte("menuentry 'Debian GNU/Linux' {}\n"), 0o644); err != nil {
			return system.Output{}, err
		}
	default:
		return system.Output{ExitCode: 127, Stderr: []byte("chroot: " + prog + " isn't simulated\n")}, nil
	}
	return system.Output{}, nil
}
