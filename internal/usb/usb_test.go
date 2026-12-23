package usb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
)

// machine is a server in a folder: its files are real, and mounting moves
// what is on a device into the mount point, so whatever is written there is
// gone from it again once it is unmounted.
type machine struct {
	t    *testing.T
	root string
	sys  *system.Backend
	// mounted are the devices by where they are mounted, and order the places
	// in the order they were mounted.
	mounted map[string]string
	order   []string
	// ran are the commands run, one a line.
	ran []string
	// onUnmount runs as a device is unmounted, with where its files are.
	onUnmount func(target, dir string)
	// reply answers other commands, and fail makes any of them fail.
	reply func(line string) (string, error)
	fail  func(line string) error
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	m := &machine{t: t, root: t.TempDir(), mounted: map[string]string{}}
	m.sys = linux.NewWith(linux.Options{Root: m.root, Runner: m})
	m.write("/proc/self/mountinfo", "")
	// The person running the tests takes root's place, so that files can be
	// given to it. The people in the tests have numbers from 4000 on, since
	// theirs is often 1000, the first one Debian gives out.
	m.write("/etc/passwd", fmt.Sprintf("root:x:%d:%d:root:/root:/bin/bash\n", os.Getuid(), os.Getgid()))
	m.write("/etc/group", fmt.Sprintf("root:x:%d:\n", os.Getgid()))
	return m
}

func (m *machine) path(p string) string { return filepath.Join(m.root, p) }

func (m *machine) write(p, data string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.path(p)), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(m.path(p), []byte(data), 0o644); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) read(p string) string {
	m.t.Helper()
	data, err := os.ReadFile(m.path(p))
	if err != nil {
		m.t.Fatal(err)
	}
	return string(data)
}

// list names the files below a folder.
func (m *machine) list(p string) []string {
	m.t.Helper()
	var out []string
	err := filepath.WalkDir(m.path(p), func(name string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(m.path(p), name)
			out = append(out, rel)
		}
		return err
	})
	if err != nil {
		m.t.Fatal(err)
	}
	return out
}

// files names everything below a folder, the folders too.
func (m *machine) files(p string) []string {
	m.t.Helper()
	var out []string
	if err := filepath.WalkDir(m.path(p), func(name string, _ os.DirEntry, err error) error {
		out = append(out, name)
		return err
	}); err != nil {
		m.t.Fatal(err)
	}
	return out
}

func (m *machine) saveMounts() {
	var b strings.Builder
	for _, target := range m.order {
		fmt.Fprintf(&b, "30 1 0:30 / %s rw - vfat %s rw\n", target, m.mounted[target])
	}
	m.write("/proc/self/mountinfo", b.String())
}

func (m *machine) Run(_ context.Context, c system.Command) (system.Output, error) {
	line := strings.Join(append([]string{c.Path}, c.Args...), " ")
	m.ran = append(m.ran, line)
	last := ""
	if len(c.Args) > 0 {
		last = c.Args[len(c.Args)-1]
	}
	if m.fail != nil {
		if err := m.fail(line); err != nil {
			return system.Output{}, err
		}
	}
	switch c.Path {
	case progCp:
		// The machine's folders are below root.
		args := slices.Clone(c.Args)
		for i, a := range args {
			if strings.HasPrefix(a, "/") {
				args[i] = m.root + a
			}
		}
		out, err := exec.Command("/bin/cp", args...).CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%s: %w: %s", line, err, out)
		}
		return system.Output{}, err
	case progBtrfs:
		if c.Args[0] == "subvolume" && c.Args[1] == "create" {
			return system.Output{}, os.Mkdir(m.path(last), 0o755)
		}
		if c.Args[0] == "subvolume" && c.Args[1] == "delete" {
			return system.Output{}, os.RemoveAll(m.path(last))
		}
	case progMount:
		// File systems are moved into place. A folder that is bound to
		// another place stays where it is, with a link to it among what the
		// start mounts for itself.
		if slices.Contains(c.Args, "--make-private") {
			return system.Output{}, nil
		}
		source := c.Args[len(c.Args)-2]
		switch {
		case slices.Contains(c.Args, "overlay"):
			// What is written to it is all there is to see of it.
			_, source, _ = strings.Cut(line, "upperdir=")
			source, _, _ = strings.Cut(source, ",")
		case slices.Contains(c.Args, "squashfs"):
			source = m.unpack(source)
		case source == "racksail-zfs":
			if err := errors.Join(os.RemoveAll(m.path(source)), os.Mkdir(m.path(source), 0o755)); err != nil {
				return system.Output{}, err
			}
		}
		if slices.Contains(c.Args, "bind") {
			if !strings.HasPrefix(last, RunDir) {
				return system.Output{}, nil
			}
			return system.Output{}, errors.Join(os.Remove(m.path(last)), os.Symlink(m.path(source), m.path(last)))
		}
		if m.mounted[last] != "" {
			return system.Output{}, fmt.Errorf("%s is mounted twice", last)
		}
		if err := errors.Join(os.Remove(m.path(last)), os.Rename(m.path(source), m.path(last))); err != nil {
			return system.Output{}, err
		}
		m.mounted[last] = source
		m.order = append(m.order, last)
		m.saveMounts()
		return system.Output{}, nil
	case "/usr/bin/umount":
		source := m.mounted[last]
		if source == "" {
			return system.Output{}, fmt.Errorf("%s isn't mounted", last)
		}
		if m.onUnmount != nil {
			m.onUnmount(last, m.path(last))
		}
		delete(m.mounted, last)
		m.order = slices.DeleteFunc(m.order, func(p string) bool { return p == last })
		m.saveMounts()
		return system.Output{}, errors.Join(os.Rename(m.path(last), m.path(source)), os.Mkdir(m.path(last), 0o755))
	}
	if m.reply != nil {
		out, err := m.reply(line)
		return system.Output{Stdout: []byte(out)}, err
	}
	return system.Output{}, nil
}

func (m *machine) Stream(context.Context, system.Command, io.Reader, io.Writer) error {
	return errors.New("nothing here streams")
}

// What is at the top of a pool under one of these names is a server's data,
// and everything else that starts alike is not.
func TestIsData(t *testing.T) {
	for name, want := range map[string]bool{
		DataFolder: true, DataFolder + "-20261223-051500": true,
		"": false, "racksail": false, ".racksai": false, DataFolder + "-": false, DataFolder + "-old": false, DataFolder + "-restore": false,
		DataFolder + "-staging": false, DataFolder + "-20261223": false, DataFolder + "-20261323-051500": false, DataFolder + "-20261223-051500-2": false,
	} {
		if got := IsData(name); got != want {
			t.Errorf("IsData(%q) = %v", name, got)
		}
	}
	for name, want := range map[string]bool{"racksail": true, "racksail-20261223-051500": true, "": false, ".racksail": false, "racksail-media": false, "racksails": false} {
		if got := IsDataset(name); got != want {
			t.Errorf("IsDataset(%q) = %v", name, got)
		}
	}
	// It is how data that is set aside is called.
	if end := time.Date(2026, 12, 23, 5, 15, 0, 0, time.UTC).Format(asideEnd); !IsData(DataFolder+end) || end != "-20261223-051500" {
		t.Errorf("data that is set aside is called %s", DataFolder+end)
	}
}
