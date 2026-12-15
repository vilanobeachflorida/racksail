package usb

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ConfigDir holds what a server that runs from a stick knows of itself: its
// Config, and the administrator's accounts entries. The boot script puts it
// there from the stick's settings.
const (
	ConfigDir   = "/etc/racksail-usb"
	ConfigFile  = ConfigDir + "/server.json"
	accountsDir = ConfigDir + "/accounts"
)

// Config is what Racksail itself needs to know before its data is there.
type Config struct {
	// Admin is the user who administers the server over SSH and at its
	// screen.
	Admin string `json:"admin,omitempty"`
	// Pool is where the server's data is. Without it, the server is new.
	Pool *Pool `json:"pool,omitempty"`
}

// The types of data pools.
const (
	PoolBtrfs = "btrfs"
	PoolMD    = "mdadm"
	PoolZFS   = "zfs"
	// PoolSingle is one disk with a file system of its own, as a cache disk
	// of Unraid's often is.
	PoolSingle = "disk"
)

// Pool is the pool that holds a server's data, with what it takes to bring
// it up before anything else runs.
type Pool struct {
	// Name is what the storage module calls it.
	Name string `json:"name"`
	// Mount is the name its file system is mounted under, beside the other
	// pools, when that isn't the pool's: a single disk has its own place
	// there, and the pool shows it.
	Mount string `json:"mount,omitempty"`
	Type  string `json:"type"`
	// UUID is the file system's, or a ZFS pool's number.
	UUID string `json:"uuid"`
	// Array is an mdadm array's UUID.
	Array string `json:"array,omitempty"`
	// FSType is the file system, and Options what it is mounted with.
	FSType  string   `json:"fsType"`
	Options []string `json:"options,omitempty"`
	// Disks are the disks' serial numbers and models, to say which ones are
	// missing.
	Disks []PoolDisk `json:"disks"`
}

// PoolDisk is a disk of the data pool.
type PoolDisk struct {
	Serial string `json:"serial"`
	Model  string `json:"model,omitempty"`
}

var (
	userPattern    = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)
	fsUUIDPattern  = lazyregexp.New(`^[0-9A-Fa-f]{4,12}(-[0-9A-Fa-f]{4,12}){1,4}$`)
	zpoolIDPattern = lazyregexp.New(`^[0-9]{1,20}$`)
	optionPattern  = lazyregexp.New(`^[a-z][a-z0-9_]*(=[A-Za-z0-9:._-]+)?$`)
)

// Validate checks what is read off a stick, since it ends up in commands.
func (c Config) Validate() error {
	if c.Admin != "" && !userPattern.MatchString(c.Admin) {
		return fmt.Errorf("the administrator %q: %w", c.Admin, system.ErrInvalid)
	}
	if c.Pool == nil {
		return nil
	}
	return c.Pool.Validate()
}

// MountName is the name of the pool's folder in system.DataDisksDir.
func (p Pool) MountName() string {
	if p.Mount != "" {
		return p.Mount
	}
	return p.Name
}

// Missing returns the pool's disks that aren't among those of a server. A
// disk without a serial number is only told apart by its model.
func (p Pool) Missing(disks []system.Disk) []PoolDisk {
	return slices.DeleteFunc(slices.Clone(p.Disks), func(d PoolDisk) bool {
		return slices.ContainsFunc(disks, func(have system.Disk) bool {
			return have.Serial == d.Serial && (d.Serial != "" || have.Model == d.Model)
		})
	})
}

// Validate checks that the pool is one a server's data can be on.
func (p Pool) Validate() error {
	ok := fsUUIDPattern.MatchString(p.UUID)
	switch p.Type {
	case PoolBtrfs:
		ok = ok && p.FSType == "btrfs"
	case PoolMD:
		ok = ok && system.ValidMDUUID(p.Array) && system.ValidMDName(p.Name) && slices.Contains([]string{"btrfs", "ext4", "xfs"}, p.FSType)
	case PoolSingle:
		ok = ok && slices.Contains([]string{"btrfs", "ext4", "xfs"}, p.FSType)
	case PoolZFS:
		ok = zpoolIDPattern.MatchString(p.UUID) && system.ValidZPoolName(p.Name) && p.FSType == "zfs"
	default:
		ok = false
	}
	for _, name := range []string{p.Name, p.MountName()} {
		ok = ok && name != "" && path.Base(name) == name && !strings.HasPrefix(name, ".")
	}
	for _, o := range p.Options {
		ok = ok && optionPattern.MatchString(o)
	}
	if !ok {
		return fmt.Errorf("the data pool %q (%s, %s %s): %w", p.Name, p.Type, p.FSType, p.UUID, system.ErrInvalid)
	}
	return nil
}

// ParseConfig reads a Config.
func ParseConfig(data []byte) (Config, error) {
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, fmt.Errorf("reading the stick's settings: %w", err)
	}
	return c, c.Validate()
}

// Encode renders the Config.
func (c Config) Encode() ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	return append(data, '\n'), err
}

// Entry is a file, folder or link of a server's settings.
type Entry struct {
	// Path is where it belongs on the server.
	Path     string
	Mode     fs.FileMode
	UID, GID int
	// Target is where a link leads.
	Target string
	Data   []byte
}

// keptFiles are what the stick keeps of a server: its name and identity,
// its network, its clock, keyboard and language, the keys SSH and browsers
// know it by, where the panel answers, who may reach it, and how its
// administrator signs in. Everything else Racksail writes again from its
// database, once the data pool is there.
var keptFiles = []string{
	"/etc/hostname", "/etc/hosts", "/etc/machine-id", "/etc/localtime", "/etc/timezone",
	"/etc/default/keyboard", "/etc/default/locale", "/etc/locale.conf", "/etc/locale.gen", "/etc/vconsole.conf",
	"/etc/ssh/ssh_host_*", sshConfig, system.SSHConfigDir + "/*.conf", system.NetworkdDir + "/*", system.TimesyncdDropIn,
	adminSudoFile, ConfigFile, accountsDir + "/*",
	system.ConfigFile, panelCert, panelKey, system.FirewallBootFile,
}

// sshConfig has the SSH server's settings. Until someone changes them they
// are those of its package, which the image has.
const (
	sshConfig        = "/etc/ssh/sshd_config"
	packageSSHConfig = "/usr/share/openssh/sshd_config"
)

// ownSSHFiles starts the names of the files Racksail writes for the logins
// in its database, next to those someone made by hand.
const ownSSHFiles = system.SSHConfigDir + "/racksail-"

// The panel's own certificate and its key, which are the panel's user's.
const (
	panelCertDir = system.StateDir + "/tls"
	panelCert    = panelCertDir + "/panel.crt"
	panelKey     = panelCertDir + "/panel.key"
)

// adminSudoFile lets an administrator who signs in with a key use sudo, as
// the installer writes it.
const adminSudoFile = "/etc/sudoers.d/racksail-admin"

// imageFiles are the files of those folders that come with the image.
var imageFiles = []string{DefaultNetworkFile}

// DefaultNetworkFile asks for an address on every wired port until the
// server has a network configuration of its own.
const DefaultNetworkFile = system.NetworkdDir + "/95-racksail-dhcp.network"

// maxSettings is far more than the settings of any server take.
const maxSettings = 4 << 20

// adminHome returns the administrator's folder and the files in it the
// stick keeps.
func adminHome(admin string) []string {
	home := "/home/" + admin
	return []string{home, home + "/.ssh", home + "/.ssh/authorized_keys"}
}

// Kept reports whether a path is one of those the settings of a server with
// that administrator hold.
func Kept(p, admin string) bool {
	if path.Clean(p) != p || slices.Contains(imageFiles, p) || strings.HasPrefix(p, ownSSHFiles) {
		return false
	}
	if admin != "" && slices.Contains(adminHome(admin), p) {
		return true
	}
	return slices.ContainsFunc(keptFiles, func(pattern string) bool {
		ok, err := path.Match(pattern, p)
		return ok && err == nil
	})
}

// Collect reads a server's settings off it, in the order of their paths.
func Collect(ctx context.Context, files system.Files) ([]Entry, error) {
	raw, err := files.ReadFile(ctx, ConfigFile, maxSettings)
	if err != nil {
		return nil, err
	}
	cfg, err := ParseConfig(raw)
	if err != nil {
		return nil, err
	}
	var out []Entry
	add := func(p string) error {
		e, err := readEntry(ctx, files, p)
		if errors.Is(err, system.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(p, accountsDir):
			return nil
		case path.Dir(p) == panelCertDir && !e.Mode.IsRegular():
			// The panel's user could put a link in the place of its files.
			return nil
		case p == sshConfig:
			if original, err := files.ReadFile(ctx, packageSSHConfig, maxSettings); err == nil && bytes.Equal(original, e.Data) {
				return nil
			}
		case p == system.FirewallBootFile:
			// A server that keeps nothing else starts without rules too.
			if e.Data = shortRules(e.Data); cfg.Pool == nil || len(e.Data) > maxRules {
				return nil
			}
		}
		out = append(out, e)
		return nil
	}
	for _, pattern := range keptFiles {
		dir, name := path.Split(pattern)
		if !strings.Contains(name, "*") {
			if err := add(pattern); err != nil {
				return nil, err
			}
			continue
		}
		list, err := files.ReadDir(ctx, path.Clean(dir))
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, f := range list {
			if Kept(f.Path, "") && !f.IsDir() {
				if err := add(f.Path); err != nil {
					return nil, err
				}
			}
		}
	}
	if cfg.Admin != "" {
		for _, p := range adminHome(cfg.Admin) {
			if err := add(p); err != nil {
				return nil, err
			}
		}
		accounts, err := readAccounts(ctx, files, "")
		if err != nil {
			return nil, err
		}
		accounts = accounts.Only(cfg.Admin)
		for _, f := range accountFiles {
			if data := *f.of(&accounts); len(data) > 0 {
				out = append(out, Entry{Path: path.Join(accountsDir, path.Base(f.Path)), Mode: 0o600, Data: data})
			}
		}
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func readEntry(ctx context.Context, files system.Files, p string) (Entry, error) {
	info, err := files.Stat(ctx, p)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Path: p, Mode: info.Mode, UID: info.UID, GID: info.GID, Target: info.Target}
	if info.Mode.IsRegular() {
		most := int64(maxSettings)
		if p == system.FirewallBootFile {
			most = 64 << 20
		}
		e.Data, err = files.ReadFile(ctx, p, most)
	}
	return e, err
}

// maxRules is far more than the firewall rules of any server take without
// their long lists.
const maxRules = 1 << 20

// shortRules leaves the long lists of addresses, such as those of a whole
// country, out of a server's firewall rules, so that they fit on the stick.
// They are for a server that waits for its data: the pool has all of them.
func shortRules(script []byte) []byte {
	const longest = 4 << 10
	var out []byte
	for line := range bytes.Lines(script) {
		if len(line) <= longest || !bytes.HasPrefix(line, []byte("add element ")) {
			out = append(out, line...)
		}
	}
	return out
}

// readAccounts reads the files that name users and groups below dir.
func readAccounts(ctx context.Context, files system.Files, dir string) (Accounts, error) {
	var a Accounts
	for _, f := range accountFiles {
		p := f.Path
		if dir != "" {
			p = path.Join(dir, path.Base(f.Path))
		}
		data, err := files.ReadFile(ctx, p, maxSettings)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return Accounts{}, err
		}
		*f.of(&a) = data
	}
	return a, nil
}

// Pack puts settings in an archive the boot script unpacks over the image.
// The same settings always make the same archive, so one that changed
// tells there is something to write to the stick.
func Pack(entries []Entry) ([]byte, error) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{
			Name: strings.TrimPrefix(e.Path, "/"), Mode: int64(e.Mode.Perm()), Uid: e.UID, Gid: e.GID,
			ModTime: time.Unix(0, 0), Format: tar.FormatPAX,
		}
		switch {
		case e.Mode.IsDir():
			h.Typeflag, h.Name = tar.TypeDir, h.Name+"/"
		case e.Mode&fs.ModeSymlink != 0:
			h.Typeflag, h.Linkname = tar.TypeSymlink, e.Target
		case e.Mode.IsRegular():
			h.Typeflag, h.Size = tar.TypeReg, int64(len(e.Data))
		default:
			return nil, fmt.Errorf("%s is neither a file nor a folder or link: %w", e.Path, system.ErrInvalid)
		}
		if err := w.WriteHeader(h); err != nil {
			return nil, fmt.Errorf("packing %s: %w", e.Path, err)
		}
		if _, err := w.Write(e.Data); err != nil && h.Typeflag == tar.TypeReg {
			return nil, fmt.Errorf("packing %s: %w", e.Path, err)
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if b.Len() > maxSettings {
		return nil, fmt.Errorf("the settings take %d bytes: %w", b.Len(), system.ErrTooLarge)
	}
	return b.Bytes(), nil
}

// Unpack reads an archive Pack made. Files that aren't settings are left
// out: another version of Racksail may keep more of them, and the archive
// may come from anywhere.
func Unpack(data []byte) ([]Entry, Config, error) {
	var all []Entry
	var cfg Config
	r := tar.NewReader(io.LimitReader(bytes.NewReader(data), maxSettings))
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, Config{}, fmt.Errorf("reading the settings: %w", err)
		}
		e := Entry{Path: "/" + strings.TrimSuffix(h.Name, "/"), Mode: fs.FileMode(h.Mode).Perm(), UID: h.Uid, GID: h.Gid}
		switch h.Typeflag {
		case tar.TypeDir:
			e.Mode |= fs.ModeDir
		case tar.TypeSymlink:
			e.Mode |= fs.ModeSymlink
			e.Target = h.Linkname
		case tar.TypeReg:
			if e.Data, err = io.ReadAll(r); err != nil {
				return nil, Config{}, fmt.Errorf("reading %s of the settings: %w", e.Path, err)
			}
		default:
			return nil, Config{}, fmt.Errorf("%s of the settings is neither a file nor a folder or link: %w", e.Path, system.ErrInvalid)
		}
		if e.Path == ConfigFile {
			if cfg, err = ParseConfig(e.Data); err != nil {
				return nil, Config{}, err
			}
		}
		all = append(all, e)
	}
	return slices.DeleteFunc(all, func(e Entry) bool { return !Kept(e.Path, cfg.Admin) }), cfg, nil
}

// checksum is the SHA-256 of data, as sha256sum writes it.
func checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
