package unraid

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Files are what a scan read of an Unraid server: the flash drive's
// config directory, emhttp's view of the disks, the boot loader's
// settings, the VMs' libvirt definitions and the sizes of their disk
// images. Both ways of reaching a server fill them, from the flash drive
// mounted here or live over SSH, and Parse reads them without reaching
// anything, so tests and fuzzing cover it.
type Files struct {
	// Config are the files of config/ on the flash drive, by their path
	// below it, such as ident.cfg or shares/media.cfg.
	Config map[string][]byte
	// Disks is emhttp's disks.ini, which says which disk is in which slot
	// of the array and the pools, by serial number.
	Disks []byte
	// Shares is emhttp's shares.ini, which lists every share the server
	// has with the settings it serves it with, those whose settings were
	// never saved, and so have no file in config/shares, among them.
	Shares []byte
	// Folders are the names of the folders at the top of the old disks,
	// by the place they were listed in: user for /mnt/user over SSH, and
	// with the flash drive here each place of the pools a copy mounted
	// here. Unraid makes every such folder a share, whether its settings
	// were ever saved or not. Loose is what else is there, in no share.
	// Both are nil when nothing was listed.
	Folders map[string][]string
	Loose   map[string][]string
	// Unlisted are the places mounted here whose top wasn't listed, with
	// why, for the plan's warnings.
	Unlisted map[string]string
	// Syslinux is syslinux/syslinux.cfg, whose kernel arguments say
	// whether the server overrides PCIe ACS or binds devices to vfio-pci.
	Syslinux []byte
	// Domains are the VMs' libvirt definitions, by file name.
	Domains map[string][]byte
	// Sizes are the sizes of files the VMs' disks are, by their path on
	// the server.
	Sizes map[string]int64
	// Version is the Unraid version the server runs, when it says.
	Version string
	// Containers are the names of the containers the server's Docker has,
	// which tell the templates of containers it still runs from those
	// dockerMan keeps of removed ones; ContainersKnown says the scan could
	// list them, as only a running server's Docker has them to list.
	Containers      []string
	ContainersKnown bool
}

// Device is a disk in a slot of the array or of a pool.
type Device struct {
	// Slot is its slot's name: parity, parity2, disk1 and on for the
	// array, and a pool's name and the pool's name with a number for the
	// pool's disks, such as cache and cache2.
	Slot string
	// Kind is parity, data or pool.
	Kind   string
	ID     string
	Serial string
	// Status is emhttp's, such as DISK_OK, or DISK_DSBL for a disk the
	// array emulates from parity.
	Status     string
	FileSystem string
	Encrypted  bool
	SizeBytes  int64
}

// Pool is one of the server's pools, such as cache.
type Pool struct {
	Name       string
	FileSystem string
	Profile    string
	Devices    []Device
}

// Share is a user share and its settings.
type Share struct {
	Name    string
	Comment string
	// UseCache is no, yes, only or prefer: kept on the array, written to
	// the primary pool and moved on to the secondary storage, kept on the
	// pool alone, or kept there with what doesn't fit on the secondary.
	UseCache string
	// CachePool is the share's primary pool, and CachePool2 its secondary
	// one, which Unraid 7 keeps what is moved on or doesn't fit on in
	// place of the array, as on a server without one.
	CachePool  string
	CachePool2 string
	// Defaults says no settings of the share were ever saved, so the
	// server serves it with Unraid's defaults, which since 6.10 don't
	// export a share over SMB.
	Defaults bool
	// Export is -, e, eh, et or eth: not over SMB, exported, hidden from
	// the shares a client browses, for Time Machine, or both.
	Export string
	// Hidden says the share was left out of the shares a client browses.
	Hidden bool
	// Security is public, secure or private.
	Security  string
	ReadList  []string
	WriteList []string
	NFS       bool
	// TimeMachine says it is exported for Macs to back up to.
	TimeMachine bool
}

// User is a user of the server's shares.
type User struct {
	Name        string
	UID         int
	Description string
}

// LANNetwork is one of the networks Docker gives containers addresses on
// the LAN with, on one of the server's interfaces, as docker.cfg keeps its
// settings.
type LANNetwork struct {
	Subnet  string
	Gateway string
	Range   string
}

// ShareSettings are the server's settings of every share, from
// config/share.cfg.
type ShareSettings struct {
	// UserShares says user shares are turned on; DiskShares that each disk
	// is shared on its own as well.
	UserShares bool
	DiskShares bool
	// CacheEnabled says shares may keep files on a pool; without it every
	// share's files are on the array.
	CacheEnabled bool
	// NFS says NFS is turned on, without which no share is exported over
	// it whatever its own settings say.
	NFS bool
}

// Network is the server's own network settings, which stay behind.
type Network struct {
	DHCP    bool
	Address string
	Netmask string
	Gateway string
	Bridge  string
	Bonding bool
	DNS     []string
}

// Config is an Unraid server's configuration as a scan reads it.
type Config struct {
	Hostname string
	Version  string
	Array    []Device
	Pools    []Pool
	Shares   []Share
	Users    []User
	Network  Network
	AppData  string
	// Docker and VMs say the services were turned on.
	Docker bool
	VMs    bool
	// LANNetworks are Docker's networks on the LAN, by the interface they
	// are on, such as br0.
	LANNetworks   map[string]LANNetwork
	ShareSettings ShareSettings
	Templates     []Template
	// Containers are the containers Docker has, by name, when
	// ContainersKnown.
	Containers      map[string]bool
	ContainersKnown bool
	Domains         []Domain
	Plugins         []string
	// ACSOverride is the pcie_acs_override the boot loader passes the
	// kernel, and VFIO the devices bound to vfio-pci for passthrough.
	ACSOverride string
	VFIO        []string
	// Problems are files that couldn't be read, for the plan's warnings.
	Problems []string
	// Sizes are the VMs' disk images' sizes, by their path.
	Sizes map[string]int64
	// OnDisks is where the old disks mounted here have the folders the
	// apps mount and the VMs' disk images: the places, with a file's size,
	// by the path below /mnt/user. What the scan couldn't look for isn't
	// in it, and it is nil while no disk is mounted here.
	OnDisks map[string]map[string]int64
	// Folders, Loose and Unlisted are what the scan listed at the top of
	// the old disks, as Files has them, and SharesListed says it read
	// emhttp's list of every share.
	Folders      map[string][]string
	Loose        map[string][]string
	Unlisted     map[string]string
	SharesListed bool
}

// Parse reads what a scan read of a server.
func Parse(f Files) (*Config, error) {
	if len(f.Disks) == 0 {
		return nil, ErrNoAssignments.New()
	}
	f.Config, f.Domains = withoutMacFiles(f.Config), withoutMacFiles(f.Domains)
	c := &Config{Version: f.Version, Sizes: f.Sizes, ContainersKnown: f.ContainersKnown}
	ident := parseCfg(f.Config["ident.cfg"])
	c.Hostname = ident["NAME"]
	c.readDisks(f.Disks, poolNames(f.Config), parseCfg(f.Config["disk.cfg"]))
	if len(c.Array) == 0 && len(c.Pools) == 0 {
		return nil, ErrNoAssignments.New()
	}
	c.ShareSettings = parseShareSettings(parseCfg(f.Config["share.cfg"]))
	// shares.ini is empty while the array is stopped, which says nothing.
	c.Folders, c.Loose, c.Unlisted, c.SharesListed = f.Folders, f.Loose, f.Unlisted, len(parseIni(f.Shares)) > 0
	c.readShares(f.Config, f.Shares, f.Folders)
	c.Users = parseUsers(f.Config["passwd"])
	c.Network = parseNetwork(parseCfg(f.Config["network.cfg"]))
	docker := parseCfg(f.Config["docker.cfg"])
	c.Docker = yes(docker["DOCKER_ENABLED"])
	c.AppData = appDataPath(docker)
	c.LANNetworks = lanNetworks(docker)
	c.VMs = parseCfg(f.Config["domain.cfg"])["SERVICE"] == "enable"
	if c.ContainersKnown {
		c.Containers = map[string]bool{}
		for _, name := range f.Containers {
			c.Containers[name] = true
		}
	}
	for _, name := range sortedKeys(f.Config) {
		switch {
		case isTemplate(name):
			t, err := parseTemplate(f.Config[name])
			if err != nil {
				c.Problems = append(c.Problems, fmt.Sprintf("The template config/%s can't be read: %v", name, err))
				continue
			}
			t.File = path.Base(name)
			t.Raw = f.Config[name]
			c.Templates = append(c.Templates, t)
		case path.Dir(name) == "plugins" && strings.HasSuffix(name, ".plg"):
			c.Plugins = append(c.Plugins, strings.TrimSuffix(path.Base(name), ".plg"))
		}
	}
	for _, name := range sortedKeys(f.Domains) {
		d, err := parseDomain(f.Domains[name])
		if err != nil {
			c.Problems = append(c.Problems, fmt.Sprintf("The VM definition %s can't be read: %v", name, err))
			continue
		}
		c.Domains = append(c.Domains, d)
	}
	c.ACSOverride, c.VFIO = kernelArgs(f.Syslinux)
	if bind := parseCfg(f.Config["vfio-pci.cfg"])["BIND"]; bind != "" {
		for _, dev := range strings.Fields(bind) {
			if !slices.Contains(c.VFIO, dev) {
				c.VFIO = append(c.VFIO, dev)
			}
		}
	}
	return c, nil
}

// withoutMacFiles leaves out what a Mac adds beside the files it writes to
// a drive like the flash drive, such as ._media.cfg beside media.cfg.
func withoutMacFiles(files map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for name, data := range files {
		if !strings.HasPrefix(path.Base(name), "._") {
			out[name] = data
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// templateDir is where dockerMan keeps the templates of the containers
// people added, below config/.
const templateDir = "plugins/dockerMan/templates-user"

// isTemplate says a file of config/ is the template of a container people
// added, which dockerMan names my-<name>.xml.
func isTemplate(name string) bool {
	return path.Dir(name) == templateDir && strings.HasSuffix(name, ".xml") && strings.HasPrefix(path.Base(name), "my-")
}

// appDataPath is where Docker's settings keep the apps' own folders.
func appDataPath(docker map[string]string) string {
	if p := strings.TrimSuffix(docker["DOCKER_APP_CONFIG_PATH"], "/"); p != "" {
		return path.Clean(p)
	}
	return "/mnt/user/appdata"
}

// appDataDir is the apps' folder by where it is below the shares, such as
// appdata for /mnt/user/appdata, or none when it isn't in /mnt.
func appDataDir(appData string) string {
	p := path.Clean(appData)
	top, rest, ok := strings.Cut(strings.TrimPrefix(p, "/mnt/"), "/")
	if !strings.HasPrefix(p, "/mnt/") || !ok || top == "" || rest == "" {
		return ""
	}
	return rest
}

// sizedPaths are what a scan over SSH measures on the server, so the plan
// says what the copies bring: each share that can come over in /mnt/user,
// and the folders of the apps the server still has below the apps' folder
// and the VMs' disk images, apart, as a share may take much longer to
// measure.
func sizedPaths(f Files) (shares, others []string) {
	var out []string
	dir := appDataDir(appDataPath(parseCfg(f.Config["docker.cfg"])))
	settings, _ := shareSettings(f.Config, f.Shares, f.Folders)
	for name := range settings {
		if shareNamePattern.MatchString(name) {
			shares = append(shares, userDir+"/"+name)
		}
	}
	for name, data := range f.Config {
		if !isTemplate(name) {
			continue
		}
		t, err := parseTemplate(data)
		if err != nil || f.ContainersKnown && !slices.Contains(f.Containers, t.Name) {
			continue
		}
		for _, c := range t.Configs {
			p := path.Clean(c.value())
			_, rest, ok := strings.Cut(strings.TrimPrefix(p, "/mnt/"), "/")
			if strings.EqualFold(c.Type, "path") && strings.HasPrefix(p, "/mnt/") && ok && dir != "" && strings.HasPrefix(rest, dir+"/") {
				out = append(out, p)
			}
		}
	}
	for _, data := range f.Domains {
		d, err := parseDomain(data)
		if err != nil {
			continue
		}
		for _, disk := range d.Disks {
			if p := path.Clean(disk.File); strings.HasPrefix(p, "/mnt/") {
				out = append(out, p)
			}
		}
	}
	slices.Sort(shares)
	slices.Sort(out)
	return slices.Compact(shares), slices.Compact(out)
}

// poolNames are the pools config/pools/ defines, by the names of their
// files.
func poolNames(config map[string][]byte) map[string]map[string]string {
	out := map[string]map[string]string{}
	for name, data := range config {
		if path.Dir(name) == "pools" && strings.HasSuffix(name, ".cfg") {
			out[strings.TrimSuffix(path.Base(name), ".cfg")] = parseCfg(data)
		}
	}
	return out
}

var (
	slotNumber = lazyregexp.New(`^(.*?)([0-9]+)$`)
	// paritySlot and dataSlot are the array's slots as emhttp names them.
	paritySlot = lazyregexp.New(`^parity[0-9]*$`)
	dataSlot   = lazyregexp.New(`^disk[0-9]+$`)
)

// readDisks reads emhttp's disks.ini into the array's slots and the
// pools': every section is a slot, with the disk in it by its ID, model
// and serial joined with an underscore. Empty slots are left out. A disk
// the file gives no file system, as one written by hand for a server that
// no longer starts may not, has the one disk.cfg sets for its slot, or its
// pool's file in config/pools, encrypted or not.
func (c *Config) readDisks(data []byte, pools map[string]map[string]string, disks map[string]string) {
	byPool := map[string]*Pool{}
	var order []string
	for _, sec := range parseIni(data) {
		v := sec.Values
		name := sec.Name
		if n := v["name"]; n != "" {
			name = n
		}
		kind := strings.ToLower(v["type"])
		id := strings.TrimSpace(v["id"])
		if id == "" {
			// A disk assigned to the slot but missing has no ID of its
			// own, only the one the array knows it by.
			id = strings.TrimSpace(v["idSb"])
		}
		if id == "" || kind == "flash" {
			continue
		}
		d := Device{Slot: name, ID: id, Serial: serialOf(id), Status: v["status"], SizeBytes: kib(v["size"])}
		d.FileSystem, d.Encrypted = fileSystem(v["fsType"])
		if v["luksState"] != "" && v["luksState"] != "0" {
			d.Encrypted = true
		}
		switch {
		case kind == "parity" || paritySlot.MatchString(name) && kind == "":
			d.Kind = "parity"
			d.FileSystem = ""
			c.Array = append(c.Array, d)
		case kind == "data" || dataSlot.MatchString(name) && kind == "":
			d.Kind = "data"
			if d.FileSystem == "" && v["fsType"] == "" {
				fs, enc := fileSystem(disks["diskFsType."+strings.TrimPrefix(name, "disk")])
				d.FileSystem, d.Encrypted = fs, d.Encrypted || enc
			}
			c.Array = append(c.Array, d)
		case kind == "cache" || kind == "pool":
			d.Kind = "pool"
			pool := poolOf(name, pools)
			p := byPool[pool]
			if p == nil {
				p = &Pool{Name: pool}
				if cfg := pools[pool]; cfg != nil {
					p.FileSystem, _ = fileSystem(cfg["diskFsType"])
					p.Profile = cfg["diskFsProfile"]
				}
				byPool[pool] = p
				order = append(order, pool)
			}
			if p.FileSystem == "" && d.FileSystem != "" {
				p.FileSystem = d.FileSystem
			}
			if cfg := pools[pool]; cfg != nil && v["fsType"] == "" {
				_, enc := fileSystem(cfg["diskFsType"])
				d.Encrypted = d.Encrypted || enc
			}
			p.Devices = append(p.Devices, d)
		}
	}
	for _, name := range order {
		c.Pools = append(c.Pools, *byPool[name])
	}
	sort.SliceStable(c.Array, func(i, j int) bool { return slotOrder(c.Array[i].Slot) < slotOrder(c.Array[j].Slot) })
}

// slotOrder sorts the array's parity slots first, then its data disks by
// number.
func slotOrder(slot string) int {
	n := 0
	if m := slotNumber.FindStringSubmatch(slot); m != nil {
		n, _ = strconv.Atoi(m[2])
	}
	if strings.HasPrefix(slot, "parity") {
		return n
	}
	return 100 + n
}

// poolOf is the pool a slot belongs to: the pool of its name, or of its
// name without the number Unraid adds for a pool's second disk and on.
func poolOf(slot string, pools map[string]map[string]string) string {
	if _, ok := pools[slot]; ok {
		return slot
	}
	if m := slotNumber.FindStringSubmatch(slot); m != nil && m[1] != "" {
		if _, ok := pools[m[1]]; ok {
			return m[1]
		}
		if len(pools) == 0 {
			return m[1]
		}
	}
	return slot
}

// serialOf is a disk's serial number from the ID Unraid knows it by: the
// model, an underscore and the serial.
func serialOf(id string) string {
	if i := strings.LastIndexByte(id, '_'); i >= 0 && i < len(id)-1 {
		return id[i+1:]
	}
	return id
}

// fileSystem reads emhttp's fsType, such as xfs, or luks:btrfs for a file
// system in a LUKS container.
func fileSystem(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	enc := false
	if rest, ok := strings.CutPrefix(s, "luks:"); ok {
		s, enc = rest, true
	}
	switch s {
	case "xfs", "btrfs", "zfs":
		return s, enc
	}
	return "", enc
}

// kib reads a size in kibibytes, as emhttp writes them.
func kib(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 || n > 1<<50 {
		return 0
	}
	return n << 10
}

// parseShareSettings reads config/share.cfg. What it leaves out is as a
// new server has it: user shares on, disks not shared on their own, pools
// allowed, and NFS off until it is turned on in Unraid's NFS settings.
func parseShareSettings(v map[string]string) ShareSettings {
	s := ShareSettings{UserShares: true, CacheEnabled: true}
	if u, ok := v["shareUser"]; ok {
		s.UserShares = strings.HasPrefix(u, "e") || yes(u)
	}
	if d, ok := v["shareDisk"]; ok {
		s.DiskShares = strings.HasPrefix(d, "e") || yes(d)
	}
	if cache, ok := v["shareCacheEnabled"]; ok {
		s.CacheEnabled = yes(cache)
	}
	if nfs, ok := v["shareNFSEnabled"]; ok {
		s.NFS = yes(nfs)
	}
	return s
}

// lanNetworks reads the networks docker.cfg gives containers addresses on
// the LAN with: DOCKER_SUBNET_BR0 for br0, and DOCKER_SUBNET_BR0_20 for its
// VLAN br0.20, with the gateway and range of each.
func lanNetworks(docker map[string]string) map[string]LANNetwork {
	out := map[string]LANNetwork{}
	for key, subnet := range docker {
		iface, ok := strings.CutPrefix(key, "DOCKER_SUBNET_")
		if !ok || subnet == "" || iface == "" {
			continue
		}
		name := strings.ReplaceAll(strings.ToLower(iface), "_", ".")
		out[name] = LANNetwork{Subnet: subnet, Gateway: docker["DOCKER_GATEWAY_"+iface], Range: docker["DOCKER_RANGE_"+iface]}
	}
	return out
}

// iniShareKeys are the settings of shares.ini the scan reads, by the names
// config/shares/<name>.cfg keeps them under.
var iniShareKeys = map[string]string{"comment": "shareComment", "useCache": "shareUseCache", "cachePool": "shareCachePool", "cachePool2": "shareCachePool2"}

// shareSettings are the settings of every share the server has, by name:
// those config/shares/<name>.cfg saved of a share, over those emhttp's
// shares.ini lists of every share, and none of a folder at the top of the
// disks found alone. saved says which shares have a file of their own.
func shareSettings(config map[string][]byte, ini []byte, folders map[string][]string) (settings map[string]map[string]string, saved map[string]bool) {
	settings, saved = map[string]map[string]string{}, map[string]bool{}
	of := func(name string) map[string]string {
		if settings[name] == nil {
			settings[name] = map[string]string{}
		}
		return settings[name]
	}
	for _, sec := range parseIni(ini) {
		name := sec.Name
		if n := sec.Values["name"]; n != "" {
			name = n
		}
		if !folderName(name) {
			continue
		}
		v := of(name)
		for from, to := range iniShareKeys {
			if s, ok := sec.Values[from]; ok {
				v[to] = s
			}
		}
	}
	for _, names := range folders {
		for _, name := range names {
			if folderName(name) {
				of(name)
			}
		}
	}
	for file, data := range config {
		if path.Dir(file) != "shares" || !strings.HasSuffix(file, ".cfg") {
			continue
		}
		name := strings.TrimSuffix(path.Base(file), ".cfg")
		maps.Copy(of(name), parseCfg(data))
		saved[name] = true
	}
	return settings, saved
}

// folderName says a name could be a folder's: neither empty, . nor .., and
// without a slash or a NUL.
func folderName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\x00")
}

// readShares reads every share shareSettings finds, with Unraid's defaults
// for those whose settings were never saved.
func (c *Config) readShares(config map[string][]byte, ini []byte, folders map[string][]string) {
	settings, saved := shareSettings(config, ini, folders)
	for _, name := range sortedKeys(settings) {
		v := settings[name]
		if !saved[name] {
			// Unraid 6.10 and later export a new share neither over SMB
			// nor over NFS.
			v["shareExport"], v["shareSecurity"] = "-", "public"
		}
		s := Share{
			Name: name, Comment: v["shareComment"], Defaults: !saved[name],
			UseCache: strings.ToLower(v["shareUseCache"]), CachePool: v["shareCachePool"], CachePool2: v["shareCachePool2"],
			Export: v["shareExport"], Security: strings.ToLower(v["shareSecurity"]),
			ReadList: splitList(v["shareReadList"]), WriteList: splitList(v["shareWriteList"]),
			NFS: strings.HasPrefix(v["shareExportNFS"], "e"),
		}
		// Unraid exports a share for Time Machine as et, or eth hidden.
		if flags, ok := strings.CutPrefix(s.Export, "e"); ok {
			s.TimeMachine, s.Hidden = strings.Contains(flags, "t"), strings.Contains(flags, "h")
		}
		if s.UseCache == "" || !c.ShareSettings.CacheEnabled {
			// Without pools for shares every share's files are on the
			// array, whatever its own setting says.
			s.UseCache = "no"
		}
		s.NFS = s.NFS && c.ShareSettings.NFS
		if s.CachePool == "" && s.UseCache != "no" {
			s.CachePool = "cache"
		}
		if s.Export == "" {
			s.Export = "-"
		}
		if s.Security == "" {
			s.Security = "public"
		}
		c.Shares = append(c.Shares, s)
	}
}

// parseUsers reads config/passwd, the users people added in Unraid's
// web interface, those from uid 1000 to the one before nobody's.
func parseUsers(data []byte) []User {
	var out []User
	for line := range strings.SplitSeq(string(data), "\n") {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) < 4 {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil || uid < 1000 || uid >= 65534 || f[0] == "" {
			continue
		}
		u := User{Name: f[0], UID: uid}
		if len(f) > 4 {
			u.Description = strings.TrimSpace(f[4])
		}
		out = append(out, u)
	}
	return out
}

// parseNetwork reads config/network.cfg: the first interface's settings,
// which Unraid indexes as [0], or keeps without an index in older
// releases.
func parseNetwork(v map[string]string) Network {
	get := func(key string) string {
		if s, ok := v[key+"[0]"]; ok {
			return s
		}
		return v[key]
	}
	n := Network{DHCP: yes(get("USE_DHCP")), Address: get("IPADDR"), Netmask: get("NETMASK"), Gateway: get("GATEWAY"), Bonding: yes(v["BONDING"])}
	if yes(v["BRIDGING"]) {
		n.Bridge = v["BRNAME"]
		if n.Bridge == "" {
			n.Bridge = "br0"
		}
	}
	for _, key := range []string{"DNS_SERVER1", "DNS_SERVER2", "DNS_SERVER3"} {
		if s := v[key]; s != "" {
			n.DNS = append(n.DNS, s)
		}
	}
	return n
}

var (
	acsArg  = lazyregexp.New(`(?:^|\s)pcie_acs_override=(\S+)`)
	vfioArg = lazyregexp.New(`(?:^|\s)vfio-pci\.ids=(\S+)`)
)

// kernelArgs reads the boot loader's settings for what the kernel is told
// of passthrough: an ACS override and devices bound to vfio-pci.
func kernelArgs(data []byte) (string, []string) {
	acs := ""
	var vfio []string
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), "append") {
			continue
		}
		if m := acsArg.FindStringSubmatch(line); m != nil && acs == "" {
			acs = m[1]
		}
		if m := vfioArg.FindStringSubmatch(line); m != nil {
			for _, id := range splitList(m[1]) {
				if !slices.Contains(vfio, id) {
					vfio = append(vfio, id)
				}
			}
		}
	}
	return acs, vfio
}

// newDecoder reads XML from Unraid's files, which declare UTF-8 or
// nothing.
func newDecoder(data []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.CharsetReader = func(charset string, r io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "utf-8", "us-ascii", "iso-8859-1":
			return r, nil
		}
		return nil, fmt.Errorf("the character set %s isn't supported", charset)
	}
	return dec
}
