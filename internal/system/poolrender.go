package system

import (
	"bytes"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Where the storage module keeps what it renders. Root runs what each of
// these names, so none is in a location the agent's general file
// operations write.
const (
	// SnapraidConfigDir holds each parity pool's SnapRAID configuration,
	// which names the files root's syncs, scrubs and rebuilds write.
	SnapraidConfigDir = "/etc/snapraid"
	// MDConfigDir is read by mdadm after mdadm.conf, so each array Racksail
	// made or assembled is named the same at every boot.
	MDConfigDir = "/etc/mdadm/mdadm.conf.d"
	// SmartdConfigFile is what smartd, from smartmontools, reads.
	SmartdConfigFile = "/etc/smartd.conf"
	// SpinDownUnit runs hd-idle with the disks' idle times.
	SpinDownUnit = "racksail-hd-idle.service"
	// SnapraidLockDir holds the locks a parity pool's runs take in turn.
	// It is root's alone: systemd makes it as a run starts, and keeps it.
	SnapraidLockDir = "/run/racksail-snapraid"
	// ConfinedRoot is the root directory SnapRAID's runs and the cache
	// movers see: empty but for the mount points systemd makes in it for
	// what each run's unit binds there. systemd makes it beside the locks
	// as a run starts, and keeps it.
	ConfinedRoot = SnapraidLockDir + "/root"
	// ParityStateDir holds what the agent notes of parity pools across
	// restarts: which of their disks are being rebuilt from parity.
	// SnapRAID's runs read it.
	ParityStateDir = AgentStateDir + "/parity"
)

// Schedule is when a timer runs: every hour, day, week or month, at a
// time of day.
type Schedule struct {
	// Every is hourly, daily, weekly or monthly.
	Every string `json:"every" enum:"hourly,daily,weekly,monthly" doc:"How often it runs"`
	// At is the time of day, HH:MM; ignored for hourly.
	At string `json:"at,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"The time of day it runs, as HH:MM" example:"03:30"`
	// Weekday is the day of weekly runs, mon to sun.
	Weekday string `json:"weekday,omitempty" enum:"mon,tue,wed,thu,fri,sat,sun" doc:"The day of the week of weekly runs"`
	// Day is the day of the month of monthly runs, 1 to 28.
	Day int `json:"day,omitempty" minimum:"0" maximum:"28" doc:"The day of the month of monthly runs"`
}

var weekdays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// Validate checks a schedule.
func (s Schedule) Validate() error {
	switch s.Every {
	case "hourly":
		return nil
	case "daily", "weekly", "monthly":
	default:
		return fmt.Errorf("schedule %q isn't hourly, daily, weekly or monthly: %w", s.Every, ErrInvalid)
	}
	if s.At != "" && !timeOfDayPattern.MatchString(s.At) {
		return fmt.Errorf("time of day %q isn't HH:MM: %w", s.At, ErrInvalid)
	}
	if s.Every == "weekly" && s.Weekday != "" && !slices.Contains(weekdays, s.Weekday) {
		return fmt.Errorf("weekday %q: %w", s.Weekday, ErrInvalid)
	}
	if s.Every == "monthly" && (s.Day < 0 || s.Day > 28) {
		return fmt.Errorf("day of the month %d isn't between 1 and 28: %w", s.Day, ErrInvalid)
	}
	return nil
}

// OnCalendar returns the schedule as systemd timers write it.
func (s Schedule) OnCalendar() string {
	at := s.At
	if at == "" {
		at = "03:00"
	}
	switch s.Every {
	case "hourly":
		return "hourly"
	case "weekly":
		day := s.Weekday
		if day == "" {
			day = "sun"
		}
		return strings.ToUpper(day[:1]) + day[1:] + " *-*-* " + at + ":00"
	case "monthly":
		day := s.Day
		if day == 0 {
			day = 1
		}
		return fmt.Sprintf("*-*-%02d %s:00", day, at)
	}
	return "*-*-* " + at + ":00"
}

// MountUnit is a filesystem on a data disk that systemd mounts at boot.
type MountUnit struct {
	Description string
	// What is the device, by its link under /dev/disk.
	What string
	// Where is /mnt/racksail/<name>.
	Where   string
	Type    string
	Options []string
}

// Name is the unit's name, which systemd derives from where it mounts.
func (m MountUnit) Name() string { return UnitNameForPath(m.Where) + ".mount" }

var descriptionPattern = lazyregexp.New(`^[^\n\r%\\]{1,200}$`)

// Render writes the unit. Options always include nosuid and nodev.
func (m MountUnit) Render() ([]byte, error) {
	if err := dataMountPoint(m.Where); err != nil {
		return nil, err
	}
	checked, err := CheckMount(Mount{Source: m.What, Target: m.Where, FSType: m.Type, Options: m.Options})
	if err != nil {
		return nil, err
	}
	if !descriptionPattern.MatchString(m.Description) {
		return nil, fmt.Errorf("unit description %q: %w", m.Description, ErrInvalid)
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\n\n[Mount]\nWhat=%s\nWhere=%s\nType=%s\nOptions=%s\n\n[Install]\nWantedBy=multi-user.target\n",
		m.Description, checked.Source, checked.Target, checked.FSType, strings.Join(checked.Options, ","))
	return b.Bytes(), nil
}

// UnionBranch is a directory a mergerfs pool joins.
type UnionBranch struct {
	Path string `json:"path" doc:"The directory, a disk's mount point or a directory on another pool"`
	// Mode is RW, RO or NC: read and written, only read, or read and
	// written but never given new files.
	Mode string `json:"mode,omitempty" enum:"RW,RO,NC" doc:"RW, RO or NC: read and written, only read, or never given new files"`
	// MinFreeGB keeps new files off the branch when it has less free.
	MinFreeGB int `json:"minFreeGB,omitempty" minimum:"0" doc:"New files go elsewhere when the branch has less free than this, in GB"`
}

// UnionMount joins directories into one with mergerfs, the way a parity
// pool shows its data disks, and a cache in front of them, as one.
type UnionMount struct {
	Description string
	// Where is /mnt/racksail/<name>.
	Where    string
	Branches []UnionBranch
	// Create picks the branch new files go to: ff (the first with room,
	// so a cache in front gets them), epmfs (where their directory is,
	// most free first, as long as there is room; see policies) or mfs
	// (most free).
	Create   string
	ReadOnly bool
}

// Name is the unit's name.
func (u UnionMount) Name() string { return UnitNameForPath(u.Where) + ".mount" }

var unionCreatePolicies = []string{"ff", "epmfs", "mfs", "lfs", "epff"}

// policies are mergerfs's policies for new files and for new directories.
//
// Its own epmfs only ever uses the branches that have a directory, which is
// the one it was made on. Once that is full there is no room for the
// directory's files, however much the others have, and a branch that joins
// later gets none of them. So here new directories go where the most is
// free, which spreads them over the branches, and files stay with their
// directory, so that reading them wakes one disk, until it has no room:
// mergerfs's mspmfs then takes the branch with the most free.
func (u UnionMount) policies() (files, dirs string) {
	if u.Create == "epmfs" {
		return "mspmfs", "mfs"
	}
	return u.Create, u.Create
}

// UnionOption is an option of mergerfs.
type UnionOption struct{ Name, Value string }

// Placement are the options that say which branch files go to, each of
// which mergerfs takes while the union is mounted too.
//
// What is renamed or linked stays on its branch, whose missing directories
// mergerfs makes. Policies that keep to paths would have it refuse a move
// into a directory that branch doesn't have, and leave behind what other
// branches hold of a directory that moves.
func (u UnionMount) Placement() []UnionOption {
	files, dirs := u.policies()
	return []UnionOption{
		{"func.create", files}, {"func.mkdir", dirs}, {"func.mknod", files}, {"func.symlink", files},
		{"ignorepponrename", "true"},
	}
}

// Validate checks the union's directories and policy.
func (u UnionMount) Validate() error {
	if err := dataMountPoint(u.Where); err != nil {
		return err
	}
	if len(u.Branches) == 0 || len(u.Branches) > 64 {
		return fmt.Errorf("a union takes between 1 and 64 directories: %w", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, b := range u.Branches {
		if err := dataPath(b.Path); err != nil {
			return err
		}
		if b.Path == u.Where || strings.HasPrefix(b.Path, u.Where+"/") || seen[b.Path] || strings.ContainsAny(b.Path, ":=,") {
			return fmt.Errorf("union directory %q: %w", b.Path, ErrInvalid)
		}
		seen[b.Path] = true
		switch b.Mode {
		case "", "RW", "RO", "NC":
		default:
			return fmt.Errorf("union directory mode %q: %w", b.Mode, ErrInvalid)
		}
		if b.MinFreeGB < 0 || b.MinFreeGB > 100000 {
			return fmt.Errorf("union directory free space %d GB: %w", b.MinFreeGB, ErrInvalid)
		}
	}
	if !slices.Contains(unionCreatePolicies, u.Create) {
		return fmt.Errorf("mergerfs create policy %q: %w", u.Create, ErrInvalid)
	}
	if !descriptionPattern.MatchString(u.Description) {
		return fmt.Errorf("unit description %q: %w", u.Description, ErrInvalid)
	}
	return nil
}

// Render writes the mount unit, which mounts the union once its
// directories' own mounts are there.
func (u UnionMount) Render() ([]byte, error) {
	if err := u.Validate(); err != nil {
		return nil, err
	}
	branches := make([]string, len(u.Branches))
	var needs []string
	for i, b := range u.Branches {
		branches[i] = b.Path
		mode := b.Mode
		if u.ReadOnly {
			mode = "RO"
		}
		// A branch's own free space keeps new files off it alone, such as a
		// cache in front of the disks; the others keep mergerfs's default.
		if b.MinFreeGB > 0 && mode == "" {
			mode = "RW"
		}
		if mode != "" {
			branches[i] += "=" + mode
		}
		if b.MinFreeGB > 0 {
			branches[i] += "," + strconv.Itoa(b.MinFreeGB) + "G"
		}
		needs = append(needs, b.Path)
	}
	// Apps' databases, such as SQLite's, map their files into memory, which
	// Linux refuses on a union that caches nothing. This one caches a file
	// while it is open.
	opts := []string{"allow_other", "cache.files=partial"}
	for _, o := range u.Placement() {
		opts = append(opts, o.Name+"="+o.Value)
	}
	opts = append(opts, "dropcacheonclose=true", "func.getattr=newest", "moveonenospc=true", "fsname="+path.Base(u.Where))
	if u.ReadOnly {
		opts = append(opts, "ro")
	}
	opts = append(opts, "nosuid", "nodev")
	var b bytes.Buffer
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\nRequiresMountsFor=%s\n\n[Mount]\nWhat=%s\nWhere=%s\nType=fuse.mergerfs\nOptions=%s\n\n[Install]\nWantedBy=multi-user.target\n",
		u.Description, strings.Join(needs, " "), strings.Join(branches, ":"), u.Where, strings.Join(opts, ","))
	return b.Bytes(), nil
}

// dataMountPoint checks a mount point Racksail makes for a data disk or
// pool: /mnt/racksail/<name>.
func dataMountPoint(p string) error {
	if path.Clean(p) != p || path.Dir(p) != DataDisksDir || !mountNamePattern.MatchString(path.Base(p)) {
		return fmt.Errorf("mount point %q isn't %s/<name>: %w", p, DataDisksDir, ErrInvalid)
	}
	return nil
}

// dataPath checks a path on a data disk or pool, below /mnt/racksail.
func dataPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || !strings.HasPrefix(p, DataDisksDir+"/") || strings.ContainsAny(p, " \t\n\r\"'\\%$`") {
		return fmt.Errorf("path %q isn't on a data disk: %w", p, ErrInvalid)
	}
	return nil
}

// dataFile checks a file kept at the top of a data disk, such as
// SnapRAID's parity and content files: directly in a mount point
// dataMountPoint allows, where nothing but the disk can be once it is
// mounted.
func dataFile(p string) error {
	if err := dataPath(p); err != nil {
		return err
	}
	if dataMountPoint(path.Dir(p)) != nil || !dataFileName.MatchString(path.Base(p)) {
		return fmt.Errorf("file %q isn't at the top of a disk mounted in %s: %w", p, DataDisksDir, ErrInvalid)
	}
	return nil
}

var (
	mountNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	dataFileName     = lazyregexp.New(`^[A-Za-z0-9_.-]{1,128}$`)
)

// checkMounts checks the mount points a run binds to: at least one, each
// directly in /mnt/racksail, none twice.
func checkMounts(mounts []string) error {
	if len(mounts) == 0 || len(mounts) > 256 {
		return fmt.Errorf("a run binds to between 1 and 256 mount points, not %d: %w", len(mounts), ErrInvalid)
	}
	seen := map[string]bool{}
	for _, m := range mounts {
		if err := dataMountPoint(m); err != nil {
			return err
		}
		if seen[m] {
			return fmt.Errorf("mount point %q is given twice: %w", m, ErrInvalid)
		}
		seen[m] = true
	}
	return nil
}

// Root runs SnapRAID and the mover on paths below /mnt/racksail, where the
// file operations make links, so each run is kept to its pool's disks,
// whether it writes or reads through a link planted after its paths were
// checked: it binds to their mounts, which systemd won't mount on a link
// and which can't become one while mounted, and sees them in a root
// directory of its own, where nothing else of the machine is but its
// programs, read-only, its lock and the kernel's own file systems. A link
// to anywhere else leads nowhere. Its /proc shows its own processes alone,
// since another process's root, open files and memory lead out of the
// sandbox; the kernel's settings and /dev are read-only to it, it has no
// network, and it opens no device beyond the harmless ones, nor what other
// services keep in /dev.

// mountUnits names the mount units of mount points.
func mountUnits(mounts []string) string {
	names := make([]string, len(mounts))
	for i, m := range mounts {
		names[i] = UnitNameForPath(m) + ".mount"
	}
	return strings.Join(names, " ")
}

// confinedSystem is what a confined run sees of the machine's own files,
// read-only: the programs it runs and the libraries they load, wherever
// the dynamic loader looks for them on either architecture, and the shell
// SnapRAID asks about ZFS through.
var confinedSystem = []string{"/usr", "-/bin", "-/lib", "-/lib64"}

// diskConfinement are the settings that keep a run to its pool's disks.
// The run's root directory is ConfinedRoot, where the mounts are bound to
// their own paths, the only places it writes besides its lock, with the
// system's programs and what read names, the pool's SnapRAID
// configuration, bound read-only. hidden are mount points of the pool
// whose disks aren't there: the run finds each an empty directory of its
// own, as SnapRAID expects a missing disk's, which goes when it ends.
func diskConfinement(mounts, hidden, read []string) []string {
	run := strings.TrimPrefix(SnapraidLockDir, "/run/")
	out := []string{
		"RuntimeDirectory=" + run + " " + run + "/" + path.Base(ConfinedRoot), "RuntimeDirectoryPreserve=yes",
		"RootDirectory=" + ConfinedRoot, "MountAPIVFS=yes",
		"BindReadOnlyPaths=" + strings.Join(append(slices.Clone(confinedSystem), read...), " "),
		"BindPaths=" + strings.Join(mounts, " "),
	}
	if len(hidden) > 0 {
		out = append(out, "TemporaryFileSystem="+strings.Join(hidden, " "))
	}
	return append(out,
		// systemd binds the runtime directory in with the root in it as
		// far as it has mounted that, before making any of it read-only,
		// so the root there would lead to the machine's programs and to
		// files later runs load, writable. The machine's /dev, which
		// SnapRAID finds disks' UUIDs in, holds what other services share
		// in memory too, and stays as it is.
		"InaccessiblePaths=+"+ConfinedRoot+" -+/dev/shm -+/dev/mqueue -+/dev/hugepages", "ReadOnlyPaths=+/dev",
		"ProtectSystem=strict", "ProtectHome=yes", "PrivateTmp=yes", "PrivatePIDs=yes", "ProtectProc=invisible", "ProcSubset=pid", "PrivateNetwork=yes",
		"DevicePolicy=strict", "DeviceAllow=/dev/null rw", "DeviceAllow=/dev/zero rw", "DeviceAllow=/dev/full rw", "DeviceAllow=/dev/random r", "DeviceAllow=/dev/urandom r",
		"ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectKernelLogs=yes", "ProtectControlGroups=yes", "NoNewPrivileges=yes")
}

// diskShare is how a run on a pool's disks shares them with whatever else
// uses them.
type diskShare string

const (
	// besideOthers gives a run its part of the disks' time. It is for what
	// files' safety waits for, or someone who asked for it.
	besideOthers diskShare = "Nice=19\nIOSchedulingClass=best-effort\nIOSchedulingPriority=7\n"
	// behindOthers leaves the disks to everything else. While a program
	// reads for hours, as a media server that looks through its films does,
	// the kernel lets such a run read about once in ten seconds, so it
	// stands still. That is fine for a scrub, which can wait.
	behindOthers diskShare = "Nice=19\nIOSchedulingClass=idle\n"
)

// confinedService renders a oneshot service that runs commands as root on
// a pool's disks, bound to their mounts and confined to them, with the
// directory of the pool's lock and what read names.
func confinedService(title string, share diskShare, mounts, hidden, read []string, exec ...string) []byte {
	var b bytes.Buffer
	units := mountUnits(mounts)
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\nBindsTo=%s\nAfter=%s\n\n[Service]\nType=oneshot\n", title, units, units)
	for _, e := range exec {
		fmt.Fprintf(&b, "ExecStart=%s\n", e)
	}
	b.WriteString(string(share))
	for _, s := range diskConfinement(mounts, hidden, read) {
		b.WriteString(s + "\n")
	}
	return b.Bytes()
}

// SnapraidData is a data disk of a parity pool.
type SnapraidData struct {
	Name string `json:"name" doc:"The disk's name in the pool, such as disk1"`
	Dir  string `json:"dir" doc:"Where its file system is mounted"`
}

// SnapraidConfig is the SnapRAID configuration of a parity pool.
type SnapraidConfig struct {
	Pool string
	// Parity are the parity files, one per level of parity, each on a
	// disk of its own.
	Parity  []string
	Content []string
	Data    []SnapraidData
	Exclude []string
	// BlockSizeKiB is SnapRAID's block size; 256 when zero.
	BlockSizeKiB int
	// AutosaveGB saves the state every so many gigabytes of a sync, so an
	// interrupted one doesn't start over; 500 when zero.
	AutosaveGB int
}

var (
	snapraidNamePattern    = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)
	snapraidExcludePattern = lazyregexp.New(`^[^\n\r\x00]{1,200}$`)
	snapraidParityKeywords = []string{"parity", "2-parity", "3-parity", "4-parity", "5-parity", "6-parity"}
)

// Validate checks the configuration.
func (c SnapraidConfig) Validate() error {
	if !snapraidNamePattern.MatchString(c.Pool) {
		return fmt.Errorf("pool name %q: %w", c.Pool, ErrInvalid)
	}
	if len(c.Parity) == 0 || len(c.Parity) > len(snapraidParityKeywords) {
		return fmt.Errorf("a parity pool has between 1 and 6 parity disks, not %d: %w", len(c.Parity), ErrInvalid)
	}
	if len(c.Data) == 0 || len(c.Data) > 64 {
		return fmt.Errorf("a parity pool has between 1 and 64 data disks: %w", ErrInvalid)
	}
	if len(c.Content) == 0 || len(c.Content) > 70 {
		return fmt.Errorf("a parity pool keeps between 1 and 70 content files, not %d: %w", len(c.Content), ErrInvalid)
	}
	// Root's runs write these, so each is on a disk's mount point, which
	// they bind to.
	for _, p := range slices.Concat(c.Parity, c.Content) {
		if err := dataFile(p); err != nil {
			return err
		}
	}
	names := map[string]bool{}
	for _, d := range c.Data {
		if !snapraidNamePattern.MatchString(d.Name) || names[d.Name] {
			return fmt.Errorf("data disk name %q: %w", d.Name, ErrInvalid)
		}
		names[d.Name] = true
		if err := dataMountPoint(d.Dir); err != nil {
			return err
		}
	}
	for _, e := range c.Exclude {
		if !snapraidExcludePattern.MatchString(e) {
			return fmt.Errorf("exclude pattern %q: %w", e, ErrInvalid)
		}
	}
	if c.BlockSizeKiB < 0 || c.BlockSizeKiB > 16384 || c.AutosaveGB < 0 || c.AutosaveGB > 100000 {
		return fmt.Errorf("block size or autosave out of range: %w", ErrInvalid)
	}
	return nil
}

// Render writes the configuration as SnapRAID reads it.
func (c SnapraidConfig) Render() ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(GeneratedHeader + "\n")
	fmt.Fprintf(&b, "# The parity pool %s.\n\n", c.Pool)
	for i, p := range c.Parity {
		fmt.Fprintf(&b, "%s %s\n", snapraidParityKeywords[i], p)
	}
	b.WriteString("\n")
	for _, p := range c.Content {
		fmt.Fprintf(&b, "content %s\n", p)
	}
	b.WriteString("\n")
	for _, d := range c.Data {
		fmt.Fprintf(&b, "data %s %s/\n", d.Name, d.Dir)
	}
	b.WriteString("\n")
	for _, e := range slices.Concat([]string{"*.unrecoverable", "/lost+found/", "/.snapraid.content", "/.snapraid.content.tmp", "/" + RestoreDir + "/"}, c.Exclude) {
		fmt.Fprintf(&b, "exclude %s\n", e)
	}
	block, autosave := c.BlockSizeKiB, c.AutosaveGB
	if block == 0 {
		block = 256
	}
	if autosave == 0 {
		autosave = 500
	}
	fmt.Fprintf(&b, "\nblocksize %d\nautosave %d\n", block, autosave)
	return b.Bytes(), nil
}

// Mounts are the mount points of the disks the configuration names: its
// data disks' and those its parity and content files are on.
func (c SnapraidConfig) Mounts() []string {
	var out []string
	for _, d := range c.Data {
		out = append(out, d.Dir)
	}
	for _, p := range slices.Concat(c.Parity, c.Content) {
		out = append(out, path.Dir(p))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// DataDir is where the data disk of a name is mounted.
func (c SnapraidConfig) DataDir(name string) (string, bool) {
	for _, d := range c.Data {
		if d.Name == name {
			return d.Dir, true
		}
	}
	return "", false
}

// ParityDir is where the file of the parity level SnapRAID calls level is,
// such as 2-parity: the mount point of its disk.
func (c SnapraidConfig) ParityDir(level string) (string, bool) {
	i := slices.Index(snapraidParityKeywords, level)
	if i < 0 || i >= len(c.Parity) {
		return "", false
	}
	return path.Dir(c.Parity[i]), true
}

// ParseSnapraidConfig reads back the disks of a configuration Render wrote
// for a pool, checked as Render checks them.
func ParseSnapraidConfig(pool string, data []byte) (SnapraidConfig, error) {
	c := SnapraidConfig{Pool: pool}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && slices.Contains(snapraidParityKeywords, f[0]):
			c.Parity = append(c.Parity, f[1])
		case len(f) == 2 && f[0] == "content":
			c.Content = append(c.Content, f[1])
		case len(f) == 3 && f[0] == "data":
			c.Data = append(c.Data, SnapraidData{Name: f[1], Dir: strings.TrimSuffix(f[2], "/")})
		}
	}
	if err := c.Validate(); err != nil {
		return SnapraidConfig{}, err
	}
	return c, nil
}

// SnapraidConfigPath is where a parity pool's configuration is written.
func SnapraidConfigPath(pool string) string { return SnapraidConfigDir + "/racksail-" + pool + ".conf" }

// SnapraidRebuildPath notes the disks of a parity pool whose files are
// being rebuilt from its parity, or whose parity is being built anew, by
// their SnapRAID names, one a line. While it names any, the pool's syncs
// and scrubs end without running: a sync would take the files not rebuilt
// yet for deleted and give up their parity, the only copy of them left.
func SnapraidRebuildPath(pool string) string { return ParityStateDir + "/" + pool + ".rebuild" }

// SnapraidDiskName reports whether name is what SnapRAID can call one of a
// pool's disks: a data disk's name in the pool, or a parity level, parity,
// 2-parity and so on.
func SnapraidDiskName(name string) bool {
	return snapraidNamePattern.MatchString(name) || slices.Contains(snapraidParityKeywords, name)
}

// SnapraidParityLevel is SnapRAID's name for a pool's parity level i,
// counted from 0: parity, 2-parity and so on.
func SnapraidParityLevel(i int) string {
	if i < 0 || i >= len(snapraidParityKeywords) {
		return ""
	}
	return snapraidParityKeywords[i]
}

// SnapraidHold is a disk of a parity pool whose rebuild holds the pool's
// syncs: its name as SnapRAID calls it, and when its rebuild's service had
// last ended when the hold began, the zero time when it hadn't since the
// server started. Only a rebuild that ends after that lifts the hold, not
// one of an earlier disk in its place.
type SnapraidHold struct {
	Disk  string
	Ended time.Time
}

// ParseSnapraidRebuild reads what SnapraidRebuildPath notes, a line for
// each disk held: its name, and when its rebuild had last ended, or "-".
// Each name SnapRAID can call a disk is kept once, in order.
func ParseSnapraidRebuild(data []byte) []SnapraidHold {
	var out []SnapraidHold
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) == 0 || !SnapraidDiskName(f[0]) || slices.ContainsFunc(out, func(h SnapraidHold) bool { return h.Disk == f[0] }) {
			continue
		}
		h := SnapraidHold{Disk: f[0]}
		if len(f) > 1 && f[1] != "-" {
			h.Ended, _ = time.Parse(time.RFC3339Nano, f[1])
		}
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b SnapraidHold) int { return strings.Compare(a.Disk, b.Disk) })
	return out
}

// FormatSnapraidRebuild writes holds as ParseSnapraidRebuild reads them,
// each disk once, in order.
func FormatSnapraidRebuild(holds []SnapraidHold) []byte {
	holds = slices.Clone(holds)
	slices.SortStableFunc(holds, func(a, b SnapraidHold) int { return strings.Compare(a.Disk, b.Disk) })
	holds = slices.CompactFunc(holds, func(a, b SnapraidHold) bool { return a.Disk == b.Disk })
	var b strings.Builder
	for _, h := range holds {
		if !SnapraidDiskName(h.Disk) {
			continue
		}
		ended := "-"
		if !h.Ended.IsZero() {
			ended = h.Ended.UTC().Format(time.RFC3339Nano)
		}
		fmt.Fprintf(&b, "%s %s\n", h.Disk, ended)
	}
	return []byte(b.String())
}

// SnapraidHeld names the disks holds are of.
func SnapraidHeld(holds []SnapraidHold) []string {
	names := make([]string, 0, len(holds))
	for _, h := range holds {
		names = append(names, h.Disk)
	}
	return names
}

// SnapraidLockPath is the lock a parity pool's sync, scrub, rebuild and
// mover take in turn. SnapRAID refuses to start while another run holds its
// own lock, so each waits here for the one before it to finish instead, and
// the mover changes no data disk while SnapRAID reads them. Only root
// makes files where it is, so nobody else can hold it.
func SnapraidLockPath(pool string) string { return SnapraidLockDir + "/" + pool + ".lock" }

// parityRunEnv is what the services that run parity-run have besides:
// without a home, Racksail's program warns that it has none. A run that is
// told to stop ends with SnapraidStopped, a fix that couldn't rebuild all
// with SnapraidPartial, and a sync writes how far it got to each data disk
// first, over a gigabyte for an array of twenty terabytes.
var parityRunEnv = fmt.Sprintf("Environment=HOME=/root\nSuccessExitStatus=%d %d\nTimeoutStopSec=15min\n", SnapraidStopped, SnapraidPartial)

// snapraidCommand runs SnapRAID on a pool's configuration once no other
// run of the pool's holds its lock.
func snapraidCommand(pool string, args ...string) string {
	return strings.Join(append([]string{"/usr/bin/flock", SnapraidLockPath(pool), "/usr/bin/snapraid", "--conf", SnapraidConfigPath(pool)}, args...), " ")
}

// SnapraidStatus renders the command that reports a parity pool's parity:
// snapraid status, which systemd-run runs as a unit, confined as the pool's
// runs are, and whose output it passes back. mounts are the mount points of
// the pool's disks that are mounted, and hidden those of the disks that
// aren't there. Status writes nothing but SnapRAID's own lock, beside the
// first content file. The unit needs the disks by their mount points,
// which, unlike the names of mount units, need no escaping on systemd-run's
// command line.
func SnapraidStatus(pool, unit string, mounts, hidden []string) (Command, error) {
	if !snapraidNamePattern.MatchString(pool) {
		return Command{}, fmt.Errorf("pool name %q: %w", pool, ErrInvalid)
	}
	if !ValidUnitName(unit+".service") || !strings.HasPrefix(unit, "racksail-snapraid-"+pool+"-") {
		return Command{}, fmt.Errorf("unit %q: %w", unit, ErrInvalid)
	}
	if err := checkMounts(mounts); err != nil {
		return Command{}, err
	}
	for _, h := range hidden {
		if err := dataMountPoint(h); err != nil {
			return Command{}, err
		}
	}
	args := []string{"--wait", "--pipe", "--collect", "--quiet", "--service-type=exec", "--unit=" + unit,
		"--description=Report the parity of the pool " + pool, "--property=RequiresMountsFor=" + strings.Join(mounts, " ")}
	for _, p := range diskConfinement(mounts, hidden, []string{SnapraidConfigPath(pool)}) {
		args = append(args, "--property="+p)
	}
	args = append(args, "--", "/usr/bin/snapraid", "--conf", SnapraidConfigPath(pool), "status")
	return Command{Path: "/usr/bin/systemd-run", Args: args}, nil
}

// ParitySchedule is when a parity pool's parity is updated and checked.
type ParitySchedule struct {
	Pool string
	// Mounts are the mount points of the pool's disks, which the runs bind
	// to and are kept to.
	Mounts []string
	// Program is the racksail executable, whose parity-run command runs
	// SnapRAID and tells files that changed meanwhile from what went wrong.
	// Without one the runs are SnapRAID's own.
	Program string
	Sync    Schedule
	Scrub   Schedule
	// ScrubPercent is how much of the array a scrub reads, and
	// ScrubOlderThanDays how old a block's last check must be.
	ScrubPercent       int
	ScrubOlderThanDays int
}

// SnapraidUnitName names the service or timer of a parity pool's sync or
// scrub.
func SnapraidUnitName(pool, run, suffix string) string {
	return "racksail-snapraid-" + pool + "-" + run + "." + suffix
}

// Units renders the services and timers that sync and scrub the pool.
func (s ParitySchedule) Units() (map[string][]byte, error) {
	if !snapraidNamePattern.MatchString(s.Pool) {
		return nil, fmt.Errorf("pool name %q: %w", s.Pool, ErrInvalid)
	}
	for _, sch := range []Schedule{s.Sync, s.Scrub} {
		if err := sch.Validate(); err != nil {
			return nil, err
		}
	}
	if err := checkMounts(s.Mounts); err != nil {
		return nil, err
	}
	if s.Program != "" && !slices.Contains(RacksailBinaries, s.Program) {
		return nil, fmt.Errorf("the racksail executable %q: %w", s.Program, ErrInvalid)
	}
	if s.ScrubPercent < 1 || s.ScrubPercent > 100 || s.ScrubOlderThanDays < 0 || s.ScrubOlderThanDays > 365 {
		return nil, fmt.Errorf("scrub of %d%% of blocks older than %d days: %w", s.ScrubPercent, s.ScrubOlderThanDays, ErrInvalid)
	}
	out := map[string][]byte{}
	runs := []struct {
		run, title string
		share      diskShare
		args       []string
		sch        Schedule
	}{
		{"sync", "Update the parity of the pool " + s.Pool, besideOthers, []string{"sync"}, s.Sync},
		{"scrub", "Check the data of the pool " + s.Pool + " against its parity", behindOthers, []string{"scrub", "--plan", strconv.Itoa(s.ScrubPercent), "--older-than", strconv.Itoa(s.ScrubOlderThanDays)}, s.Scrub},
	}
	for _, r := range runs {
		// A sync and a scrub of one pool never run at once: one that starts
		// while the other runs waits for it rather than stopping it.
		command, env, read := snapraidCommand(s.Pool, r.args...), "", []string{SnapraidConfigPath(s.Pool)}
		if s.Program != "" {
			// parity-run takes the lock itself, so a run that waits for it
			// can be told to stop, and ends without running while one of
			// the pool's disks is rebuilt, as ParityStateDir notes.
			command = strings.Join(append([]string{s.Program, "parity-run", "--lock", s.Pool, "--"}, r.args...), " ")
			env, read = parityRunEnv, append(read, ParityStateDir)
		}
		service := append(confinedService(r.title, r.share, s.Mounts, nil, read, command), env...)
		if s.Program != "" {
			// What a run marks bad, parity-run checks for the files
			// that hold it, and notes them for the agent.
			service = append(service, snapraidNotesBinding(s.Pool)...)
		}
		out[SnapraidUnitName(s.Pool, r.run, "service")] = service
		var timer bytes.Buffer
		fmt.Fprintf(&timer, "[Unit]\nDescription=%s on schedule\n\n[Timer]\nOnCalendar=%s\nRandomizedDelaySec=10min\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n",
			r.title, r.sch.OnCalendar())
		out[SnapraidUnitName(s.Pool, r.run, "timer")] = timer.Bytes()
	}
	return out, nil
}

// SpinDownDisk is a disk hd-idle spins down when it was idle long enough.
type SpinDownDisk struct {
	// Device is the disk's link under /dev/disk/by-id.
	Device string `json:"device" doc:"The disk, by its link under /dev/disk/by-id"`
	// IdleMinutes is how long it must be idle; zero never spins it down.
	IdleMinutes int `json:"idleMinutes" minimum:"0" maximum:"1440" doc:"How long the disk must be idle before it spins down, in minutes"`
}

// SpinDownUnitFile renders the service that runs hd-idle for the disks,
// leaving every other disk spinning.
func SpinDownUnitFile(disks []SpinDownDisk) ([]byte, error) {
	if len(disks) == 0 || len(disks) > 256 {
		return nil, fmt.Errorf("give between 1 and 256 disks: %w", ErrInvalid)
	}
	args := []string{"/usr/sbin/hd-idle", "-i", "0"}
	seen := map[string]bool{}
	for _, d := range disks {
		if !strings.HasPrefix(d.Device, DiskByIDDir+"/") || !StableDevicePath(d.Device) || seen[d.Device] {
			return nil, fmt.Errorf("disk %q: %w", d.Device, ErrInvalid)
		}
		if d.IdleMinutes < 0 || d.IdleMinutes > 1440 {
			return nil, fmt.Errorf("idle time %d minutes: %w", d.IdleMinutes, ErrInvalid)
		}
		seen[d.Device] = true
		args = append(args, "-a", d.Device, "-i", strconv.Itoa(d.IdleMinutes*60))
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "[Unit]\nDescription=Spin down idle disks\nAfter=local-fs.target\n\n[Service]\nExecStart=%s\nRestart=on-failure\nRestartSec=10\n\n[Install]\nWantedBy=multi-user.target\n",
		strings.Join(args, " "))
	return b.Bytes(), nil
}

// Mover moves what a pool's caches hold onto the disks behind it.
type Mover struct {
	Pool string
	// From is the directory of the cache the pool uses, if it uses one,
	// and Retired those of caches it no longer uses that still hold its
	// files, oldest first; To is where their files go. All are on data
	// disks.
	From     string
	Retired  []string
	To       string
	Schedule Schedule
}

// MoverUnitName names the service or timer of a pool's mover.
func MoverUnitName(pool, suffix string) string { return "racksail-mover-" + pool + "." + suffix }

// cacheMount is the mount point a path on a data disk is on, directly in
// /mnt/racksail.
func cacheMount(p string) string {
	first, _, _ := strings.Cut(strings.TrimPrefix(p, DataDisksDir+"/"), "/")
	return DataDisksDir + "/" + first
}

// retiredCache checks the directory of a cache the pool no longer uses,
// whose emptied directories the mover removes: <mount>/.cache/<pool> on
// another data disk or pool, and nothing else of it.
func retiredCache(dir, pool string) error {
	if err := dataPath(dir); err != nil {
		return err
	}
	if path.Base(dir) != pool || path.Base(path.Dir(dir)) != ".cache" || dataMountPoint(path.Dir(path.Dir(dir))) != nil {
		return fmt.Errorf("%s isn't where a cache keeps the files of the pool %s, %s/<pool>/.cache/%s: %w", dir, pool, DataDisksDir, pool, ErrInvalid)
	}
	return nil
}

// Units renders the mover's service and timer. The service binds to the
// mounts the caches are on and to the pool's disks, and sees nothing else
// of the machine but its programs, so whatever link a cache's directory
// became since it was checked, rsync reads nothing but what those disks
// hold.
//
// It empties the caches the pool no longer uses first, oldest first, and
// removes the directories their moved files leave behind, which rsync
// keeps, so that one it has emptied holds nothing at all; then the cache
// the pool uses, whose directories new files go back into. Every run goes
// through all of them, so one that still holds a file never keeps the
// files of the others from the disks.
func (m Mover) Units() (map[string][]byte, error) {
	if !snapraidNamePattern.MatchString(m.Pool) {
		return nil, fmt.Errorf("pool name %q: %w", m.Pool, ErrInvalid)
	}
	if err := dataMountPoint(m.To); err != nil {
		return nil, err
	}
	sources := slices.Clone(m.Retired)
	for _, dir := range m.Retired {
		if err := retiredCache(dir, m.Pool); err != nil {
			return nil, err
		}
	}
	if m.From != "" {
		if err := dataPath(m.From); err != nil {
			return nil, err
		}
		sources = append(sources, m.From)
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("the mover of the pool %s has no cache to move from: %w", m.Pool, ErrInvalid)
	}
	mounts := []string{m.To}
	for i, dir := range sources {
		if slices.Contains(sources[:i], dir) {
			return nil, fmt.Errorf("the mover moves from %s once: %w", dir, ErrInvalid)
		}
		cache := cacheMount(dir)
		if err := dataMountPoint(cache); err != nil {
			return nil, err
		}
		if cache == m.To {
			return nil, fmt.Errorf("the mover moves between two separate places, not %s and %s: %w", dir, m.To, ErrInvalid)
		}
		if !slices.Contains(mounts, cache) {
			mounts = append(mounts, cache)
		}
	}
	if err := m.Schedule.Validate(); err != nil {
		return nil, err
	}
	// The run's root holds no user database, so files keep their owners
	// by number, which are the same on both sides. A restore still writes
	// what is in its directory.
	move := func(dir string) string {
		return fmt.Sprintf("/usr/bin/flock %s /usr/bin/rsync --archive --hard-links --acls --xattrs --numeric-ids --remove-source-files --exclude=/%s/ -- %s/ %s/", SnapraidLockPath(m.Pool), RestoreDir, dir, m.To)
	}
	var exec []string
	for _, dir := range m.Retired {
		exec = append(exec, move(dir), "/usr/bin/find "+dir+" -xdev -mindepth 1 -type d -empty -delete")
	}
	if m.From != "" {
		exec = append(exec, move(m.From))
	}
	title := "Move the files of the pool " + m.Pool + " from its cache to its disks"
	if len(sources) > 1 {
		title = "Move the files of the pool " + m.Pool + " from its caches to its disks"
	}
	svc := confinedService(title, behindOthers, slices.Sorted(slices.Values(mounts)), nil, nil, exec...)
	var timer bytes.Buffer
	fmt.Fprintf(&timer, "[Unit]\nDescription=Move the files of the pool %s from its cache on schedule\n\n[Timer]\nOnCalendar=%s\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n",
		m.Pool, m.Schedule.OnCalendar())
	return map[string][]byte{MoverUnitName(m.Pool, "service"): svc, MoverUnitName(m.Pool, "timer"): timer.Bytes()}, nil
}

// SmartdConfig is how smartd watches the disks.
type SmartdConfig struct {
	// ShortTest is daily, weekly or off; LongTest weekly, monthly or off.
	ShortTest string `json:"shortTest" enum:"daily,weekly,off" doc:"How often disks run their short self-test"`
	LongTest  string `json:"longTest" enum:"weekly,monthly,off" doc:"How often disks run their long self-test"`
	// Hour is when tests start, 0 to 23.
	Hour int `json:"hour" minimum:"0" maximum:"23" doc:"The hour self-tests start at"`
	// WarnC and CritC are the temperatures smartd logs a warning and a
	// critical message at.
	WarnC int `json:"warnC" minimum:"30" maximum:"80" doc:"The temperature smartd warns at, in °C"`
	CritC int `json:"critC" minimum:"35" maximum:"90" doc:"The temperature smartd reports as critical, in °C"`
}

// Validate checks the settings.
func (s SmartdConfig) Validate() error {
	switch {
	case !slices.Contains([]string{"daily", "weekly", "off"}, s.ShortTest):
		return fmt.Errorf("short test schedule %q: %w", s.ShortTest, ErrInvalid)
	case !slices.Contains([]string{"weekly", "monthly", "off"}, s.LongTest):
		return fmt.Errorf("long test schedule %q: %w", s.LongTest, ErrInvalid)
	case s.Hour < 0 || s.Hour > 23:
		return fmt.Errorf("hour %d: %w", s.Hour, ErrInvalid)
	case s.WarnC < 30 || s.CritC > 90 || s.WarnC >= s.CritC:
		return fmt.Errorf("temperatures %d and %d °C: %w", s.WarnC, s.CritC, ErrInvalid)
	}
	return nil
}

// Render writes smartd.conf: every disk is watched, sleeping disks aren't
// woken for it, and self-tests run on schedule. Problems go to the
// journal, where Racksail reads them.
func (s SmartdConfig) Render() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	var tests []string
	hour := fmt.Sprintf("%02d", s.Hour)
	switch s.ShortTest {
	case "daily":
		tests = append(tests, "S/../.././"+hour)
	case "weekly":
		tests = append(tests, "S/../../7/"+hour)
	}
	longHour := fmt.Sprintf("%02d", (s.Hour+1)%24)
	switch s.LongTest {
	case "weekly":
		tests = append(tests, "L/../../6/"+longHour)
	case "monthly":
		tests = append(tests, "L/../01/./"+longHour)
	}
	var b bytes.Buffer
	b.WriteString(GeneratedHeader + "\n")
	b.WriteString("DEVICESCAN -a -o on -S on -n standby,q")
	if len(tests) > 0 {
		fmt.Fprintf(&b, " -s (%s)", strings.Join(tests, "|"))
	}
	fmt.Fprintf(&b, " -W 4,%d,%d\n", s.WarnC, s.CritC)
	return b.Bytes(), nil
}

// MDConfig is the line that names an array at every boot.
func MDConfig(name, uuid string) ([]byte, error) {
	if !ValidMDName(name) || !ValidMDUUID(uuid) {
		return nil, fmt.Errorf("array %q with UUID %q: %w", name, uuid, ErrInvalid)
	}
	return []byte(GeneratedHeader + "\nARRAY /dev/md/" + name + " metadata=1.2 UUID=" + uuid + "\n"), nil
}

// MDConfigPath is where an array's line goes.
func MDConfigPath(name string) string { return MDConfigDir + "/racksail-" + name + ".conf" }

// Pool types, as the storage module names them.
const (
	PoolBtrfs  = "btrfs"
	PoolMD     = "mdadm"
	PoolZFS    = "zfs"
	PoolParity = "parity"
)

// PoolTask is one of a pool's long jobs, run by a oneshot service that a
// timer or a person starts: a scrub, a Btrfs balance or device removal,
// rebuilding a parity pool's data disk from its parity, or repairing the
// blocks of a parity pool's files a sync or a scrub found damaged.
type PoolTask struct {
	Pool string
	// Kind is scrub, balance, remove, fix or repair.
	Kind string
	// Type is the pool's: btrfs, mdadm, zfs or parity.
	Type string
	// Profiles are what a balance converts a Btrfs pool to, and what a
	// removal leaves it with: chunks it wrote with fewer copies while it
	// ran without a disk are converted back once the disk is out.
	Profiles BtrfsProfiles
	// Before are the profiles a removal converts the pool to first, as the
	// metadata of a pool going down to one disk needs dup rather than
	// raid1, which btrfs won't keep on one device.
	Before BtrfsProfiles
	// Disk is what a fix rebuilds, by its SnapRAID name: a data disk's
	// name in the pool, or a parity level, such as 2-parity, whose parity
	// it builds anew.
	Disk string
	// Program is the racksail executable, whose parity-run command runs a
	// fix and tells one told to stop from one that finished. Without one
	// the fix is SnapRAID's own.
	Program string
	// Device is the device a removal takes out of a Btrfs pool, by its
	// link under /dev/disk, or missing for the devices that are gone.
	Device string
	// Mounts are the mount points of the parity pool's disks a fix or a
	// repair binds to and writes, those mounted as it starts, and Missing
	// those of its disks that aren't there, which a fix finds empty:
	// SnapRAID rebuilds without them. A repair needs every disk.
	Mounts  []string
	Missing []string
}

// convertArgs are a balance's arguments that convert chunks to profiles.
// soft leaves chunks that have them already, so converting again, or a
// pool that is mostly converted, only rewrites what isn't.
func convertArgs(p BtrfsProfiles) ([]string, error) {
	var args []string
	for _, c := range []struct{ flag, profile string }{{"-dconvert=", p.Data}, {"-mconvert=", p.Metadata}} {
		if c.profile == "" {
			continue
		}
		if !btrfsProfile(c.profile) {
			return nil, fmt.Errorf("btrfs profile %q: %w", c.profile, ErrInvalid)
		}
		args = append(args, c.flag+c.profile+",soft")
	}
	return args, nil
}

// PoolTaskUnit names the service of a pool's task.
func PoolTaskUnit(pool, kind, disk string) string {
	switch kind {
	case "fix":
		return "racksail-snapraid-" + pool + "-fix-" + disk + ".service"
	case "repair":
		return "racksail-snapraid-" + pool + "-repair.service"
	}
	return "racksail-" + kind + "-" + pool + ".service"
}

// taskCommands are what a task's service runs: its title, and the
// commands before, as and after its main one.
type taskCommands struct {
	title           string
	pre, args, post []string
}

// Validate checks the task, but for the disks a fix binds to, which the
// pool's configuration gives as it starts.
func (t PoolTask) Validate() error {
	_, err := t.commands()
	return err
}

func (t PoolTask) commands() (taskCommands, error) {
	if !snapraidNamePattern.MatchString(t.Pool) {
		return taskCommands{}, fmt.Errorf("pool name %q: %w", t.Pool, ErrInvalid)
	}
	mount := DataDisksDir + "/" + t.Pool
	var title string
	var args, pre, post []string
	switch {
	case t.Kind == "scrub" && t.Type == PoolBtrfs:
		title, args = "Scrub the pool "+t.Pool, []string{"/usr/bin/btrfs", "scrub", "start", "-B", "--", mount}
	case t.Kind == "scrub" && t.Type == PoolZFS:
		title, args = "Scrub the pool "+t.Pool, []string{"/usr/sbin/zpool", "scrub", "-w", "--", t.Pool}
	case t.Kind == "scrub" && t.Type == PoolMD:
		title, args = "Check the redundancy of the pool "+t.Pool, []string{"/usr/sbin/mdadm", "--action=check", "/dev/md/" + t.Pool}
	case t.Kind == "balance" && t.Type == PoolBtrfs:
		if !btrfsProfile(t.Profiles.Data) || !btrfsProfile(t.Profiles.Metadata) {
			return taskCommands{}, fmt.Errorf("btrfs profiles %q and %q: %w", t.Profiles.Data, t.Profiles.Metadata, ErrInvalid)
		}
		convert, err := convertArgs(t.Profiles)
		if err != nil {
			return taskCommands{}, err
		}
		title = "Convert the pool " + t.Pool + " to " + t.Profiles.Data
		args = append(append([]string{"/usr/bin/btrfs", "balance", "start"}, convert...), "--", mount)
	case t.Kind == "remove" && t.Type == PoolBtrfs:
		if t.Device != "missing" && !StableDevicePath(t.Device) {
			return taskCommands{}, fmt.Errorf("device %q: %w", t.Device, ErrInvalid)
		}
		title = "Move the data off a disk of the pool " + t.Pool + " and take it out"
		args = []string{"/usr/bin/btrfs", "device", "remove", "--", t.Device, mount}
		for _, step := range []struct {
			profiles BtrfsProfiles
			to       *[]string
		}{{t.Before, &pre}, {t.Profiles, &post}} {
			convert, err := convertArgs(step.profiles)
			if err != nil {
				return taskCommands{}, err
			}
			if len(convert) > 0 {
				*step.to = append(append([]string{"/usr/bin/btrfs", "balance", "start"}, convert...), "--", mount)
			}
		}
	case t.Kind == "fix" && t.Type == PoolParity:
		if !SnapraidDiskName(t.Disk) {
			return taskCommands{}, fmt.Errorf("disk name %q: %w", t.Disk, ErrInvalid)
		}
		if t.Program != "" && !slices.Contains(RacksailBinaries, t.Program) {
			return taskCommands{}, fmt.Errorf("the racksail executable %q: %w", t.Program, ErrInvalid)
		}
		title = "Rebuild the disk " + t.Disk + " of the pool " + t.Pool + " from its parity"
		if slices.Contains(snapraidParityKeywords, t.Disk) {
			title = "Build the " + t.Disk + " of the pool " + t.Pool + " from its data"
		}
		args = []string{snapraidCommand(t.Pool, "fix", "-d", t.Disk)}
		if t.Program != "" {
			args = []string{t.Program, "parity-run", "--lock", t.Pool, "--", "fix", "-d", t.Disk}
		}
	case t.Kind == "repair" && t.Type == PoolParity:
		if t.Program != "" && !slices.Contains(RacksailBinaries, t.Program) {
			return taskCommands{}, fmt.Errorf("the racksail executable %q: %w", t.Program, ErrInvalid)
		}
		title = "Repair the damaged files of the pool " + t.Pool + " from its parity"
		// SnapRAID's own runs fix, then check again; parity-run checks
		// what is left too, and notes what it found for the agent.
		args, post = []string{snapraidCommand(t.Pool, snapraidFixBad...)}, []string{snapraidCommand(t.Pool, snapraidRescrub...)}
		if t.Program != "" {
			args, post = []string{t.Program, "parity-run", "--lock", t.Pool, "--", "repair"}, nil
		}
	default:
		return taskCommands{}, fmt.Errorf("a %s pool has no %s task: %w", t.Type, t.Kind, ErrInvalid)
	}
	return taskCommands{title: title, pre: pre, args: args, post: post}, nil
}

// Unit renders the task's service. A Btrfs pool's tasks act on the
// filesystem at its mount point, so they bind to its mount, without which
// they would act on whatever is there instead. A fix is confined to the
// parity pool's disks, as its sync is.
func (t PoolTask) Unit() (string, []byte, error) {
	cmd, err := t.commands()
	if err != nil {
		return "", nil, err
	}
	name := PoolTaskUnit(t.Pool, t.Kind, t.Disk)
	if t.Type == PoolParity {
		if err := checkMounts(t.Mounts); err != nil {
			return "", nil, err
		}
		for _, m := range t.Missing {
			if err := dataMountPoint(m); err != nil {
				return "", nil, err
			}
			if slices.Contains(t.Mounts, m) {
				return "", nil, fmt.Errorf("mount point %q is both there and missing: %w", m, ErrInvalid)
			}
		}
		exec, read := []string{strings.Join(cmd.args, " ")}, []string{SnapraidConfigPath(t.Pool)}
		if len(cmd.post) > 0 {
			exec = append(exec, strings.Join(cmd.post, " "))
		}
		if t.Kind == "repair" && t.Program != "" {
			// parity-run doesn't repair while one of the pool's disks is
			// rebuilt, as ParityStateDir notes.
			read = append(read, ParityStateDir)
		}
		unit := confinedService(cmd.title, besideOthers, t.Mounts, t.Missing, read, exec...)
		if t.Program != "" {
			unit = append(append(unit, parityRunEnv...), snapraidNotesBinding(t.Pool)...)
		}
		return name, unit, nil
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\n", cmd.title)
	if t.Type == PoolBtrfs {
		mount := DataDisksDir + "/" + t.Pool
		unit := mountUnits([]string{mount})
		fmt.Fprintf(&b, "RequiresMountsFor=%s\nBindsTo=%s\nAfter=%s\n", mount, unit, unit)
	}
	b.WriteString("\n[Service]\nType=oneshot\n")
	if len(cmd.pre) > 0 {
		fmt.Fprintf(&b, "ExecStartPre=%s\n", strings.Join(cmd.pre, " "))
	}
	fmt.Fprintf(&b, "ExecStart=%s\n", strings.Join(cmd.args, " "))
	if len(cmd.post) > 0 {
		fmt.Fprintf(&b, "ExecStartPost=%s\n", strings.Join(cmd.post, " "))
	}
	share := besideOthers
	if t.Kind == "scrub" {
		share = behindOthers
	}
	b.WriteString(string(share))
	return name, b.Bytes(), nil
}

// RemovalDevice is the device the service of a Btrfs pool's removal takes
// out, as Unit wrote it: a link under /dev/disk, or missing.
func RemovalDevice(unit []byte) string {
	for _, line := range strings.Split(string(unit), "\n") {
		rest, ok := strings.CutPrefix(line, "ExecStart=/usr/bin/btrfs device remove -- ")
		if !ok {
			continue
		}
		if f := strings.Fields(rest); len(f) == 2 {
			return f[0]
		}
	}
	return ""
}

var fsUUIDPattern = lazyregexp.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// DegradedRulePath is where the rule that lets a Btrfs pool mount without
// one of its devices goes.
func DegradedRulePath(pool string) string {
	return UdevRulesDir + "/65-racksail-degraded-" + pool + ".rules"
}

// DegradedRule renders the udev rule that marks the devices of a Btrfs
// filesystem ready while one of them is gone. udev's own rule holds every
// device of a filesystem back until all of them are there, and systemd
// waits for a device that is held back, so without this rule a pool that
// lost a disk never mounts, degraded or not. It runs after that rule.
func DegradedRule(pool, uuid string) ([]byte, error) {
	if !snapraidNamePattern.MatchString(pool) {
		return nil, fmt.Errorf("pool name %q: %w", pool, ErrInvalid)
	}
	if !fsUUIDPattern.MatchString(uuid) {
		return nil, fmt.Errorf("filesystem UUID %q: %w", uuid, ErrInvalid)
	}
	return fmt.Appendf(nil, "%s\n# The Btrfs pool %s runs without one of its disks until it is replaced.\n"+
		"SUBSYSTEM==\"block\", ENV{ID_FS_TYPE}==\"btrfs\", ENV{ID_FS_UUID}==\"%s\", ENV{SYSTEMD_READY}=\"1\"\n", GeneratedHeader, pool, uuid), nil
}

func btrfsProfile(p string) bool {
	return slices.Contains([]string{"single", "dup", "raid1", "raid1c3", "raid1c4", "raid10"}, p)
}

// ScrubTimerUnit names the timer of a pool's scrub.
func ScrubTimerUnit(pool string) string { return "racksail-scrub-" + pool + ".timer" }

// ScrubTimer renders the timer that scrubs a pool on schedule.
func ScrubTimer(pool string, s Schedule) ([]byte, error) {
	if !snapraidNamePattern.MatchString(pool) {
		return nil, fmt.Errorf("pool name %q: %w", pool, ErrInvalid)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "[Unit]\nDescription=Scrub the pool %s on schedule\n\n[Timer]\nOnCalendar=%s\nRandomizedDelaySec=30min\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n",
		pool, s.OnCalendar()), nil
}

// FilesystemLabel is the label a pool gives the filesystem it makes on a
// device, short enough for every filesystem it makes: XFS takes 12
// characters.
func FilesystemLabel(seed string) string {
	h := fnvHash(seed)
	return fmt.Sprintf("rs%010x", h&0xffffffffff)
}

func fnvHash(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}
