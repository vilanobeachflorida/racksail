package linux

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

type mountEntry struct {
	// Root is the path inside the filesystem that is mounted, such as /@srv
	// for a Btrfs subvolume.
	Root    string
	Target  string
	FSType  string
	Source  string
	Options []string
	// Subvolume is the ID of the Btrfs subvolume that Root is in, and
	// SubvolumeRoot where that one is in the filesystem.
	Subvolume     uint64
	SubvolumeRoot string
}

// parseMountinfo reads /proc/self/mountinfo.
func parseMountinfo(data []byte) []mountEntry {
	var out []mountEntry
	eachLine(data, func(line string) {
		f := strings.Fields(line)
		sep := -1
		for i := 6; i < len(f); i++ {
			if f[i] == "-" {
				sep = i
				break
			}
		}
		if len(f) < 10 || sep < 0 || sep+2 >= len(f) {
			return
		}
		m := mountEntry{
			Root:    unescapeMount(f[3]),
			Target:  unescapeMount(f[4]),
			Options: strings.Split(f[5], ","),
			FSType:  f[sep+1],
			Source:  unescapeMount(f[sep+2]),
		}
		if m.FSType == "btrfs" && sep+3 < len(f) {
			// These two come last, and the path may have a comma in it.
			_, last, _ := strings.Cut(f[sep+3], ",subvolid=")
			id, root, _ := strings.Cut(last, ",subvol=")
			m.Subvolume, _ = strconv.ParseUint(id, 10, 64)
			m.SubvolumeRoot = unescapeMount(root)
		}
		out = append(out, m)
	})
	return out
}

// unescapeMount decodes the octal escapes the kernel uses for spaces, tabs,
// newlines and backslashes in mount paths.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

type mounts struct{ h *host }

func (m *mounts) List(ctx context.Context) ([]system.Mount, error) {
	data, err := os.ReadFile(m.h.path("/proc/self/mountinfo"))
	if err != nil {
		return nil, fmt.Errorf("reading mountinfo: %w", err)
	}
	entries := parseMountinfo(data)
	out := make([]system.Mount, len(entries))
	for i, e := range entries {
		out[i] = system.Mount{Source: e.Source, Target: e.Target, FSType: e.FSType, Options: e.Options}
	}
	return out, nil
}

var (
	mountOptionPattern = lazyregexp.New(`^[A-Za-z0-9=._:/@+-]+$`)
	mountSourcePattern = lazyregexp.New(`^[A-Za-z0-9/][A-Za-z0-9=._:/@+-]*$`)
	fsTypePattern      = lazyregexp.New(`^[a-z0-9.]+$`)
)

// mountPoint checks that a mount point is a directory reached without a
// symbolic link, since mount and umount resolve links in the path they're
// given.
func (m *mounts) mountPoint(ctx context.Context, target string) error {
	if err := checkPath(target); err != nil {
		return err
	}
	info, err := (&files{m.h}).Beneath("/").Stat(ctx, target)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("mount point %s isn't a directory: %w", target, system.ErrInvalid)
	}
	return nil
}

func (m *mounts) Mount(ctx context.Context, mt system.Mount) error {
	if err := m.mountPoint(ctx, mt.Target); err != nil {
		return err
	}
	if !mountSourcePattern.MatchString(mt.Source) || !fsTypePattern.MatchString(mt.FSType) {
		return fmt.Errorf("mount %s of %q (%s): %w", mt.Target, mt.Source, mt.FSType, system.ErrInvalid)
	}
	args := []string{"-t", mt.FSType}
	if len(mt.Options) > 0 {
		for _, o := range mt.Options {
			if !mountOptionPattern.MatchString(o) {
				return fmt.Errorf("mount option %q: %w", o, system.ErrInvalid)
			}
		}
		args = append(args, "-o", strings.Join(mt.Options, ","))
	}
	args = append(args, "--", mt.Source, mt.Target)
	_, err := m.h.exec(ctx, progMount, args...)
	return wrap("mounting "+mt.Target, err)
}

// busyFor is how long Unmount goes on asking for a filesystem that is in
// use. A program the agent starts shares the files the agent has open until
// it runs, so one whose files were all closed may be busy for a moment more.
const busyFor = 2 * time.Second

func (m *mounts) Unmount(ctx context.Context, target string) error {
	if target == "/" {
		return fmt.Errorf("refusing to unmount /: %w", system.ErrInvalid)
	}
	if err := m.mountPoint(ctx, target); err != nil {
		return err
	}
	for until := time.Now().Add(busyFor); ; {
		_, err := m.h.exec(ctx, progUmount, "--", target)
		if !inUse(err) || !time.Now().Before(until) {
			return wrap("unmounting "+target, err)
		}
		select {
		case <-ctx.Done():
			return wrap("unmounting "+target, err)
		case <-time.After(busyFor / 20):
		}
	}
}

// inUse reports whether umount failed because something uses the
// filesystem.
func inUse(err error) bool {
	var exit *system.ExitError
	return errors.As(err, &exit) && strings.Contains(exit.Stderr, "target is busy")
}

// Unclean reads what ext4 and Btrfs say of their journal in the superblock.
// XFS says nothing there: its log has to be searched for where it ends.
func (m *mounts) Unclean(ctx context.Context, device, fstype string) (bool, error) {
	if err := checkPath(device); err != nil {
		return false, err
	}
	what := "finding out how the filesystem on " + device + " was unmounted"
	switch fstype {
	case "xfs":
		// It goes on to print the log's changes, and may give up on one it
		// doesn't know: the line with the state comes before them.
		out, err := m.h.exec(ctx, progXfsLogprint, "-t", device)
		switch {
		case bytes.Contains(out, []byte("state: <CLEAN>")):
			return false, nil
		case bytes.Contains(out, []byte("state: <DIRTY>")):
			return true, nil
		case err == nil:
			err = fmt.Errorf("%s doesn't say: %w", progXfsLogprint, system.ErrInvalid)
		}
		return false, wrap(what, err)
	case "ext4":
		// The superblock is 1 KiB in, with the flag that the journal needs
		// recovery among the features at 0x60.
		sb, err := readDevice(m.h.path(device), 1<<10, 0x64)
		if err != nil {
			return false, wrap(what, err)
		}
		return binary.LittleEndian.Uint32(sb[0x60:])&0x4 != 0, nil
	case "btrfs":
		// The superblock is 64 KiB in, with where the tree of the log starts
		// at 0x60: nowhere, when there is none.
		sb, err := readDevice(m.h.path(device), 64<<10, 0x68)
		if err != nil {
			return false, wrap(what, err)
		}
		return binary.LittleEndian.Uint64(sb[0x60:]) != 0, nil
	}
	return false, nil
}

// unionControl is the file at the top of a mergerfs union that isn't listed
// there and whose extended attributes, below unionAttr, are its options.
const (
	unionControl = "/.mergerfs"
	unionAttr    = "user.mergerfs."
)

var unionOptionPattern = lazyregexp.New(`^[a-z]+([._-][a-z]+)*$`)

// unionOption is where an option of a union is read and set.
func (m *mounts) unionOption(target, name string) (file, attr string, err error) {
	if err := checkPath(target); err != nil {
		return "", "", err
	}
	if !unionOptionPattern.MatchString(name) {
		return "", "", fmt.Errorf("mergerfs option %q: %w", name, system.ErrInvalid)
	}
	return m.h.path(target + unionControl), unionAttr + name, nil
}

func (m *mounts) UnionOption(ctx context.Context, target, name string) (string, error) {
	file, attr, err := m.unionOption(target, name)
	if err != nil {
		return "", err
	}
	value := make([]byte, 1<<10)
	n, err := unix.Getxattr(file, attr, value)
	if err != nil {
		return "", wrap("reading the option "+name+" of the union at "+target, err)
	}
	return string(value[:n]), nil
}

func (m *mounts) SetUnionOption(ctx context.Context, target, name, value string) error {
	file, attr, err := m.unionOption(target, name)
	if err != nil {
		return err
	}
	return wrap("setting the option "+name+" of the union at "+target+" to "+value, unix.Setxattr(file, attr, []byte(value), 0))
}

// Users goes by the paths /proc gives of what processes have open, which
// asks nothing of a filesystem that may have stopped answering.
func (m *mounts) Users(ctx context.Context, target string) ([]system.MountUser, error) {
	if err := checkPath(target); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(m.h.path("/proc"))
	if err != nil {
		return nil, fmt.Errorf("reading /proc: %w", err)
	}
	var out []system.MountUser
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := m.h.path(path.Join("/proc", e.Name()))
		links := []string{dir + "/cwd", dir + "/root", dir + "/exe"}
		// A process that ends meanwhile has nothing open any more.
		files, _ := os.ReadDir(dir + "/fd")
		for _, f := range files {
			links = append(links, dir+"/fd/"+f.Name())
		}
		for _, l := range links {
			open, err := os.Readlink(l)
			if err != nil || open != target && !strings.HasPrefix(open, target+"/") {
				continue
			}
			comm, _ := os.ReadFile(dir + "/comm")
			group, _ := os.ReadFile(dir + "/cgroup")
			out = append(out, system.MountUser{PID: pid, Command: strings.TrimSpace(string(comm)), Unit: unitFromCgroup(group), Path: open})
			break
		}
	}
	slices.SortFunc(out, func(a, b system.MountUser) int { return a.PID - b.PID })
	return out, nil
}

// readDevice reads n bytes of a device from where a filesystem keeps its
// superblock.
func readDevice(device string, at int64, n int) ([]byte, error) {
	f, err := os.Open(device)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b := make([]byte, n)
	if _, err := f.ReadAt(b, at); err != nil {
		return nil, err
	}
	return b, nil
}

func (m *mounts) Usage(ctx context.Context, target string) (system.FSUsage, error) {
	list, err := m.List(ctx)
	if err != nil {
		return system.FSUsage{}, err
	}
	for _, mt := range list {
		if mt.Target != target {
			continue
		}
		u, err := statfs(m.h.path(target))
		if err != nil {
			return system.FSUsage{}, fmt.Errorf("reading the space of %s: %w", target, err)
		}
		u.Mount, u.Device, u.FSType = mt.Target, mt.Source, mt.FSType
		return u, nil
	}
	return system.FSUsage{}, fmt.Errorf("mount %s: %w", target, system.ErrNotFound)
}
