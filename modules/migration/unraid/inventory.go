package unraid

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
		"The Unraid server's disk assignments can't be read. Read the server over SSH while it runs, or copy /var/local/emhttp/disks.ini to racksail/disks.ini on its flash drive before shutting it down; for a server that no longer starts, write that file by hand, as the guide to migrating from Unraid shows.")
	// ErrEmulatedDisk says a data disk's files are only in the array's
	// parity, which doesn't come over.
	ErrEmulatedDisk = i18n.Define("migration.unraid_emulated_disk", http.StatusConflict,
		"{slot} of the Unraid array is {status, select, disabled {disabled and emulated from parity} missing {missing} invalid {invalid} wrong {a different disk than the one assigned} other {in the state {state}}}, so its files are only in the old parity, which doesn't come over. Rebuild or replace the disk on the Unraid server, then scan again.")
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
	// within are the places of the array's disks, by their slots, and the
	// array's own place, whose files are theirs.
	within map[string]string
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
	// slots are the array's data disks that come over, by slot.
	slots map[string]bool
	// inShare names what of the apps and VMs is in each share, by its
	// name, found there by the share's path rather than a disk's.
	inShare map[string][]string
	// shareKeys are the keys of the shares' items, by the shares' names.
	shareKeys map[string]string
}

// buildPlan makes the inventory of a server's configuration.
func buildPlan(c *Config, opts Options) (*plan, error) {
	b := &builder{c: c, opts: opts, pools: map[string]bool{}, shares: map[string]Share{}, users: map[string]bool{}, slots: map[string]bool{}, inShare: map[string][]string{}, shareKeys: map[string]string{}, p: &plan{
		inv:       &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name, Version: lineOrEmpty(c.Version, 64), Hostname: hostnameOrEmpty(c.Hostname)}, Accounts: []hooks.ImportAccount{}},
		places:    map[string]string{},
		paths:     map[string]string{},
		sizes:     map[string]int64{},
		secretEnv: map[string]map[string]string{},
		encrypted: map[string]bool{},
		within:    map[string]string{},
	}}
	if err := b.arrayPool(); err != nil {
		return nil, err
	}
	for slot := range b.slots {
		b.p.within[slot] = b.array
	}
	b.cachePools()
	b.shareUsers()
	b.shareItems()
	b.apps()
	b.vms()
	b.shareSizes()
	b.splitShares()
	b.notes()
	b.settle()
	return b.p, nil
}

// settle makes the warnings about items that didn't come over, such as a
// pool none of whose disks can, warnings about the server, so each names
// an item of the inventory or none.
func (b *builder) settle() {
	in := map[string]bool{}
	for _, it := range b.p.inv.Items {
		in[it.Key] = true
	}
	for i := range b.p.inv.Warnings {
		if w := &b.p.inv.Warnings[i]; w.Item != "" && !in[w.Item] {
			w.Item = ""
		}
	}
}

// maxKey is how long an item's key is at most, in bytes.
const maxKey = 255

// keyOf is the key of an item called name: the name as it is, but for its
// spaces and control characters, which keys don't have, made dashes, and
// cut short past the longest key with a hash of the whole name, so long
// names that start alike still differ.
func keyOf(t capabilities.ItemType, name string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(name, "?"))
	key := source.Key(t, strings.Join(strings.Fields(clean), "-"))
	if len(key) <= maxKey {
		return key
	}
	sum := sha256.Sum256([]byte(name))
	return cutKey(key, maxKey-9) + "-" + hex.EncodeToString(sum[:4])
}

// cutKey cuts a key to n bytes at most, where a character starts.
func cutKey(key string, n int) string {
	if len(key) <= n {
		return key
	}
	for n > 0 && !utf8.RuneStart(key[n]) {
		n--
	}
	return key[:n]
}

// numbered is a key with a number after it, within the longest key.
func numbered(key string, i int) string {
	suffix := "-" + strconv.Itoa(i)
	return cutKey(key, maxKey-len(suffix)) + suffix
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
		// Only disks that stay take a new parity.
		if b.opts.Network || b.opts.Copy {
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
			return ErrEmulatedDisk.New("slot", d.Slot, "status", statusCode(d.Status), "state", d.Status)
		}
		if b.opts.Network {
			// The old server reads its own file systems, whichever they are.
			pool.Disks = append(pool.Disks, capabilities.PoolDisk{Slot: d.Slot, Role: "data", Serial: d.Serial})
			b.slots[d.Slot] = true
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
		b.slots[d.Slot] = true
	}
	if len(pool.Disks) == 0 {
		b.array = ""
		b.slots = map[string]bool{}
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
	parity := b.opts.Parity
	if b.opts.Copy {
		// Copied off, the disks are let go when the migration finishes,
		// and the copies are on this server's own pools.
		parity, oldParity = nil, nil
		if len(b.opts.Parity) > 0 {
			b.warn("", "The disks chosen for the new parity aren't used: the files are copied onto this server's pools, and the old disks are let go when the migration finishes.")
		}
	}
	for i, serial := range parity {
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
	case b.opts.Copy:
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

// statusCode names an emhttp disk status for the messages that say it in
// words: disabled, missing, invalid, wrong or other.
func statusCode(s string) string {
	switch s {
	case "DISK_DSBL", "DISK_DSBL_NEW":
		return "disabled"
	case "DISK_NP", "DISK_NP_DSBL", "DISK_NP_MISSING":
		return "missing"
	case "DISK_INVALID":
		return "invalid"
	case "DISK_WRONG":
		return "wrong"
	}
	return "other"
}

// statusWords says what an emhttp disk status means, as the plan's
// warnings say it.
func statusWords(s string) string {
	switch statusCode(s) {
	case "disabled":
		return "disabled and emulated from parity"
	case "missing":
		return "missing"
	case "invalid":
		return "invalid"
	case "wrong":
		return "a different disk than the one assigned"
	}
	return "in the state " + s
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
		if b.users[u.Name] {
			b.warn("", "The old server's config/passwd has the user %s twice; the first comes over.", u.Name)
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
// the array. A share kept on a pool alone has none when its pool doesn't
// come over. Over SSH the server serves a share from all its disks and
// pools at once, so it is always somewhere, if only in /mnt/user.
func (b *builder) placeOf(s Share) string {
	switch {
	case (s.UseCache == "only" || s.UseCache == "prefer") && b.pools[s.CachePool]:
		return s.CachePool
	case s.UseCache == "only" && !b.opts.Network:
		return ""
	case b.array != "":
		return b.array
	case b.pools[s.CachePool]:
		return s.CachePool
	case b.opts.Network:
		return "user"
	}
	return ""
}

var shareNamePattern = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9 _.+-]{0,78}[A-Za-z0-9_.+-])?$`)

// shareItems are the user shares, with who may reach them and how.
func (b *builder) shareItems() {
	// A share whose name can be its key keeps it; the others, with spaces
	// in their names, take theirs after them.
	taken := map[string]bool{}
	for _, s := range b.c.Shares {
		if key := source.Key(capabilities.ItemShare, s.Name); keyOf(capabilities.ItemShare, s.Name) == key {
			taken[key] = true
		}
	}
	for _, s := range b.c.Shares {
		if !shareNamePattern.MatchString(s.Name) {
			b.warn("", "The share %s has a name a share here can't have, so it stays behind.", s.Name)
			continue
		}
		key := source.Key(capabilities.ItemShare, s.Name)
		if base := keyOf(capabilities.ItemShare, s.Name); base != key {
			key = base
			for i := 2; taken[key]; i++ {
				key = numbered(base, i)
			}
			taken[key] = true
		}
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
		place := b.placeOf(s)
		// Moved, a share's files on a pool that stays behind stay with it.
		poolGone := !b.opts.Network && s.UseCache != "no" && !b.pools[s.CachePool]
		switch {
		case place == "" && poolGone:
			b.warn(key, "The share %s is kept on the pool %s, which doesn't come over, so it comes over empty.", s.Name, s.CachePool)
		case place == "":
			b.warn(key, "The share %s is kept on disks that don't come over, so it comes over empty.", s.Name)
		case poolGone && s.UseCache == "prefer":
			b.warn(key, "The share %s is kept on the pool %s, which doesn't come over: only what didn't fit there, on the array, comes over with it.", s.Name, s.CachePool)
		case poolGone:
			b.warn(key, "New files of the share %s land on the pool %s, which doesn't come over: run the mover on the old server before moving the disks, or what is still on the pool stays behind.", s.Name, s.CachePool)
		}
		if place != "" {
			k := dataKey(key, "files")
			it.Data = []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}
			b.p.places[k] = place + "/" + s.Name
			// /mnt/user has the share's files on every disk and pool.
			b.p.paths[k] = "/mnt/user/" + s.Name
			if n, ok := b.c.Sizes[b.p.paths[k]]; ok {
				b.p.sizes[k] = n
			}
		}
		b.shareWarnings(key, s, si)
		b.add(it)
		if slices.ContainsFunc(b.p.inv.Items, func(x capabilities.ArchiveItem) bool { return x.Key == key }) {
			b.shares[s.Name] = s
			b.shareKeys[s.Name] = key
		}
	}
}

// shareWarnings warns of what a share did on the old server that it does
// otherwise here.
func (b *builder) shareWarnings(key string, s Share, si *capabilities.ShareItem) {
	smb := slices.Contains(si.Protocols, "smb")
	if s.Name == "system" {
		b.warn(key, "The share system holds Unraid's Docker and libvirt images, which nothing here uses: leave it behind unless it keeps other files.")
	}
	if s.NFS {
		b.warn(key, "The share %s was exported over NFS, which names the machines it lets in by their addresses: it is reached over SMB here until you turn NFS on on its page, naming this network's machines.", s.Name)
	}
	if s.Security == "public" && smb {
		b.warn(key, "Guests could change the files of the share %s on the old server; here they only read them, until you give its users write access or let guests write on its page.", s.Name)
	}
	if s.Hidden {
		b.warn(key, "The share %s was hidden from the shares people browse; here it is shown, until you hide it on its page.", s.Name)
	}
	switch {
	case !s.TimeMachine:
	case si.Guest:
		b.warn(key, "Macs backed up to the share %s with Time Machine, which a share guests reach can't take here: turn guests off on its page and Time Machine on.", s.Name)
	case !b.opts.Copy && !b.opts.Network:
		b.warn(key, "Macs backed up to the share %s with Time Machine. Taken in place, it is read-only until its pool is made writable, and a share Macs back up to can't be: turn Time Machine on on its page once read-only is off.", s.Name)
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
	case dataSlot.MatchString(top) && b.array != "" && b.slots[top]:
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
	// itemNetworkPattern is a network's name as an app item names it.
	itemNetworkPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

// serverPorts are ports this server's own services may listen on: SSH,
// mail, DNS, the web, the panel's and the cluster's.
var serverPorts = []int{22, 25, 53, 80, 110, 143, 443, 465, 587, 993, 995, 4190, 8443, 8444, 8446}

// apps are the containers dockerMan added, from their templates, which
// travel with them: the containers module makes each app of its template,
// with its appdata where it is. The plan warns of what a template asks for
// that apps here do otherwise, or not at all.
func (b *builder) apps() {
	taken := map[string]string{}
	seen := map[string]bool{}
	shared := map[string][]string{}
	var stale []string
	published := false
	for _, t := range b.c.Templates {
		if b.c.ContainersKnown && !b.c.Containers[t.Name] {
			stale = append(stale, t.Name)
			continue
		}
		name := strings.Trim(appNameCleaner.ReplaceAllString(t.Name, "-"), "-.")
		if name == "" {
			name = strings.TrimSuffix(strings.TrimPrefix(t.File, "my-"), ".xml")
		}
		if !appNamePattern.MatchString(name) {
			b.warn("", "The container %s from %s can't come over under its name, so it stays behind.", t.Name, t.File)
			continue
		}
		// Apps here are called by their names in lower case, so two
		// templates' names may make one.
		here := capabilities.ContainerAppName(name)
		if other, clash := taken[here]; clash {
			base := here
			for i := 2; taken[here] != ""; i++ {
				suffix := "-" + strconv.Itoa(i)
				here = strings.Trim(base[:min(len(base), 40-len(suffix))], "-") + suffix
			}
			b.warn("", "%s and %s would both be called %s here, so %s comes over as %s.", other, t.Name, base, t.Name, here)
			name = here
		}
		key := source.Key(capabilities.ItemApp, strings.ToLower(name))
		if seen[key] {
			b.warn("", "The container %s from %s can't come over under its name, so it stays behind.", t.Name, t.File)
			continue
		}
		seen[key], taken[here] = true, t.Name
		app := &capabilities.AppItem{Name: name, Image: t.Repository}
		it := capabilities.ArchiveItem{Type: capabilities.ItemApp, Key: key, Title: t.Name, App: app}
		if tmpl, ok := carriedTemplate(t.Raw); ok {
			app.Template = tmpl
		} else {
			b.warn(key, "The template of %s can't be read whole, so %s comes over with its image, ports, paths and variables alone.", t.Name, t.Name)
		}
		// mapped says its ports are mapped on this server: on the bridge,
		// or on a bridge network of its own.
		mapped := true
		switch n := strings.ToLower(t.Network); {
		case n == "" || n == "bridge":
			app.Network = "bridge"
		case n == "host":
			app.Network, mapped = "host", false
			b.warn(key, "%s uses the old server's own network, with every address and port of the server, and comes over the same way here, with that risk accepted for it.", t.Name)
		case n == "none":
			app.Network, mapped = "none", false
		case strings.HasPrefix(n, "container:"):
			app.Network, mapped = "bridge", false
			b.warn(key, "%s runs in the network of the container %s, which an app here can't: it comes over stopped and reached by no port, until you give it a network of its own on its page.", t.Name, strings.TrimPrefix(t.Network, "container:"))
		case capabilities.UnraidVPNNetwork.MatchString(n):
			// Its traffic went out through the old server's tunnel; on the
			// bridge here it would leave through this server's own
			// connection, unseen.
			app.Network, mapped = "bridge", false
			b.warn(key, "%s sends its traffic through the old server's WireGuard tunnel %s, which doesn't come over: it comes over stopped and reached by no port, rather than sending that traffic out through this server's own connection. Start it on its page if it may, or run it in a stack behind a VPN container instead.", t.Name, t.Network)
		case capabilities.UnraidLANNetwork.MatchString(n):
			app.Network, mapped = t.Network, false
			b.warn(key, "%s", b.lanWords(t))
		default:
			app.Network = "bridge"
			if itemNetworkPattern.MatchString(t.Network) {
				app.Network = t.Network
			}
			shared[t.Network] = append(shared[t.Network], t.Name)
		}
		secret := map[string]string{}
		env := map[string]string{}
		dataNames := map[string]bool{}
		var ownPorts []string
		var devices []string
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
				if !mapped || slices.ContainsFunc(app.Ports, func(p capabilities.AppPort) bool { return int(p.Host) == hp && p.Protocol == proto }) {
					continue
				}
				app.Ports = append(app.Ports, capabilities.AppPort{Host: uint16(hp), Container: uint16(cp), Protocol: proto})
				if slices.Contains(serverPorts, hp) {
					ownPorts = append(ownPorts, strconv.Itoa(hp)+"/"+proto)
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
				if host, _, _ := strings.Cut(value, ":"); host != "" && host != "/dev/dri" && !strings.HasPrefix(host, "/dev/dri/") {
					devices = append(devices, host)
				}
			}
		}
		published = published || len(app.Ports) > 0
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
		if len(ownPorts) > 0 {
			b.warn(key, "%s publishes %s, which this server's own services may listen on: if it doesn't start, give it another port on its page.", t.Name, joinWords(ownPorts))
		}
		params := parseExtraParams(t.ExtraParams)
		devices = append(devices, params.devices...)
		if len(devices) > 0 {
			b.warn(key, "%s is given the old server's device %s, and gets this server's device of that name where apps here may have it: check it on its page.", t.Name, joinWords(devices))
		}
		var risky []string
		for _, c := range params.caps {
			if slices.Contains(capabilities.RiskyCapabilities, c) && !slices.Contains(risky, c) {
				risky = append(risky, c)
			}
		}
		switch {
		case t.Privileged || params.privileged:
			b.warn(key, "%s runs privileged on the old server, with every privilege of the server, and comes over privileged, with that risk accepted for it.", t.Name)
		case len(risky) > 0:
			b.warn(key, "%s has the capability %s on the old server, which gives it much of the server, and comes over with it, with that risk accepted for it.", t.Name, joinWords(risky))
		}
		if params.nvidia || env["NVIDIA_VISIBLE_DEVICES"] != "" {
			b.warn(key, "%s is given an NVIDIA GPU on the old server, which apps here aren't: GPUs here are Intel's and AMD's, through /dev/dri.", t.Name)
		}
		switch {
		case !params.ok:
			b.warn(key, "The extra parameters of %s (%s) can't be read, so they are left out: set what they did on its page.", t.Name, t.ExtraParams)
		case len(params.leftOut) > 0:
			b.warn(key, "%s of the extra parameters of %s doesn't come over: set what it did on its page if it still needs it.", joinWords(params.leftOut), t.Name)
		}
		b.add(it)
	}
	if published {
		b.warn("", "Apps' ports are published for this server alone at first, where the old server published them on its network: open the ports others reach on each app's page.")
	}
	for _, network := range sortedKeys(shared) {
		apps := shared[network]
		if len(apps) == 1 {
			b.warn("", "%s was on the old server's own network %s: a bridge network of that name is made for it here, on which it is reached by its old name.", apps[0], network)
			continue
		}
		b.warn("", "%s were on the old server's own network %s: a bridge network of that name is made for them here, on which they reach each other by their old names.", joinWords(apps), network)
	}
	switch {
	case len(stale) > 0:
		b.warn("", "The templates of %s are of containers the old server no longer has, kept among its previous apps, so they stay behind.", joinWords(stale))
	case !b.c.ContainersKnown && len(b.c.Templates) > 0 && b.opts.Network:
		b.warn("", "Docker isn't running on the old server, so which templates are of containers it still has can't be told: templates of containers removed from it come over too, so leave those out.")
	case !b.c.ContainersKnown && len(b.c.Templates) > 0:
		b.warn("", "The flash drive keeps the templates of containers removed from the old server as well, among its previous apps, and they come over too: leave out those it no longer ran, or list the containers it has in racksail/containers.txt on the flash drive, as the guide to migrating from Unraid shows, and scan again.")
	}
	if !b.c.Docker && len(b.c.Templates) > 0 {
		b.warn("", "Docker was turned off on the old server, so its containers weren't running there; here they start like the others, so leave out those you don't want running.")
	}
}

// lanWords says how an app with an address of its own on the old server's
// LAN gets one here.
func (b *builder) lanWords(t Template) string {
	addr := "an address of its own"
	if t.MyIP != "" {
		addr = "its own address " + t.MyIP
	}
	network := "a macvlan network on this server's LAN interface"
	if n, ok := b.c.LANNetworks[strings.ToLower(t.Network)]; ok {
		network += " with the subnet " + n.Subnet
		if n.Gateway != "" {
			network += " and the gateway " + n.Gateway
		}
	}
	return fmt.Sprintf("%s has %s on the old server's network %s. Make a container network with addresses on the LAN in Containers before the import, %s, and it joins it at that address; without one it comes over stopped and reached by no port, until you put it on one.", t.Name, addr, t.Network, network)
}

// extraParams is what the plan makes of a template's extra docker run
// parameters, which the containers module reads from the template itself.
type extraParams struct {
	// ok says they could be read; leftOut are the flags apps here have no
	// setting for.
	ok      bool
	leftOut []string
	caps    []string
	devices []string
	// privileged and nvidia say it runs privileged, and with an NVIDIA
	// GPU.
	privileged bool
	nvidia     bool
}

// parseExtraParams reads a template's extra parameters as the containers
// module does, which splits them and keeps or leaves out each flag as
// capabilities.DockerRunFlags says.
func parseExtraParams(params string) extraParams {
	words, err := capabilities.ShellWords(params)
	out := extraParams{ok: err == nil}
	for i := 0; out.ok && i < len(words); i++ {
		flag := words[i]
		name, value, hasValue := strings.Cut(flag, "=")
		next := func() string {
			if hasValue {
				return value
			}
			if i+1 < len(words) {
				i++
				return words[i]
			}
			return ""
		}
		f, known := capabilities.DockerRunFlags[name]
		switch {
		case !strings.HasPrefix(flag, "-"):
			out.leftOut = append(out.leftOut, flag)
		case name == "--cap-add":
			out.caps = append(out.caps, strings.TrimPrefix(strings.ToUpper(next()), "CAP_"))
		case name == "--device":
			if host, _, _ := strings.Cut(next(), ":"); host != "" && host != "/dev/dri" && !strings.HasPrefix(host, "/dev/dri/") {
				out.devices = append(out.devices, host)
			}
		case name == "--privileged":
			out.privileged = true
		case name == "--gpus":
			next()
			out.nvidia = true
		case name == "--runtime":
			if v := next(); v == "nvidia" {
				out.nvidia = true
			} else {
				out.leftOut = append(out.leftOut, name+" "+v)
			}
		case known && f.Kept:
			if f.Value {
				next()
			}
		case known && f.Value:
			out.leftOut = append(out.leftOut, name+" "+next())
		default:
			out.leftOut = append(out.leftOut, name)
		}
	}
	return out
}

// joinWords joins a list as a sentence names it: a, b and c.
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// hostFiles are the server's files any app may mount read-only, as many
// images expect the server's time zone that way, which this server has
// too.
var hostFiles = []string{"/etc/localtime", "/etc/timezone"}

// engineSockets are where the old server's Docker was reached.
var engineSockets = []string{"/var/run/docker.sock", "/run/docker.sock"}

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
	switch clean := path.Clean(host); {
	case slices.Contains(hostFiles, clean) && ro:
		return
	case slices.Contains(engineSockets, clean):
		if target == "/var/run/docker.sock" {
			b.warn(it.Key, "%s controls the old server's Docker through its socket, and comes over controlling this server's container engine, with every container and the server through them, with that risk accepted for it.", t.Name)
		} else {
			b.warn(it.Key, "%s mounts the old server's Docker socket at %s, which apps here get at /var/run/docker.sock alone, so it is left out: give it the engine's socket on its page if it needs it.", t.Name, target)
		}
		return
	}
	place, rest, share, ok := b.resolve(host)
	if !ok {
		b.warn(it.Key, "%s mounts %s at %s, which doesn't come over: map it to a share or a directory here on its page.", t.Name, host, target)
		return
	}
	// An app's own data is a folder below the apps' folder, in whichever
	// of /mnt's views the template names it; the apps' folder itself, as
	// a backup app mounts it, is the share the other apps' data is in.
	dir := appDataDir(b.c.AppData)
	appdata := dir != "" && strings.HasPrefix(rest, dir+"/")
	if share != "" && rest == share && !appdata {
		it.App.Volumes = append(it.App.Volumes, capabilities.AppVolume{Share: b.shareKeys[share], Path: target, ReadOnly: ro})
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
	k := dataKey(it.Key, name)
	size, sized := b.c.Sizes[path.Clean(host)]
	it.Data = append(it.Data, capabilities.ItemData{Name: name, Type: capabilities.ContentAppData, Format: capabilities.FormatTar, SizeBytes: size})
	it.App.Volumes = append(it.App.Volumes, capabilities.AppVolume{Data: name, Path: target, ReadOnly: ro})
	b.p.places[k] = place + "/" + rest
	b.p.paths[k] = path.Clean(host)
	if sized {
		b.p.sizes[k] = size
	}
	if strings.HasPrefix(path.Clean(host), "/mnt/user/") {
		b.inShare[share] = append(b.inShare[share], "the appdata of "+t.Name)
	}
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

// placed finds which of the old disks or pools that come over holds a
// file named by its share's path, as people list the VMs' disks of each
// with du -ab /mnt/*/domains: Unraid keeps a file on one of them,
// whichever its share prefers.
func (b *builder) placed(p string) (string, int64, bool) {
	rest, ok := strings.CutPrefix(path.Clean(p), "/mnt/user/")
	if !ok {
		if rest, ok = strings.CutPrefix(path.Clean(p), "/mnt/user0/"); !ok {
			return "", 0, false
		}
	}
	var places []string
	for _, d := range b.c.Array {
		if b.slots[d.Slot] {
			places = append(places, d.Slot)
		}
	}
	for _, pool := range b.c.Pools {
		if b.pools[pool.Name] && pool.Name != b.array {
			places = append(places, pool.Name)
		}
	}
	for _, place := range places {
		if n := b.c.Sizes["/mnt/"+place+"/"+rest]; n > 0 {
			return place, n, true
		}
	}
	return "", 0, false
}

// vms are the VMs libvirt defines, with their disk images: the VMs module
// reads each definition, and its disks come over where they are.
func (b *builder) vms() {
	seen := map[string]bool{}
	for _, d := range b.c.Domains {
		base := keyOf(capabilities.ItemVM, d.Name)
		key := base
		for i := 2; seen[strings.ToLower(key)]; i++ {
			key = numbered(base, i)
		}
		seen[strings.ToLower(key)] = true
		def, passworded, readable := carriedDefinition([]byte(d.Definition))
		vm := &capabilities.VMItem{Name: d.Name, CPUs: max(d.CPUs, 1), MemoryMB: d.MemoryMB, Firmware: "bios", SecureBoot: d.SecureBoot, TPM: d.TPM, Definition: def}
		if d.UEFI {
			vm.Firmware = "uefi"
		} else {
			vm.SecureBoot, vm.TPM = false, false
		}
		it := capabilities.ArchiveItem{Type: capabilities.ItemVM, Key: key, Title: d.Name, VM: vm}
		skip := ""
		var shares []string
		for i, disk := range d.Disks {
			place, rest, share, ok := b.resolve(disk.File)
			if !ok {
				skip = fmt.Sprintf("its disk %s isn't a file on the array or a pool that comes over", disk.File)
				break
			}
			size := b.c.Sizes[path.Clean(disk.File)]
			if exact, n, found := b.placed(disk.File); found {
				place, size = exact, n
			} else if strings.HasPrefix(path.Clean(disk.File), "/mnt/user/") {
				shares = append(shares, share)
			}
			switch {
			case size > 0:
			case b.opts.Network:
				skip = fmt.Sprintf("its disk %s couldn't be measured on the old server; start the array if it is stopped and check the file is there, then scan again", disk.File)
			default:
				skip = fmt.Sprintf("the size of its disk %s isn't known; read the server over SSH, or list it in racksail/vdisks.txt on the flash drive", disk.File)
			}
			if skip != "" {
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
		for _, share := range shares {
			if !slices.Contains(b.inShare[share], "the disks of the VM "+d.Name) {
				b.inShare[share] = append(b.inShare[share], "the disks of the VM "+d.Name)
			}
		}
		for _, n := range d.Networks {
			vm.Networks = append(vm.Networks, vmNetwork(n))
		}
		if !readable {
			b.warn(key, "The definition of the VM %s can't be read whole, so it comes over with its CPUs, memory, firmware, disks and networks alone.", d.Name)
		}
		if passworded {
			b.warn(key, "The password of the VM %s's graphical console stays behind with the old server.", d.Name)
		}
		switch {
		case vm.TPM:
			b.warn(key, "The VM %s comes over with a new TPM and new UEFI settings, as the old server keeps their state in its libvirt image. A disk BitLocker encrypts asks for its recovery key when it first starts here, so have the key at hand, and a system that boots from a UEFI entry of its own rather than the default one needs that entry made again.", d.Name)
		case vm.Firmware == "uefi":
			b.warn(key, "The VM %s comes over with new UEFI settings, as the old server keeps them in its libvirt image: a system that boots from a UEFI entry of its own rather than the default one needs that entry made again.", d.Name)
		}
		switch len(d.Passthrough) {
		case 0:
		case 1:
			b.warn(key, "The VM %s is given the old server's %s, which doesn't come with it: pass this server's devices through on its page.", d.Name, d.Passthrough[0])
		default:
			b.warn(key, "The VM %s is given the old server's %s, which don't come with it: pass this server's devices through on its page.", d.Name, joinWords(d.Passthrough))
		}
		if len(d.CDROMs) > 0 {
			b.warn(key, "The VM %s mounts %s, which doesn't come with it: attach an image from this server on its page if it still needs one.", d.Name, strings.Join(d.CDROMs, ", "))
		}
		b.add(it)
	}
}

// splitShares warns of the shares whose files may be on the array and a
// pool both, of which only one place's come over when the disks move.
func (b *builder) splitShares() {
	if b.opts.Network || b.array == "" {
		return
	}
	for _, s := range b.c.Shares {
		if _, ok := b.shares[s.Name]; !ok || !b.pools[s.CachePool] {
			continue
		}
		var msg string
		switch s.UseCache {
		case "yes":
			msg = fmt.Sprintf("New files of the share %s land on the pool %s and the mover moves them to the array: run the mover on the old server before moving the disks, or what is still on %s stays behind.", s.Name, s.CachePool, s.CachePool)
		case "prefer":
			msg = fmt.Sprintf("The share %s is kept on the pool %s, and files that didn't fit there are on the array: run the mover on the old server before moving the disks, which moves them to %s, or what is on the array stays behind.", s.Name, s.CachePool, s.CachePool)
		default:
			continue
		}
		if deps := b.inShare[s.Name]; len(deps) > 0 {
			msg += " That holds " + joinWords(deps) + "."
		}
		b.warn(b.shareKeys[s.Name], "%s", msg)
	}
}

// shareSizes gives each share's files the size of what the share brings
// beyond the data of the apps and VMs in it, which come over on their
// own, so the plan counts every file once. A copy of the share that
// leaves fewer of them out, as when an app doesn't come over, says how
// much more it brings itself.
func (b *builder) shareSizes() {
	for i, it := range b.p.inv.Items {
		if it.Type != capabilities.ItemShare || len(it.Data) == 0 {
			continue
		}
		total, ok := b.p.sizes[dataKey(it.Key, "files")]
		if !ok {
			continue
		}
		var owned []ownedData
		for k, place := range b.p.places {
			if item, _, _ := strings.Cut(k, " "); !strings.HasPrefix(item, string(capabilities.ItemShare)+":") {
				owned = append(owned, ownedData{place: place, size: b.p.sizes[k]})
			}
		}
		_, left := excludes(b.p.places[dataKey(it.Key, "files")], map[string][]ownedData{it.Share.Name: owned}, b.opts.Network, b.p.within)
		b.p.inv.Items[i].Data[0].SizeBytes = max(total-left, 0)
	}
}

// notes warns of what the server did that doesn't come over at all, and
// of what moving or copying its disks asks of people.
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
	if b.c.ShareSettings.DiskShares {
		b.warn("", "The old server also shared each of its disks on its own, which doesn't come over: its user shares do.")
	}
	if !b.c.ShareSettings.UserShares && len(b.c.Shares) > 0 {
		b.warn("", "User shares were turned off on the old server, so its shares weren't in use: they come over as their settings describe them, so leave out those you don't want.")
	}
	switch {
	case b.opts.Network:
		b.warn("", "Read over SSH, the files are copied over the network and the disks stay in the old server. To move the disks into this server instead, with the files where they are, copy /var/local/emhttp/disks.ini to racksail/disks.ini on the flash drive, shut the server down, move its disks and flash drive here and migrate from the flash drive.")
	case !b.opts.Copy && len(b.p.places) > 0:
		b.warn("", "The old disks become this server's pools read-only, and stay so until you make each writable on its page in Storage once the migration finishes, which builds the new parity. Until then the shares taken in place are read-only, and the apps whose data stays on them come over stopped: start them once their pool is writable, and turn off read-only on each share people write to.")
	}
	if !b.opts.Network && len(b.c.Domains) == 0 && b.c.VMs {
		b.warn("", "The old server's VMs come over only from their definitions copied to racksail/qemu on the flash drive, as it keeps them in its libvirt image: copy /etc/libvirt/qemu there while it runs to bring them.")
	}
	if b.opts.Network && len(b.c.Domains) == 0 && b.c.VMs {
		b.warn("", "No VM definitions were found in /etc/libvirt/qemu on the old server: start its VM service to bring its VMs.")
	}
	for _, p := range b.c.Problems {
		b.warn("", "%s, so what it describes stays behind.", p)
	}
	// Copies are written as the migration's own user, so the owners the
	// files had on the old server, such as Unraid's nobody and users, stay
	// behind.
	if b.opts.Network || b.opts.Copy {
		var copied []string
		for _, it := range b.p.inv.Items {
			if it.Type == capabilities.ItemApp && len(it.Data) > 0 {
				copied = append(copied, it.Title)
			}
		}
		if len(copied) > 0 {
			msg := fmt.Sprintf("The data of %s is copied, and copies don't keep who owned the files on the old server: they come over owned by this server's migration user. Images that give their files to the user they run as when they start, as linuxserver's do with PUID and PGID, don't mind, but an app that runs as a user of its own may not be able to write its data until its files are given to that user.", joinWords(copied))
			if !b.opts.Network {
				msg += " Disks that stay as pools of this server's keep their files as they are, owners and all."
			}
			b.warn("", "%s", msg)
		}
	}
	if b.opts.Network {
		var unsized []string
		for _, it := range b.p.inv.Items {
			for _, d := range it.Data {
				if _, ok := b.p.sizes[dataKey(it.Key, d.Name)]; ok {
					continue
				}
				name := it.Title + "'s data"
				if it.Type == capabilities.ItemShare {
					name = "the share " + it.Title
				}
				if !slices.Contains(unsized, name) {
					unsized = append(unsized, name)
				}
			}
		}
		if len(unsized) > 0 {
			b.warn("", "The sizes of %s couldn't be measured on the old server, so the copies don't check that this server has room for them: start its array if it is stopped, then scan again.", joinWords(unsized))
		}
	}
}
