package unraid

import (
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// What a scan refuses, so nothing is planned that would lose data.
var (
	// ErrNoAssignments says the scan found no disks in the array or the
	// pools.
	ErrNoAssignments = i18n.Define("migration.unraid_no_assignments", http.StatusUnprocessableEntity,
		"The Unraid server's disk assignments can't be read. Read the server over SSH while it runs, or copy /var/local/emhttp/disks.ini to racksail/disks.ini on its flash drive before shutting it down.")
	// ErrEmulatedDisk says a data disk's files are only in the array's
	// parity, which doesn't come over.
	ErrEmulatedDisk = i18n.Define("migration.unraid_emulated_disk", http.StatusConflict,
		"{slot} of the Unraid array is {status}, so its files are only in the old parity, which doesn't come over. Rebuild or replace the disk on the Unraid server, then scan again.")
	// ErrParityDisk says a disk chosen for the new parity is one of the
	// old server's.
	ErrParityDisk = i18n.Define("migration.unraid_parity_disk", http.StatusUnprocessableEntity,
		"The disk {serial} chosen for the new parity is the old server's {slot}. Choose an empty disk: the old disks are left as they are until the new parity checks out.")
)

// arrayName is the array's name in the inventory, which transfers' paths
// start with for files anywhere on its data disks, as Unraid's /mnt/user0
// has them together.
const arrayName = "array"

// maxParity is how many disks SnapRAID's parity takes.
const maxParity = 6

// Options are a migration's choices of the source's own settings.
type Options struct {
	// Copy copies the files off the old disks onto this server's pools,
	// rather than keeping the disks as pools of this server's with the
	// files where they are.
	Copy bool
	// Parity are the serials of this server's disks the array's new
	// parity is built on.
	Parity []string
	// Key says the migration has the key the disks are encrypted with.
	Key bool
	// Network copies the files over the network from the running server,
	// which keeps its disks, so its pools don't come over as pools.
	Network bool
}

// plan is what a scan makes of a server's configuration: the inventory
// and where every item's data is in the source's pools.
type plan struct {
	inv *hooks.ImportInventory
	// places are where each item's data is, by the item's key and the
	// data's name, as a transfer's path: a place and the path below it.
	places map[string]string
	// paths are where each item's data is on the old server, which a copy
	// over the network reads, by the same keys.
	paths map[string]string
	// sizes are the data's sizes when they are known.
	sizes map[string]int64
	// secretEnv are the masked variables of each app, by its item's key.
	secretEnv map[string]map[string]string
	// encrypted are the pools whose disks are encrypted, by item key.
	encrypted map[string]bool
}

func dataKey(item, data string) string { return item + " " + data }

// builder builds the plan.
type builder struct {
	c     *Config
	opts  Options
	p     *plan
	array string
	// pools are the pools in the inventory by their name on the source.
	pools map[string]bool
	// shares are the shares in the inventory by name.
	shares map[string]Share
	users  map[string]bool
}

// buildPlan makes the inventory of a server's configuration.
func buildPlan(c *Config, opts Options) (*plan, error) {
	b := &builder{c: c, opts: opts, pools: map[string]bool{}, shares: map[string]Share{}, users: map[string]bool{}, p: &plan{
		inv:       &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name, Version: lineOrEmpty(c.Version, 64), Hostname: hostnameOrEmpty(c.Hostname)}, Accounts: []hooks.ImportAccount{}},
		places:    map[string]string{},
		paths:     map[string]string{},
		sizes:     map[string]int64{},
		secretEnv: map[string]map[string]string{},
		encrypted: map[string]bool{},
	}}
	if err := b.arrayPool(); err != nil {
		return nil, err
	}
	b.cachePools()
	b.shareUsers()
	b.shareItems()
	b.apps()
	b.vms()
	b.notes()
	return b.p, nil
}

var hostnamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

func hostnameOrEmpty(s string) string {
	if hostnamePattern.MatchString(s) {
		return s
	}
	return ""
}

func lineOrEmpty(s string, max int) string {
	if len(s) > max || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return ""
	}
	return s
}

func (b *builder) warn(item, format string, args ...any) {
	// What the server's files say reaches the message, so it is made one
	// line of text whatever they hold.
	msg := strings.ToValidUTF8(fmt.Sprintf(format, args...), "?")
	msg = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, msg)
	msg = strings.Join(strings.Fields(msg), " ")
	if r := []rune(msg); len(r) > 1000 {
		msg = string(r[:997]) + "..."
	}
	b.p.inv.Warnings = append(b.p.inv.Warnings, hooks.ImportWarning{Item: item, Message: msg})
}

// readableStatus are the states of a disk whose files are on it, as
// emhttp names them.
var readableStatus = []string{"", "DISK_OK", "DISK_NEW"}

// arrayPool describes the array: its data disks, which keep their file
// systems, and the disks the new parity is built on. The old parity disks
// stay out of it, so nothing here writes to them; the old server's parity
// stays whole on them until the new parity checks out.
func (b *builder) arrayPool() error {
	var data, oldParity []Device
	for _, d := range b.c.Array {
		switch d.Kind {
		case "parity":
			oldParity = append(oldParity, d)
		case "data":
			data = append(data, d)
		}
	}
	every := slices.Concat(b.c.Array)
	for _, p := range b.c.Pools {
		every = append(every, p.Devices...)
	}
	for i, serial := range b.opts.Parity {
		if b.opts.Network {
			break
		}
		if j := slices.IndexFunc(every, func(d Device) bool { return strings.EqualFold(d.Serial, serial) || strings.EqualFold(d.ID, serial) }); j >= 0 {
			return ErrParityDisk.New("serial", serial, "slot", every[j].Slot)
		}
		if slices.Contains(b.opts.Parity[:i], serial) {
			return ErrParityDisk.New("serial", serial, "slot", "new parity disk")
		}
	}
	if len(data) == 0 {
		return nil
	}
	b.array = arrayName
	for _, p := range b.c.Pools {
		if p.Name == arrayName {
			b.array = "user0"
		}
	}
	pool := capabilities.PoolItem{Name: b.array, Type: "parity"}
	var largest int64
	encrypted := 0
	for _, d := range data {
		// A running server serves an emulated disk's files from parity,
		// so only moving the disks needs every one of them whole.
		if !slices.Contains(readableStatus, d.Status) && !b.opts.Network {
			return ErrEmulatedDisk.New("slot", d.Slot, "status", statusWords(d.Status))
		}
		if b.opts.Network {
			// The old server reads its own file systems, whichever they are.
			pool.Disks = append(pool.Disks, capabilities.PoolDisk{Slot: d.Slot, Role: "data", Serial: d.Serial})
			continue
		}
		if d.FileSystem == "" {
			b.warn("", "%s of the array (%s) has no file system Racksail reads, XFS, Btrfs or ZFS, so it stays behind with whatever it holds.", d.Slot, d.Serial)
			continue
		}
		if d.SizeBytes <= 0 {
			b.warn("", "%s of the array (%s) has no size in the old server's assignments, so it stays behind.", d.Slot, d.Serial)
			continue
		}
		largest = max(largest, d.SizeBytes)
		if d.Encrypted {
			encrypted++
		}
		pool.Disks = append(pool.Disks, capabilities.PoolDisk{Slot: d.Slot, Role: "data", Serial: d.Serial, SizeBytes: d.SizeBytes, FileSystem: d.FileSystem, Encrypted: d.Encrypted})
	}
	if len(pool.Disks) == 0 {
		b.array = ""
		return nil
	}
	if encrypted == len(pool.Disks) {
		pool.Encrypted = true
		for i := range pool.Disks {
			pool.Disks[i].Encrypted = false
		}
	}
	if b.opts.Network {
		b.pools[b.array] = true
		return nil
	}
	for i, serial := range b.opts.Parity {
		slot := "parity"
		if i > 0 {
			slot = "parity" + strconv.Itoa(i+1)
		}
		// The new disk has to hold as much as the largest data disk,
		// which is what the pool asks of it.
		pool.Disks = append(pool.Disks, capabilities.PoolDisk{Slot: slot, Role: "parity", Serial: serial, SizeBytes: largest})
	}
	key := source.Key(capabilities.ItemPool, b.array)
	b.add(capabilities.ArchiveItem{Type: capabilities.ItemPool, Key: key, Title: "The Unraid array", Pool: &pool})
	b.pools[b.array] = true
	if encrypted > 0 {
		b.p.encrypted[key] = true
		if !b.opts.Key {
			b.warn(key, "The array's disks are encrypted: give the key the old server unlocks them with in the migration's settings before copying.")
		}
	}
	var old []string
	for _, d := range oldParity {
		old = append(old, d.Slot+" ("+d.Serial+")")
	}
	switch {
	case len(b.opts.Parity) == 0 && len(old) > 0:
		b.warn(key, "The array comes over without parity: its data disks are pooled as they are. Choose an empty disk for the new parity in the migration's settings, or add one to the pool once it is writable. The old parity disk %s is left as it is.", strings.Join(old, ", "))
	case len(b.opts.Parity) == 0:
		b.warn(key, "The array had no parity, and comes over without it. Choose an empty disk for SnapRAID parity in the migration's settings, or add one to the pool once it is writable.")
	case len(old) > 0:
		b.warn(key, "The new parity is built on %s once the pool is made writable. The old parity disk %s is left as it is: keep it until the new parity has been built and checked from the pool's page in Storage.", strings.Join(b.opts.Parity, ", "), strings.Join(old, ", "))
	}
	for _, d := range oldParity {
		if !slices.Contains(readableStatus, d.Status) {
			b.warn(key, "The old parity disk %s is %s on the old server; the new parity is built from the data disks, so it isn't needed.", d.Slot, statusWords(d.Status))
		}
	}
	return nil
}

// statusWords says what an emhttp disk status means.
func statusWords(s string) string {
	switch s {
	case "DISK_DSBL", "DISK_DSBL_NEW":
		return "disabled and emulated from parity"
	case "DISK_NP", "DISK_NP_DSBL", "DISK_NP_MISSING":
		return "missing"
	case "DISK_INVALID":
		return "invalid"
	case "DISK_WRONG":
		return "a different disk than the one assigned"
	}
	return strings.ToLower(strings.TrimPrefix(s, "DISK_"))
}

var poolNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// cachePools describes the pools: one file system on their disks.
func (b *builder) cachePools() {
	slots := map[string]bool{}
	for _, d := range b.c.Array {
		slots[d.Slot] = true
	}
	for _, p := range b.c.Pools {
		key := source.Key(capabilities.ItemPool, p.Name)
		switch {
		case !poolNamePattern.MatchString(p.Name) || p.Name == b.array || slots[p.Name]:
			b.warn("", "The pool %s has a name a pool here can't have, so it stays behind with what it holds.", p.Name)
			continue
		case p.FileSystem == "":
			b.warn("", "The pool %s has no file system Racksail reads, XFS, Btrfs or ZFS, so it stays behind with what it holds.", p.Name)
			continue
		}
		item := capabilities.PoolItem{Name: p.Name, Type: p.FileSystem}
		encrypted := 0
		for _, d := range p.Devices {
			if !slices.Contains(readableStatus, d.Status) {
				if !b.opts.Network {
					b.warn(key, "The disk %s of the pool %s is %s on the old server, so the pool comes over without it.", d.Slot, p.Name, statusWords(d.Status))
				}
				continue
			}
			if d.SizeBytes <= 0 || slots[d.Slot] || d.Slot == b.array {
				continue
			}
			if d.Encrypted {
				encrypted++
			}
			item.Disks = append(item.Disks, capabilities.PoolDisk{Slot: d.Slot, Role: "data", Serial: d.Serial, SizeBytes: d.SizeBytes, Encrypted: d.Encrypted})
		}
		if len(item.Disks) == 0 {
			b.warn("", "The pool %s has no disk that can come over, so it stays behind.", p.Name)
			continue
		}
		if encrypted == len(item.Disks) {
			item.Encrypted = true
			for i := range item.Disks {
				item.Disks[i].Encrypted = false
			}
		}
		if b.opts.Network {
			b.pools[p.Name] = true
			continue
		}
		if err := item.Validate(); err != nil {
			b.warn("", "The pool %s can't come over as it is: %v.", p.Name, err)
			continue
		}
		b.add(capabilities.ArchiveItem{Type: capabilities.ItemPool, Key: key, Title: "The pool " + p.Name, Pool: &item})
		b.pools[p.Name] = true
		if encrypted > 0 {
			b.p.encrypted[key] = true
			if !b.opts.Key {
				b.warn(key, "The pool %s is encrypted: give the key the old server unlocks it with in the migration's settings before copying.", p.Name)
			}
		}
	}
}

func (b *builder) add(it capabilities.ArchiveItem) {
	if err := it.Validate(); err != nil {
		b.warn("", "%s can't come over as it is: %v.", it.Title, err)
		for _, d := range it.Data {
			delete(b.p.places, dataKey(it.Key, d.Name))
			delete(b.p.paths, dataKey(it.Key, d.Name))
			delete(b.p.sizes, dataKey(it.Key, d.Name))
		}
		return
	}
	b.p.inv.Items = append(b.p.inv.Items, it)
}

var shareUserPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)

// shareUsers are the users of the server's shares. Their passwords are
// kept as Samba's hashes, which nothing here can sign in with, so they
// come over waiting for new ones.
func (b *builder) shareUsers() {
	for _, u := range b.c.Users {
		if !shareUserPattern.MatchString(u.Name) {
			b.warn("", "The user %s has a name a share user here can't have, so it stays behind.", u.Name)
			continue
		}
		title := u.Name
		if d := lineOrEmpty(u.Description, 200); d != "" {
			title = d
		}
		key := source.Key(capabilities.ItemShareUser, u.Name)
		b.add(capabilities.ArchiveItem{Type: capabilities.ItemShareUser, Key: key, Title: title, ShareUser: &capabilities.ShareUserItem{Username: u.Name}})
		b.users[u.Name] = true
	}
	if len(b.users) > 0 {
		b.warn("", "Share users come over without their passwords, which Unraid keeps only as Samba's hashes: set a password for each on its page in Shares to turn it on.")
	}
}

// placeOf is the place a share's files are in: the pool it is kept on, or
// the array.
func (b *builder) placeOf(s Share) string {
	if (s.UseCache == "only" || s.UseCache == "prefer") && b.pools[s.CachePool] {
		return s.CachePool
	}
	if b.array != "" {
		return b.array
	}
	if b.pools[s.CachePool] {
		return s.CachePool
	}
	return ""
}

var shareNamePattern = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9 _.+-]{0,78}[A-Za-z0-9_.+-])?$`)

// shareItems are the user shares, with who may reach them and how.
func (b *builder) shareItems() {
	for _, s := range b.c.Shares {
		if !shareNamePattern.MatchString(s.Name) {
			b.warn("", "The share %s has a name a share here can't have, so it stays behind.", s.Name)
			continue
		}
		key := source.Key(capabilities.ItemShare, s.Name)
		si := &capabilities.ShareItem{Name: s.Name, TimeMachine: s.TimeMachine}
		if s.Export != "-" && s.Export != "" {
			si.Protocols = append(si.Protocols, "smb")
		}
		if s.NFS {
			si.Protocols = append(si.Protocols, "nfs")
		}
		access := map[string]string{}
		switch s.Security {
		case "private":
			for _, u := range s.ReadList {
				access[u] = "read"
			}
			for _, u := range s.WriteList {
				access[u] = "write"
			}
		case "secure":
			si.Guest = true
			for _, u := range s.WriteList {
				access[u] = "write"
			}
		default:
			si.Guest = true
		}
		for u, a := range access {
			if b.users[u] {
				if si.Users == nil {
					si.Users = map[string]string{}
				}
				si.Users[source.Key(capabilities.ItemShareUser, u)] = a
			}
		}
		it := capabilities.ArchiveItem{Type: capabilities.ItemShare, Key: key, Title: s.Name, Share: si}
		if place := b.placeOf(s); place != "" {
			it.Data = []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}
			b.p.places[dataKey(key, "files")] = place + "/" + s.Name
			// /mnt/user has the share's files on every disk and pool.
			b.p.paths[dataKey(key, "files")] = "/mnt/user/" + s.Name
			if s.UseCache == "yes" && b.pools[s.CachePool] && place != s.CachePool && !b.opts.Network {
				b.warn(key, "New files of the share %s land on the pool %s and the mover moves them to the array: run the mover on the old server before moving the disks, or what is still on %s stays behind.", s.Name, s.CachePool, s.CachePool)
			}
		} else {
			b.warn(key, "The share %s is kept on disks that don't come over, so it comes over empty.", s.Name)
		}
		if s.Name == "system" {
			b.warn(key, "The share system holds Unraid's Docker and libvirt images, which nothing here uses: leave it behind unless it keeps other files.")
		}
		b.add(it)
		if slices.ContainsFunc(b.p.inv.Items, func(x capabilities.ArchiveItem) bool { return x.Key == key }) {
			b.shares[s.Name] = s
		}
	}
}

// resolve finds where a path of the old server is in the source's pools:
// a place and the path below it, as a transfer's path, and the share it is
// in, by name, when it is one's. The array's disks are found by their
// slots, the pools by their names, and /mnt/user, which has them all, by
// the place the share's files are kept in.
func (b *builder) resolve(p string) (place, rest, share string, ok bool) {
	p = path.Clean(p)
	parts := strings.SplitN(strings.TrimPrefix(p, "/mnt/"), "/", 3)
	if !strings.HasPrefix(p, "/mnt/") || len(parts) < 2 || parts[1] == "" {
		return "", "", "", false
	}
	top, shareName := parts[0], parts[1]
	if len(parts) == 3 {
		rest = parts[2]
	}
	if _, isShare := b.shares[shareName]; isShare {
		share = shareName
	}
	switch {
	case top == "user" || top == "user0":
		s, ok := b.shares[shareName]
		if !ok {
			return "", "", "", false
		}
		place = b.placeOf(s)
		if top == "user0" {
			place = b.array
		}
	case dataSlot.MatchString(top) && b.array != "" && slices.ContainsFunc(b.c.Array, func(d Device) bool { return d.Slot == top && d.Kind == "data" }):
		place = top
	case b.pools[top] && top != b.array:
		place = top
	default:
		return "", "", "", false
	}
	if place == "" {
		return "", "", "", false
	}
	return place, path.Join(shareName, rest), share, true
}

var (
	appNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	appNameCleaner = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)
	envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`)
	dataCleaner    = regexp.MustCompile(`[^a-z0-9_-]+`)
	webPortPattern = regexp.MustCompile(`\[PORT:(\d{1,5})\]`)
)

// apps are the containers dockerMan added, from their templates: the
// containers module makes an app of each, with its appdata where it is.
func (b *builder) apps() {
	seen := map[string]bool{}
	for _, t := range b.c.Templates {
		name := strings.Trim(appNameCleaner.ReplaceAllString(t.Name, "-"), "-.")
		if name == "" {
			name = strings.TrimSuffix(strings.TrimPrefix(t.File, "my-"), ".xml")
		}
		key := source.Key(capabilities.ItemApp, strings.ToLower(name))
		if !appNamePattern.MatchString(name) || seen[key] {
			b.warn("", "The container %s from %s can't come over under its name, so it stays behind.", t.Name, t.File)
			continue
		}
		seen[key] = true
		app := &capabilities.AppItem{Name: name, Image: t.Repository}
		it := capabilities.ArchiveItem{Type: capabilities.ItemApp, Key: key, Title: t.Name, App: app}
		switch n := strings.ToLower(t.Network); {
		case n == "" || n == "bridge":
			app.Network = "bridge"
		case n == "host" || n == "none":
			app.Network = n
		case strings.HasPrefix(n, "container:"):
			app.Network = "bridge"
			b.warn(key, "%s runs in the network of the container %s, which apps here don't; it gets the bridge and its own ports instead.", t.Name, strings.TrimPrefix(t.Network, "container:"))
		default:
			app.Network = "bridge"
			b.warn(key, "%s has an address of its own on the old server's network %s. It gets the bridge here; give it a container network with addresses on the LAN on its page if it needs one.", t.Name, t.Network)
		}
		secret := map[string]string{}
		env := map[string]string{}
		dataNames := map[string]bool{}
		for _, c := range t.Configs {
			value := c.value()
			switch strings.ToLower(c.Type) {
			case "port":
				cp, err := strconv.Atoi(strings.TrimSpace(c.Target))
				if err != nil || cp < 1 || cp > 65535 {
					b.warn(key, "The port %q of %s isn't a port, so it is left out.", c.Target, t.Name)
					continue
				}
				hp, err := strconv.Atoi(value)
				if err != nil || hp < 1 || hp > 65535 {
					hp = cp
				}
				proto := "tcp"
				if strings.EqualFold(strings.TrimSpace(c.Mode), "udp") {
					proto = "udp"
				}
				if app.Network == "bridge" && !slices.ContainsFunc(app.Ports, func(p capabilities.AppPort) bool { return int(p.Host) == hp && p.Protocol == proto }) {
					app.Ports = append(app.Ports, capabilities.AppPort{Host: uint16(hp), Container: uint16(cp), Protocol: proto})
				}
			case "path":
				b.appVolume(&it, t, c, value, dataNames)
			case "variable":
				name := strings.TrimSpace(c.Target)
				if !envNamePattern.MatchString(name) || strings.ContainsFunc(value, func(r rune) bool { return r < ' ' && r != '\t' }) {
					b.warn(key, "The variable %q of %s can't be passed to a container, so it is left out.", name, t.Name)
					continue
				}
				if yes(c.Mask) {
					secret[name] = value
					continue
				}
				env[name] = value
			case "device":
				b.warn(key, "%s is given the device %s on the old server. Give it the device, or the GPU for /dev/dri, on its page here.", t.Name, value)
			}
		}
		if len(env) > 0 {
			app.Env = env
		}
		if len(secret) > 0 {
			b.p.secretEnv[key] = secret
		}
		if m := webPortPattern.FindStringSubmatch(t.WebUI); m != nil {
			if port, err := strconv.Atoi(m[1]); err == nil && port > 0 && port <= 65535 {
				app.WebPort = uint16(port)
			}
		}
		if t.Privileged {
			b.warn(key, "%s runs privileged on the old server, with every privilege of the server. It comes over without; turn it on on its page if it needs it.", t.Name)
		}
		if t.ExtraParams != "" {
			b.warn(key, "%s has extra docker run parameters (%s), which don't come over: set what they did on its page.", t.Name, t.ExtraParams)
		}
		b.add(it)
	}
}

// appVolume adds what a template's path mounts: its appdata, which comes
// over as the app's data, or a share, which the app mounts here too.
func (b *builder) appVolume(it *capabilities.ArchiveItem, t Template, c TemplateConfig, host string, names map[string]bool) {
	target := path.Clean(strings.TrimSpace(c.Target))
	if !path.IsAbs(target) || target == "/" {
		b.warn(it.Key, "%s mounts %q, which isn't a path in a container, so it is left out.", t.Name, c.Target)
		return
	}
	ro := strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.Mode)), "ro")
	if host == "" {
		return
	}
	place, rest, share, ok := b.resolve(host)
	if !ok {
		b.warn(it.Key, "%s mounts %s at %s, which doesn't come over: map it to a share or a directory here on its page.", t.Name, host, target)
		return
	}
	appdata := strings.HasPrefix(path.Clean(host)+"/", b.c.AppData+"/") || share == path.Base(b.c.AppData) && rest != share
	if share != "" && rest == share && !appdata {
		it.App.Volumes = append(it.App.Volumes, capabilities.AppVolume{Share: source.Key(capabilities.ItemShare, share), Path: target, ReadOnly: ro})
		return
	}
	if !appdata {
		b.warn(it.Key, "%s mounts %s at %s, part of a share rather than all of it: map it to a share or a directory here on its page.", t.Name, host, target)
		return
	}
	name := strings.Trim(dataCleaner.ReplaceAllString(strings.ToLower(path.Base(target)), "-"), "-")
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = "v-" + name
	}
	if len(name) > 60 {
		name = name[:60]
	}
	base := name
	for i := 2; names[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	names[name] = true
	it.Data = append(it.Data, capabilities.ItemData{Name: name, Type: capabilities.ContentAppData, Format: capabilities.FormatTar})
	it.App.Volumes = append(it.App.Volumes, capabilities.AppVolume{Data: name, Path: target, ReadOnly: ro})
	b.p.places[dataKey(it.Key, name)] = place + "/" + rest
	b.p.paths[dataKey(it.Key, name)] = path.Clean(host)
}

// vmNetwork is how a VM's card reaches the network here: the old server's
// bridges are on the LAN, and libvirt's own networks behind NAT.
func vmNetwork(n string) string {
	switch {
	case strings.HasPrefix(n, "virbr") || strings.HasPrefix(n, "network:") || n == "user":
		return "nat"
	case strings.HasPrefix(n, "br") || strings.HasPrefix(n, "bond") || strings.HasPrefix(n, "eth"):
		return "lan"
	}
	return "isolated"
}

// vms are the VMs libvirt defines, with their disk images: the VMs module
// reads each definition, and its disks come over where they are.
func (b *builder) vms() {
	for _, d := range b.c.Domains {
		key := source.Key(capabilities.ItemVM, strings.ReplaceAll(d.Name, " ", "-"))
		vm := &capabilities.VMItem{Name: d.Name, CPUs: max(d.CPUs, 1), MemoryMB: d.MemoryMB, Firmware: "bios", SecureBoot: d.SecureBoot, TPM: d.TPM, Definition: d.Definition}
		if d.UEFI {
			vm.Firmware = "uefi"
		} else {
			vm.SecureBoot, vm.TPM = false, false
		}
		it := capabilities.ArchiveItem{Type: capabilities.ItemVM, Key: key, Title: d.Name, VM: vm}
		skip := ""
		for i, disk := range d.Disks {
			place, rest, _, ok := b.resolve(disk.File)
			if !ok {
				skip = fmt.Sprintf("its disk %s isn't a file on the array or a pool that comes over", disk.File)
				break
			}
			size := b.c.Sizes[disk.File]
			if size <= 0 {
				skip = fmt.Sprintf("the size of its disk %s isn't known; read the server over SSH, or list it in racksail/vdisks.txt on the flash drive", disk.File)
				break
			}
			name := "disk" + strconv.Itoa(i)
			bus := disk.Bus
			switch bus {
			case "virtio", "sata", "scsi":
			case "ide":
				bus = "sata"
			default:
				bus = ""
			}
			it.Data = append(it.Data, capabilities.ItemData{Name: name, Type: capabilities.ContentVMDisk, Format: capabilities.FormatRaw, SizeBytes: size})
			vm.Disks = append(vm.Disks, capabilities.VMDisk{Data: name, SizeBytes: size, Bus: bus})
			b.p.places[dataKey(key, name)] = place + "/" + rest
			b.p.paths[dataKey(key, name)] = path.Clean(disk.File)
			b.p.sizes[dataKey(key, name)] = size
		}
		if skip == "" && vm.MemoryMB < 1 {
			skip = "its definition gives it no memory"
		}
		if skip != "" {
			for _, data := range it.Data {
				delete(b.p.places, dataKey(key, data.Name))
				delete(b.p.paths, dataKey(key, data.Name))
				delete(b.p.sizes, dataKey(key, data.Name))
			}
			b.warn("", "The VM %s stays behind: %s.", d.Name, skip)
			continue
		}
		for _, n := range d.Networks {
			vm.Networks = append(vm.Networks, vmNetwork(n))
		}
		if len(d.Passthrough) > 0 {
			b.warn(key, "The VM %s is given %s of the old server, which don't come with it: pass this server's devices through on its page.", d.Name, strings.Join(d.Passthrough, ", "))
		}
		if len(d.CDROMs) > 0 {
			b.warn(key, "The VM %s mounts %s, which doesn't come with it: attach an image from this server on its page if it still needs one.", d.Name, strings.Join(d.CDROMs, ", "))
		}
		b.add(it)
	}
}

// notes warns of what the server did that doesn't come over at all.
func (b *builder) notes() {
	for _, p := range b.c.Plugins {
		b.warn("", "The plugin %s doesn't come over: plugins change Unraid itself. Look in the catalog for an app that does what it did.", p)
	}
	if b.c.ACSOverride != "" {
		b.warn("", "The old server overrides PCIe ACS (pcie_acs_override=%s) so devices pass through on their own, which this server doesn't: a VM may get only devices that are in an IOMMU group of their own here.", b.c.ACSOverride)
	}
	if len(b.c.VFIO) > 0 {
		b.warn("", "The old server binds %s to vfio-pci for its VMs. Bind this server's devices from the VMs' pages here.", strings.Join(b.c.VFIO, ", "))
	}
	n := b.c.Network
	if n.Address != "" || n.Bridge != "" {
		addr := "an address from DHCP"
		if !n.DHCP && n.Address != "" {
			addr = n.Address
			if n.Netmask != "" {
				addr += " with the netmask " + n.Netmask
			}
			if n.Gateway != "" {
				addr += " and the gateway " + n.Gateway
			}
		}
		bridge := ""
		if n.Bridge != "" {
			bridge = " on the bridge " + n.Bridge + ", which its containers and VMs had LAN addresses on"
		}
		b.warn("", "The old server's network settings stay behind: it had %s%s. Set this server's in Network.", addr, bridge)
	}
	for _, p := range b.c.Problems {
		b.warn("", "%s, so what it describes stays behind.", p)
	}
}
