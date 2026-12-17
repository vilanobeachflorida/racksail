// Package unraid imports from Unraid servers: the array, whose data disks
// keep their XFS, Btrfs or ZFS file systems and are pooled with mergerfs
// here, with SnapRAID parity built anew on a disk people choose; the
// pools; the user shares with their users and who may reach them; the
// containers dockerMan added, from their templates; and the VMs libvirt
// defines, with their disk images. It reads the flash drive, mounted on
// this server or live over SSH from the running server, and changes
// nothing there. With the flash drive here, the disks themselves are
// moved into this server, where the storage module takes them in
// read-only: kept, the files stay where they are, and copied, they are
// copied onto this server's pools and the disks let go. Over SSH the
// files are copied across the network and the disks stay in the old
// server. The old parity disks are left as they are.
package unraid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/usb"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Name is the source's name in a migration's settings.
const Name = "unraid"

// The source's own settings.
const (
	// OptionDisks is keep, for the old disks to become pools of this
	// server's with the files where they are, or copy, for their files to
	// be copied onto this server's pools.
	OptionDisks = "disks"
	// OptionParity are the serial numbers of the empty disks the array's
	// new parity is built on.
	OptionParity = "parity"
	// OptionKey is the passphrase or key file the old server unlocks its
	// encrypted disks with.
	OptionKey = "key"
)

// Where a running server keeps what the scan reads, and where the flash
// drive keeps it once it is mounted here.
const (
	bootDir      = "/boot"
	emhttpDisks  = "/var/local/emhttp/disks.ini"
	emhttpShares = "/var/local/emhttp/shares.ini"
	libvirtDir   = "/etc/libvirt/qemu"
	versionFile  = "/etc/unraid-version"
	// userDir is where a running server serves every share, from all its
	// disks and pools at once, and userPlace the place Files lists it as.
	userDir      = "/mnt/user"
	userPlace    = "user"
	flashExtra   = "racksail"
	flashDisks   = flashExtra + "/disks.ini"
	flashShares  = flashExtra + "/shares.ini"
	flashLibvirt = flashExtra + "/qemu"
	// flashSizes is what du -ab printed of the VMs' disk images, for a
	// flash drive prepared before the first copy measured them itself.
	flashSizes = flashExtra + "/vdisks.txt"
	// flashContainers lists the containers Docker had, as docker ps -a
	// prints their names, which tells the templates of those from the
	// templates dockerMan keeps of removed ones.
	flashContainers = flashExtra + "/containers.txt"
	findBin         = "/usr/bin/find"
	duBin           = "/usr/bin/du"
)

func init() {
	source.Register(source.Source{
		Name: Name, Title: "Unraid",
		Description: "The array, pools, shares and their users, Docker containers and VMs of an Unraid server, read from its flash drive mounted here or over SSH while it runs. " +
			"With the flash drive here, the old disks move into this server, which keeps them as its pools with their files or copies their files onto its own pools; " +
			"over SSH, the files are copied across the network and the disks stay in the old server.",
		Reaches: []source.Reach{source.ReachMounted, source.ReachSSH},
		Fields: []source.Field{
			{Name: OptionDisks, Title: "The old disks", Choices: []string{"keep", "copy"}, Reaches: []source.Reach{source.ReachMounted},
				Description: "keep: the array's and pools' disks become this server's pools, read-only until you make them writable, with the files where they are. copy: their files are copied onto this server's pools, and the disks are let go when the migration finishes. keep when left out."},
			{Name: OptionParity, Title: "Disks for the new parity", Reaches: []source.Reach{source.ReachMounted},
				Description: "The serial numbers of this server's empty disks the array's SnapRAID parity is built on when the old disks are kept, separated by commas, each at least as large as the largest data disk. The old parity disks are left as they are."},
			{Name: OptionKey, Title: "Encryption key", Secret: true, Multiline: true, Reaches: []source.Reach{source.ReachMounted},
				Description: "The passphrase or key file the old server unlocks its encrypted disks with, if they are encrypted."},
		},
		Validate: validate,
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			switch {
			case env.Mounted != nil:
				return &Importer{env: env, files: mountedFiles{m: env.Mounted, places: env.Places}}, nil
			case env.Session != nil:
				return &Importer{env: env, files: sshFiles{env.Session}}, nil
			}
			return nil, fmt.Errorf("an Unraid server is read from its flash drive mounted here or over SSH")
		},
	})
}

// validate checks the source's own settings: the new parity disks'
// serial numbers.
func validate(s source.Settings) []i18n.FieldError {
	serials := parityOption(s.Options[OptionParity])
	at := "spec.settings.options." + OptionParity
	switch {
	case len(serials) > maxParity:
		return []i18n.FieldError{i18n.Field(at, i18n.ErrBadValue, "reason", fmt.Sprintf("SnapRAID takes at most %d parity disks", maxParity))}
	}
	for i, serial := range serials {
		if len(serial) > 128 || strings.ContainsFunc(serial, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return []i18n.FieldError{i18n.Field(at, i18n.ErrBadValue, "reason", "a serial number is one word of up to 128 characters")}
		}
		if slices.Contains(serials[:i], serial) {
			return []i18n.FieldError{i18n.Field(at, i18n.ErrBadValue, "reason", serial+" is given twice")}
		}
	}
	return nil
}

func parityOption(s string) []string { return splitList(s) }

// Importer reads an Unraid server.
type Importer struct {
	env   source.Env
	files reader

	mu   sync.Mutex
	plan *plan
}

var (
	_ hooks.Importer      = (*Importer)(nil)
	_ source.SecretReader = (*Importer)(nil)
)

// reader reads what a scan needs of a server, one way or the other.
type reader interface {
	read(ctx context.Context) (Files, error)
}

// diskReader is implemented by the readers that can look on the old disks
// for what a server's configuration names, once it is read.
type diskReader interface {
	lookUp(ctx context.Context, c *Config)
}

// load reads the server and makes its plan, once for the importer.
func (im *Importer) load(ctx context.Context) (*plan, error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	if im.plan != nil {
		return im.plan, nil
	}
	f, err := im.files.read(ctx)
	if err != nil {
		return nil, err
	}
	c, err := Parse(f)
	if err != nil {
		return nil, err
	}
	if r, ok := im.files.(diskReader); ok {
		r.lookUp(ctx, c)
	}
	p, err := buildPlan(c, im.options())
	if err != nil {
		return nil, err
	}
	im.plan = p
	return p, nil
}

func (im *Importer) options() Options {
	o := im.env.Settings.Options
	return Options{
		Copy:    o[OptionDisks] == "copy",
		Parity:  parityOption(o[OptionParity]),
		Key:     o[OptionKey] != "",
		Network: im.env.Reach == source.ReachSSH,
	}
}

// Scan implements hooks.Importer.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	p, err := im.load(ctx)
	if err != nil {
		return nil, err
	}
	return p.inv, nil
}

// Transfers implements hooks.Importer: every item's data is read where it
// is on the old disks, taken in place when they stay as pools of this
// server's, and copied from them otherwise; read over SSH, the server
// keeps its disks, and the data is copied over the network from where it
// serves it. A copy of a share leaves out the apps' data and the VMs'
// disks in it that come over with their apps and VMs, so nothing is
// copied twice.
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	p, err := im.load(ctx)
	if err != nil {
		return nil, err
	}
	opts := im.options()
	method := hooks.TransferAdopt
	switch {
	case opts.Network:
		method = hooks.TransferRsync
	case opts.Copy:
		method = hooks.TransferMounted
	}
	// owned are the data of the apps and VMs that come over, by the share
	// they are in.
	owned := map[string][]ownedData{}
	if method != hooks.TransferAdopt {
		for _, it := range items {
			if it.Type == capabilities.ItemShare {
				continue
			}
			for _, d := range it.Data {
				k := dataKey(it.Key, d.Name)
				if place, ok := p.places[k]; ok {
					_, rest, _ := strings.Cut(place, "/")
					share, _, _ := strings.Cut(rest, "/")
					owned[share] = append(owned[share], ownedData{place: place, size: p.sizes[k]})
				}
			}
		}
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		for _, d := range it.Data {
			k := dataKey(it.Key, d.Name)
			place, ok := p.places[k]
			if !ok {
				continue
			}
			t := hooks.ImportTransfer{Item: it.Key, Data: d.Name, Method: method, Path: place, SizeBytes: p.sizes[k]}
			if opts.Network {
				t.Path, t.SSH = p.paths[k], im.env.Settings.Endpoint()
			}
			if it.Type == capabilities.ItemShare {
				// The share's copy brings what the scan measured of it but
				// for what it leaves out, which may be more than its item
				// says when an app or a VM in it doesn't come over.
				var left int64
				t.Exclude, left = excludes(place, owned, opts.Network, p.within)
				if t.SizeBytes > 0 {
					t.SizeBytes = max(t.SizeBytes-left, 0)
				}
			}
			out = append(out, t)
		}
	}
	return out, nil
}

var _ source.PoolTaker = (*Importer)(nil)

// TakesPools implements source.PoolTaker: with the flash drive here the
// old disks are too, so the first copy takes every pool that comes over
// in, to stay unless the migration copies the files off it. Only once
// they are here does the scan see on which of them each share, each app's
// folder and each disk image is.
func (im *Importer) TakesPools() (take, keep bool) {
	o := im.options()
	return !o.Network, !o.Copy
}

var _ source.OwnerKeeper = (*Importer)(nil)

// KeepsOwners implements source.OwnerKeeper: copied, the apps' data keeps
// the numeric owners it has on the server, such as nobody and users (99
// and 100), which its containers run as. A share's files don't: the
// Shares module puts every file it takes in root's name and the shares'
// group, as it keeps every share's (shares.ImportShareFiles), so owners
// kept in the staging copy would only cost a pass over every file before
// and after each copy, and refusals for files that end up root's anyway.
func (im *Importer) KeepsOwners(t hooks.ImportTransfer) bool {
	kind, _, _ := strings.Cut(t.Item, ":")
	return kind == string(capabilities.ItemApp)
}

// ownedData is data of an app or a VM that comes over on its own: where
// it is, as a transfer's path, and its size when the scan measured it.
type ownedData struct {
	place string
	size  int64
}

// excludes are the patterns a copy of a share, at a place, leaves out: the
// data of the apps and VMs in it that come over on their own, with how
// much of the share that is, as far as the scan measured it. Copied from a
// place of the old disks, those elsewhere aren't in the copy anyway, but
// for those on one of the array's disks when the share is copied from the
// array, which has the files of every disk in it, as within says;
// copied over the network from where the server serves the share, every
// place's are.
func excludes(share string, owned map[string][]ownedData, network bool, within map[string]string) ([]string, int64) {
	sharePlace, name, _ := strings.Cut(share, "/")
	var out []string
	sizes := map[string]int64{}
	for _, o := range owned[name] {
		at, rest, _ := strings.Cut(o.place, "/")
		rel := strings.TrimPrefix(rest, name+"/")
		if rel == rest || rel == "" || !network && at != sharePlace && within[at] != sharePlace || strings.Contains(rel, `\`) {
			continue
		}
		pattern := "/" + globEscaper.Replace(rel)
		if _, seen := sizes[rel]; !seen && len(out) == maxExcludes {
			continue
		}
		if !slices.Contains(out, pattern) {
			out = append(out, pattern)
		}
		sizes[rel] = max(sizes[rel], o.size)
	}
	slices.Sort(out)
	// What is left out inside something else left out is counted with it.
	rels := slices.Collect(maps.Keys(sizes))
	var left int64
	for _, rel := range rels {
		if !slices.ContainsFunc(rels, func(other string) bool { return strings.HasPrefix(rel, other+"/") }) {
			left += sizes[rel]
		}
	}
	return out, left
}

// maxExcludes is how many patterns one copy leaves out.
const maxExcludes = 256

// globEscaper escapes what rsync's and the copies' patterns read as
// wildcards, so a path is left out as it is named.
var globEscaper = strings.NewReplacer("*", `\*`, "?", `\?`, "[", `\[`)

// Secrets implements source.SecretReader: the key encrypted pools open
// with, from the migration's settings, and apps' masked variables, which
// the containers module keeps as their secret environment.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	p, err := im.load(ctx)
	if err != nil {
		return nil, err
	}
	var out []capabilities.ArchiveSecret
	for _, it := range items {
		switch {
		case it.Type == capabilities.ItemPool && p.encrypted[it.Key]:
			if im.env.Secret == nil || im.env.Settings.Options[OptionKey] == "" {
				continue
			}
			key, err := im.env.Secret(ctx, source.OptionSecret(OptionKey))
			if err != nil {
				return nil, err
			}
			out = append(out, capabilities.ArchiveSecret{Item: it.Key, Name: "key", Value: key})
		case it.Type == capabilities.ItemApp && len(p.secretEnv[it.Key]) > 0:
			env := p.secretEnv[it.Key]
			var b strings.Builder
			for _, name := range sortedKeys(env) {
				b.WriteString(name + "=" + env[name] + "\n")
			}
			out = append(out, capabilities.ArchiveSecret{Item: it.Key, Name: "spec.secretEnv", Value: b.String()})
		}
	}
	return out, nil
}

// configFiles are the files of config/ the scan reads, beside the shares',
// pools', templates' and plugins' it lists.
var configFiles = []string{"ident.cfg", "network.cfg", "docker.cfg", "domain.cfg", "passwd", "vfio-pci.cfg", "disk.cfg", "share.cfg"}

// configDirs are the directories of config/ the scan lists, with the end
// of the names of the files it reads in each.
var configDirs = map[string]string{"shares": ".cfg", "pools": ".cfg", templateDir: ".xml", "plugins": ".plg"}

// mountedFiles reads the flash drive mounted on this server: config/ as
// Unraid keeps it, and racksail/, where people copy what a running server
// keeps only in memory and its libvirt image before they shut it down;
// and the tops of the old disks once a copy mounted them here, which
// places opens.
type mountedFiles struct {
	m      *remote.Mounted
	places func(ctx context.Context) (map[string]*remote.Mounted, map[string]error)
}

func (r mountedFiles) read(ctx context.Context) (Files, error) {
	entries, _, err := r.m.List(ctx, "", 2)
	if err != nil {
		return Files{}, err
	}
	has := map[string]string{}
	for _, e := range entries {
		has[e.Name] = e.Type
	}
	if has["config"] != remote.EntryDir {
		return Files{}, fmt.Errorf("%s isn't an Unraid flash drive: it has no config directory", r.m.Root())
	}
	names := []string{"syslinux/syslinux.cfg", flashDisks, flashShares, flashSizes, flashContainers}
	for _, n := range configFiles {
		names = append(names, "config/"+n)
	}
	list := func(dir, suffix string) error {
		if has[dir] != remote.EntryDir {
			return nil
		}
		found, _, err := r.m.List(ctx, dir, 0)
		if err != nil {
			return err
		}
		for _, e := range found {
			if e.Type == remote.EntryFile && strings.HasSuffix(e.Name, suffix) {
				names = append(names, e.Name)
			}
		}
		return nil
	}
	for _, dir := range sortedKeys(configDirs) {
		if dir == templateDir {
			// The plugins directory is listed below config/ two deep.
			has["config/"+dir] = remote.EntryDir
		}
		if err := list("config/"+dir, configDirs[dir]); err != nil && dir != templateDir {
			return Files{}, err
		}
	}
	if err := list(flashLibvirt, ".xml"); err != nil {
		return Files{}, err
	}
	files, err := r.m.ReadFiles(ctx, maxXML, names...)
	if err != nil {
		return Files{}, err
	}
	f := Files{Config: map[string][]byte{}, Domains: map[string][]byte{}, Disks: files[flashDisks], Shares: files[flashShares], Syslinux: files["syslinux/syslinux.cfg"]}
	for name, data := range files {
		switch {
		case strings.HasPrefix(name, "config/"):
			f.Config[strings.TrimPrefix(name, "config/")] = data
		case strings.HasPrefix(name, flashLibvirt+"/"):
			f.Domains[path.Base(name)] = data
		}
	}
	f.Sizes = parseSizes(files[flashSizes])
	// An empty list, as docker ps writes while Docker is stopped, says
	// nothing of which containers there are.
	if names := parseNames(files[flashContainers]); len(names) > 0 {
		f.Containers, f.ContainersKnown = names, true
	}
	if r.places != nil {
		f.Folders, f.Loose, f.Unlisted = listPlaces(ctx, r.places)
	}
	return f, nil
}

// listPlaces lists the top of each place of the old disks mounted here,
// where each folder is a share to Unraid; none before a copy mounted them.
// A place that can't be read, has more there than a listing holds, or has
// nothing at its top where no filesystem is mounted, as where its disk
// didn't mount, says nothing of the shares: it is left out, as if it
// weren't mounted, with why. A filesystem mounted there that is empty, as
// a data disk newly added is, has no share. The folder this server keeps its
// own data in, perhaps on the old cache pool, is no share of Unraid's.
func listPlaces(ctx context.Context, open func(context.Context) (map[string]*remote.Mounted, map[string]error)) (folders, loose map[string][]string, unlisted map[string]string) {
	places, failed := open(ctx)
	if len(places) == 0 && len(failed) == 0 {
		return nil, nil, nil
	}
	folders, loose, unlisted = map[string][]string{}, map[string][]string{}, map[string]string{}
	for place, err := range failed {
		unlisted[place] = "it couldn't be read: " + err.Error()
	}
	for _, place := range sortedKeys(places) {
		entries, truncated, mounted, err := places[place].ListTop(ctx)
		switch {
		case err != nil:
			unlisted[place] = "it couldn't be read: " + err.Error()
			continue
		case truncated:
			unlisted[place] = "it holds more at its top than a listing takes"
			continue
		}
		var dirs, other []string
		for _, e := range entries {
			switch {
			case e.Name == usb.DataFolder:
			case e.Type == remote.EntryDir:
				dirs = append(dirs, e.Name)
			default:
				other = append(other, e.Name)
			}
		}
		if len(dirs) == 0 && !mounted {
			unlisted[place] = "no filesystem is mounted there, as when its disk didn't mount"
			continue
		}
		folders[place], loose[place] = dirs, other
	}
	if len(folders) == 0 {
		folders, loose = nil, nil
	}
	return folders, loose, unlisted
}

// lookUp implements diskReader: it finds where the old disks mounted here,
// if any are, have the folders the apps mount and the VMs' disk images,
// and forgets the folder of a share that holds no file beside another of
// the share that does, as the mover may leave one behind.
func (r mountedFiles) lookUp(ctx context.Context, c *Config) {
	if r.places == nil {
		return
	}
	places, _ := r.places(ctx)
	if len(places) == 0 {
		return
	}
	l := looker{places: places, listed: map[string][]remote.ArchiveEntry{}}
	c.OnDisks = map[string]map[string]int64{}
	for _, rel := range c.named() {
		if found, ok := l.find(ctx, rel); ok {
			c.OnDisks[rel] = found
		}
	}
	pools := map[string]bool{}
	for _, p := range c.Pools {
		pools[p.Name] = true
	}
	// The array's disks are one place, which the shares' files are spread
	// over.
	at := map[string]map[string][]string{}
	for place, names := range c.Folders {
		group := "/"
		if pools[place] {
			group = place
		}
		for _, name := range names {
			if at[name] == nil {
				at[name] = map[string][]string{}
			}
			at[name][group] = append(at[name][group], place)
		}
	}
	for _, name := range sortedKeys(at) {
		groups := sortedKeys(at[name])
		for _, group := range groups {
			on := at[name][group]
			if len(at[name]) < 2 || slices.ContainsFunc(on, func(place string) bool { return l.hasFiles(ctx, place, name) }) {
				continue
			}
			for _, place := range on {
				c.Folders[place] = slices.DeleteFunc(c.Folders[place], func(n string) bool { return n == name })
			}
			delete(at[name], group)
		}
	}
}

// named are the paths below /mnt/user of the VMs' disk images and of the
// folders the templates mount, whichever of /mnt's views they name them
// by.
func (c *Config) named() []string {
	paths := map[string]bool{}
	add := func(p string) {
		if rel := belowView(p); rel != "" {
			paths[rel] = true
		}
	}
	for _, d := range c.Domains {
		for _, disk := range d.Disks {
			add(disk.File)
		}
	}
	for _, t := range c.Templates {
		for _, cfg := range t.Configs {
			if strings.EqualFold(cfg.Type, "path") {
				add(cfg.value())
			}
		}
	}
	return sortedKeys(paths)
}

// belowView is the path of a file or folder of the server below the view
// of /mnt it is named in, /mnt/user or a disk's or a pool's own, or none
// when it is in none.
func belowView(p string) string {
	rest, ok := strings.CutPrefix(path.Clean(p), "/mnt/")
	if !ok {
		return ""
	}
	_, rel, _ := strings.Cut(rest, "/")
	return rel
}

// looker looks for files and folders on the old disks mounted here.
type looker struct {
	places map[string]*remote.Mounted
	// listed are the folders listed already, by the place and the path.
	listed map[string][]remote.ArchiveEntry
}

// errTruncated says a folder holds more than a listing takes.
var errTruncated = errors.New("it holds more than a listing takes")

// list lists a folder of a place, which has nothing when it isn't there.
func (l looker) list(ctx context.Context, place, dir string) ([]remote.ArchiveEntry, error) {
	key := place + "/" + dir
	if entries, ok := l.listed[key]; ok {
		return entries, nil
	}
	entries, truncated, err := l.places[place].List(ctx, dir, 0)
	switch {
	case agent.ErrNotFound.Is(err):
		entries = nil
	case err != nil:
		return nil, err
	case truncated:
		return nil, errTruncated
	}
	l.listed[key] = entries
	return entries, nil
}

// find answers which places have a file or folder, with a file's size,
// and whether it could look in every one.
func (l looker) find(ctx context.Context, rel string) (map[string]int64, bool) {
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	out := map[string]int64{}
	for _, place := range sortedKeys(l.places) {
		entries, err := l.list(ctx, place, dir)
		if err != nil {
			return nil, false
		}
		for _, e := range entries {
			if e.Name == rel && (e.Type == remote.EntryDir || e.Type == remote.EntryFile) {
				out[place] = e.Size
			}
		}
	}
	return out, true
}

// lookDirs is how many folders hasFiles looks through.
const lookDirs = 200

// hasFiles reports whether a folder has anything but folders in it. One
// it can't list, or of more folders than it looks through, it takes as
// having some.
func (l looker) hasFiles(ctx context.Context, place, dir string) bool {
	left := lookDirs
	var walk func(dir string) bool
	walk = func(dir string) bool {
		if left--; left < 0 {
			return true
		}
		entries, err := l.list(ctx, place, dir)
		if err != nil || slices.ContainsFunc(entries, func(e remote.ArchiveEntry) bool { return e.Type != remote.EntryDir }) {
			return true
		}
		return slices.ContainsFunc(entries, func(e remote.ArchiveEntry) bool { return walk(e.Name) })
	}
	return walk(dir)
}

// parseNames reads the containers' names people list on the flash drive,
// one a line, as docker ps -a --format '{{.Names}}' prints them.
func parseNames(data []byte) []string {
	var out []string
	for line := range strings.SplitSeq(string(data), "\n") {
		if name := strings.TrimPrefix(strings.TrimSpace(line), "/"); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// parseSizes reads the sizes of the VMs' disk images people list on the
// flash drive, as du -ab prints them: a size in bytes and a path.
func parseSizes(data []byte) map[string]int64 {
	out := map[string]int64{}
	for line := range strings.SplitSeq(string(data), "\n") {
		size, p, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			size, p, ok = strings.Cut(strings.TrimSpace(line), " ")
		}
		n, err := strconv.ParseInt(strings.TrimSpace(size), 10, 64)
		if !ok || err != nil || n <= 0 || !path.IsAbs(strings.TrimSpace(p)) {
			continue
		}
		out[path.Clean(strings.TrimSpace(p))] = n
	}
	return out
}

// sshFiles reads a running server over SSH, with programs that only read.
type sshFiles struct{ s *remote.Session }

func (r sshFiles) read(ctx context.Context) (Files, error) {
	names := []string{emhttpDisks, emhttpShares, bootDir + "/syslinux/syslinux.cfg", versionFile}
	for _, n := range configFiles {
		names = append(names, bootDir+"/config/"+n)
	}
	for _, dir := range sortedKeys(configDirs) {
		found, err := r.find(ctx, bootDir+"/config/"+dir, "*"+configDirs[dir])
		if err != nil {
			return Files{}, err
		}
		names = append(names, found...)
	}
	domains, err := r.find(ctx, libvirtDir, "*.xml")
	if err != nil {
		return Files{}, err
	}
	names = append(names, domains...)
	files, err := r.s.ReadFiles(ctx, names)
	if err != nil {
		return Files{}, err
	}
	f := Files{Config: map[string][]byte{}, Domains: map[string][]byte{}, Disks: files[emhttpDisks], Shares: files[emhttpShares], Syslinux: files[bootDir+"/syslinux/syslinux.cfg"]}
	if v := parseCfg(files[versionFile])["version"]; v != "" {
		f.Version = v
	}
	for name, data := range files {
		switch {
		case strings.HasPrefix(name, bootDir+"/config/"):
			f.Config[strings.TrimPrefix(name, bootDir+"/config/")] = data
		case strings.HasPrefix(name, libvirtDir+"/"):
			f.Domains[path.Base(name)] = data
		}
	}
	if f.Folders, f.Loose, err = r.top(ctx); err != nil {
		return Files{}, err
	}
	if f.Containers, f.ContainersKnown, err = r.containers(ctx); err != nil {
		return Files{}, err
	}
	// What the copies bring is measured where it is, for the plan and for
	// the room the copies need here: the apps' folders and the VMs' disk
	// images first, then the shares, so a share too large to measure in
	// time leaves no VM behind unmeasured.
	shares, others := sizedPaths(f)
	if f.Sizes, err = r.measure(ctx, others, shares); err != nil {
		return Files{}, err
	}
	return f, nil
}

// top lists the top of /mnt/user, where each folder is one of the shares
// the server serves. An exclusive share, which Unraid 6.12 and later serve
// straight from the one pool it is kept on, is a link there to its folder
// on the pool, so find says what each entry leads to.
func (r sshFiles) top(ctx context.Context) (folders, loose map[string][]string, err error) {
	res, err := r.s.Run(ctx, findBin, userDir, "-mindepth", "1", "-maxdepth", "1", "-printf", `%Y %p\0`)
	if err != nil || res.ExitCode != 0 {
		return nil, nil, err
	}
	folders, loose = parseTop(res.Stdout)
	return folders, loose, nil
}

// parseTop reads what find printed of the top of /mnt/user, the type of
// what an entry leads to and its path each. A stopped array serves no
// share, leaving /mnt/user gone or empty, so a listing without a folder
// says nothing of the shares.
func parseTop(out []byte) (folders, loose map[string][]string) {
	var dirs, other []string
	for entry := range strings.SplitSeq(string(out), "\x00") {
		kind, p, _ := strings.Cut(entry, " ")
		// find prints /mnt/user and an entry's name, which is never empty,
		// . nor .., nor has a slash: anything else is no entry of it.
		name, ok := strings.CutPrefix(p, userDir+"/")
		switch {
		case !ok || !folderName(name):
		case kind == "d":
			dirs = append(dirs, name)
		default:
			other = append(other, name)
		}
	}
	if len(dirs) == 0 {
		return nil, nil
	}
	slices.Sort(dirs)
	slices.Sort(other)
	return map[string][]string{userPlace: dirs}, map[string][]string{userPlace: other}
}

// duBatch is how many paths one du measures, which saves a call to the
// server for each.
const duBatch = 20

// duRetryRoom is how much of the scan's time measuring paths again on
// their own leaves for what the scan does once the shares are measured.
const duRetryRoom = 30 * time.Minute

// measure sizes groups of paths of the server with du.
func (r sshFiles) measure(ctx context.Context, groups ...[]string) (map[string]int64, error) {
	return measurePaths(ctx, groups, r.du)
}

// du sizes paths with one du on the server, following a path that is a
// link, as an exclusive share is in /mnt/user, to what it leads to. A path
// du can't read, as while the array is stopped, has no size; a du that
// can't finish, as one of a share of millions of files that takes longer
// than a command may, fails.
func (r sshFiles) du(ctx context.Context, paths []string) (map[string]int64, error) {
	res, err := r.s.Run(ctx, append([]string{duBin, "-sbD", "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for p, n := range source.ParseDu(res.Stdout) {
		if slices.Contains(paths, p) {
			out[p] = n
		}
	}
	return out, nil
}

// measurePaths sizes groups of paths in batches with du, in the order
// given, each group's batches of its own paths alone, so a path du can't
// finish leaves no other group's unsized. Once every batch of every group
// has had its du, the paths of those du couldn't finish are measured each
// on its own, the first group's first, while the scan has time for one
// more du that can't finish, which takes as long as a command may, and for
// what it does after measuring. Only what du can't finish alone is left
// unsized, for the plan to say, rather than every path of its batch, and
// measuring again never takes the time a batch still to come needs, which
// would fail the scan.
func measurePaths(ctx context.Context, groups [][]string, du func(context.Context, []string) (map[string]int64, error)) (map[string]int64, error) {
	out := map[string]int64{}
	var again []string
	for _, paths := range groups {
		for _, batch := range duBatches(paths, duBatch) {
			sizes, err := du(ctx, batch)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			switch {
			case err == nil:
				maps.Copy(out, sizes)
			case len(batch) > 1:
				again = append(again, batch...)
			}
		}
	}
	for _, p := range again {
		if !timeLeft(ctx, duRetryRoom+remote.RunTimeout) {
			break
		}
		one, err := du(ctx, []string{p})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			maps.Copy(out, one)
		}
	}
	return out, nil
}

// now is the time a scan's time left is counted from; tests set it.
var now = time.Now

// timeLeft reports whether ctx has at least d left before its deadline.
func timeLeft(ctx context.Context, d time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return !ok || deadline.Sub(now()) >= d
}

// duBatches splits paths into batches of up to n, none of which holds a
// path inside another of its own: du counts what it saw once, so it
// wouldn't size the second.
func duBatches(paths []string, n int) [][]string {
	paths = slices.Clone(paths)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	inside := func(a, b string) bool { return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") }
	var out [][]string
	for _, p := range paths {
		i := slices.IndexFunc(out, func(batch []string) bool {
			return len(batch) < n && !slices.ContainsFunc(batch, func(q string) bool { return inside(p, q) })
		})
		if i < 0 {
			out = append(out, nil)
			i = len(out) - 1
		}
		out[i] = append(out[i], p)
	}
	return out
}

// dockerContainers is where Docker keeps each container's settings, in
// its image, which is mounted there while Docker runs.
const dockerContainers = "/var/lib/docker/containers"

// containers lists the names of the containers the server's Docker has;
// ok is false when they can't be listed, as while Docker is stopped.
func (r sshFiles) containers(ctx context.Context) ([]string, bool, error) {
	res, err := r.s.Run(ctx, findBin, dockerContainers, "-mindepth", "2", "-maxdepth", "2", "-type", "f", "-name", "config.v2.json", "-print0")
	if err != nil {
		return nil, false, err
	}
	if res.ExitCode != 0 {
		return nil, false, nil
	}
	var files []string
	for name := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if name != "" && path.Dir(path.Dir(name)) == dockerContainers {
			files = append(files, name)
		}
	}
	data, err := r.s.ReadFiles(ctx, files)
	if errors.Is(err, remote.ErrFileTooLarge) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out []string
	for _, f := range files {
		var c struct {
			Name string `json:"Name"`
		}
		if err := json.Unmarshal(data[f], &c); err != nil || !strings.HasPrefix(c.Name, "/") {
			// One container that can't be read leaves which templates
			// are in use unknown, rather than its template left out.
			return nil, false, nil
		}
		out = append(out, strings.TrimPrefix(c.Name, "/"))
	}
	slices.Sort(out)
	return out, true, nil
}

// find lists the files of a directory of the server whose names match a
// pattern; a directory that isn't there has none.
func (r sshFiles) find(ctx context.Context, dir, pattern string) ([]string, error) {
	res, err := r.s.Run(ctx, findBin, dir, "-maxdepth", "1", "-type", "f", "-name", pattern, "-print0")
	if err != nil {
		return nil, err
	}
	// find exits with 1 when the directory isn't there, listing nothing.
	if res.ExitCode > 1 {
		return nil, fmt.Errorf("listing %s on the Unraid server: %s", dir, res.Stderr)
	}
	var out []string
	for name := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if name != "" && path.Dir(name) == dir {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}
