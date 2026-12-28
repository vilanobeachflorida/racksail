package linux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

type btrfs struct {
	h      *host
	kernel subvolumeCalls
}

func (b *btrfs) mountinfo() ([]mountEntry, error) {
	data, err := os.ReadFile(b.h.path("/proc/self/mountinfo"))
	if err != nil {
		return nil, fmt.Errorf("reading mountinfo: %w", err)
	}
	return parseMountinfo(data), nil
}

// Subvolumes lists those that can be reached through a mount.
func (b *btrfs) Subvolumes(_ context.Context, mount string) ([]system.Subvolume, error) {
	if err := checkPath(mount); err != nil {
		return nil, err
	}
	mounts, err := b.mountinfo()
	if err != nil {
		return nil, err
	}
	m, ok := holdingMount(mounts, mount)
	if !ok || m.FSType != "btrfs" {
		return nil, fmt.Errorf("%s is not on a Btrfs filesystem: %w", mount, system.ErrInvalid)
	}
	dir, err := b.open(m.Target)
	if err != nil {
		return nil, wrap("listing subvolumes of "+mount, err)
	}
	defer dir.close()
	all, err := b.kernel.all(dir)
	if err != nil {
		return nil, fmt.Errorf("asking the kernel for the subvolumes of %s: %w", mount, err)
	}
	from := fromTop(all)
	var out []system.Subvolume
	for _, sv := range all {
		if full, ok := from[sv.ID]; ok {
			if sv.Path, ok = livePath(mounts, m, full); ok {
				out = append(out, sv.Subvolume)
			}
		}
	}
	return out, nil
}

// open opens the directory at p, following no symbolic link on the way.
func (b *btrfs) open(p string) (*fdDir, error) {
	view := &beneath{f: &files{b.h}, root: "/", limit: "/"}
	parts, err := view.locate(p)
	if err != nil {
		return nil, err
	}
	root, err := view.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.close()
	return root.dir(parts)
}

// livePath turns a path from the top of a Btrfs filesystem, such as
// "/@srv/accounts/blog", into one where the same can be reached, such as
// "/srv/racksail/accounts/blog", if a mount shows it: the mount asked about,
// or else the one that shows the least around it. Those that show it for
// something that uses it, such as an app or an SFTP login, count only for what
// can't be reached anywhere else, and so does where the start of a server on a
// USB stick has its data pool.
func livePath(mounts []mountEntry, asked mountEntry, full string) (string, bool) {
	same := func(a, b mountEntry) bool { return a.Target == b.Target && a.Source == b.Source && a.Root == b.Root }
	best, bestLen, bestSecond := "", -1, false
	for _, m := range mounts {
		if m.FSType != "btrfs" || m.Source != asked.Source || !isUnderPath(full, m.Root) {
			continue
		}
		p := path.Join(m.Target, strings.TrimPrefix(full, m.Root))
		if on, _ := holdingMount(mounts, p); !same(on, m) || len(p) > maxPath {
			continue // another mount hides it
		}
		second := system.IsSecondMountPoint(m.Target) || isUnderPath(m.Target, path.Dir(system.StickStateFile))
		if same(m, asked) && !second {
			return p, true
		}
		if bestLen < 0 || bestSecond && !second || bestSecond == second && len(m.Root) > bestLen {
			best, bestLen, bestSecond = p, len(m.Root), second
		}
	}
	return best, bestLen >= 0
}

// TopLevel asks the kernel which folder of the filesystem is mounted: a bind
// mount shows one of those at its top too.
func (b *btrfs) TopLevel(_ context.Context, mount string) (bool, error) {
	mounts, err := b.mountinfo()
	if err != nil {
		return false, err
	}
	m, ok := holdingMount(mounts, mount)
	return ok && m.Target == mount && m.FSType == "btrfs" && m.Root == "/", nil
}

func isUnderPath(p, dir string) bool {
	return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/")
}

func (b *btrfs) CreateSubvolume(ctx context.Context, p string) error {
	if err := checkPath(p); err != nil {
		return err
	}
	_, err := b.h.exec(ctx, progBtrfs, "subvolume", "create", "--", p)
	return wrap("creating subvolume "+p, err)
}

func (b *btrfs) DeleteSubvolume(ctx context.Context, p string) error {
	if err := checkPath(p); err != nil {
		return err
	}
	_, err := b.h.exec(ctx, progBtrfs, "subvolume", "delete", "--", p)
	return wrap("deleting subvolume "+p, err)
}

func (b *btrfs) Snapshot(ctx context.Context, source, dest string, readOnly bool) error {
	if err := checkPath(source); err != nil {
		return err
	}
	if err := checkPath(dest); err != nil {
		return err
	}
	args := []string{"subvolume", "snapshot"}
	if readOnly {
		args = append(args, "-r")
	}
	of, ok, err := b.subvolume(source)
	if err != nil {
		return wrap("snapshotting "+source, err)
	}
	if !ok {
		return fmt.Errorf("no subvolume is at %s: %w", source, system.ErrNotFound)
	}
	if _, err := b.h.exec(ctx, progBtrfs, append(args, "--", source, dest)...); err != nil {
		return wrap("snapshotting "+source, err)
	}
	// btrfs follows symbolic links, and whoever owns the directory that source
	// is in can put one in its place at any time.
	made, ok, err := b.subvolume(dest)
	if err == nil && (!ok || made.ParentUUID != of.UUID) {
		err = fmt.Errorf("something else took its place meanwhile: %w", system.ErrInvalid)
	}
	if err != nil {
		return wrap("snapshotting "+source, errors.Join(err, b.DeleteSubvolume(context.WithoutCancel(ctx), dest)))
	}
	return nil
}

// subvolume returns the subvolume at p, if one is there and no symbolic link
// is on the way.
func (b *btrfs) subvolume(p string) (system.Subvolume, bool, error) {
	dir, err := b.open(p)
	if errors.Is(err, system.ErrNotFound) || errors.Is(err, system.ErrInvalid) {
		return system.Subvolume{}, false, nil
	}
	if err != nil {
		return system.Subvolume{}, false, err
	}
	defer dir.close()
	sv, ok, err := b.kernel.at(dir)
	sv.Path = p
	return sv, ok, err
}

// holdingMount returns the mount p is on: the deepest mount point above it,
// whatever its filesystem.
func holdingMount(mounts []mountEntry, p string) (mountEntry, bool) {
	var best mountEntry
	found := false
	for _, m := range mounts {
		if isUnderPath(p, m.Target) && (!found || len(m.Target) >= len(best.Target)) {
			best, found = m, true
		}
	}
	return best, found
}

// mountPointOf returns where the filesystem holding p is mounted.
func (b *btrfs) mountPointOf(p string) (string, error) {
	mounts, err := b.mountinfo()
	if err != nil {
		return "", err
	}
	m, ok := holdingMount(mounts, p)
	if !ok || m.FSType != "btrfs" {
		return "", fmt.Errorf("%s is not on a Btrfs filesystem: %w", p, system.ErrInvalid)
	}
	return m.Target, nil
}

func (b *btrfs) SetQuota(ctx context.Context, p string, limit int64) error {
	if err := checkPath(p); err != nil {
		return err
	}
	if limit < 0 {
		return fmt.Errorf("quota limit %d: %w", limit, system.ErrInvalid)
	}
	mount, err := b.mountPointOf(p)
	if err != nil {
		return err
	}
	if _, err := b.h.exec(ctx, progBtrfs, "quota", "enable", "--", mount); err != nil {
		return wrap("enabling quotas on "+mount, err)
	}
	value := "none"
	if limit > 0 {
		value = strconv.FormatInt(limit, 10)
	}
	_, err = b.h.exec(ctx, progBtrfs, "qgroup", "limit", value, p)
	return wrap("setting the quota of "+p, err)
}

func (b *btrfs) Quota(ctx context.Context, p string) (system.QuotaUsage, error) {
	if err := checkPath(p); err != nil {
		return system.QuotaUsage{}, err
	}
	out, err := b.h.exec(ctx, progBtrfs, "qgroup", "show", "-reF", "--raw", "--", p)
	if err != nil {
		return system.QuotaUsage{}, wrap("reading the quota of "+p, err)
	}
	return parseQgroupShow(out)
}

func parseQgroupShow(out []byte) (system.QuotaUsage, error) {
	var q system.QuotaUsage
	found := false
	eachLine(out, func(line string) {
		f := strings.Fields(line)
		if found || len(f) < 5 || !strings.Contains(f[0], "/") || f[0] == "qgroupid" {
			return
		}
		if _, err := strconv.ParseInt(f[1], 10, 64); err != nil {
			return
		}
		q.ReferencedBytes, q.ExclusiveBytes = atoi64(f[1]), atoi64(f[2])
		if f[3] != "none" {
			q.LimitBytes = atoi64(f[3])
		}
		found = true
	})
	if !found {
		return q, fmt.Errorf("no qgroup in btrfs output: %w", system.ErrNotFound)
	}
	return q, nil
}

func (b *btrfs) Usage(ctx context.Context, mount string) (system.FilesystemUsage, error) {
	if err := checkPath(mount); err != nil {
		return system.FilesystemUsage{}, err
	}
	out, err := b.h.exec(ctx, progBtrfs, "filesystem", "usage", "-b", "--", mount)
	if err != nil {
		return system.FilesystemUsage{}, wrap("reading the usage of "+mount, err)
	}
	return parseFilesystemUsage(out), nil
}

func parseFilesystemUsage(out []byte) system.FilesystemUsage {
	var u system.FilesystemUsage
	seen := map[string]bool{}
	profiles := map[string]map[string]bool{"Data": {}, "Metadata": {}}
	// Each device is listed once under Unallocated, where those that are
	// gone are called missing.
	section := ""
	firstNumber := func(s string) int64 {
		f := strings.Fields(s)
		if len(f) == 0 {
			return 0
		}
		return atoi64(f[0])
	}
	eachLine(out, func(line string) {
		key, value, ok := strings.Cut(line, ":")
		// A section starts with a heading of its own, or with a profile and
		// its sizes.
		heading := ok && strings.TrimSpace(value) == ""
		if heading || strings.HasPrefix(key, "Data,") || strings.HasPrefix(key, "Metadata,") || strings.HasPrefix(key, "System,") {
			section = key
		}
		switch {
		case section == "Unallocated" && strings.Fields(line)[0] == "missing":
			u.MissingDevices++
		case strings.HasPrefix(line, "/dev/"):
			dev := strings.Fields(line)[0]
			if !seen[dev] {
				seen[dev] = true
				u.Devices = append(u.Devices, dev)
			}
		case !ok:
		case key == "Device size":
			u.SizeBytes = firstNumber(value)
		case key == "Used":
			u.UsedBytes = firstNumber(value)
		case key == "Free (estimated)":
			u.FreeBytes = firstNumber(value)
		case key == "Device missing":
			u.MissingBytes = firstNumber(value)
		case key == "Multiple profiles":
			u.MultipleProfiles = strings.HasPrefix(strings.TrimSpace(value), "yes")
		case strings.HasPrefix(key, "Data,"):
			p := strings.ToLower(strings.TrimPrefix(key, "Data,"))
			u.Data, profiles["Data"][p] = weakerProfile(u.Data, p), true
		case strings.HasPrefix(key, "Metadata,"):
			p := strings.ToLower(strings.TrimPrefix(key, "Metadata,"))
			u.Metadata, profiles["Metadata"][p] = weakerProfile(u.Metadata, p), true
		}
	})
	// Older btrfs-progs don't say so, but list each profile apart.
	if len(profiles["Data"]) > 1 || len(profiles["Metadata"]) > 1 {
		u.MultipleProfiles = true
	}
	return u
}

// weakerProfile is the one of two Btrfs profiles that keeps fewer copies:
// with both, part of the data has only that many.
func weakerProfile(a, b string) string {
	if a == "" || system.BtrfsCopies(b) < system.BtrfsCopies(a) {
		return b
	}
	return a
}

func (b *btrfs) Send(ctx context.Context, snapshot, parent string, w io.Writer) error {
	if err := checkPath(snapshot); err != nil {
		return err
	}
	args := []string{"send"}
	if parent != "" {
		if err := checkPath(parent); err != nil {
			return err
		}
		args = append(args, "-p", parent)
	}
	args = append(args, "--", snapshot)
	return wrap("sending "+snapshot, b.h.run.Stream(ctx, system.Command{Path: progBtrfs, Args: args}, nil, w))
}

func (b *btrfs) Receive(ctx context.Context, dir string, r io.Reader, allow func(uuid string) error) error {
	if err := checkPath(dir); err != nil {
		return err
	}
	filter := system.FilterSendStream(r, allow)
	// --chroot confines what the stream does to dir, whatever paths it names.
	err := b.h.run.Stream(ctx, system.Command{Path: progBtrfs, Args: []string{"receive", "--chroot", "--", dir}}, filter, io.Discard)
	if ferr := filter.Err(); ferr != nil {
		// btrfs only saw the stream end early; say why.
		return fmt.Errorf("receiving into %s: %w", dir, ferr)
	}
	return wrap("receiving into "+dir, err)
}

func (b *btrfs) AddDevice(ctx context.Context, mount, device string) error {
	if err := checkPath(mount); err != nil {
		return err
	}
	if err := checkDevice(device); err != nil {
		return err
	}
	_, err := b.h.exec(ctx, progBtrfs, "device", "add", "--", device, mount)
	return wrap("adding "+device+" to "+mount, err)
}

func (b *btrfs) RemoveDevice(ctx context.Context, mount, device string) error {
	if err := checkPath(mount); err != nil {
		return err
	}
	// "missing" removes the devices that are gone, as after a disk failed.
	if err := checkDevice(device); err != nil && device != "missing" {
		return err
	}
	_, err := b.h.exec(ctx, progBtrfs, "device", "remove", "--", device, mount)
	return wrap("removing "+device+" from "+mount, err)
}

var btrfsProfiles = map[string]bool{"single": true, "dup": true, "raid1": true, "raid1c3": true, "raid1c4": true, "raid10": true}

func (b *btrfs) Balance(ctx context.Context, mount string, p system.BtrfsProfiles) error {
	if err := checkPath(mount); err != nil {
		return err
	}
	args := []string{"balance", "start"}
	if p.Data != "" {
		if !btrfsProfiles[p.Data] {
			return fmt.Errorf("btrfs profile %q: %w", p.Data, system.ErrInvalid)
		}
		args = append(args, "-dconvert="+p.Data)
	}
	if p.Metadata != "" {
		if !btrfsProfiles[p.Metadata] {
			return fmt.Errorf("btrfs profile %q: %w", p.Metadata, system.ErrInvalid)
		}
		args = append(args, "-mconvert="+p.Metadata)
	}
	// Converting profiles rewrites every block, which can take many hours.
	_, err := b.h.run.Run(ctx, system.Command{Path: progBtrfs, Args: append(args, "--", mount), Timeout: 24 * time.Hour})
	return wrap("balancing "+mount, err)
}

func (b *btrfs) ScrubStart(ctx context.Context, mount string) error {
	if err := checkPath(mount); err != nil {
		return err
	}
	_, err := b.h.exec(ctx, progBtrfs, "scrub", "start", "--", mount)
	return wrap("starting a scrub of "+mount, err)
}

func (b *btrfs) ScrubStatus(ctx context.Context, mount string) (system.ScrubStatus, error) {
	if err := checkPath(mount); err != nil {
		return system.ScrubStatus{}, err
	}
	out, err := b.h.exec(ctx, progBtrfs, "scrub", "status", "-R", "--", mount)
	if err != nil {
		return system.ScrubStatus{}, wrap("reading the scrub status of "+mount, err)
	}
	return parseScrubStatus(out), nil
}

func parseScrubStatus(out []byte) system.ScrubStatus {
	var s system.ScrubStatus
	var errorsTotal int64
	eachLine(out, func(line string) {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch key {
		case "Status":
			s.Running = value == "running"
		case "Scrub started":
			if t, err := time.Parse("Mon Jan _2 15:04:05 2006", value); err == nil {
				s.StartedAt = t.UTC()
			}
		case "data_bytes_scrubbed", "tree_bytes_scrubbed":
			s.BytesScrubbed += atoi64(value)
		case "read_errors", "csum_errors", "verify_errors", "super_errors", "uncorrectable_errors":
			errorsTotal += atoi64(value)
		case "corrected_errors":
			s.CorrectedCount = atoi64(value)
		}
	})
	s.Errors = errorsTotal
	return s
}

func (b *btrfs) SetNoCOW(ctx context.Context, p string) error {
	if err := checkPath(p); err != nil {
		return err
	}
	_, err := b.h.exec(ctx, progChattr, "+C", "--", p)
	return wrap("turning off copy-on-write for "+p, err)
}

func wrap(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}

var devicePattern = lazyregexp.New(`^/dev/[A-Za-z0-9][A-Za-z0-9/_.:-]*$`)

func checkDevice(dev string) error {
	if !devicePattern.MatchString(dev) || strings.Contains(dev, "..") {
		return fmt.Errorf("device %q: %w", dev, system.ErrInvalid)
	}
	return nil
}
