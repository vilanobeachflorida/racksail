package linux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Programs of the storage adapters.
const (
	// mdadm takes no "--" before the devices: it looks at nothing after one.
	progMdadm      = "/usr/sbin/mdadm"
	progZpool      = "/usr/sbin/zpool"
	progZfs        = "/usr/sbin/zfs"
	progMokutil    = "/usr/bin/mokutil"
	progSystemdRun = "/usr/bin/systemd-run"
	progHdIdle     = "/usr/sbin/hd-idle"
	progBadblocks  = "/usr/sbin/badblocks"
	progXfsInfo    = "/usr/sbin/xfs_info"
	progXfsGrowfs  = "/usr/sbin/xfs_growfs"
	// progXfsLogprint prints what an XFS filesystem's log holds.
	progXfsLogprint = "/usr/sbin/xfs_logprint"
	progDumpe2fs    = "/usr/sbin/dumpe2fs"
	progResize2fs   = "/usr/sbin/resize2fs"
)

// dkmsKey is the certificate DKMS signs the modules it builds with.
const dkmsKey = system.DKMSDir + "/mok.pub"

// Programs that compile ZFS's module and load it.
const (
	progDkms     = "/usr/sbin/dkms"
	progModprobe = "/usr/sbin/modprobe"
)

type raid struct{ h *host }

// mdstatArray is one array as /proc/mdstat lists it.
type mdstatArray struct {
	Device     string
	Active     bool
	ReadOnly   bool
	Level      string
	Members    []system.MDMember
	Want, Have int
	Action     string
	Percent    float64
}

var (
	mdstatHead     = lazyregexp.New(`^(md[0-9]+|md_[A-Za-z0-9_]+)\s*:\s*(\S+)\s*(\((?:auto-)?read-only\))?\s*(raid[0-9]+|linear)?\s*(.*)$`)
	mdstatMember   = lazyregexp.New(`^([A-Za-z0-9]+)\[([0-9]+)\](\((?:F|S|W|J|R)\))?$`)
	mdstatCount    = lazyregexp.New(`\[([0-9]+)/([0-9]+)\]`)
	mdstatProgress = lazyregexp.New(`(resync|recovery|reshape|check|repair)\s*=\s*([0-9.]+)%`)
)

// parseMdstat reads /proc/mdstat.
func parseMdstat(data string) []mdstatArray {
	var out []mdstatArray
	var cur *mdstatArray
	for _, line := range strings.Split(data, "\n") {
		if m := mdstatHead.FindStringSubmatch(strings.TrimSpace(line)); m != nil && !strings.HasPrefix(line, " ") {
			out = append(out, mdstatArray{Device: "/dev/" + m[1], Active: m[2] == "active", ReadOnly: m[3] != "", Level: m[4]})
			cur = &out[len(out)-1]
			for _, f := range strings.Fields(m[5]) {
				mm := mdstatMember.FindStringSubmatch(f)
				if mm == nil {
					continue
				}
				slot, _ := strconv.Atoi(mm[2])
				state := "active"
				switch mm[3] {
				case "(F)":
					state = "faulty"
				case "(S)":
					state, slot = "spare", -1
				}
				cur.Members = append(cur.Members, system.MDMember{Device: "/dev/" + mm[1], Slot: slot, State: state})
			}
			continue
		}
		if cur == nil {
			continue
		}
		if m := mdstatCount.FindStringSubmatch(line); m != nil && cur.Want == 0 {
			cur.Want, _ = strconv.Atoi(m[1])
			cur.Have, _ = strconv.Atoi(m[2])
		}
		if m := mdstatProgress.FindStringSubmatch(line); m != nil {
			cur.Action = m[1]
			if cur.Action == "recovery" {
				cur.Action = "recover"
			}
			cur.Percent, _ = strconv.ParseFloat(m[2], 64)
		}
		if strings.TrimSpace(line) == "" {
			cur = nil
		}
	}
	return out
}

// parseMDExport reads mdadm --detail --export.
func parseMDExport(data string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(data, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			out[k] = strings.Trim(v, `'"`)
		}
	}
	return out
}

func (r *raid) sysfs(dev, file string) string {
	data, err := os.ReadFile(r.h.path("/sys/block/" + strings.TrimPrefix(dev, "/dev/") + "/md/" + file))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (r *raid) Arrays(ctx context.Context) ([]system.MDArray, error) {
	data, err := os.ReadFile(r.h.path("/proc/mdstat"))
	if errors.Is(err, os.ErrNotExist) {
		return []system.MDArray{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading /proc/mdstat: %w", err)
	}
	out := []system.MDArray{}
	for _, s := range parseMdstat(string(data)) {
		if !s.Active {
			continue
		}
		detail, err := r.h.exec(ctx, progMdadm, "--detail", "--export", s.Device)
		if err != nil {
			return nil, wrap("reading the array "+s.Device, err)
		}
		d := parseMDExport(string(detail))
		a := system.MDArray{
			Device: s.Device, UUID: d["MD_UUID"], Level: d["MD_LEVEL"], ReadOnly: s.ReadOnly, Members: s.Members,
			SyncAction: "idle",
		}
		a.Name = d["MD_DEVNAME"]
		if a.Name == "" {
			_, a.Name, _ = strings.Cut(d["MD_NAME"], ":")
		}
		a.HomeHost, _, _ = strings.Cut(d["MD_NAME"], ":")
		a.RaidDevices, _ = strconv.Atoi(d["MD_DEVICES"])
		if a.Level == "" {
			a.Level = s.Level
		}
		if sectors, err := strconv.ParseInt(r.sysfs(s.Device, "../size"), 10, 64); err == nil {
			a.SizeBytes = sectors * 512
		}
		a.MismatchSectors, _ = strconv.ParseInt(r.sysfs(s.Device, "mismatch_cnt"), 10, 64)
		if act := r.sysfs(s.Device, "sync_action"); act != "" {
			a.SyncAction = act
		}
		if s.Action != "" {
			a.SyncAction, a.SyncPercent = s.Action, s.Percent
		}
		a.Degraded = s.Have < s.Want
		if fs, err := r.h.exec(ctx, progLsblk, "--noheadings", "--nodeps", "--output", "FSTYPE,UUID,LABEL", "--", s.Device); err == nil {
			f := strings.Fields(string(fs))
			if len(f) > 1 {
				a.FSType, a.FSUUID = f[0], f[1]
			}
			if len(f) > 2 {
				a.FSLabel = f[2]
			}
		}
		switch {
		case a.SyncAction == "resync":
			a.State = "resyncing"
		case a.SyncAction == "recover":
			a.State = "recovering"
		case a.SyncAction == "reshape":
			a.State = "reshaping"
		case a.Degraded:
			a.State = "degraded"
		default:
			a.State = "clean"
		}
		for i := range a.Members {
			if a.Members[i].State == "active" && a.SyncAction == "recover" && a.Members[i].Slot >= s.Have {
				a.Members[i].State = "rebuilding"
			}
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

var examineArray = lazyregexp.New(`^ARRAY\s+(\S+)\s+(.*)$`)

// parseExamineScan reads mdadm --examine --scan --verbose: an ARRAY line
// per array, with a devices= line under it.
func parseExamineScan(data string) []system.MDArray {
	var out []system.MDArray
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if m := examineArray.FindStringSubmatch(line); m != nil {
			a := system.MDArray{State: "foreign", Name: strings.TrimPrefix(m[1], "/dev/md/")}
			for _, f := range strings.Fields(m[2]) {
				k, v, _ := strings.Cut(f, "=")
				switch k {
				case "level":
					a.Level = v
				case "num-devices":
					a.RaidDevices, _ = strconv.Atoi(v)
				case "UUID":
					a.UUID = v
				case "name":
					host, name, ok := strings.Cut(v, ":")
					if ok {
						a.HomeHost, a.Name = host, name
					} else {
						a.Name = v
					}
				}
			}
			out = append(out, a)
			continue
		}
		if devs, ok := strings.CutPrefix(line, "devices="); ok && len(out) > 0 {
			cur := &out[len(out)-1]
			for i, d := range strings.Split(devs, ",") {
				cur.Members = append(cur.Members, system.MDMember{Device: d, Slot: i, State: "active"})
			}
			cur.Degraded = len(cur.Members) < cur.RaidDevices
		}
	}
	return out
}

func (r *raid) Foreign(ctx context.Context) ([]system.MDArray, error) {
	running, err := r.Arrays(ctx)
	if err != nil {
		return nil, err
	}
	out, err := r.h.exec(ctx, progMdadm, "--examine", "--scan", "--verbose")
	if err != nil {
		return nil, wrap("looking for arrays on the disks", err)
	}
	foreign := []system.MDArray{}
	for _, a := range parseExamineScan(string(out)) {
		if !slices.ContainsFunc(running, func(r system.MDArray) bool { return r.UUID == a.UUID }) {
			foreign = append(foreign, a)
		}
	}
	return foreign, nil
}

func mdDevice(name string) (string, error) {
	if !system.ValidMDName(name) {
		return "", fmt.Errorf("array %q: %w", name, system.ErrInvalid)
	}
	return "/dev/md/" + name, nil
}

func (r *raid) Create(ctx context.Context, spec system.MDCreate) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	args := []string{"--create", "/dev/md/" + spec.Name, "--run", "--metadata=1.2", "--level=" + spec.Level,
		"--raid-devices=" + strconv.Itoa(len(spec.Devices)), "--name=" + spec.Name, "--uuid=" + spec.UUID, "--bitmap=internal"}
	if _, err := r.h.exec(ctx, progMdadm, append(args, spec.Devices...)...); err != nil {
		return wrap("creating the array "+spec.Name, err)
	}
	return wrap("waiting for the array "+spec.Name, r.h.settle(ctx))
}

func (r *raid) Assemble(ctx context.Context, uuid, name string, readOnly bool) error {
	if !system.ValidMDUUID(uuid) {
		return fmt.Errorf("array UUID %q: %w", uuid, system.ErrInvalid)
	}
	foreign, err := r.Foreign(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(foreign, func(a system.MDArray) bool { return a.UUID == uuid })
	if i < 0 {
		return fmt.Errorf("an array with UUID %s: %w", uuid, system.ErrNotFound)
	}
	if name == "" {
		name = foreign[i].Name
	}
	dev, err := mdDevice(name)
	if err != nil {
		return err
	}
	args := []string{"--assemble", dev, "--uuid=" + uuid, "--run"}
	if readOnly {
		args = append(args, "--readonly")
	}
	for _, mb := range foreign[i].Members {
		if err := checkDevice(mb.Device); err != nil {
			return err
		}
		args = append(args, mb.Device)
	}
	if _, err := r.h.exec(ctx, progMdadm, args...); err != nil {
		return wrap("assembling the array "+name, err)
	}
	return wrap("waiting for the array "+name, r.h.settle(ctx))
}

func (r *raid) SetReadOnly(ctx context.Context, name string, readOnly bool) error {
	dev, err := mdDevice(name)
	if err != nil {
		return err
	}
	mode := "--readwrite"
	if readOnly {
		mode = "--readonly"
	}
	_, err = r.h.exec(ctx, progMdadm, mode, dev)
	return wrap("switching the array "+name, err)
}

func (r *raid) Stop(ctx context.Context, name string) error {
	dev, err := mdDevice(name)
	if err != nil {
		return err
	}
	_, err = r.h.exec(ctx, progMdadm, "--stop", dev)
	return wrap("stopping the array "+name, err)
}

func (r *raid) manage(ctx context.Context, name string, args ...string) error {
	dev, err := mdDevice(name)
	if err != nil {
		return err
	}
	for i := 1; i < len(args); i += 2 {
		if err := checkDevice(args[i]); err != nil {
			return err
		}
	}
	_, err = r.h.exec(ctx, progMdadm, append([]string{"--manage", dev}, args...)...)
	return wrap("changing the array "+name, err)
}

func (r *raid) Add(ctx context.Context, name, device string) error {
	return r.manage(ctx, name, "--add", device)
}

func (r *raid) Remove(ctx context.Context, name, device string) error {
	return r.manage(ctx, name, "--fail", device, "--remove", device)
}

func (r *raid) Replace(ctx context.Context, name, old, device string) error {
	if err := r.manage(ctx, name, "--add-spare", device); err != nil {
		return err
	}
	return r.manage(ctx, name, "--replace", old, "--with", device)
}

func (r *raid) Grow(ctx context.Context, name string, devices int, level string) error {
	dev, err := mdDevice(name)
	if err != nil {
		return err
	}
	if devices < 2 || devices > 64 {
		return fmt.Errorf("%d members: %w", devices, system.ErrInvalid)
	}
	args := []string{"--grow", dev, "--raid-devices=" + strconv.Itoa(devices)}
	if level != "" {
		if system.MDMinDevices(level) == 0 {
			return fmt.Errorf("RAID level %q: %w", level, system.ErrInvalid)
		}
		args = append(args, "--level="+level)
	}
	_, err = r.h.exec(ctx, progMdadm, args...)
	return wrap("growing the array "+name, err)
}

func (r *raid) Action(ctx context.Context, name, action string) error {
	dev, err := mdDevice(name)
	if err != nil {
		return err
	}
	switch action {
	case "check", "repair", "idle":
	default:
		return fmt.Errorf("array action %q: %w", action, system.ErrInvalid)
	}
	_, err = r.h.exec(ctx, progMdadm, "--action="+action, dev)
	return wrap("starting a "+action+" of the array "+name, err)
}

// arrayFS returns an array's device, its size and its filesystem's type.
func (r *raid) arrayFS(ctx context.Context, name string) (string, int64, string, error) {
	dev, err := mdDevice(name)
	if err != nil {
		return "", 0, "", err
	}
	out, err := r.h.exec(ctx, progLsblk, "--bytes", "--noheadings", "--nodeps", "--output", "SIZE,FSTYPE", "--", dev)
	if err != nil {
		return "", 0, "", wrap("reading the array "+name, err)
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", 0, "", fmt.Errorf("lsblk said nothing of %s", dev)
	}
	size, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return "", 0, "", fmt.Errorf("the size of %s: %w", dev, err)
	}
	fsType := ""
	if len(f) > 1 {
		fsType = f[1]
	}
	return dev, size, fsType, nil
}

var (
	xfsData        = lazyregexp.New(`(?m)^data\s+=\s+bsize=([0-9]+)\s+blocks=([0-9]+)`)
	ext4BlockCount = lazyregexp.New(`(?m)^Block count:\s+([0-9]+)`)
	ext4BlockSize  = lazyregexp.New(`(?m)^Block size:\s+([0-9]+)`)
)

// filesystemBytes reads the size of an XFS filesystem from xfs_info, or of
// an ext4 one from dumpe2fs, as blocks times their size.
func filesystemBytes(fsType, out string) (int64, error) {
	var blocks, size []string
	switch fsType {
	case "xfs":
		if m := xfsData.FindStringSubmatch(out); m != nil {
			size, blocks = m[1:2], m[2:3]
		}
	case "ext4":
		if m := ext4BlockCount.FindStringSubmatch(out); m != nil {
			blocks = m[1:]
		}
		if m := ext4BlockSize.FindStringSubmatch(out); m != nil {
			size = m[1:]
		}
	}
	if len(blocks) == 0 || len(size) == 0 {
		return 0, fmt.Errorf("no %s block count in %q", fsType, out)
	}
	n, err := strconv.ParseInt(blocks[0], 10, 64)
	if err != nil {
		return 0, err
	}
	b, err := strconv.ParseInt(size[0], 10, 64)
	return n * b, err
}

func (r *raid) FilesystemRoom(ctx context.Context, name, mount string) (int64, error) {
	if !strings.HasPrefix(mount, system.DataDisksDir+"/") {
		return 0, fmt.Errorf("mount point %q: %w", mount, system.ErrInvalid)
	}
	dev, size, fsType, err := r.arrayFS(ctx, name)
	if err != nil {
		return 0, err
	}
	var out []byte
	switch fsType {
	case "xfs":
		out, err = r.h.exec(ctx, progXfsInfo, mount)
	case "ext4":
		out, err = r.h.exec(ctx, progDumpe2fs, "-h", "--", dev)
	default:
		return 0, nil
	}
	if err != nil {
		return 0, wrap("reading the filesystem of the array "+name, err)
	}
	fs, err := filesystemBytes(fsType, string(out))
	if err != nil {
		return 0, err
	}
	return max(0, size-fs), nil
}

func (r *raid) GrowFilesystem(ctx context.Context, name, mount string) error {
	if !strings.HasPrefix(mount, system.DataDisksDir+"/") {
		return fmt.Errorf("mount point %q: %w", mount, system.ErrInvalid)
	}
	dev, _, fsType, err := r.arrayFS(ctx, name)
	if err != nil {
		return err
	}
	switch fsType {
	case "xfs":
		// XFS grows only while mounted, by its mount point.
		_, err = r.h.exec(ctx, progXfsGrowfs, "-d", mount)
	case "ext4":
		_, err = r.h.exec(ctx, progResize2fs, dev)
	default:
		return fmt.Errorf("a %s filesystem on the array %s: %w", fsType, name, system.ErrInvalid)
	}
	return wrap("growing the filesystem of the array "+name, err)
}

func (r *raid) Zero(ctx context.Context, device string) error {
	if err := checkDevice(device); err != nil {
		return err
	}
	_, err := r.h.exec(ctx, progMdadm, "--zero-superblock", device)
	return wrap("removing the array superblock from "+device, err)
}

type zfsAdapter struct{ h *host }

func (z *zfsAdapter) installed() bool {
	_, err := os.Stat(z.h.path(progZpool))
	return err == nil
}

func (z *zfsAdapter) Status(ctx context.Context) (system.ZFSStatus, error) {
	st := system.ZFSStatus{Installed: z.installed()}
	if data, err := os.ReadFile(z.h.path("/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c")); err == nil && len(data) >= 5 {
		st.SecureBoot = data[4] == 1
	}
	if data, err := os.ReadFile(z.h.path("/sys/module/zfs/version")); err == nil {
		st.Loaded, st.Version = true, strings.TrimSpace(string(data))
	}
	if data, err := os.ReadFile(z.h.path("/proc/sys/kernel/osrelease")); err == nil {
		st.Kernel = strings.TrimSpace(string(data))
	}
	st.Kernels = z.kernels(st.Kernel)
	if _, err := os.Stat(z.h.path(progMokutil)); err == nil && st.SecureBoot {
		if _, err := os.Stat(z.h.path(dkmsKey)); err == nil {
			out, err := z.h.run.Run(ctx, system.Command{Path: progMokutil, Args: []string{"--test-key", dkmsKey}})
			text := string(out.Stdout) + string(out.Stderr)
			st.KeyEnrolled = strings.Contains(text, "is already enrolled")
			if err == nil || !st.KeyEnrolled {
				pending, _ := z.h.run.Run(ctx, system.Command{Path: progMokutil, Args: []string{"--list-new"}})
				st.KeyPending = len(strings.TrimSpace(string(pending.Stdout))) > 0 && !strings.Contains(string(pending.Stdout), "MokNew is empty")
			}
		}
	}
	return st, nil
}

// kernels lists the kernels installed, by the files GRUB starts them from,
// and the one that runs, the oldest first, with whether the ZFS module is
// compiled for each.
func (z *zfsAdapter) kernels(running string) []system.ZFSKernel {
	var releases []string
	if system.ValidKernel(running) {
		releases = append(releases, running)
	}
	entries, _ := os.ReadDir(z.h.path("/boot"))
	for _, e := range entries {
		if r, ok := strings.CutPrefix(e.Name(), "vmlinuz-"); ok && system.ValidKernel(r) && !slices.Contains(releases, r) {
			releases = append(releases, r)
		}
	}
	slices.SortFunc(releases, system.CompareKernels)
	out := make([]system.ZFSKernel, 0, len(releases))
	for _, r := range releases {
		out = append(out, system.ZFSKernel{Release: r, Module: z.compiled(r)})
	}
	return out
}

// compiled reports whether DKMS installed the ZFS module for a kernel:
// where Debian's DKMS puts the modules it compiles, or where others do, as
// ZFS's own configuration of it asks.
func (z *zfsAdapter) compiled(kernel string) bool {
	for _, dir := range []string{system.ZFSModuleDir(kernel), path.Dir(system.ZFSModuleDir(kernel)), "/usr/lib/modules/" + kernel + "/extra"} {
		entries, err := os.ReadDir(z.h.path(dir))
		if err == nil && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), "zfs.ko") }) {
			return true
		}
	}
	return false
}

// Build has DKMS compile the module of every package that gives it one,
// ZFS's among them, for the kernel. It takes minutes.
func (z *zfsAdapter) Build(ctx context.Context, kernel string) error {
	if !system.ValidKernel(kernel) {
		return fmt.Errorf("kernel %q: %w", kernel, system.ErrInvalid)
	}
	_, err := z.h.run.Run(ctx, system.Command{Path: progDkms, Args: []string{"autoinstall", "-k", kernel}, Timeout: time.Hour})
	if err == nil && !z.compiled(kernel) {
		err = fmt.Errorf("DKMS compiled no ZFS module for it")
	}
	if err == nil {
		return nil
	}
	if kept, _ := system.KeepZFSBuildLog(ctx, &files{z.h}); kept {
		return fmt.Errorf("compiling ZFS for the kernel %s: %w; %s has what the compiler said", kernel, err, system.ZFSBuildLog)
	}
	return wrap("compiling ZFS for the kernel "+kernel, err)
}

func (z *zfsAdapter) Load(ctx context.Context) error {
	_, err := z.h.exec(ctx, progModprobe, "zfs")
	return wrap("loading the ZFS module", err)
}

// parseZpoolList reads zpool list -H -p -o
// name,size,alloc,free,health,guid,readonly.
func parseZpoolList(data string) []system.ZPool {
	var out []system.ZPool
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			continue
		}
		out = append(out, system.ZPool{
			Name: f[0], SizeBytes: atoi64(f[1]), AllocBytes: atoi64(f[2]), FreeBytes: atoi64(f[3]),
			State: f[4], GUID: f[5], ReadOnly: f[6] == "on",
		})
	}
	return out
}

// zpoolStatusJSON is the part of zpool status -j that Racksail reads.
type zpoolStatusJSON struct {
	Pools map[string]struct {
		State      string            `json:"state"`
		ErrorCount json.Number       `json:"error_count"`
		Vdevs      map[string]zvJSON `json:"vdevs"`
		ScanStats  *struct {
			Function  string      `json:"function"`
			State     string      `json:"state"`
			EndTime   json.Number `json:"end_time"`
			ToExamine json.Number `json:"to_examine"`
			Examined  json.Number `json:"examined"`
			Errors    json.Number `json:"errors"`
			Processed json.Number `json:"processed"`
		} `json:"scan_stats"`
	} `json:"pools"`
}

type zvJSON struct {
	Name     string            `json:"name"`
	Type     string            `json:"vdev_type"`
	Path     string            `json:"path"`
	State    string            `json:"state"`
	Read     json.Number       `json:"read_errors"`
	Write    json.Number       `json:"write_errors"`
	Checksum json.Number       `json:"checksum_errors"`
	Vdevs    map[string]zvJSON `json:"vdevs"`
}

func number(n json.Number) int64 {
	i, err := n.Int64()
	if err != nil {
		f, _ := n.Float64()
		return int64(f)
	}
	return i
}

// zvdevType names a group as Racksail does.
func zvdevType(t string, children int) string {
	switch {
	case t == "raidz" && children > 0:
		return "raidz"
	case strings.HasPrefix(t, "raidz"):
		return t
	}
	return t
}

// parseZpoolStatus reads zpool status -j --json-int -P into each pool's
// groups of devices, scan and error count.
func parseZpoolStatus(data []byte, pools []system.ZPool) error {
	var doc zpoolStatusJSON
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("reading zpool status: %w", err)
	}
	for i := range pools {
		st, ok := doc.Pools[pools[i].Name]
		if !ok {
			continue
		}
		pools[i].Errors = number(st.ErrorCount)
		root, ok := st.Vdevs[pools[i].Name]
		if !ok {
			continue
		}
		names := make([]string, 0, len(root.Vdevs))
		for n := range root.Vdevs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			v := root.Vdevs[n]
			group := system.ZVdev{Type: v.Type, State: v.State}
			if v.Type == "disk" {
				group.Devices = []system.ZDevice{{Path: v.Path, State: v.State, Errors: number(v.Read) + number(v.Write) + number(v.Checksum)}}
			} else {
				if v.Type == "raidz" {
					// zpool names a raidz group by its parity, as raidz2-0.
					if p, _, ok := strings.Cut(strings.TrimPrefix(n, "raidz"), "-"); ok && p != "" {
						group.Type = "raidz" + p
					} else {
						group.Type = "raidz1"
					}
				}
				children := make([]string, 0, len(v.Vdevs))
				for c := range v.Vdevs {
					children = append(children, c)
				}
				sort.Strings(children)
				for _, c := range children {
					d := v.Vdevs[c]
					group.Devices = append(group.Devices, system.ZDevice{Path: d.Path, State: d.State, Errors: number(d.Read) + number(d.Write) + number(d.Checksum)})
				}
			}
			group.Type = zvdevType(group.Type, len(group.Devices))
			pools[i].Vdevs = append(pools[i].Vdevs, group)
		}
		if s := st.ScanStats; s != nil {
			scan := system.ZPoolScan{Function: strings.ToLower(s.Function), State: strings.ToLower(s.State), Errors: number(s.Errors), Repaired: number(s.Processed)}
			if total := number(s.ToExamine); total > 0 {
				scan.Percent = min(100, 100*float64(number(s.Examined))/float64(total))
			}
			if end := number(s.EndTime); end > 0 && scan.State == "finished" {
				scan.Finished = time.Unix(end, 0).UTC()
			}
			pools[i].Scan = scan
		}
	}
	return nil
}

func (z *zfsAdapter) Pools(ctx context.Context) ([]system.ZPool, error) {
	out, err := z.h.exec(ctx, progZpool, "list", "-H", "-p", "-o", "name,size,alloc,free,health,guid,readonly")
	if err != nil {
		return nil, wrap("listing ZFS pools", err)
	}
	pools := parseZpoolList(string(out))
	if len(pools) == 0 {
		return []system.ZPool{}, nil
	}
	status, err := z.h.exec(ctx, progZpool, "status", "-j", "--json-int", "-P")
	if err != nil {
		return nil, wrap("reading the status of ZFS pools", err)
	}
	if err := parseZpoolStatus(status, pools); err != nil {
		return nil, err
	}
	for i := range pools {
		if mp, err := z.h.exec(ctx, progZfs, "get", "-H", "-o", "value", "mountpoint", "--", pools[i].Name); err == nil {
			pools[i].Mountpoint = strings.TrimSpace(string(mp))
		}
	}
	return pools, nil
}

var (
	importPool  = lazyregexp.New(`^\s*pool:\s*(\S+)`)
	importID    = lazyregexp.New(`^\s*id:\s*(\S+)`)
	importState = lazyregexp.New(`^\s*state:\s*(\S+)`)
	importGroup = lazyregexp.New(`^(mirror|raidz[1-3]?|draid[0-9]*)(-[0-9]+)?$`)
)

// parseZpoolImport reads what zpool import lists: each pool's name, id and
// state, and the groups of devices of its config.
func parseZpoolImport(data string) []system.ZPool {
	var out []system.ZPool
	var cur *system.ZPool
	inConfig, poolIndent := false, -1
	for _, line := range strings.Split(data, "\n") {
		if m := importPool.FindStringSubmatch(line); m != nil {
			out = append(out, system.ZPool{Name: m[1]})
			cur, inConfig, poolIndent = &out[len(out)-1], false, -1
			continue
		}
		if cur == nil {
			continue
		}
		if m := importID.FindStringSubmatch(line); m != nil && cur.GUID == "" {
			cur.GUID = m[1]
			continue
		}
		if m := importState.FindStringSubmatch(line); m != nil && cur.State == "" {
			cur.State = m[1]
			continue
		}
		if strings.TrimSpace(line) == "config:" {
			inConfig = true
			continue
		}
		f := strings.Fields(line)
		if !inConfig || len(f) < 2 {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		switch {
		case f[0] == cur.Name && poolIndent < 0:
			poolIndent = indent
		case importGroup.MatchString(f[0]):
			t := strings.Split(f[0], "-")[0]
			if t == "raidz" {
				t = "raidz1"
			}
			cur.Vdevs = append(cur.Vdevs, system.ZVdev{Type: t, State: f[1]})
		case poolIndent >= 0 && indent > poolIndent:
			dev := system.ZDevice{Path: f[0], State: f[1]}
			if !strings.HasPrefix(dev.Path, "/") {
				dev.Path = system.DiskByIDDir + "/" + dev.Path
			}
			if len(cur.Vdevs) > 0 && indent > poolIndent+2 && cur.Vdevs[len(cur.Vdevs)-1].Type != "disk" {
				last := &cur.Vdevs[len(cur.Vdevs)-1]
				last.Devices = append(last.Devices, dev)
			} else {
				cur.Vdevs = append(cur.Vdevs, system.ZVdev{Type: "disk", State: f[1], Devices: []system.ZDevice{dev}})
			}
		}
	}
	return out
}

func (z *zfsAdapter) Importable(ctx context.Context) ([]system.ZPool, error) {
	out, err := z.h.run.Run(ctx, system.Command{Path: progZpool, Args: []string{"import", "-d", system.DiskByIDDir}})
	text := string(out.Stdout) + string(out.Stderr)
	// zpool import exits with 1 when there is nothing to import.
	if err != nil && !strings.Contains(text, "no pools available") {
		return nil, wrap("looking for ZFS pools to import", err)
	}
	pools := parseZpoolImport(text)
	if pools == nil {
		pools = []system.ZPool{}
	}
	return pools, nil
}

func zfsCreateArgs(spec system.ZPoolCreate) []string {
	compression := spec.Compression
	if compression == "" {
		compression = "lz4"
	}
	args := []string{"create", "-f", "-o", "ashift=12", "-O", "compression=" + compression, "-O", "atime=off", "-O", "xattr=sa",
		"-O", "acltype=posixacl", "-m", spec.Mountpoint, spec.Name}
	for _, v := range spec.Vdevs {
		if v.Type != "disk" {
			args = append(args, v.Type)
		}
		args = append(args, v.Devices...)
	}
	return args
}

func (z *zfsAdapter) Create(ctx context.Context, spec system.ZPoolCreate) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	_, err := z.h.exec(ctx, progZpool, zfsCreateArgs(spec)...)
	return wrap("creating the ZFS pool "+spec.Name, err)
}

func checkPool(name string) error {
	if !system.ValidZPoolName(name) {
		return fmt.Errorf("pool name %q: %w", name, system.ErrInvalid)
	}
	return nil
}

func (z *zfsAdapter) Import(ctx context.Context, name, mountpoint string, readOnly bool) error {
	if err := checkPool(name); err != nil {
		return err
	}
	if !strings.HasPrefix(mountpoint, system.DataDisksDir+"/") {
		return fmt.Errorf("mount point %q: %w", mountpoint, system.ErrInvalid)
	}
	// Disks moved in from another server hold a pool that server never
	// exported, which zpool takes in only when forced. A read-only import
	// writes nothing to them, and the read-write one follows the typed
	// confirmation that makes the pool this server's.
	if readOnly {
		return z.importReadOnly(ctx, name, mountpoint)
	}
	if _, err := z.h.exec(ctx, progZpool, "import", "-f", "-d", system.DiskByIDDir, "--", name); err != nil {
		return wrap("importing the ZFS pool "+name, err)
	}
	_, err := z.h.exec(ctx, progZfs, "set", "mountpoint="+mountpoint, "--", name)
	return wrap("mounting the ZFS pool "+name, err)
}

// importReadOnly takes a pool in without writing to it. Its mount points
// can't be changed then, and an altroot would put its data below the place
// at the path it had on the old server, so it is imported unmounted and
// each dataset is mounted at the place, where it sits below the pool's own
// mount point. Without a cache file the pool isn't imported, writable, when
// the server starts.
func (z *zfsAdapter) importReadOnly(ctx context.Context, name, place string) error {
	if _, err := z.h.exec(ctx, progZpool, "import", "-f", "-N", "-d", system.DiskByIDDir, "-o", "readonly=on", "-o", "cachefile=none", "--", name); err != nil {
		return wrap("importing the ZFS pool "+name, err)
	}
	if err := z.mountReadOnly(ctx, name, place); err != nil {
		// A pool left imported but not mounted would look taken in, so it is
		// exported again for the next try when its datasets don't mount.
		_, _ = z.h.exec(ctx, progZpool, "export", "--", name)
		return err
	}
	return nil
}

// mountReadOnly mounts the datasets of an imported pool below a place,
// read-only.
func (z *zfsAdapter) mountReadOnly(ctx context.Context, name, place string) error {
	out, err := z.h.exec(ctx, progZfs, "list", "-H", "-o", "name,mountpoint,canmount", "-t", "filesystem", "-r", "--", name)
	if err != nil {
		return wrap("listing the datasets of the ZFS pool "+name, err)
	}
	for _, mt := range readOnlyZFSMounts(name, place, string(out)) {
		// A dataset whose directory its read-only parent lacks can't be
		// mounted there; it is reached once the pool is writable.
		if err := os.MkdirAll(z.h.path(mt.Target), 0o755); err != nil {
			continue
		}
		if _, err := z.h.exec(ctx, progMount, "-t", "zfs", "-o", "ro,zfsutil", "--", mt.Source, mt.Target); err != nil {
			return wrap("mounting "+mt.Source, err)
		}
	}
	return nil
}

func (z *zfsAdapter) Mount(ctx context.Context, name, mountpoint string, readOnly bool) error {
	if err := checkPool(name); err != nil {
		return err
	}
	if !strings.HasPrefix(mountpoint, system.DataDisksDir+"/") {
		return fmt.Errorf("mount point %q: %w", mountpoint, system.ErrInvalid)
	}
	mounts, err := (&mounts{z.h}).List(ctx)
	if err != nil {
		return err
	}
	for _, m := range slices.Backward(mounts) {
		if m.FSType == "zfs" && (m.Target == mountpoint || strings.HasPrefix(m.Target, mountpoint+"/")) {
			if _, err := z.h.exec(ctx, progUmount, "--", m.Target); err != nil {
				return wrap("unmounting "+m.Source, err)
			}
		}
	}
	if readOnly {
		return z.mountReadOnly(ctx, name, mountpoint)
	}
	if _, err := z.h.exec(ctx, progZfs, "set", "mountpoint="+mountpoint, "--", name); err != nil {
		return wrap("giving the ZFS pool "+name+" its place", err)
	}
	out, err := z.h.exec(ctx, progZfs, "list", "-H", "-o", "name,mountpoint,canmount,mounted", "-t", "filesystem", "-r", "--", name)
	if err != nil {
		return wrap("listing the datasets of the ZFS pool "+name, err)
	}
	for line := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 4 || !path.IsAbs(f[1]) || f[2] != "on" || f[3] == "yes" {
			continue
		}
		if _, err := z.h.exec(ctx, progZfs, "mount", "--", f[0]); err != nil {
			return wrap("mounting "+f[0], err)
		}
	}
	return nil
}

// readOnlyZFSMounts says where the datasets of a pool taken in read-only
// mount, from zfs list's name, mountpoint and canmount: each below place
// as it is below the pool's own mount point, parents first.
func readOnlyZFSMounts(pool, place, list string) []system.Mount {
	type dataset struct{ name, mountpoint string }
	var all []dataset
	root := ""
	for _, line := range strings.Split(list, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 || (f[0] != pool && !strings.HasPrefix(f[0], pool+"/")) {
			continue
		}
		mp := f[1]
		if !path.IsAbs(mp) {
			// none, legacy or -: not mounted by ZFS.
			mp = ""
		}
		if f[0] == pool {
			root = mp
		}
		if mp != "" && f[2] == "on" {
			all = append(all, dataset{f[0], path.Clean(mp)})
		}
	}
	var out []system.Mount
	for _, d := range all {
		rel := d.mountpoint
		if root != "" && root != "/" && (rel == root || strings.HasPrefix(rel, root+"/")) {
			rel = strings.TrimPrefix(rel, root)
		}
		target := path.Join(place, rel)
		if target != place && !strings.HasPrefix(target, place+"/") {
			continue
		}
		out = append(out, system.Mount{Source: d.name, Target: target, FSType: "zfs", Options: []string{"ro"}})
	}
	slices.SortStableFunc(out, func(a, b system.Mount) int { return strings.Count(a.Target, "/") - strings.Count(b.Target, "/") })
	return out
}

func (z *zfsAdapter) Export(ctx context.Context, name string) error {
	if err := checkPool(name); err != nil {
		return err
	}
	_, err := z.h.exec(ctx, progZpool, "export", "--", name)
	return wrap("exporting the ZFS pool "+name, err)
}

func (z *zfsAdapter) AddVdev(ctx context.Context, pool string, vdev system.ZVdevSpec) error {
	if err := checkPool(pool); err != nil {
		return err
	}
	if err := vdev.Validate(); err != nil {
		return err
	}
	args := []string{"add", "-f", pool}
	if vdev.Type != "disk" {
		args = append(args, vdev.Type)
	}
	_, err := z.h.exec(ctx, progZpool, append(args, vdev.Devices...)...)
	return wrap("adding devices to the ZFS pool "+pool, err)
}

func (z *zfsAdapter) Attach(ctx context.Context, pool, existing, device string) error {
	if err := checkPool(pool); err != nil {
		return err
	}
	// A group named as zpool names it, such as raidz1-0, is widened by the
	// new device.
	if err := checkDevice(existing); err != nil && !zvdevName.MatchString(existing) {
		return err
	}
	if err := checkDevice(device); err != nil {
		return err
	}
	_, err := z.h.exec(ctx, progZpool, "attach", "-f", pool, existing, device)
	return wrap("attaching a device to the ZFS pool "+pool, err)
}

var zvdevName = lazyregexp.New(`^(mirror|raidz[1-3]?)-[0-9]{1,3}$`)

func (z *zfsAdapter) Replace(ctx context.Context, pool, old, device string) error {
	if err := checkPool(pool); err != nil {
		return err
	}
	for _, d := range []string{old, device} {
		if err := checkDevice(d); err != nil {
			return err
		}
	}
	_, err := z.h.exec(ctx, progZpool, "replace", "-f", pool, old, device)
	return wrap("replacing a device of the ZFS pool "+pool, err)
}

func (z *zfsAdapter) Scrub(ctx context.Context, pool string) error {
	if err := checkPool(pool); err != nil {
		return err
	}
	_, err := z.h.exec(ctx, progZpool, "scrub", "--", pool)
	return wrap("scrubbing the ZFS pool "+pool, err)
}

// parseZfsList reads zfs list -H -p -o
// name,mountpoint,used,avail,quota,compression.
func parseZfsList(data string) []system.ZDataset {
	out := []system.ZDataset{}
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 6 {
			continue
		}
		d := system.ZDataset{Name: f[0], Mountpoint: f[1], UsedBytes: atoi64(f[2]), AvailBytes: atoi64(f[3]), QuotaBytes: atoi64(f[4]), Compression: f[5]}
		if d.Mountpoint == "-" || d.Mountpoint == "none" || d.Mountpoint == "legacy" {
			d.Mountpoint = ""
		}
		out = append(out, d)
	}
	return out
}

func (z *zfsAdapter) Datasets(ctx context.Context, pool string) ([]system.ZDataset, error) {
	if err := checkPool(pool); err != nil {
		return nil, err
	}
	out, err := z.h.exec(ctx, progZfs, "list", "-H", "-p", "-r", "-t", "filesystem", "-o", "name,mountpoint,used,avail,quota,compression", "--", pool)
	if err != nil {
		return nil, wrap("listing the datasets of "+pool, err)
	}
	return parseZfsList(string(out)), nil
}

func checkDataset(name string) error {
	if !system.ValidZDataset(name) {
		return fmt.Errorf("dataset %q: %w", name, system.ErrInvalid)
	}
	return nil
}

func propertyArgs(flag string, props map[string]string) []string {
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var args []string
	for _, k := range keys {
		if flag != "" {
			args = append(args, flag)
		}
		args = append(args, k+"="+props[k])
	}
	return args
}

func (z *zfsAdapter) CreateDataset(ctx context.Context, name string, props map[string]string) error {
	if err := checkDataset(name); err != nil {
		return err
	}
	if err := system.CheckZFSProperties(props); err != nil {
		return err
	}
	args := append(append([]string{"create"}, propertyArgs("-o", props)...), "--", name)
	_, err := z.h.exec(ctx, progZfs, args...)
	return wrap("creating the dataset "+name, err)
}

func (z *zfsAdapter) SetProperties(ctx context.Context, name string, props map[string]string) error {
	if err := checkDataset(name); err != nil {
		return err
	}
	if err := system.CheckZFSProperties(props); err != nil {
		return err
	}
	if len(props) == 0 {
		return nil
	}
	args := append(append([]string{"set"}, propertyArgs("", props)...), "--", name)
	_, err := z.h.exec(ctx, progZfs, args...)
	return wrap("setting properties of "+name, err)
}

func (z *zfsAdapter) Properties(ctx context.Context, name string) (map[string]string, error) {
	if err := checkDataset(name); err != nil {
		return nil, err
	}
	out, err := z.h.exec(ctx, progZfs, "get", "-H", "-p", "-o", "property,value", strings.Join(system.ZFSProperties(), ","), "--", name)
	if err != nil {
		return nil, wrap("reading the properties of "+name, err)
	}
	return parseZfsGet(string(out)), nil
}

// parseZfsGet reads zfs get -H -p -o property,value.
func parseZfsGet(data string) map[string]string {
	props := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		k, v, ok := strings.Cut(line, "\t")
		if ok {
			props[k] = system.NormalizeZFSValue(k, strings.TrimSpace(v))
		}
	}
	return props
}

func (z *zfsAdapter) DestroyDataset(ctx context.Context, name string) error {
	if err := checkDataset(name); err != nil || !strings.Contains(name, "/") {
		return fmt.Errorf("dataset %q: %w", name, system.ErrInvalid)
	}
	pool, _, _ := strings.Cut(name, "/")
	all, err := z.Datasets(ctx, pool)
	if err != nil {
		return err
	}
	for _, d := range all {
		if strings.HasPrefix(d.Name, name+"/") {
			return fmt.Errorf("dataset %s has the dataset %s: %w", name, d.Name, system.ErrNotEmpty)
		}
	}
	// With no datasets below it, -r only takes its snapshots along.
	_, err = z.h.exec(ctx, progZfs, "destroy", "-r", "--", name)
	return wrap("destroying the dataset "+name, err)
}

// parseZfsSnapshots reads zfs list -H -p -t snapshot -o name,creation,used.
func parseZfsSnapshots(data string) []system.ZSnapshot {
	out := []system.ZSnapshot{}
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 3 {
			continue
		}
		_, snap, ok := strings.Cut(f[0], "@")
		if !ok {
			continue
		}
		out = append(out, system.ZSnapshot{Name: snap, Created: time.Unix(atoi64(f[1]), 0).UTC(), UsedBytes: atoi64(f[2])})
	}
	return out
}

func (z *zfsAdapter) Snapshots(ctx context.Context, dataset string) ([]system.ZSnapshot, error) {
	if err := checkDataset(dataset); err != nil {
		return nil, err
	}
	out, err := z.h.exec(ctx, progZfs, "list", "-H", "-p", "-t", "snapshot", "-d", "1", "-s", "creation", "-o", "name,creation,used", "--", dataset)
	if err != nil {
		return nil, wrap("listing the snapshots of "+dataset, err)
	}
	return parseZfsSnapshots(string(out)), nil
}

func snapshotArg(dataset, snapshot string) (string, error) {
	if err := checkDataset(dataset); err != nil {
		return "", err
	}
	if !system.ValidZSnapshot(snapshot) {
		return "", fmt.Errorf("snapshot %q: %w", snapshot, system.ErrInvalid)
	}
	return dataset + "@" + snapshot, nil
}

func (z *zfsAdapter) Snapshot(ctx context.Context, dataset, snapshot string) error {
	arg, err := snapshotArg(dataset, snapshot)
	if err != nil {
		return err
	}
	_, err = z.h.exec(ctx, progZfs, "snapshot", "--", arg)
	return wrap("taking the snapshot "+arg, err)
}

func (z *zfsAdapter) Rollback(ctx context.Context, dataset, snapshot string) error {
	arg, err := snapshotArg(dataset, snapshot)
	if err != nil {
		return err
	}
	_, err = z.h.exec(ctx, progZfs, "rollback", "-r", "--", arg)
	return wrap("rolling back to "+arg, err)
}

func (z *zfsAdapter) DestroySnapshot(ctx context.Context, dataset, snapshot string) error {
	arg, err := snapshotArg(dataset, snapshot)
	if err != nil {
		return err
	}
	_, err = z.h.exec(ctx, progZfs, "destroy", "--", arg)
	return wrap("destroying the snapshot "+arg, err)
}

func (z *zfsAdapter) EnrollKey(ctx context.Context, password string) error {
	if len(password) < 8 || len(password) > 256 || strings.ContainsAny(password, "\x00\n") {
		return fmt.Errorf("the one-time password: %w", system.ErrInvalid)
	}
	// mokutil asks for the password twice on its standard input, where no
	// other user of the server can read it, as they could its arguments.
	_, err := z.h.execInput(ctx, []byte(password+"\n"+password+"\n"), progMokutil, "--import", dkmsKey)
	return wrap("asking the firmware to enroll the module signing key", err)
}

type tasks struct{ h *host }

func (c *tasks) Queue(ctx context.Context, unit string) error {
	if !system.ValidUnitName(unit) {
		return fmt.Errorf("unit name %q: %w", unit, system.ErrInvalid)
	}
	_, err := c.h.exec(ctx, progSystemctl, "start", "--no-block", "--", unit)
	return wrap("starting "+unit, err)
}

func burnInUnit(dev string) string {
	return "racksail-burnin-" + strings.TrimPrefix(dev, "/dev/") + ".service"
}

// burnInBlockSize keeps badblocks' block count below what it can address.
func burnInBlockSize(size int64) int {
	bs := 4096
	for size/int64(bs) >= 1<<32-1 {
		bs *= 2
	}
	return bs
}

func (c *tasks) disk(ctx context.Context, name string) (system.Disk, error) {
	dev, err := diskDevice(name)
	if err != nil {
		return system.Disk{}, err
	}
	all, err := (&disks{c.h}).List(ctx)
	if err != nil {
		return system.Disk{}, err
	}
	for _, d := range all {
		if d.Path == dev {
			return d, nil
		}
	}
	return system.Disk{}, fmt.Errorf("disk %s: %w", name, system.ErrNotFound)
}

func (c *tasks) StartBurnIn(ctx context.Context, name string, spec system.BurnInSpec) error {
	if spec.Passes < 1 || spec.Passes > 4 {
		return fmt.Errorf("burn-in passes %d: %w", spec.Passes, system.ErrInvalid)
	}
	d, err := c.disk(ctx, name)
	if err != nil {
		return err
	}
	unit := burnInUnit(d.Path)
	// A failed run's unit stays loaded until it is reset.
	_, _ = c.h.exec(ctx, progSystemctl, "reset-failed", unit)
	args := []string{"--unit=" + unit, "--description=Burn-in test of " + d.Path, "--property=Nice=10", "--property=IOSchedulingClass=idle",
		progBadblocks, "-b", strconv.Itoa(burnInBlockSize(d.SizeBytes)), "-c", "64", "-w", "-s", "-v"}
	for range spec.Passes {
		args = append(args, "-t", "0xaa", "-t", "0x55", "-t", "0xff", "-t", "0x00")
	}
	_, err = c.h.exec(ctx, progSystemdRun, append(args, "--", d.Path)...)
	return wrap("starting the burn-in of "+d.Path, err)
}

var (
	burnInDone = lazyregexp.New(`(?i)(writing|testing with pattern|reading and comparing)[^:]*:\s*done`)
	burnInPass = lazyregexp.New(`Pass completed, ([0-9]+) bad blocks found`)
)

// parseBurnIn reads what badblocks wrote to the journal in its latest run:
// each phase it finished, and the bad blocks the pass found.
func parseBurnIn(journal string, phases int) (done int, bad int64, finished bool) {
	lines := strings.Split(journal, "\n")
	start := 0
	for i, l := range lines {
		if strings.Contains(l, "Checking for bad blocks in read-write mode") {
			start = i
		}
	}
	for _, l := range lines[start:] {
		if burnInDone.MatchString(l) {
			done++
		}
		if m := burnInPass.FindStringSubmatch(l); m != nil {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			bad, finished = n, true
		}
	}
	return min(done, phases), bad, finished
}

func (c *tasks) BurnIn(ctx context.Context, name string) (system.BurnInState, error) {
	dev, err := diskDevice(name)
	if err != nil {
		return system.BurnInState{}, err
	}
	unit := burnInUnit(dev)
	show, err := c.h.exec(ctx, progSystemctl, "show", "--property=ActiveState,Result,ExecMainStartTimestamp,ExecMainExitTimestamp,ExecMainStatus", "--", unit)
	if err != nil {
		return system.BurnInState{}, wrap("reading the burn-in of "+dev, err)
	}
	props := parseMDExport(string(show))
	journal, err := c.h.exec(ctx, progJournalctl, "--unit="+unit, "--output=cat", "--no-pager", "--lines=400")
	if err != nil {
		return system.BurnInState{}, wrap("reading the burn-in's log of "+dev, err)
	}
	st := system.BurnInState{State: "idle"}
	if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", props["ExecMainStartTimestamp"]); err == nil {
		st.Started = t.UTC()
	}
	passes := max(1, strings.Count(c.cmdline(ctx, unit), "-t 0xaa"))
	phases := passes * system.BurnInPatterns * 2
	done, bad, finished := parseBurnIn(string(journal), phases)
	st.Percent = 100 * float64(done) / float64(phases)
	step := min(done/2, passes*system.BurnInPatterns-1)
	st.Pass, st.Pattern, st.BadBlocks = step/system.BurnInPatterns+1, step%system.BurnInPatterns+1, bad
	switch {
	case props["ActiveState"] == "active" || props["ActiveState"] == "activating":
		st.State = "running"
	case finished && bad > 0:
		st.State = "failed"
	case finished:
		st.State, st.Percent = "passed", 100
	case strings.TrimSpace(string(journal)) != "":
		// It ended without finishing its pass: someone stopped it.
		st.State = "stopped"
	}
	if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", props["ExecMainExitTimestamp"]); err == nil && st.Done() {
		st.Finished = t.UTC()
	}
	return st, nil
}

// cmdline returns the command a burn-in unit runs, to tell how many passes
// it makes.
func (c *tasks) cmdline(ctx context.Context, unit string) string {
	out, err := c.h.exec(ctx, progSystemctl, "show", "--property=ExecStart", "--value", "--", unit)
	if err != nil {
		return ""
	}
	return string(out)
}

func (c *tasks) StopBurnIn(ctx context.Context, name string) error {
	dev, err := diskDevice(name)
	if err != nil {
		return err
	}
	_, err = c.h.exec(ctx, progSystemctl, "stop", "--", burnInUnit(dev))
	return wrap("stopping the burn-in of "+dev, err)
}

func (c *tasks) SpinDown(ctx context.Context, name string) error {
	dev, err := diskDevice(name)
	if err != nil {
		return err
	}
	_, err = c.h.exec(ctx, progHdIdle, "-t", strings.TrimPrefix(dev, "/dev/"))
	return wrap("spinning "+dev+" down", err)
}

func (c *tasks) PowerState(ctx context.Context, name string) (string, error) {
	dev, err := diskDevice(name)
	if err != nil {
		return "", err
	}
	out, err := c.h.run.Run(ctx, system.Command{Path: progSmartctl, Args: []string{"--nocheck=standby", "--info", "--", dev}})
	var exitErr *system.ExitError
	switch {
	case err == nil:
		return system.PowerActive, nil
	case errors.As(err, &exitErr) && strings.Contains(strings.ToUpper(string(out.Stdout)), "STANDBY"):
		return system.PowerStandby, nil
	case errors.As(err, &exitErr) && exitErr.ExitCode&3 == 0:
		return system.PowerActive, nil
	}
	return "", wrap("reading the power state of "+dev, err)
}
