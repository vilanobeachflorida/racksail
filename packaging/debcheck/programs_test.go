package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

// everywhere are the programs every server has, by the package they are in:
// one Debian itself counts among its required or important ones, or that
// the installer's packages bring.
var everywhere = map[string][]string{
	"apt":             {"/usr/bin/apt-cache", "/usr/bin/apt-get", "/usr/bin/apt-mark"},
	"bash":            {"/bin/bash", "/usr/bin/bash"},
	"btrfs-progs":     {"/usr/bin/btrfs", "/usr/sbin/mkfs.btrfs"},
	"console-setup":   {"/usr/bin/ckbcomp"},
	"dash":            {"/bin/sh"},
	"dosfstools":      {"/usr/sbin/mkfs.vfat"},
	"dpkg":            {"/usr/bin/dpkg-query"},
	"findutils":       {"/usr/bin/find"},
	"grep":            {"/usr/bin/grep"},
	"grub2-common":    {"/usr/sbin/grub-install", "/usr/sbin/update-grub"},
	"hostname":        {"/usr/bin/hostname"},
	"initramfs-tools": {"/usr/sbin/update-initramfs"},
	"iproute2":        {"/usr/bin/ip"},
	"kbd":             {"/usr/bin/loadkeys"},
	"kmod":            {"/usr/sbin/depmod", "/usr/sbin/modprobe"},
	"libc-bin":        {"/usr/bin/getent"},
	"locales":         {"/usr/sbin/locale-gen"},
	"login":           {"/bin/login", "/usr/sbin/nologin"},
	"mokutil":         {"/usr/bin/mokutil"},
	"nftables":        {"/usr/sbin/nft"},
	"openssh-client":  {"/usr/bin/ssh", "/usr/bin/ssh-keygen", "/usr/bin/ssh-keyscan"},
	"openssh-server":  {"/usr/sbin/sshd"},
	"openssl":         {"/usr/bin/openssl"},
	"procps":          {"/usr/bin/kill"},
	"racksail":        {"/usr/bin/racksail"},
	"tar":             {"/usr/bin/tar"},
	"udev":            {"/usr/bin/udevadm"},
	"mount":           {"/usr/bin/mount", "/usr/bin/umount", "/usr/sbin/losetup"},
	"e2fsprogs":       {"/usr/bin/chattr", "/usr/bin/lsattr", "/usr/sbin/badblocks", "/usr/sbin/dumpe2fs", "/usr/sbin/mkfs.ext4", "/usr/sbin/resize2fs"},
	"passwd":          {"/usr/bin/gpasswd", "/usr/sbin/chpasswd", "/usr/sbin/groupadd", "/usr/sbin/groupdel", "/usr/sbin/useradd", "/usr/sbin/userdel", "/usr/sbin/usermod"},
	"util-linux":      {"/sbin/runuser", "/usr/bin/flock", "/usr/bin/lsblk", "/usr/sbin/mkswap", "/usr/sbin/runuser", "/usr/sbin/wipefs"},
	"coreutils": {
		"/bin/false", "/usr/bin/chmod", "/usr/bin/chown", "/usr/bin/cp", "/usr/bin/du", "/usr/bin/env", "/usr/bin/false", "/usr/bin/mv", "/usr/bin/readlink",
		"/usr/bin/rm", "/usr/bin/stat", "/usr/bin/tee", "/usr/bin/true", "/usr/bin/truncate", "/usr/sbin/chroot",
	},
	"systemd": {
		"/usr/bin/hostnamectl", "/usr/bin/journalctl", "/usr/bin/loginctl", "/usr/bin/networkctl", "/usr/bin/systemctl", "/usr/bin/systemd-creds",
		"/usr/bin/systemd-detect-virt", "/usr/bin/systemd-run", "/usr/bin/systemd-sysusers", "/usr/bin/systemd-tmpfiles", "/usr/bin/timedatectl",
	},
	"systemd-sysv": {"/sbin/shutdown"},
}

// onSource are the programs the migration module runs on the server it
// brings accounts from, over SSH.
var onSource = []string{
	"/bin/mariadb-dump", "/bin/mysqldump", "/bin/pg_dump", "/usr/bin/mariadb-dump", "/usr/bin/mysql", "/usr/bin/mysqldump",
	"/usr/bin/pg_dump", "/usr/bin/php", "/usr/bin/psql", "/usr/sbin/plesk", "/usr/sbin/rndc",
}

// borrowed are the modules that run another one's programs, on what that
// one made with them.
var borrowed = map[string]string{
	"performance": "databases", // reads the statistics of its servers
	"web":         "vms",       // asks Incus where a proxied machine answers
}

// programPattern is the path of a program within a string of the code.
var programPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])(/(?:usr/)?s?bin/[A-Za-z0-9][A-Za-z0-9._+-]*)`)

// programsIn lists the programs a file of Go code names in its strings. One
// that is put together from parts is left out: what follows a + is the end
// of a path that began before it, and a name a + comes after goes on.
func programsIn(t *testing.T, file string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	before, after := map[ast.Expr]bool{}, map[ast.Expr]bool{}
	var found []string
	ast.Inspect(parsed, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if n.Op == token.ADD {
				after[n.X], before[n.Y] = true, true
				if x, ok := n.X.(*ast.BinaryExpr); ok {
					after[x.Y] = true
				}
			}
		case *ast.BasicLit:
			if n.Kind != token.STRING {
				break
			}
			text, err := strconv.Unquote(n.Value)
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			for _, at := range programPattern.FindAllStringSubmatchIndex(text, -1) {
				if at[2] == 0 && before[n] || at[3] == len(text) && after[n] {
					continue
				}
				found = append(found, text[at[2]:at[3]])
			}
		}
		return true
	})
	slices.Sort(found)
	return slices.Compact(found)
}

// usbPackages are the packages the USB stick's image has.
func usbPackages(t *testing.T) []string {
	t.Helper()
	lists, err := filepath.Glob("../../iso/usb/config/package-lists/*.list.chroot")
	if err != nil || len(lists) == 0 {
		t.Fatalf("the USB image's package lists: %v, %v", lists, err)
	}
	var out []string
	for _, list := range lists {
		data, err := os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				out = append(out, line)
			}
		}
	}
	return out
}

// Every program the code runs is there when it does: every server has it,
// or the module whose code names it installs a package that brings it. The
// tests run on a simulated server, which answers for the programs itself,
// so a program nothing installs shows here or on a real server.
func TestEveryProgramIsInstalled(t *testing.T) {
	const root = "../.."
	known := map[string]bool{}
	for _, programs := range everywhere {
		for _, p := range programs {
			known[p] = true
		}
	}
	// What each module installs, and what any part of Racksail does.
	installs, code := map[string][]string{}, slices.Collect(maps.Keys(inCode))
	all := usbPackages(t)
	usb := slices.Clone(all)
	for _, arch := range debian.Arches {
		want, err := wanted(arch, nfpmConfig)
		if err != nil {
			t.Fatal(err)
		}
		for _, wants := range want {
			for _, w := range wants {
				all = append(all, w.Name)
			}
		}
	}
	for _, m := range modules.Default().All() {
		man := m.Manifest()
		for _, u := range man.Upstream {
			installs[man.ID] = append(installs[man.ID], u.Source.Packages...)
		}
	}
	for id, from := range borrowed {
		installs[id] = append(installs[id], installs[from]...)
	}

	named := map[string]bool{}
	for _, dir := range []string{"cmd", "internal", "modules"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			file, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			file = filepath.ToSlash(file)
			switch {
			case d.IsDir() && (file == "internal/system/sim" || file == "internal/system/debian" || d.Name() == "testdata"):
				return fs.SkipDir
			case d.IsDir(), !strings.HasSuffix(file, ".go"), strings.HasSuffix(file, "_test.go"), strings.HasPrefix(d.Name(), "sim"):
				return nil
			}
			have, who := all, "Racksail"
			switch module, isModule := strings.CutPrefix(file, "modules/"); {
			case isModule:
				module, _, _ = strings.Cut(module, "/")
				have, who = slices.Concat(installs[module], code), "the "+module+" module"
			case strings.HasPrefix(file, "internal/usb/"), file == "cmd/racksail/usb.go":
				have, who = slices.Concat(usb, installs["storage"]), "the USB stick's image"
			}
			for _, program := range programsIn(t, p) {
				named[program] = true
				switch _, recorded := debian.Programs[program]; {
				case known[program]:
				case strings.HasPrefix(file, "modules/migration/") && slices.Contains(onSource, program):
				case !recorded:
					t.Errorf("%s runs %s, and nothing says which package that is in: internal/system/debian's Programs does, "+
						"or everywhere here when every server has it", file, program)
				case !debian.Brings(program, slices.Values(have)):
					t.Errorf("%s runs %s, and %s installs none of %s, which bring it", file, program, who, strings.Join(debian.Programs[program], ", "))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, program := range slices.Sorted(maps.Keys(debian.Programs)) {
		if !named[program] {
			t.Errorf("internal/system/debian's Programs has %s, which nothing runs", program)
		}
		if known[program] {
			t.Errorf("%s is in internal/system/debian's Programs, and here among the programs every server has", program)
		}
	}
	for _, program := range slices.Sorted(maps.Keys(known)) {
		if !named[program] {
			t.Errorf("%s is listed here, and nothing runs it", program)
		}
	}
	for _, program := range onSource {
		if !named[program] {
			t.Errorf("%s is listed as run on the server accounts come from, and nothing runs it", program)
		}
	}
}
