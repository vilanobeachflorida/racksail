package unraid

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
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
	// halved are the apps with a folder of theirs in two places that come
	// over, by the share the folder is in.
	halved map[string][]string
	// shareKeys are the keys of the shares' items, by the shares' names.
	shareKeys map[string]string
	// folders are the places that come over each share's folder was found
	// on, by its name, the array's first; listed says the scan listed
	// every one of them, or /mnt/user over SSH, so a share without a
	// folder there has no files to bring.
	folders map[string][]string
	listed  bool
}

// buildPlan makes the inventory of a server's configuration.
func buildPlan(c *Config, opts Options) (*plan, error) {
	b := &builder{c: c, opts: opts, pools: map[string]bool{}, shares: map[string]Share{}, users: map[string]bool{}, slots: map[string]bool{}, halved: map[string][]string{}, shareKeys: map[string]string{}, p: &plan{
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
	b.listFolders()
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

var hostnamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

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

var poolNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,62}$`)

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

var shareUserPattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)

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
		b.warn("", "Share users come over turned off and without their passwords, which Unraid keeps only as Samba's hashes: on the Share users page, set a password for each and turn them on.")
	}
}

// storage is where a share keeps files on the old server: the array, or
// one of its pools by name, and neither for none.
type storage struct {
	array bool
	pool  string
}

func (s storage) none() bool { return !s.array && s.pool == "" }

// words name it as the plan's warnings do.
func (s storage) words() string {
	if s.array {
		return "the array"
	}
	return "the pool " + s.pool
}

// storageOf is where a share's settings keep its files on the old server:
// home, where they are kept, and other, where some may be until the mover
// moves them. Its secondary storage is the second pool it names, as
// Unraid 7 allows, or else the array, which a server without one lacks.
func (b *builder) storageOf(s Share) (home, other storage) {
	array := storage{array: slices.ContainsFunc(b.c.Array, func(d Device) bool { return d.Kind == "data" })}
	primary, secondary := storage{pool: s.CachePool}, array
	if s.CachePool2 != "" {
		secondary = storage{pool: s.CachePool2}
	}
	switch s.UseCache {
	case "only":
		return primary, storage{}
	case "prefer":
		return primary, secondary
	case "yes":
		return secondary, primary
	}
	return array, storage{}
}

// placeIn is the place here of where a share keeps files on the old
// server, or none when that doesn't come over.
func (b *builder) placeIn(s storage) string {
	switch {
	case s.array:
		return b.array
	case s.pool != "" && s.pool != b.array && b.pools[s.pool]:
		return s.pool
	}
	return ""
}

// placeWords name a place here that comes over as the plan's warnings do.
func (b *builder) placeWords(place string) string {
	return storage{array: place == b.array, pool: place}.words()
}

// listFolders finds which places that come over each share's folder is on,
// from what the scan listed at the top of each, the array's data disks'
// being the array's. It knows only once every pool that comes over was
// listed: until then a share's files are where its settings say. Over SSH
// /mnt/user has every share the server serves.
func (b *builder) listFolders() {
	f := b.c.Folders
	b.folders = map[string][]string{}
	if f == nil {
		return
	}
	if b.opts.Network {
		names, ok := f[userPlace]
		for _, name := range names {
			b.folders[name] = []string{userPlace}
		}
		b.listed = ok
		return
	}
	here := func(place string) string {
		switch {
		case b.array != "" && (place == b.array || b.slots[place]):
			return b.array
		case b.pools[place]:
			return place
		}
		return ""
	}
	disks := 0
	for slot := range b.slots {
		if _, ok := f[slot]; ok {
			disks++
		}
	}
	for pool := range b.pools {
		if _, ok := f[pool]; !ok && (pool != b.array || disks < len(b.slots)) {
			return
		}
	}
	b.listed = len(b.pools) > 0
	rank := func(place string) int {
		return slices.IndexFunc(b.c.Pools, func(p Pool) bool { return p.Name == place }) + 1
	}
	for _, place := range sortedKeys(f) {
		at := here(place)
		for _, name := range f[place] {
			if at != "" && !slices.Contains(b.folders[name], at) {
				b.folders[name] = append(b.folders[name], at)
			}
		}
	}
	for _, at := range b.folders {
		slices.SortFunc(at, func(x, y string) int { return rank(x) - rank(y) })
	}
}

// placeOf is the place a share's files are in: once the scan listed where
// its folder is, there, where its settings keep them if it is in more than
// one place; otherwise where its settings keep them, or the other place
// they say some may be in when that doesn't come over. A share whose
// places don't come over has none. Over SSH the server serves a share from
// all its disks and pools at once, so it is somewhere, if only in
// /mnt/user, unless the scan found no folder of it there.
func (b *builder) placeOf(s Share) string {
	home, other := b.storageOf(s)
	at, found := b.folders[s.Name]
	switch {
	case b.listed && !found:
		return ""
	case b.listed && !b.opts.Network:
		for _, st := range []storage{home, other} {
			if p := b.placeIn(st); p != "" && slices.Contains(at, p) {
				return p
			}
		}
		return at[0]
	}
	if p := b.placeIn(home); p != "" {
		return p
	}
	if p := b.placeIn(other); p != "" || !b.opts.Network {
		return p
	}
	return userPlace
}

var shareNamePattern = lazyregexp.New(`^[A-Za-z0-9_]([A-Za-z0-9 _.+-]{0,78}[A-Za-z0-9_.+-])?$`)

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
		// The files are its apps' nobody's, in the group users, which they
		// have the same IDs for here.
		si := &capabilities.ShareItem{Name: s.Name, TimeMachine: s.TimeMachine, OpenFiles: true}
		smb := s.Export != "-" && s.Export != ""
		if smb {
			si.Protocols = append(si.Protocols, "smb")
		}
		if s.NFS {
			si.Protocols = append(si.Protocols, "nfs")
		}
		access := map[string]string{}
		switch {
		case !smb:
			// Nobody reached it over SMB, which every share here is
			// reached over, so it lets nobody in until people are given
			// access to it.
		case s.Security == "private":
			for _, u := range s.ReadList {
				access[u] = "read"
			}
			for _, u := range s.WriteList {
				access[u] = "write"
			}
		case s.Security == "secure":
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
		b.placeWarnings(key, s, place)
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

// placeWarnings warns of the files of a share that don't come over with it
// when the disks move: those on the array or a pool its settings keep it
// on that doesn't come over, or all of them when it is in none of the
// places that do. Over SSH the server serves every share whole.
func (b *builder) placeWarnings(key string, s Share, place string) {
	if b.opts.Network {
		if place == "" {
			b.warn(key, "The share %s has no folder on the old server, so it comes over empty.", s.Name)
		}
		return
	}
	home, other := b.storageOf(s)
	homeGone := !home.none() && b.placeIn(home) == ""
	otherGone := !other.none() && b.placeIn(other) == ""
	switch {
	case place == "" && homeGone && home.pool != "" && (other.none() || otherGone):
		b.warn(key, "The share %s is kept on the pool %s, which doesn't come over, so it comes over empty.", s.Name, home.pool)
	case place == "" && (homeGone || otherGone || home.none()):
		b.warn(key, "The share %s is kept on disks that don't come over, so it comes over empty.", s.Name)
	case place == "":
		b.warn(key, "The share %s has no folder on the old disks, so it comes over empty.", s.Name)
	case homeGone && s.UseCache == "prefer":
		b.warn(key, "The share %s is kept on the pool %s, which doesn't come over: only what didn't fit there, on %s, comes over with it.", s.Name, home.pool, b.placeWords(place))
	case homeGone && s.UseCache == "yes":
		b.warn(key, "The mover moves the files of the share %s to %s, which doesn't come over: only what is still on %s comes over with it.", s.Name, home.words(), b.placeWords(place))
	case homeGone:
		b.warn(key, "The share %s is kept on %s, which doesn't come over: only what is on %s comes over with it.", s.Name, home.words(), b.placeWords(place))
	case otherGone && s.UseCache == "yes":
		b.warn(key, "New files of the share %s land on the pool %s, which doesn't come over: run the mover on the old server before moving the disks, or what is still on the pool stays behind.", s.Name, other.pool)
	case otherGone:
		b.warn(key, "Files of the share %s that didn't fit on the pool %s are on %s, which doesn't come over: run the mover on the old server before moving the disks, which moves them to the pool, or they stay behind.", s.Name, home.pool, other.words())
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
	switch {
	case s.Defaults:
		b.warn(key, "No settings of the share %s were ever saved on the old server, which since Unraid 6.10 doesn't export such a share over SMB: here it lets nobody in until you give people access to it on its page.", s.Name)
	case !smb:
		b.warn(key, "The share %s wasn't shared over SMB on the old server: here every share is, and it lets nobody in until you give people access to it on its page.", s.Name)
	case s.Security == "public":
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
	appNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	appNameCleaner = lazyregexp.New(`[^A-Za-z0-9_.-]+`)
	envNamePattern = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`)
	dataCleaner    = lazyregexp.New(`[^a-z0-9_-]+`)
	// itemNetworkPattern is a network's name as an app item names it.
	itemNetworkPattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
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
	var stale, gone, unsure []string
	published := false
	for _, t := range b.c.Templates {
		if b.c.ContainersKnown && !b.c.Containers[t.Name] {
			stale = append(stale, t.Name)
			continue
		}
		if isGone, told := b.foldersGone(t); isGone {
			gone = append(gone, t.Name)
			continue
		} else if !told {
			unsure = append(unsure, t.Name)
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
		if t.Tailscale {
			as := ""
			if t.TailscaleHostname != "" {
				as = " as " + t.TailscaleHostname
			}
			b.warn(key, "%s joined your tailnet%s through Unraid's Tailscale integration, which doesn't come over: here it is reached like this server's other apps. To keep it on your tailnet, run it in a stack beside a Tailscale container.", t.Name, as)
		}
		if n := len(t.ExtraNetworks); n > 0 {
			networks, them := "the network "+t.ExtraNetworks[0], "it"
			if n > 1 {
				networks, them = "the networks "+joinWords(t.ExtraNetworks), "them"
			}
			b.warn(key, "%s also joined %s on the old server, which it doesn't here, where an app joins one network: check that the apps it shared %s with still reach it.", t.Name, networks, them)
		}
		secret := map[string]string{}
		env := map[string]string{}
		dataNames := map[string]bool{}
		var ownPorts []string
		var devices []string
		// hostPorts maps the server's ports to the app's, for a web
		// address that names the server's port as a number.
		hostPorts := map[uint16]uint16{}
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
				if _, taken := hostPorts[uint16(hp)]; proto == "tcp" && !taken {
					hostPorts[uint16(hp)] = uint16(cp)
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
		if web, ok := capabilities.ParseUnraidWebUI(t.WebUI); ok {
			n := strings.ToLower(t.Network)
			bridged := n != "host" && !capabilities.UnraidLANNetwork.MatchString(n)
			if port, ok := web.ContainerPort(bridged, hostPorts); ok {
				app.WebPort = port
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
	case !b.c.ContainersKnown && b.c.OnDisks != nil && len(unsure) == 0:
		// The old disks have the data of every one of them.
	case !b.c.ContainersKnown && b.c.OnDisks != nil:
		b.warn("", "The flash drive keeps the templates of containers removed from the old server as well, and the old disks don't say whether it still had %s, which keeps no data of its own on them: leave out what it no longer ran.", joinWords(unsure))
	case !b.c.ContainersKnown && len(b.c.Templates) > 0 && b.opts.Network:
		b.warn("", "Docker isn't running on the old server, so which templates are of containers it still has can't be told: templates of containers removed from it come over too, so leave those out.")
	case !b.c.ContainersKnown && len(b.c.Templates) > 0:
		b.warn("", "The flash drive keeps the templates of containers removed from the old server as well, among its previous apps, and they come over too: leave out those it no longer ran, or list the containers it has in racksail/containers.txt on the flash drive, as the guide to migrating from Unraid shows, and scan again.")
	}
	if len(gone) > 0 {
		b.warn("", "The old disks have no data of %s, as of containers removed from the old server, so %s.", joinWords(gone), map[bool]string{true: "it stays behind", false: "they stay behind"}[len(gone) == 1])
	}
	if !b.c.Docker && len(b.c.Templates) > 0 {
		b.warn("", "Docker was turned off on the old server, so its containers weren't running there; here they start like the others, so leave out those you don't want running.")
	}
}

// lanWords says how an app with an address of its own on the old server's
// LAN gets one here.
func (b *builder) lanWords(t Template) string {
	// MyIP names its addresses, IPv4 and IPv6, split at spaces and commas.
	addrs := strings.Fields(strings.ReplaceAll(t.MyIP, ",", " "))
	addr, at := "an address of its own", "that address"
	switch {
	case len(addrs) == 1:
		addr = "its own address " + addrs[0]
	case len(addrs) > 1:
		addr, at = "its own addresses "+joinWords(addrs), "those addresses"
	}
	network := "a macvlan network on this server's LAN interface"
	if n, ok := b.c.LANNetworks[strings.ToLower(t.Network)]; ok {
		network += " with the subnet " + n.Subnet
		if n.Gateway != "" {
			network += " and the gateway " + n.Gateway
		}
	}
	return fmt.Sprintf("%s has %s on the old server's network %s. Make a container network with addresses on the LAN in Containers before the import, %s, and it joins it at %s; without one it comes over stopped and reached by no port, until you put it on one.", t.Name, addr, t.Network, network, at)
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

// ownFolder is the path below /mnt/user of a folder an app's template
// mounts that is the app's own: below the apps' folder, in whichever of
// /mnt's views the template names it. The apps' folder itself, as a backup
// app mounts it, is the share the other apps' data is in.
func (b *builder) ownFolder(rest string) bool {
	dir := appDataDir(b.c.AppData)
	return dir != "" && strings.HasPrefix(rest, dir+"/")
}

// foldersGone reports whether the old disks have none of the folders an
// app keeps its own data in, and whether they tell: Docker makes a
// container's folders when it starts, so the template is then one of a
// container removed since.
func (b *builder) foldersGone(t Template) (gone, told bool) {
	own := 0
	for _, c := range t.Configs {
		host := c.value()
		if !strings.EqualFold(c.Type, "path") || host == "" {
			continue
		}
		place, rest, _, ok := b.resolve(host)
		if !ok || !b.ownFolder(rest) {
			continue
		}
		on, looked := b.folderOn(host, place, rest)
		if !looked || len(on) > 0 {
			return false, looked
		}
		own++
	}
	return own > 0, own > 0
}

// folderOn are the places that come over which have a folder an app
// mounts, of those the path the template names it by can mean, and whether
// the scan looked for it on the old disks.
func (b *builder) folderOn(host, place, rest string) ([]string, bool) {
	on, looked := b.on(rest)
	if _, whole := inUser(host); looked && !whole {
		on = slices.DeleteFunc(on, func(at string) bool { return at != place && b.p.within[place] != at })
	}
	return on, looked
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
	appdata := b.ownFolder(rest)
	if share != "" && !appdata {
		folder := strings.TrimPrefix(strings.TrimPrefix(rest, share), "/")
		it.App.Volumes = append(it.App.Volumes, capabilities.AppVolume{Share: b.shareKeys[share], Folder: folder, Path: target, ReadOnly: ro})
		return
	}
	if !appdata {
		b.warn(it.Key, "%s mounts %s at %s, which is in no share that comes over: map it to a share or a directory here on its page.", t.Name, host, target)
		return
	}
	// The folder comes over from where the scan found it, whichever place
	// its share's settings keep it in.
	if on, looked := b.folderOn(host, place, rest); looked {
		if len(on) == 0 {
			b.warn(it.Key, "%s mounts %s at %s, and the old disks have no such folder, so it is left out: map it to a share or a directory here on its page.", t.Name, host, target)
			return
		}
		if len(on) > 1 && !slices.Contains(b.halved[share], t.Name) {
			b.halved[share] = append(b.halved[share], t.Name)
		}
		if !slices.Contains(on, place) && b.p.within[place] == "" {
			place = on[0]
		}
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

// inUser is the path below /mnt/user of one named there, or in
// /mnt/user0, its view without the pools.
func inUser(p string) (string, bool) {
	clean := path.Clean(p)
	if rest, ok := strings.CutPrefix(clean, "/mnt/user/"); ok {
		return rest, true
	}
	return strings.CutPrefix(clean, "/mnt/user0/")
}

// on are the places that come over, the array and the pools, that have a
// folder the server names, as the scan found on the old disks, and whether
// it looked for it there.
func (b *builder) on(rel string) ([]string, bool) {
	found, looked := b.c.OnDisks[rel]
	if !looked {
		return nil, false
	}
	var out []string
	if b.array != "" {
		_, has := found[b.array]
		for slot := range b.slots {
			_, there := found[slot]
			has = has || there
		}
		if has {
			out = append(out, b.array)
		}
	}
	for _, p := range b.c.Pools {
		if _, has := found[p.Name]; has && b.pools[p.Name] && p.Name != b.array {
			out = append(out, p.Name)
		}
	}
	return out, true
}

// placed finds which of the old disks or pools that come over holds a
// file named by its share's path, as the scan found it there, or people
// listed the VMs' disks of each with du -ab /mnt/*/domains: Unraid keeps a
// file on one of them, whichever its share prefers.
func (b *builder) placed(p string) (string, int64, bool) {
	rest, ok := inUser(p)
	if !ok {
		return "", 0, false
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
		n := b.c.OnDisks[rest][place]
		if n == 0 {
			n = b.c.Sizes["/mnt/"+place+"/"+rest]
		}
		if n > 0 {
			return place, n, true
		}
	}
	return "", 0, false
}

// vms are the VMs libvirt defines, with their disk images: the VMs module
// reads each definition, and its disks come over where they are.
func (b *builder) vms() {
	seen := map[string]bool{}
	var later []string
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
		skip, wait := "", false
		for i, disk := range d.Disks {
			place, rest, _, ok := b.resolve(disk.File)
			if !ok {
				skip = fmt.Sprintf("its disk %s isn't a file on the array or a pool that comes over", disk.File)
				break
			}
			size := b.c.Sizes[path.Clean(disk.File)]
			found, looked := b.c.OnDisks[belowView(disk.File)]
			if exact, n, ok := b.placed(disk.File); ok {
				place, size = exact, n
			} else if n := found[place]; n > 0 {
				size = n
			}
			switch {
			case size > 0:
			case b.opts.Network:
				skip = fmt.Sprintf("its disk %s couldn't be measured on the old server; start the array if it is stopped and check the file is there, then scan again", disk.File)
			case b.c.OnDisks == nil:
				// Only the old disks say, and they aren't here yet.
				wait = true
			case looked:
				skip = fmt.Sprintf("its disk %s isn't on the old disks", disk.File)
			default:
				skip = fmt.Sprintf("its disk %s couldn't be looked for on the old disks; scan again once they read well", disk.File)
			}
			if skip != "" || wait {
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
		if skip != "" || wait {
			for _, data := range it.Data {
				delete(b.p.places, dataKey(key, data.Name))
				delete(b.p.paths, dataKey(key, data.Name))
				delete(b.p.sizes, dataKey(key, data.Name))
			}
			if skip == "" {
				later = append(later, d.Name)
				continue
			}
			b.warn("", "The VM %s stays behind: %s.", d.Name, skip)
			continue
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
	switch len(later) {
	case 0:
	case 1:
		b.warn("", "The VM %s isn't among what comes over yet, as only the old disks say how large its disk is: the first copy takes them in, measures it there and adds the VM.", later[0])
	default:
		b.warn("", "The VMs %s aren't among what comes over yet, as only the old disks say how large their disks are: the first copy takes them in, measures them there and adds the VMs.", joinWords(later))
	}
}

// split is how the files of shares are in two places that come over, as
// the plan's warnings name them: from is where those are that don't come
// over with the share, and to where it comes over from.
type split struct {
	from, to string
	// kept says the share's settings keep it where it comes over from,
	// its files elsewhere being those that didn't fit, and mover that the
	// mover brings them there.
	kept, mover bool
}

// splitShares warns of the shares whose files are in two places that come
// over, the array and a pool or two pools, of which only one place's come
// over with the share when the disks move: where the scan found its folder
// in more than one, or where its settings say it may be until the mover
// moves them, when the scan didn't list the places. Shares with the same
// places are named together, before every other warning, since what they
// say has to be done before the import.
func (b *builder) splitShares() {
	if b.opts.Network {
		return
	}
	var order []split
	shares := map[split][]string{}
	for _, s := range b.c.Shares {
		key, ok := b.shareKeys[s.Name]
		place, _, _ := strings.Cut(b.p.places[dataKey(key, "files")], "/")
		if !ok || place == "" {
			continue
		}
		home, other := b.storageOf(s)
		var sp split
		switch {
		case b.listed:
			var elsewhere []string
			// The mover moves files to where the share's settings keep it.
			mover := b.placeIn(home) == place && !other.none()
			for _, at := range b.folders[s.Name] {
				if at != place {
					elsewhere = append(elsewhere, b.placeWords(at))
					mover = mover && b.placeIn(other) == at
				}
			}
			if len(elsewhere) == 0 {
				continue
			}
			sp = split{from: joinWords(elsewhere), to: b.placeWords(place), mover: mover}
		case b.placeIn(home) == "" || b.placeIn(other) == "" || s.UseCache != "yes" && s.UseCache != "prefer":
			continue
		default:
			sp = split{from: other.words(), to: home.words(), kept: s.UseCache == "prefer", mover: true}
		}
		if len(shares[sp]) == 0 {
			order = append(order, sp)
		}
		shares[sp] = append(shares[sp], s.Name)
	}
	before := len(b.p.inv.Warnings)
	for _, sp := range order {
		names := shares[sp]
		key, words, are, they, have := b.shareKeys[names[0]], "share "+names[0], "is", "it comes", "has"
		if len(names) > 1 {
			key, words, are, they, have = "", "shares "+joinWords(names), "are", "they come", "have"
		}
		const stopped = "Stop Docker and the VMs first, as the mover leaves files in use where they are."
		switch {
		case !b.listed && sp.kept:
			b.warn(key, "The %s %s kept on %s, and files that didn't fit there are on %s: run the mover on the old server before moving the disks, which moves them to %s, or what is on %s stays behind. %s", words, are, sp.to, sp.from, sp.to, sp.from, stopped)
			continue
		case !b.listed:
			b.warn(key, "New files of the %s land on %s and the mover moves them to %s: run the mover on the old server before moving the disks, or what is still on %s stays behind. %s", words, sp.from, sp.to, sp.from, stopped)
			continue
		}
		msg := fmt.Sprintf("The %s %s files on %s as well as on %s, which %s over from, so what is on %s isn't in the %s here.", words, have, sp.from, sp.to, they, sp.from, strings.Fields(words)[0])
		var apps []string
		for _, name := range names {
			for _, app := range b.halved[name] {
				if !slices.Contains(apps, app) {
					apps = append(apps, app)
				}
			}
		}
		switch len(apps) {
		case 0:
		case 1:
			msg += fmt.Sprintf(" The data of %s is in both places, so it would start here with part of it.", apps[0])
		default:
			msg += fmt.Sprintf(" The data of %s is in both places, so they would start here with part of it.", joinWords(apps))
		}
		move := "move it onto " + sp.to + " there"
		if sp.mover {
			move = "run its mover with Docker and the VMs stopped"
		}
		b.warn(key, "%s To bring it all, start the old server again with its disks, which nothing here has changed, %s, and move the disks once more.", msg, move)
	}
	all := b.p.inv.Warnings
	b.p.inv.Warnings = slices.Concat(all[before:], all[:before])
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

// maxNamed is how many of a list a warning names, the rest counted.
const maxNamed = 10

// leftOut warns of what the scan couldn't find, or found in no share: the
// places mounted here it couldn't list, the shares whose settings were
// never saved, while it read neither emhttp's list of the shares nor the
// places they are in, and what is at the top of the disks besides folders.
func (b *builder) leftOut() {
	unread := 0
	for _, place := range sortedKeys(b.c.Unlisted) {
		where := ""
		switch {
		case b.array != "" && place == b.array:
			where = "The array"
		case b.slots[place]:
			where = "The array's " + place
		case b.pools[place]:
			where = "The pool " + place
		default:
			continue
		}
		unread++
		msg := where + " mounted here wasn't listed: " + b.c.Unlisted[place] + "."
		if !b.listed {
			msg += " Until a scan lists it, shares come over where their settings keep them"
			switch {
			case b.c.SharesListed:
			case len(b.c.Folders) > 0:
				msg += ", and those whose settings were never saved are found only in the places that were listed"
			default:
				msg += ", and those whose settings were never saved aren't found"
			}
			msg += "."
		}
		b.warn("", "%s", msg)
	}
	switch {
	case b.c.SharesListed || b.listed || unread > 0:
	case b.opts.Network:
		b.warn("", "Neither the old server's list of its shares nor /mnt/user could be read, as while its array is stopped, so shares whose settings were never saved, such as folders Docker or a plugin made, aren't found: start the array, then scan again.")
	default:
		b.warn("", "Shares whose settings were never saved in Unraid, such as folders Docker or a plugin made, have no file on the flash drive, so they aren't found until the old disks are mounted here: copy /var/local/emhttp/shares.ini to racksail/shares.ini on the flash drive while the server runs, as the guide to migrating from Unraid shows, or copy the data once and scan again, which finds them on the disks.")
	}
	seen := map[string]bool{}
	var loose []string
	for _, place := range sortedKeys(b.c.Loose) {
		where := ""
		switch {
		case b.opts.Network && place == userPlace:
		case b.opts.Network:
			continue
		case b.array != "" && (place == b.array || b.slots[place]):
			where = " on the array"
		case b.pools[place]:
			where = " on the pool " + place
		default:
			continue
		}
		for _, name := range b.c.Loose[place] {
			if entry := name + where; !seen[entry] {
				seen[entry] = true
				loose = append(loose, entry)
			}
		}
	}
	if len(loose) > maxNamed {
		loose = append(loose[:maxNamed], fmt.Sprintf("%d more", len(loose)-maxNamed))
	}
	switch {
	case len(loose) == 0:
	case b.opts.Network:
		b.warn("", "What is at the top of /mnt/user on the old server rather than in a folder is in no share, so it isn't copied and stays there: %s.", joinWords(loose))
	case b.opts.Copy:
		b.warn("", "What is at the top of the old disks rather than in a folder is in no share, so it isn't copied and stays on them when they are let go: %s.", joinWords(loose))
	default:
		b.warn("", "What is at the top of the old disks rather than in a folder is in no share, so no share has it here, though it stays where it is on its pool: %s.", joinWords(loose))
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
	b.leftOut()
	switch {
	case b.opts.Network:
		b.warn("", "Read over SSH, the files are copied over the network and the disks stay in the old server. To move the disks into this server instead, with the files where they are, copy /var/local/emhttp/disks.ini and shares.ini into racksail/ on the flash drive, with the rest the guide to migrating from Unraid lists, shut the server down, move its disks and flash drive here and migrate from the flash drive.")
	case !b.opts.Copy && len(b.p.places) > 0:
		b.warn("", "The old disks become this server's pools read-only, and stay so until you make each writable on its page in Storage once the migration finishes, which builds the new parity. Until then the shares taken in place are read-only, and the apps whose data stays on them come over stopped: start them once their pool is writable, and turn off read-only on each share people write to.")
	}
	if !b.opts.Network && len(b.c.Domains) == 0 && b.c.VMs {
		b.warn("", "The old server's VMs come over only from their definitions copied to racksail/qemu on the flash drive, as it keeps them in its libvirt image: copy /etc/libvirt/qemu there while it runs to bring them. A server that no longer starts can't give them, so make its VMs again in Virtual machines, from their XML if you kept a copy.")
	}
	if b.opts.Network && len(b.c.Domains) == 0 && b.c.VMs {
		b.warn("", "No VM definitions were found in /etc/libvirt/qemu on the old server: start its VM service to bring its VMs.")
	}
	for _, p := range b.c.Problems {
		b.warn("", "%s, so what it describes stays behind.", p)
	}
	// Copies keep the numeric owners files have on the old server, but
	// those this server keeps for itself, which only the copy finds.
	if b.opts.Network || b.opts.Copy {
		var copied []string
		for _, it := range b.p.inv.Items {
			if it.Type == capabilities.ItemApp && len(it.Data) > 0 {
				copied = append(copied, it.Title)
			}
		}
		if len(copied) > 0 {
			b.warn("", "The data of %s is copied with the owners its files have on the old server, such as nobody and users (99 and 100), which the apps run as. "+
				"A file whose owner or group is one this server keeps for itself, such as one of its system users, comes over owned by its migration user instead, "+
				"and the migration's Copies tab names those owners: give such files to the user their app runs as.", joinWords(copied))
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
			b.warn("", "The sizes of %s couldn't be measured on the old server, so the copies can't check before they start that this server has room for them, though each stops before it would fill the disk: start its array if it is stopped, then scan again.", joinWords(unsized))
		}
	}
}
