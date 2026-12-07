package hooks

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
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
	names := map[string]bool{}
	for _, acct := range inv.Accounts {
		if strings.TrimSpace(acct.Account.Slug) == "" {
			errs = append(errs, errors.New("an account of the source has no name"))
			continue
		}
		if err := acct.Account.ValidateSource(); err != nil {
			errs = append(errs, err)
			continue
		}
		if names[acct.Account.Slug] {
			errs = append(errs, fmt.Errorf("the source has two accounts called %s", acct.Account.Slug))
		}
		names[acct.Account.Slug] = true
		where := "account " + acct.Account.Slug
		check(where, acct.Items, func(t capabilities.ItemType) bool { return t.At(store.ScopeAccount) })
		if plan := acct.Account.Plan; plan != "" && seen[plan] != capabilities.ItemPlan {
			errs = append(errs, fmt.Errorf("%s is on %s, which isn't one of the source's plans", where, plan))
		}
	}
	for _, w := range inv.Warnings {
		switch {
		case w.Item != "" && !capabilities.ValidItemKey(w.Item):
			errs = append(errs, fmt.Errorf("a warning is about %q, which isn't an item's key", w.Item))
		case strings.TrimSpace(w.Message) == "" || utf8.RuneCountInString(w.Message) > maxWarning || !plainText(w.Message):
			errs = append(errs, errors.New("a warning needs a message of one line, up to 1000 characters"))
		}
	}
	places := map[string]string{}
	for _, it := range inv.Items {
		// Pools that aren't valid were reported with their items.
		if it.Type != capabilities.ItemPool || it.Pool == nil || it.Pool.Validate() != nil {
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
	Message string `json:"message" minLength:"1" maxLength:"1000" doc:"What won't come over, and what happens instead, on one line"`
}

// maxWarning is how long a warning's message may be, in characters.
const maxWarning = 1000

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
	// person uploaded or the source's download reach fetched, one a
	// download fetched, or one another archive transfer took out. With an
	// ID it takes a file out as an archive for other archive transfers,
	// such as the compressed archive of a site's files inside a panel's
	// backup (web/example.com/domain_data.tar.zst), rather than filling an
	// item's data. A dump, zone or certificate kept compressed with gzip
	// or zstd, as panels keep their dumps (db/shop/shop.sql.zst), is
	// decompressed as it is taken out.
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
	// transfer fills. A download or archive transfer that keeps an
	// archive for archive transfers to take data out of fills none and
	// has an ID instead.
	Item string `json:"item,omitempty" doc:"The key of the item whose data it is"`
	Data string `json:"data,omitempty" doc:"The name of the item's data it fills" example:"files"`
	// ID names the archive a download fetches, or an archive transfer
	// takes out of another, for the archive transfers that take data out
	// of it.
	ID     string         `json:"id,omitempty" doc:"The name of the archive a download fetches, or an archive transfer takes out of another, for archive transfers to take data out of" example:"acme-backup"`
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
	// Archive is the ID of the download, or of the archive transfer, whose
	// archive an archive transfer takes data out of; the archive a person
	// uploaded, or the source's download reach fetched, when empty.
	Archive string `json:"archive,omitempty" doc:"The download or archive transfer, by its ID, whose archive an archive transfer takes data out of; the archive uploaded or fetched for the source when left out"`
	// Exclude are patterns of what rsync and copies leave out, such as
	// caches.
	Exclude []string `json:"exclude,omitempty" doc:"Patterns of what is left out"`
	// As is the user on the source an rsync copy reads as, such as the
	// account whose files they are, so the copy brings nothing that user
	// couldn't read there, whatever links the account made on the way:
	// the source is signed in to as root, or as that user. It is a plain
	// user name, like SSH's.
	As string `json:"as,omitempty" pattern:"^[A-Za-z_][A-Za-z0-9_.-]{0,31}$" doc:"The user on the source an rsync copy reads as, such as the account whose files they are; the user signed in as when left out" example:"acme"`
	// Command is what a dump runs on the source, as an argument vector.
	Command []string `json:"command,omitempty" doc:"What a dump runs on the source, as an argument vector"`
	// SizeBytes estimates what comes over, for the plan.
	SizeBytes int64 `json:"sizeBytes,omitempty" doc:"About how much comes over, in bytes"`
}

// SSHEndpoint is how a source is reached over SSH.
type SSHEndpoint struct {
	Host string `json:"host" doc:"The source's address" example:"old.example.com"`
	Port int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its SSH port; 22 when left out"`
	// User reaches ssh and rsync as an argument, so it is a plain user
	// name that never starts with a dash.
	User string `json:"user" pattern:"^[A-Za-z_][A-Za-z0-9_.-]{0,31}$" doc:"The user to sign in as: letters, digits, _, . and -, starting with a letter or _" example:"root"`
	// HostKey is the SHA256 fingerprint of the source's host key, which
	// every connection checks, as ssh-keygen -l prints it.
	HostKey string `json:"hostKey" pattern:"^SHA256:[A-Za-z0-9+/]{43}$" doc:"The SHA256 fingerprint of the source's host key, as ssh-keygen -l prints it" example:"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"`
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
	// SHA256 is the file's own SHA-256, in hex, which the download checks
	// once it is fetched, when the source knows it.
	SHA256 string `json:"sha256,omitempty" doc:"The SHA-256 of the file, checked once it is fetched"`
	// Header, Prefix and Secret sign the request in: the header holds
	// Prefix followed by the secret's value, such as Authorization with
	// "whm root:" and the WHM API token.
	Header string        `json:"header,omitempty" doc:"The header that signs the request in" example:"Authorization"`
	Prefix string        `json:"prefix,omitempty" doc:"What the header holds before the secret" example:"whm root:"`
	Secret SecretSetting `json:"secret,omitempty" doc:"The secret setting whose value the header holds" example:"apiToken"`
}

// IMAPEndpoint is an IMAP server a mailbox is copied from.
type IMAPEndpoint struct {
	Host string `json:"host" doc:"The IMAP server" example:"mail.example.com"`
	Port int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its port; 993 when left out"`
	// Username is sent to the server as it is, so it is one line of text
	// that doesn't start with a dash or a space.
	Username string `json:"username" minLength:"1" maxLength:"255" doc:"The mailbox's user: one line of text, not starting with - or a space" example:"jo@example.com"`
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

var secretSettingPattern = lazyregexp.New(`^[A-Za-z][A-Za-z0-9_-]*(\.[A-Za-z][A-Za-z0-9_-]*)*$`)

// Valid reports whether s is a settings path.
func (s SecretSetting) Valid() bool { return secretSettingPattern.MatchString(string(s)) }

var (
	transferIDPattern = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	headerPattern     = lazyregexp.New("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,64}$")
	certPattern       = lazyregexp.New(`^[0-9a-f]{64}$`)
	hostPattern       = lazyregexp.New(`^[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9])?)*\.?$`)
	// sshUserPattern keeps users to plain names: one starting with a dash
	// would reach ssh as an option, such as -oProxyCommand=..., and one
	// with an @ or a colon would change the host rsync reaches.
	sshUserPattern = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,31}$`)
)

// Limits on what a transfer says, which come from importers, add-ons'
// among them.
const (
	maxTransferPath = 4096
	maxExcludes     = 256
	maxExclude      = 1024
	maxCommandArgs  = 64
	maxCommandArg   = 4096
	maxHeaderPrefix = 256
	maxIMAPUser     = 255
	maxURL          = 2048
	maxHostName     = 253
)

// ValidHostKey reports whether s is the SHA256 fingerprint of an SSH host
// key as ssh-keygen -l prints it: SHA256: and the hash in base64 without
// padding.
func ValidHostKey(s string) bool {
	rest, ok := strings.CutPrefix(s, "SHA256:")
	if !ok || len(rest) != 43 {
		return false
	}
	sum, err := base64.RawStdEncoding.Strict().DecodeString(rest)
	return err == nil && len(sum) == sha256.Size
}

// validPort reports whether a port a transfer gives is one, or left out.
func validPort(port int) bool { return port >= 0 && port <= 65535 }

// plainText reports whether s is text without control characters, such as
// line breaks, which a value passed to a program or written in a protocol
// can't hold.
func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// validIMAPUser reports whether a mailbox's user is one line of text that
// a program reading its arguments can't take for an option.
func validIMAPUser(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= maxIMAPUser && plainText(s) &&
		!strings.HasPrefix(s, "-") && strings.TrimSpace(s) == s
}

// validate checks how a source is reached over SSH: a host that isn't this
// server, a port, a plain user name, the host key's fingerprint and the
// secret it signs in with.
func (s *SSHEndpoint) validate() error {
	if s.Host == "" || s.User == "" || s.HostKey == "" {
		return errors.New("it needs the source's address, user and host key")
	}
	if err := remoteHost(s.Host); err != nil {
		return err
	}
	switch {
	case !sshUserPattern.MatchString(s.User):
		return fmt.Errorf("%q isn't a user name: use letters, digits, _, . and -, starting with a letter or _", s.User)
	case !validPort(s.Port):
		return fmt.Errorf("%d isn't a port", s.Port)
	case !ValidHostKey(s.HostKey):
		return fmt.Errorf("%q isn't the SHA256 fingerprint of a host key, as ssh-keygen -l prints it", s.HostKey)
	case s.Key == "" && s.Password == "":
		return errors.New("it needs a key or a password to sign in with")
	}
	return nil
}

// validate checks the IMAP server and user a mailbox is copied from.
func (m *IMAPEndpoint) validate() error {
	if m.Host == "" || m.Username == "" {
		return errors.New("it needs the server and the user")
	}
	if err := remoteHost(m.Host); err != nil {
		return err
	}
	switch {
	case !validPort(m.Port):
		return fmt.Errorf("%d isn't a port", m.Port)
	case !validIMAPUser(m.Username):
		return fmt.Errorf("%q isn't a user: it needs one line of text without control characters, not starting with - or a space", m.Username)
	}
	return nil
}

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
// keeps them. Every field is checked as strictly as what it reaches needs,
// since importers' answers, add-ons' among them, are trusted no more than
// the sources they read: users, ports, host keys, paths, patterns and
// commands go to ssh, rsync and IMAP as they are.
func (t ImportTransfer) Validate() error {
	if !slices.Contains(TransferMethods, t.Method) {
		return fmt.Errorf("the transfer of %s has the method %q", t.what(), t.Method)
	}
	if t.KeepsArchive() {
		if t.Item != "" || t.Data != "" || !transferIDPattern.MatchString(t.ID) {
			return fmt.Errorf("the %s %q keeps an archive for other transfers, so it fills no item's data itself", t.Method, t.ID)
		}
	} else if t.Item == "" || t.Data == "" || t.ID != "" {
		return errors.New("a transfer needs the item and the data it fills")
	}
	if t.Item != "" && !capabilities.ValidItemKey(t.Item) {
		return fmt.Errorf("a transfer fills the item %q, which isn't an item's key", t.Item)
	}
	if t.Data != "" && !capabilities.ValidDataName(t.Data) {
		return fmt.Errorf("the transfer of %s fills the data %q, which isn't a name of an item's data", t.what(), t.Data)
	}
	if (t.SSH != nil) != (t.Method == TransferRsync || t.Method == TransferDump) ||
		(t.HTTP != nil) != (t.Method == TransferDownload) || (t.IMAP != nil) != (t.Method == TransferIMAP) ||
		(len(t.Command) > 0) != (t.Method == TransferDump) || t.Archive != "" && t.Method != TransferArchive ||
		t.Path != "" && (t.Method == TransferDump || t.Method == TransferIMAP || t.Method == TransferDownload) ||
		t.As != "" && t.Method != TransferRsync {
		return fmt.Errorf("the %s transfer of %s has what another method needs, or lacks its own", t.Method, t.what())
	}
	if t.As != "" && !sshUserPattern.MatchString(t.As) {
		return fmt.Errorf("the rsync transfer of %s reads as %q, which isn't a user name: use letters, digits, _, . and -, starting with a letter or _", t.what(), t.As)
	}
	for _, s := range t.SecretSettings() {
		if !s.Valid() {
			return fmt.Errorf("the %s transfer of %s signs in with %q, which isn't the path of a setting", t.Method, t.what(), s)
		}
	}
	if t.SizeBytes < 0 {
		return fmt.Errorf("the %s transfer of %s has a negative size", t.Method, t.what())
	}
	if len(t.Path) > maxTransferPath || !plainText(t.Path) {
		return fmt.Errorf("the %s transfer of %s has a path with control characters, or one longer than %d bytes", t.Method, t.what(), maxTransferPath)
	}
	if len(t.Exclude) > maxExcludes {
		return fmt.Errorf("the %s transfer of %s leaves out more than %d patterns", t.Method, t.what(), maxExcludes)
	}
	for _, x := range t.Exclude {
		if strings.TrimSpace(x) == "" || len(x) > maxExclude || !plainText(x) {
			return fmt.Errorf("the %s transfer of %s leaves out %q, which isn't a pattern", t.Method, t.what(), x)
		}
	}
	if len(t.Command) > maxCommandArgs {
		return fmt.Errorf("the dump of %s runs a command of more than %d arguments", t.what(), maxCommandArgs)
	}
	for _, arg := range t.Command {
		if len(arg) > maxCommandArg || !plainText(arg) {
			return fmt.Errorf("the dump of %s runs a command with the argument %q, which has control characters or is too long", t.what(), arg)
		}
	}
	switch t.Method {
	case TransferRsync, TransferDump:
		if err := t.SSH.validate(); err != nil {
			return fmt.Errorf("the %s transfer of %s: %w", t.Method, t.what(), err)
		}
		if t.Method == TransferRsync && (!path.IsAbs(t.Path) || path.Clean(t.Path) != t.Path) {
			return fmt.Errorf("the rsync transfer of %s needs a clean absolute path on the source", t.what())
		}
		if t.Method == TransferDump && (!path.IsAbs(t.Command[0]) || path.Clean(t.Command[0]) != t.Command[0]) {
			return fmt.Errorf("the dump of %s needs a command starting with a clean absolute path", t.what())
		}
	case TransferIMAP:
		if err := t.IMAP.validate(); err != nil {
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
		if t.Archive != "" && (!transferIDPattern.MatchString(t.Archive) || t.Archive == t.ID) {
			return fmt.Errorf("the archive transfer of %s takes data out of %q, which isn't the name of another archive", t.what(), t.Archive)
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
	if len(h.URL) > maxURL || !plainText(h.URL) {
		return fmt.Errorf("the URL is longer than %d bytes or has control characters", maxURL)
	}
	u, err := url.Parse(h.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("%q isn't an https URL without credentials in it", h.URL)
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%q has the port %s", h.URL, port)
		}
	}
	if err := remoteHost(u.Hostname()); err != nil {
		return err
	}
	switch {
	case h.CertSHA256 != "" && !certPattern.MatchString(h.CertSHA256):
		return errors.New("the certificate's SHA-256 isn't 64 hex digits")
	case h.SHA256 != "" && !certPattern.MatchString(h.SHA256):
		return errors.New("the file's SHA-256 isn't 64 hex digits")
	case (h.Header == "") != (h.Secret == ""):
		return errors.New("a header signs the request in with a secret setting, and a secret setting needs its header")
	case h.Header != "" && !headerPattern.MatchString(h.Header):
		return fmt.Errorf("%q isn't a header name", h.Header)
	case len(h.Prefix) > maxHeaderPrefix || !plainText(h.Prefix):
		return errors.New("the header's prefix has control characters, such as a line break, or is too long")
	case h.Prefix != "" && h.Header == "":
		return errors.New("a prefix needs the header it goes in")
	}
	return nil
}

// numericLabel is a label the C library reads as a number, which makes a
// name it ends an address in shorthand, such as 127.1 or 0x7f.1, however
// many labels it has.
var numericLabel = lazyregexp.New(`^([0-9]+|0[xX][0-9A-Fa-f]*)$`)

// remoteHost refuses hosts written as this server itself rather than a
// source: loopback and unspecified addresses, link-local ones, where cloud
// machines answer metadata, multicast ones, localhost, and names that end
// in a number, which ssh, rsync and curl read as addresses in shorthand.
// The addresses names resolve to are checked with SourceAddress when the
// migration connects.
func remoteHost(host string) error {
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if addr.Zone() != "" {
			return fmt.Errorf("%s names an interface, which a source isn't reached through", host)
		}
		return SourceAddress(addr, nil)
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	labels := strings.Split(name, ".")
	switch {
	case len(host) > maxHostName || !hostPattern.MatchString(host):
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

// KeepsArchive reports whether the transfer keeps an archive for other
// archive transfers rather than filling an item's data: a download or an
// archive transfer with an ID.
func (t ImportTransfer) KeepsArchive() bool {
	return t.ID != "" && (t.Method == TransferDownload || t.Method == TransferArchive)
}

// ValidateTransfers checks transfers on their own and together: each item's
// data is filled once, the archives downloads and archive transfers keep
// have names of their own, and archive transfers take data out of those
// among them, never out of one that comes out of themselves.
func ValidateTransfers(ts []ImportTransfer) error {
	var errs []error
	filled := map[string]bool{}
	// kept are the archives kept, by their IDs, with the one each comes out
	// of: "" for a download, or the uploaded archive.
	kept := map[string]string{}
	for _, t := range ts {
		if t.KeepsArchive() {
			if _, dup := kept[t.ID]; dup {
				errs = append(errs, fmt.Errorf("two archives are called %s", t.ID))
			}
			kept[t.ID] = t.Archive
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
		if _, ok := kept[t.Archive]; t.Archive != "" && !ok {
			errs = append(errs, fmt.Errorf("the archive transfer of %s takes data out of %s, which no download or archive transfer keeps", t.what(), t.Archive))
		}
	}
	// An archive kept out of another comes, in the end, out of one a
	// download fetched or the archive uploaded, never out of itself.
	for _, id := range slices.Sorted(maps.Keys(kept)) {
		seen := map[string]bool{id: true}
		for at := kept[id]; at != ""; at = kept[at] {
			if seen[at] {
				errs = append(errs, fmt.Errorf("the archive %s is taken out of itself, through %s", id, at))
				break
			}
			seen[at] = true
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

// transferFills are the methods that copy one type of data only: a mailbox
// from an IMAP server, and what a dump command writes, a database's dump.
var transferFills = map[TransferMethod]capabilities.ContentType{
	TransferIMAP: capabilities.ContentMailbox,
	TransferDump: capabilities.ContentDatabase,
}

// ScopedImporter checks what an importer opened for a migration answers: an
// inventory that validates, and transfers that fill only data the items
// asked about have, of the type their method copies, and sign in with the
// migration's own secrets alone. The migration uses every importer through
// it, built-in or an add-on's.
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
			d, ok := it.DataNamed(t.Data)
			if !ok {
				return nil, fmt.Errorf("the source answered with a transfer of the %s data of %s, which has none of that name", t.Data, t.Item)
			}
			if want, only := transferFills[t.Method]; only && d.Type != want {
				return nil, fmt.Errorf("the source answered with a %s transfer of the %s data of %s, which is %s, not %s", t.Method, t.Data, t.Item, d.Type, want)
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
	Items []capabilities.ArchiveItem `json:"items" doc:"The items chosen for import, as the scan answered them"`
}

// ImportTransferList is how the chosen items' data comes over.
type ImportTransferList struct {
	Transfers []ImportTransfer `json:"transfers" doc:"How each piece of the items' data comes over, once each"`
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
