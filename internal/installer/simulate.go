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

// The simulated server runs the installer's programs: mmdebstrap lays out a
// small Debian system, and the programs run inside it through chroot change
// its files the way the real ones would, so an install can be carried out
// and checked on any machine.
func init() {
	sim.RegisterProgram("/usr/bin/mmdebstrap", simMmdebstrap)
	sim.RegisterProgram("/usr/sbin/chroot", simChroot)
}

func simWrite(ctx context.Context, f system.Files, p string, data []byte, mode fs.FileMode) error {
	if err := simMkdirAll(ctx, f, path.Dir(p)); err != nil {
		return err
	}
	return f.WriteFile(ctx, p, data, mode, system.Owner{})
}

func simMkdirAll(ctx context.Context, f system.Files, p string) error {
	if _, err := f.Stat(ctx, p); err == nil {
		return nil
	}
	if parent := path.Dir(p); parent != p {
		if err := simMkdirAll(ctx, f, parent); err != nil {
			return err
		}
	}
	if err := f.Mkdir(ctx, p, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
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
		if err := simMkdirAll(ctx, f, path.Join(root, dir)); err != nil {
			return system.Output{}, err
		}
	}
	return system.Output{}, nil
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
		conf, err := f.ReadFile(ctx, path.Join(root, "/usr/lib/tmpfiles.d/racksail.conf"), 0)
		if err != nil {
			return system.Output{}, err
		}
		for line := range strings.SplitSeq(string(conf), "\n") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "d" {
				if err := simMkdirAll(ctx, f, path.Join(root, fields[1])); err != nil {
					return system.Output{}, err
				}
			}
		}
	case "/usr/sbin/useradd":
		if len(operands) != 1 {
			return system.Output{ExitCode: 2, Stderr: []byte("useradd: give one user\n")}, nil
		}
		name := operands[0]
		if err := simAppendPasswd(ctx, f, root, name, "/home/"+name, "/bin/bash"); err != nil {
			return system.Output{}, err
		}
		if err := simMkdirAll(ctx, f, path.Join(root, "/home", name)); err != nil {
			return system.Output{}, err
		}
	case "/usr/bin/chown":
	case "/usr/bin/systemctl":
		for _, unit := range operands {
			link := path.Join(root, system.UnitDir, "multi-user.target.wants", unit)
			if err := simMkdirAll(ctx, f, path.Dir(link)); err != nil {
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
