package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Importer is what provide.importer providers implement: a source that
// migrations import from, such as another panel reached over SSH or its
// API, its backup archives, or a home server's disks. The migration module
// provides the sources it comes with, and add-ons can provide more. Open
// connects one with the settings saved for a migration: a built-in
// importer gets them with references in their secret fields, an add-on
// with the values filled in. The migration uses every importer through
// ScopedImporter, which RemoteImporter is for add-ons.
//
// What a source holds is described in the items of the portable account
// archive, so the modules that import archives import migrations too.
type Importer interface {
	// Scan reads what the source holds, changing nothing there.
	Scan(ctx context.Context) (*ImportInventory, error)
	// Transfers says how the data of the items chosen for import comes
	// over. The migration copies it into its staging directory, or takes
	// it where it is, and copies what changed again just before cutover.
	Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]ImportTransfer, error)
}

// ImportInventory is what a source holds.
type ImportInventory struct {
	Source capabilities.ArchiveSource `json:"source" doc:"What the source is"`
	// Accounts are its accounts, each with what it has.
	Accounts []ImportAccount `json:"accounts" doc:"The source's accounts with what each has"`
	// Items are what it holds besides its accounts, of types imported at
	// the server or a reseller (ItemType.At): its plans, which
	// the migration imports for the server or a reseller people choose,
	// and a home server's pools, share users, shares, apps and VMs, which
	// it imports for the server.
	Items []capabilities.ArchiveItem `json:"items,omitempty" doc:"What the source holds besides its accounts, such as plans, pools, shares, apps and VMs"`
	// Warnings are what won't come over as it is, for the migration's plan.
	Warnings []ImportWarning `json:"warnings,omitempty" doc:"What won't come over as it is"`
}

// ImportAccount is an account of a source and what it has.
type ImportAccount struct {
	// Account's Slug is the account's name on the source, which the
	// migration keeps when it is free and a valid slug here, and has
	// people choose another otherwise. Its Plan is the key of one of the
	// source's plan items.
	Account capabilities.ArchivedAccount `json:"account" doc:"The account, by its name on the source"`
	// Items are of types imported at an account.
	Items []capabilities.ArchiveItem `json:"items" doc:"What the account has"`
}

// Validate checks the source and every item of the inventory: item keys
// are unique in it, since transfers refer to items by key alone, accounts
// have items of types imported at an account and the source the rest, the
// plans accounts are on are among them, its pools are valid, and no two
// places in them, which mounted and adopt transfers' paths start with,
// have one name.
func (inv *ImportInventory) Validate() error {
	var errs []error
	if err := inv.Source.Validate(); err != nil {
		errs = append(errs, err)
	}
	seen := map[string]capabilities.ItemType{}
	check := func(where string, items []capabilities.ArchiveItem, at func(capabilities.ItemType) bool) {
		for _, it := range items {
			if err := it.Validate(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", where, err))
				continue
			}
			if _, dup := seen[it.Key]; dup {
				errs = append(errs, fmt.Errorf("%s: two items are %s", where, it.Key))
			}
			seen[it.Key] = it.Type
			if !at(it.Type) {
				errs = append(errs, fmt.Errorf("%s: item %s is a %s, which doesn't belong there", where, it.Key, it.Type))
			}
		}
	}
	check("the source", inv.Items, func(t capabilities.ItemType) bool {
		return t.At(store.ScopeServer) || t.At(store.ScopeReseller)
	})
	for _, acct := range inv.Accounts {
		if strings.TrimSpace(acct.Account.Slug) == "" {
			errs = append(errs, errors.New("an account of the source has no name"))
			continue
		}
		where := "account " + acct.Account.Slug
		check(where, acct.Items, func(t capabilities.ItemType) bool { return t.At(store.ScopeAccount) })
		if plan := acct.Account.Plan; plan != "" && seen[plan] != capabilities.ItemPlan {
			errs = append(errs, fmt.Errorf("%s is on %s, which isn't one of the source's plans", where, plan))
		}
	}
	places := map[string]string{}
	for _, it := range inv.Items {
		if it.Type != capabilities.ItemPool || it.Pool == nil {
			continue
		}
		if err := it.Pool.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("the source: item %s: %w", it.Key, err))
			continue
		}
		for _, place := range it.Pool.Places() {
			if other, taken := places[place]; taken {
				errs = append(errs, fmt.Errorf("the source: the pools %s and %s both have a place called %s", other, it.Key, place))
			}
			places[place] = it.Key
		}
	}
	return errors.Join(errs...)
}

// ImportWarning is something of the source that won't come over as it is.
type ImportWarning struct {
	// Item is the key of the item it is about, if any.
	Item    string `json:"item,omitempty" doc:"The key of the item it is about"`
	Message string `json:"message" doc:"What won't come over, and what happens instead"`
}

// TransferMethod is how data comes over from a source.
type TransferMethod string

// Transfer methods.
const (
	// TransferRsync copies a directory or file over SSH with rsync.
	TransferRsync TransferMethod = "rsync"
	// TransferDump runs a command on the source over SSH, such as
	// mysqldump, and keeps what it writes.
	TransferDump TransferMethod = "dump"
	// TransferIMAP copies a mailbox from an IMAP server.
	TransferIMAP TransferMethod = "imap"
	// TransferDownload fetches a file over HTTPS, such as the backup of an
	// account a cPanel server makes through its WHM API token: as an
	// item's data, or, with an ID, as an archive the archive transfers
	// take data out of.
	TransferDownload TransferMethod = "download"
	// TransferArchive takes a directory or file out of an archive: one a
	// person uploaded, or one a download fetched.
	TransferArchive TransferMethod = "archive"
	// TransferMounted copies from the source's disks moved into this
	// server, such as an Unraid server's, which the storage module mounts
	// read-only for the migration (StorageAllocation.Adopt).
	TransferMounted TransferMethod = "mounted"
	// TransferAdopt takes data where it is on the source's disks, without
	// copying it, for disks that stay and become a pool of this server's,
	// as an imported Unraid array's do: the import gets it as
	// capabilities.ImportData with InPlace.
	TransferAdopt TransferMethod = "adopt"
)

// TransferMethods lists every transfer method.
var TransferMethods = []TransferMethod{TransferRsync, TransferDump, TransferIMAP, TransferDownload, TransferArchive, TransferMounted, TransferAdopt}

// ImportTransfer says how some of an item's data comes over.
type ImportTransfer struct {
	// Item and Data are the key of the item and the name of its data the
	// transfer fills. A download that archive transfers take data out of
	// fills none and has an ID instead.
	Item string `json:"item,omitempty" doc:"The key of the item whose data it is"`
	Data string `json:"data,omitempty" doc:"The name of the item's data it fills" example:"files"`
	// ID names a download, for the archive transfers that take data out
	// of it.
	ID     string         `json:"id,omitempty" doc:"The name of a download that archive transfers take data out of" example:"acme-backup"`
	Method TransferMethod `json:"method" enum:"rsync,dump,imap,download,archive,mounted,adopt" doc:"How the data comes over"`
	// SSH is how rsync and dump transfers reach the source.
	SSH *SSHEndpoint `json:"ssh,omitempty" doc:"How the source is reached over SSH"`
	// HTTP is what a download fetches.
	HTTP *HTTPEndpoint `json:"http,omitempty" doc:"What a download fetches over HTTPS"`
	// IMAP is the server and user a mailbox is copied from.
	IMAP *IMAPEndpoint `json:"imap,omitempty" doc:"The IMAP server and user a mailbox is copied from"`
	// Path is, for rsync, the absolute path on the source; for archive,
	// the path inside the archive; and for mounted and adopt, the path in
	// the source's pools, starting with the name of a place in one
	// (PoolItem.Places): the pool's name for data anywhere in it, such as
	// array/media, or the slot of a parity pool's data disk, such as
	// disk1/appdata/jellyfin.
	Path string `json:"path,omitempty" doc:"The path on the source, inside the archive, or in the source's pools, starting with a pool's name or a disk's slot" example:"/home/acme/public_html"`
	// Archive is the ID of the download an archive transfer takes data
	// out of; the archive a person uploaded when empty.
	Archive string `json:"archive,omitempty" doc:"The download an archive transfer takes data out of; the uploaded archive when left out"`
	// Exclude are patterns of what rsync and copies leave out, such as
	// caches.
	Exclude []string `json:"exclude,omitempty" doc:"Patterns of what is left out"`
	// Command is what a dump runs on the source, as an argument vector.
	Command []string `json:"command,omitempty" doc:"What a dump runs on the source, as an argument vector"`
	// SizeBytes estimates what comes over, for the plan.
	SizeBytes int64 `json:"sizeBytes,omitempty" doc:"About how much comes over, in bytes"`
}

// SSHEndpoint is how a source is reached over SSH.
type SSHEndpoint struct {
	Host string `json:"host" doc:"The source's address" example:"old.example.com"`
	Port int    `json:"port,omitempty" doc:"Its SSH port; 22 when left out"`
	User string `json:"user" doc:"The user to sign in as" example:"root"`
	// HostKey is the SHA256 fingerprint of the source's host key, which
	// every connection checks.
	HostKey string `json:"hostKey" doc:"The SHA256 fingerprint of the source's host key" example:"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"`
	// Key and Password name the secret setting it signs in with.
	Key      SecretSetting `json:"key,omitempty" doc:"The secret setting that holds the private key it signs in with" example:"ssh.key"`
	Password SecretSetting `json:"password,omitempty" doc:"The secret setting that holds the password it signs in with" example:"ssh.password"`
}

// HTTPEndpoint is a file a download fetches over HTTPS.
type HTTPEndpoint struct {
	URL string `json:"url" doc:"What is fetched, over HTTPS" example:"https://old.example.com:2087/download?file=backup-acme.tar.gz"`
	// CertSHA256 pins the source's certificate by the SHA-256 of its DER,
	// in hex, for sources whose certificates no authority signed, such as
	// WHM on its own port; the system's roots check it otherwise.
	CertSHA256 string `json:"certSha256,omitempty" doc:"The SHA-256 of the source's certificate, for one no authority signed"`
	// Header, Prefix and Secret sign the request in: the header holds
	// Prefix followed by the secret's value, such as Authorization with
	// "whm root:" and the WHM API token.
	Header string        `json:"header,omitempty" doc:"The header that signs the request in" example:"Authorization"`
	Prefix string        `json:"prefix,omitempty" doc:"What the header holds before the secret" example:"whm root:"`
	Secret SecretSetting `json:"secret,omitempty" doc:"The secret setting whose value the header holds" example:"apiToken"`
}

// IMAPEndpoint is an IMAP server a mailbox is copied from.
type IMAPEndpoint struct {
	Host     string `json:"host" doc:"The IMAP server" example:"mail.example.com"`
	Port     int    `json:"port,omitempty" doc:"Its port; 993 when left out"`
	Username string `json:"username" doc:"The mailbox's user"`
	// Password names the secret setting of the mailbox's password. When it
	// is left out, people type the password on the migration's mapping
	// screen, and the migration keeps it as its own secret.
	Password SecretSetting `json:"password,omitempty" doc:"The secret setting that holds the mailbox's password; people type it when left out"`
}

// SecretSetting names one of an importer's secret settings by its path in
// the settings, such as "password" or "ssh.key". Transfers sign in with
// secrets named this way, never by value or reference, so a source only
// ever reaches the migration's own secrets: ImportScope.Ref resolves the
// name against the settings the migration saved, whose secret fields the
// change pipeline only lets hold references to the migration's own
// secrets, and refuses anything else. Add-ons, which get their settings
// with the values filled in, name them the same way.
type SecretSetting string

var secretSettingPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*(\.[A-Za-z][A-Za-z0-9_-]*)*$`)

// Valid reports whether s is a settings path.
func (s SecretSetting) Valid() bool { return secretSettingPattern.MatchString(string(s)) }

var (
	transferIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	headerPattern     = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	certPattern       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hostPattern       = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9])?)*\.?$`)
)

// what names the transfer in messages.
func (t ImportTransfer) what() string {
	if t.Item != "" {
		return t.Item
	}
	return t.ID
}

// SecretSettings lists the secret settings the transfer signs in with.
func (t ImportTransfer) SecretSettings() []SecretSetting {
	var out []SecretSetting
	add := func(s SecretSetting) {
		if s != "" {
			out = append(out, s)
		}
	}
	if t.SSH != nil {
		add(t.SSH.Key)
		add(t.SSH.Password)
	}
	if t.HTTP != nil {
		add(t.HTTP.Secret)
	}
	if t.IMAP != nil {
		add(t.IMAP.Password)
	}
	return out
}

// Validate checks that a transfer says what it fills, has what its method
// needs and nothing it doesn't, and that its paths stay where its method
// keeps them.
func (t ImportTransfer) Validate() error {
	if !slices.Contains(TransferMethods, t.Method) {
		return fmt.Errorf("the transfer of %s has the method %q", t.what(), t.Method)
	}
	if t.Method == TransferDownload && t.ID != "" {
		if t.Item != "" || t.Data != "" || !transferIDPattern.MatchString(t.ID) {
			return fmt.Errorf("the download %q is an archive for other transfers, so it fills no item's data itself", t.ID)
		}
	} else if t.Item == "" || t.Data == "" || t.ID != "" {
		return errors.New("a transfer needs the item and the data it fills")
	}
	if (t.SSH != nil) != (t.Method == TransferRsync || t.Method == TransferDump) ||
		(t.HTTP != nil) != (t.Method == TransferDownload) || (t.IMAP != nil) != (t.Method == TransferIMAP) ||
		(len(t.Command) > 0) != (t.Method == TransferDump) || t.Archive != "" && t.Method != TransferArchive {
		return fmt.Errorf("the %s transfer of %s has what another method needs, or lacks its own", t.Method, t.what())
	}
	for _, s := range t.SecretSettings() {
		if !s.Valid() {
			return fmt.Errorf("the %s transfer of %s signs in with %q, which isn't the path of a setting", t.Method, t.what(), s)
		}
	}
	for _, x := range t.Exclude {
		if strings.TrimSpace(x) == "" || strings.ContainsAny(x, "\r\n\x00") {
			return fmt.Errorf("the %s transfer of %s leaves out %q, which isn't a pattern", t.Method, t.what(), x)
		}
	}
	switch t.Method {
	case TransferRsync, TransferDump:
		if t.SSH.Host == "" || t.SSH.User == "" || t.SSH.HostKey == "" {
			return fmt.Errorf("the %s transfer of %s needs the source's address, user and host key", t.Method, t.what())
		}
		if err := remoteHost(t.SSH.Host); err != nil {
			return fmt.Errorf("the %s transfer of %s: %w", t.Method, t.what(), err)
		}
		if t.SSH.Key == "" && t.SSH.Password == "" {
			return fmt.Errorf("the %s transfer of %s needs a key or a password to sign in with", t.Method, t.what())
		}
		if t.Method == TransferRsync && (!path.IsAbs(t.Path) || path.Clean(t.Path) != t.Path) {
			return fmt.Errorf("the rsync transfer of %s needs a clean absolute path on the source", t.what())
		}
		if t.Method == TransferDump && !path.IsAbs(t.Command[0]) {
			return fmt.Errorf("the dump of %s needs a command starting with an absolute path", t.what())
		}
	case TransferIMAP:
		if t.IMAP.Host == "" || t.IMAP.Username == "" {
			return fmt.Errorf("the IMAP transfer of %s needs the server and the user", t.what())
		}
		if err := remoteHost(t.IMAP.Host); err != nil {
			return fmt.Errorf("the IMAP transfer of %s: %w", t.what(), err)
		}
	case TransferDownload:
		if err := t.HTTP.validate(); err != nil {
			return fmt.Errorf("the download of %s: %w", t.what(), err)
		}
	case TransferArchive:
		if clean, err := capabilities.CleanRelativePath(t.Path); err != nil || clean == "" || clean != t.Path {
			return fmt.Errorf("the archive transfer of %s needs a clean path inside the archive", t.what())
		}
		if t.Archive != "" && !transferIDPattern.MatchString(t.Archive) {
			return fmt.Errorf("the archive transfer of %s takes data out of %q, which isn't a download's name", t.what(), t.Archive)
		}
	case TransferMounted, TransferAdopt:
		if clean, err := capabilities.CleanRelativePath(t.Path); err != nil || clean == "" || clean != t.Path {
			return fmt.Errorf("the %s transfer of %s needs a clean path below the source's mounted disks", t.Method, t.what())
		}
	}
	return nil
}

// Under returns where a mounted or adopt transfer's data is on this
// server, with mounts saying where the places of the source's pools are
// mounted, by the names paths start with, as StorageAllocation.Adopt
// answers.
func (t ImportTransfer) Under(mounts map[string]string) (string, error) {
	if t.Method != TransferMounted && t.Method != TransferAdopt {
		return "", fmt.Errorf("the %s transfer of %s isn't of the source's mounted disks", t.Method, t.what())
	}
	clean, err := capabilities.CleanRelativePath(t.Path)
	if err != nil || clean == "" {
		return "", fmt.Errorf("the %s transfer of %s needs a path in the source's pools", t.Method, t.what())
	}
	place, rest, _ := strings.Cut(clean, "/")
	dir, ok := mounts[place]
	if !ok {
		return "", fmt.Errorf("the %s transfer of %s is in %s, which isn't a place of the source's pools mounted here", t.Method, t.what(), place)
	}
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return "", fmt.Errorf("%s is mounted at %q, which isn't a clean absolute path", place, dir)
	}
	return path.Join(dir, rest), nil
}

func (h *HTTPEndpoint) validate() error {
	u, err := url.Parse(h.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%q isn't an https URL without credentials in it", h.URL)
	}
	if err := remoteHost(u.Hostname()); err != nil {
		return err
	}
	switch {
	case h.CertSHA256 != "" && !certPattern.MatchString(h.CertSHA256):
		return errors.New("the certificate's SHA-256 isn't 64 hex digits")
	case (h.Header == "") != (h.Secret == ""):
		return errors.New("a header signs the request in with a secret setting, and a secret setting needs its header")
	case h.Header != "" && !headerPattern.MatchString(h.Header):
		return fmt.Errorf("%q isn't a header name", h.Header)
	case strings.ContainsAny(h.Prefix, "\r\n\x00"):
		return errors.New("the header's prefix has a line break")
	case h.Prefix != "" && h.Header == "":
		return errors.New("a prefix needs the header it goes in")
	}
	return nil
}

// numericLabel is a label the C library reads as a number, which makes a
// name it ends an address in shorthand, such as 127.1 or 0x7f.1, however
// many labels it has.
var numericLabel = regexp.MustCompile(`^([0-9]+|0[xX][0-9A-Fa-f]*)$`)

// remoteHost refuses hosts written as this server itself rather than a
// source: loopback and unspecified addresses, link-local ones, where cloud
// machines answer metadata, multicast ones, localhost, and names that end
// in a number, which ssh, rsync and curl read as addresses in shorthand.
// The addresses names resolve to are checked with SourceAddress when the
// migration connects.
func remoteHost(host string) error {
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return SourceAddress(addr, nil)
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	labels := strings.Split(name, ".")
	switch {
	case !hostPattern.MatchString(host):
		return fmt.Errorf("%q isn't a host name or an address", host)
	case numericLabel.MatchString(labels[len(labels)-1]):
		return fmt.Errorf("%s isn't a host name, and addresses are written in full", host)
	case name == "localhost" || strings.HasSuffix(name, ".localhost"):
		return fmt.Errorf("%s is this server", host)
	}
	return nil
}

// SourceAddress checks an address a source is reached at, as written in a
// transfer or as its name resolved when the migration connects, which then
// connects to the address it checked: never loopback or unspecified, nor
// one of own, this server's addresses, nor link-local, where cloud machines
// answer metadata, nor multicast. Sources may be on private networks, as
// the server a home server replaces often is.
func SourceAddress(addr netip.Addr, own []netip.Addr) error {
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsMulticast() {
		return fmt.Errorf("%s isn't an address a source is reached at", addr)
	}
	for _, mine := range own {
		if mine.Unmap().WithZone("") == addr {
			return fmt.Errorf("%s is one of this server's own addresses", addr)
		}
	}
	return nil
}

// ValidateTransfers checks transfers on their own and together: each item's
// data is filled once, downloads have names of their own, and archive
// transfers take data out of downloads among them.
func ValidateTransfers(ts []ImportTransfer) error {
	var errs []error
	filled := map[string]bool{}
	downloads := map[string]bool{}
	for _, t := range ts {
		if t.Method == TransferDownload && t.ID != "" {
			if downloads[t.ID] {
				errs = append(errs, fmt.Errorf("two downloads are called %s", t.ID))
			}
			downloads[t.ID] = true
		}
	}
	for _, t := range ts {
		if err := t.Validate(); err != nil {
			errs = append(errs, err)
			continue
		}
		if t.Item != "" {
			key := t.Item + " " + t.Data
			if filled[key] {
				errs = append(errs, fmt.Errorf("two transfers fill the %s data of %s", t.Data, t.Item))
			}
			filled[key] = true
		}
		if t.Archive != "" && !downloads[t.Archive] {
			errs = append(errs, fmt.Errorf("the archive transfer of %s takes data out of %s, which no download fetches", t.Item, t.Archive))
		}
	}
	return errors.Join(errs...)
}

// ImportScope is the migration an importer was opened for, which owns
// every secret the importer's transfers may sign in with.
type ImportScope struct {
	// Migration is the ID of the migration resource.
	Migration store.ID
	// Settings are the importer's settings as the migration saved them,
	// with references in their secret fields.
	Settings json.RawMessage
}

// Ref returns the reference the saved settings hold at a secret setting's
// path, refusing a setting that holds none, and a reference to a secret of
// anything but the migration.
func (s ImportScope) Ref(setting SecretSetting) (secrets.Ref, error) {
	if !setting.Valid() {
		return "", fmt.Errorf("%q isn't the path of a setting", setting)
	}
	var doc any
	if len(s.Settings) > 0 {
		if err := json.Unmarshal(s.Settings, &doc); err != nil {
			return "", fmt.Errorf("the importer's settings: %w", err)
		}
	}
	for part := range strings.SplitSeq(string(setting), ".") {
		obj, ok := doc.(map[string]any)
		if !ok {
			doc = nil
			break
		}
		doc = obj[part]
	}
	value, ok := doc.(string)
	if !ok || value == "" {
		return "", fmt.Errorf("the importer's settings hold no secret at %s", setting)
	}
	ref := secrets.Ref(value)
	if owner, _, err := ref.Parse(); err != nil || owner != s.Migration {
		return "", fmt.Errorf("the setting %s doesn't refer to a secret of the migration", setting)
	}
	return ref, nil
}

// Check checks that every secret a transfer signs in with is one of the
// migration's own.
func (s ImportScope) Check(t ImportTransfer) error {
	for _, setting := range t.SecretSettings() {
		if _, err := s.Ref(setting); err != nil {
			return fmt.Errorf("the %s transfer of %s: %w", t.Method, t.what(), err)
		}
	}
	return nil
}

// ScopedImporter checks what an importer opened for a migration answers: an
// inventory that validates, and transfers that fill only data the items
// asked about have, and sign in with the migration's own secrets alone. The
// migration uses every importer through it, built-in or an add-on's.
func ScopedImporter(imp Importer, scope ImportScope) Importer {
	return scopedImporter{imp: imp, scope: scope}
}

type scopedImporter struct {
	imp   Importer
	scope ImportScope
}

func (s scopedImporter) Scan(ctx context.Context) (*ImportInventory, error) {
	inv, err := s.imp.Scan(ctx)
	if err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, errors.New("the source answered with no inventory")
	}
	if err := inv.Validate(); err != nil {
		return nil, fmt.Errorf("the source's inventory isn't valid: %w", err)
	}
	return inv, nil
}

func (s scopedImporter) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]ImportTransfer, error) {
	out, err := s.imp.Transfers(ctx, items)
	if err != nil {
		return nil, err
	}
	if err := ValidateTransfers(out); err != nil {
		return nil, fmt.Errorf("the source answered with transfers that aren't valid: %w", err)
	}
	asked := map[string]capabilities.ArchiveItem{}
	for _, it := range items {
		asked[it.Key] = it
	}
	for _, t := range out {
		if t.Item != "" {
			it, ok := asked[t.Item]
			if !ok {
				return nil, fmt.Errorf("the source answered with a transfer for %s, which wasn't asked about", t.Item)
			}
			if _, ok := it.DataNamed(t.Data); !ok {
				return nil, fmt.Errorf("the source answered with a transfer of the %s data of %s, which has none of that name", t.Data, t.Item)
			}
		}
		if err := s.scope.Check(t); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// The methods of provide.importer, as add-ons answer them at
// POST /provide/importer/<method>.
const (
	// MethodImportScan takes nothing and answers with an ImportInventory.
	MethodImportScan = "scan"
	// MethodImportTransfers takes an ImportItems and answers with an
	// ImportTransferList.
	MethodImportTransfers = "transfers"
)

// ImportItems are the items chosen for import.
type ImportItems struct {
	Items []capabilities.ArchiveItem `json:"items"`
}

// ImportTransferList is how the chosen items' data comes over.
type ImportTransferList struct {
	Transfers []ImportTransfer `json:"transfers"`
}

// RemoteImporter returns a Caller, as an add-on's provider opens to, as an
// Importer speaking the methods above, opened for the migration scope
// names and checked as ScopedImporter checks.
func RemoteImporter(c auth.Caller, scope ImportScope) Importer {
	return ScopedImporter(remoteImporter{c}, scope)
}

type remoteImporter struct{ c auth.Caller }

func (r remoteImporter) Scan(ctx context.Context) (*ImportInventory, error) {
	var inv ImportInventory
	if err := r.c.Call(ctx, MethodImportScan, struct{}{}, &inv); err != nil {
		return nil, err
	}
	return &inv, nil
}

func (r remoteImporter) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]ImportTransfer, error) {
	var out ImportTransferList
	if err := r.c.Call(ctx, MethodImportTransfers, ImportItems{Items: items}, &out); err != nil {
		return nil, err
	}
	return out.Transfers, nil
}
