// Package source is what the migration module's sources share: how a
// source plugs in (Source and its registry), the ways it is reached and
// the settings a migration keeps for each, the mapping people make for a
// server that is no panel, and the parsers of what servers print that
// more than one source reads, such as crontabs, zone files and database
// clients' output.
//
// A source is a subpackage of modules/migration that registers itself
// from an init function: cwp for CentOS Web Panel and generic for any SSH
// server, with the other panels beside them. It declares how it is
// reached (Reach), over SSH, from an archive uploaded or fetched, through
// an HTTPS API or from a path mounted here, with settings of its own
// (Field); the migration connects the reach and opens the source to a
// hooks.Importer, the same interface add-ons provide at
// provide.importer, so the migration treats them alike.
package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// Source is a kind of server the migration module imports from.
type Source struct {
	// Name is what a migration's spec names it by, such as cwp.
	Name        string
	Title       string
	Description string
	// Reaches are the ways the source is reached, its default first; a
	// migration's settings choose one, with that reach's block.
	Reaches []Reach
	// Mapping says people choose what comes over on a mapping screen from
	// what Discover found, as for a server that is no panel and keeps no
	// record of its sites and mailboxes.
	Mapping bool
	// Fields are the source's own settings, kept in Settings.Options.
	Fields []Field
	// Validate checks the settings beyond what the reach and the fields
	// say, with paths below spec.settings; Check calls it once those
	// pass.
	Validate func(s Settings) []i18n.FieldError
	// Connect opens the migration's reach before Open, keeping what it
	// opened in env; ConnectReach, the shared step, when nil.
	Connect func(ctx context.Context, env *Env, r Reacher) error
	// Open connects to the source for a migration.
	Open func(ctx context.Context, env Env) (hooks.Importer, error)
	// Software is what reading and copying the source takes on this
	// server beyond what its reach does, among the copies' software of the
	// module's manifest, such as rsync and sshpass for a source that copies
	// over SSH what its API makes; nothing more when nil.
	Software func(s Settings) []string
}

// Env is what a source is opened with.
type Env struct {
	// Migration is the migration the source is read for.
	Migration store.ID
	Settings  Settings
	// Mapping is what people chose on the mapping screen, for sources
	// with one.
	Mapping *Mapping
	// Reach is how the migration reaches the source, and the fields below
	// what the connect step opened for it.
	Reach Reach
	// Session reaches the source over SSH.
	Session *remote.Session
	// Archive is the archive uploaded to the migration, or fetched for it.
	Archive *remote.Archive
	// API asks the source's HTTPS API.
	API *APIClient
	// Mounted is the source's directory mounted on this server.
	Mounted *remote.Mounted
	// Places opens where the places of the source's pools are mounted
	// here, by the names transfers' paths start with, for a source that
	// reads its disks once a copy has the storage module mount them; it
	// opens none before. Each place opens on its own: one that can't be
	// read, as when its disk didn't mount, is left out with why.
	Places func(ctx context.Context) (map[string]*remote.Mounted, map[string]error)
	// Secret resolves one of the migration's secret settings to its
	// value, such as a secret field's, OptionSecret(name).
	Secret func(ctx context.Context, setting hooks.SecretSetting) (string, error)
	// Room is how much may still be written to the staging directory's
	// disk before it cuts into what the server keeps free, for a source
	// that stages data of its own while it scans; nil reads as no limit
	// known.
	Room func(ctx context.Context) int64
	// BandwidthKiB is what the migration's copies are kept to, in KiB a
	// second, 0 for no limit, for a source that fetches data itself.
	BandwidthKiB int
}

// Discoverer is implemented by importers whose sources people map by
// hand: what the server holds that could come over.
type Discoverer interface {
	Discover(ctx context.Context) (*Discovery, error)
}

// HtaccessReporter is implemented by importers that read sites'
// .htaccess files: what each site's came to, by the site item's key, once
// Scan has read them.
type HtaccessReporter interface {
	Htaccess() map[string]htaccess.Result
}

// ZoneWriter is implemented by importers of sources whose zones a cutover
// may change on the source, such as a panel's BIND: where a domain's zone
// file is there.
type ZoneWriter interface {
	ZoneFile(domain string) (string, bool)
}

// SecretReader is implemented by importers that read the secrets items
// need on the source, such as mailboxes' password hashes and certificates'
// keys, so mail clients and sites keep working without new passwords.
type SecretReader interface {
	Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error)
}

var namePattern = lazyregexp.New(`^[a-z][a-z0-9-]{0,62}$`)

var (
	mu      sync.RWMutex
	sources = map[string]Source{}
	// sealed is set once the migration kind took the names of the
	// settings it keeps secret.
	sealed bool
)

// Register adds a source. Sources register from init functions, so a
// mistake stops the binary from starting. They are built into the binary,
// so test binaries check their names and fields and the binary doesn't:
// checking compiles patterns every process would keep.
func Register(s Source) {
	if s.Name == "" || s.Title == "" || s.Open == nil || testing.Testing() && !namePattern.MatchString(s.Name) {
		panic(fmt.Sprintf("migration source %q needs a name, a title and Open", s.Name))
	}
	if testing.Testing() {
		checkSource(s)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := sources[s.Name]; dup {
		panic("migration source " + s.Name + " registered twice")
	}
	checkSecretNames(s)
	sources[s.Name] = s
}

// Lookup returns a registered source.
func Lookup(name string) (Source, bool) {
	mu.RLock()
	defer mu.RUnlock()
	s, ok := sources[name]
	return s, ok
}

// All returns the registered sources by name.
func All() []Source {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Source, 0, len(sources))
	for _, s := range sources {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Settings are how a migration reaches its source, as its spec keeps them:
// the reach chosen and its block, the IMAP server mail comes from, and the
// source's own options. The fields that hold secrets hold references to
// the migration's own.
type Settings struct {
	// Reach is one of the source's reaches; its first when left out, as
	// migrations made before sources had more than one keep it.
	Reach    Reach             `json:"reach,omitempty" enum:"ssh,upload,download,api,mounted" doc:"How the source is reached, among the ways it can be; its first when left out"`
	SSH      *SSHSettings      `json:"ssh,omitempty" doc:"How the source is reached over SSH"`
	Mail     *MailSettings     `json:"mail,omitempty" doc:"The IMAP server mail is copied from, for sources whose mail only it serves"`
	Upload   *UploadSettings   `json:"upload,omitempty" doc:"The archive uploaded to the migration, for a source read from one"`
	Download *DownloadSettings `json:"download,omitempty" doc:"The archive the migration fetches over HTTPS, for a source read from one"`
	API      *APISettings      `json:"api,omitempty" doc:"The source's HTTPS API, for a source asked through one"`
	Mounted  *MountedSettings  `json:"mounted,omitempty" doc:"The directory on this server the source's files are in, for a disk or share mounted here"`
	// Options are the source's own settings, by the names of its fields.
	Options map[string]string `json:"options,omitempty" doc:"The source's own settings, as its fields describe them"`
}

// SSHSettings say how a source is reached over SSH.
type SSHSettings struct {
	Host string `json:"host" maxLength:"253" doc:"The source's name or address" example:"old.example.com"`
	Port int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its SSH port; 22 when left out"`
	User string `json:"user" pattern:"^[A-Za-z_][A-Za-z0-9_.-]{0,31}$" doc:"The user to sign in as; root reads everything a panel keeps" example:"root"`
	// HostKey is the fingerprint the person confirmed when the migration
	// was made, which every connection checks.
	HostKey  string `json:"hostKey" doc:"The SHA256 fingerprint of the source's host key, as the person confirmed it" example:"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"`
	Password string `json:"password,omitempty" doc:"The password it signs in with"`
	Key      string `json:"key,omitempty" doc:"The private key it signs in with, without a passphrase"`
}

// MailSettings are an IMAP server mail is copied from.
type MailSettings struct {
	Host     string `json:"host" maxLength:"253" doc:"The IMAP server" example:"mail.example.com"`
	Port     int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Its port; 993 when left out"`
	STARTTLS bool   `json:"starttls,omitempty" doc:"Whether it speaks plain IMAP on its port and upgrades, as on 143"`
	// Passwords is one secret, a JSON object of each mailbox's password by
	// its user, which people type on the mapping screen.
	Passwords string `json:"passwords,omitempty" doc:"The mailboxes' passwords, kept as one secret"`
}

// SSHSecret is the secret setting an SSH source signs in with.
func (s Settings) SSHSecret() (key, password hooks.SecretSetting) {
	if s.SSH == nil {
		return "", ""
	}
	if s.SSH.Key != "" {
		return SettingSSHKey, ""
	}
	return "", SettingSSHPassword
}

// Endpoint is the transfers' view of how the source is reached over SSH.
func (s Settings) Endpoint() *hooks.SSHEndpoint {
	if s.SSH == nil {
		return nil
	}
	key, password := s.SSHSecret()
	return &hooks.SSHEndpoint{Host: s.SSH.Host, Port: s.SSH.Port, User: s.SSH.User, HostKey: s.SSH.HostKey, Key: key, Password: password}
}

// Mapping is what people chose to bring over from a server that is no
// panel: everything goes into one account, as sites, databases and
// mailboxes they name.
type Mapping struct {
	// Account is the account's name on the source, which the plan maps to
	// one here like any source's.
	Account   string            `json:"account,omitempty" maxLength:"64" doc:"The name the account goes by, which the plan maps to an account here" example:"acme"`
	Email     string            `json:"email,omitempty" maxLength:"254" doc:"The account owner's email address"`
	Sites     []SiteMapping     `json:"sites,omitempty" maxItems:"500" doc:"Directories that become sites"`
	Databases []DatabaseMapping `json:"databases,omitempty" maxItems:"500" doc:"Databases that come over"`
	Mailboxes []MailboxMapping  `json:"mailboxes,omitempty" maxItems:"2000" doc:"Mailboxes copied from the IMAP server in the settings"`
}

// SiteMapping makes a directory of the source a site.
type SiteMapping struct {
	Path           string   `json:"path" maxLength:"4096" doc:"The directory with the site's files on the source" example:"/var/www/example.com"`
	Domain         string   `json:"domain" maxLength:"253" doc:"The site's domain" example:"example.com"`
	Aliases        []string `json:"aliases,omitempty" maxItems:"100" doc:"Other names it answers on"`
	Root           string   `json:"root,omitempty" maxLength:"255" doc:"The document root, within the directory; the directory itself when left out" example:"public"`
	Runtime        string   `json:"runtime,omitempty" enum:"static,php,node,python,ruby" doc:"What runs it; php when left out"`
	RuntimeVersion string   `json:"runtimeVersion,omitempty" maxLength:"16" doc:"The runtime's version" example:"8.3"`
	// Databases are names of the mapping's databases the site uses.
	Databases []string `json:"databases,omitempty" maxItems:"10" doc:"The databases of the mapping the site uses, by name"`
	Exclude   []string `json:"exclude,omitempty" maxItems:"100" doc:"Patterns of what isn't copied, such as caches"`
	// User is who the site's files are read as on the source, so the copy
	// brings nothing that user couldn't read there. When it is left out,
	// they are read as the owner of the first directory on the way that
	// isn't root's, who could have what is below lead elsewhere, or as the
	// user signed in as when root owns everything on the way.
	User string `json:"user,omitempty" pattern:"^[A-Za-z_][A-Za-z0-9_.-]{0,31}$" doc:"The user on the source its files are read as, so the copy brings nothing that user couldn't read there; the owner of its directory when left out" example:"www-data"`
}

// DatabaseMapping brings a database over.
type DatabaseMapping struct {
	Engine string `json:"engine" enum:"mariadb,mysql,postgresql" doc:"The engine the database runs on"`
	Name   string `json:"name" maxLength:"64" doc:"The database's name on the source" example:"shop"`
}

// MailboxMapping copies a mailbox from the IMAP server in the settings.
type MailboxMapping struct {
	Address  string `json:"address" maxLength:"254" doc:"The mailbox's address" example:"jo@example.com"`
	Username string `json:"username,omitempty" maxLength:"255" doc:"The user it signs in to IMAP as; the address when left out"`
	Name     string `json:"name,omitempty" maxLength:"200" doc:"Its owner's name"`
}

// Discovery is what a server that is no panel holds that could come over,
// for its mapping screen.
type Discovery struct {
	Directories []FoundDirectory `json:"directories,omitempty" doc:"Directories that look like sites"`
	Databases   []FoundDatabase  `json:"databases,omitempty" doc:"Databases the server has"`
}

// FoundDirectory is a directory that looks like a site.
type FoundDirectory struct {
	Path      string `json:"path" doc:"The directory on the source"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"What its files take, in bytes"`
	// Domain is a guess from its name, which people correct.
	Domain string `json:"domain,omitempty" doc:"The domain its name suggests"`
	// ReadAs and Shared say who its files are read as unless the mapping
	// names someone, as remote.Reader works it out.
	ReadAs  string `json:"readAs,omitempty" doc:"The user its files are read as on the source unless the mapping names another: who owns what is on the way to it, or below it"`
	Shared  string `json:"shared,omitempty" doc:"A directory on the way to it, or below it, that users other than root may change, so the mapping has to name who its files are read as"`
	Root    string `json:"root,omitempty" doc:"The document root it seems to have, within it"`
	Runtime string `json:"runtime,omitempty" doc:"What seems to run it"`
}

// FoundDatabase is a database the server has.
type FoundDatabase struct {
	Engine    string `json:"engine" doc:"Its engine"`
	Name      string `json:"name" doc:"Its name"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"What it takes, in bytes"`
}

// userName is the shape of a user's name on a source, which reaches its
// shell through runuser.
var userName = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,31}$`)

// ValidUser reports whether name can be a user's name on a source.
func ValidUser(name string) bool { return userName.MatchString(name) }

// ErrSharedDirectory says no one user reads a path of the source: a
// directory of root's on the way that others may change, which a copy read
// as root would follow wherever they had it lead.
var ErrSharedDirectory = i18n.Define("migration.shared_directory", http.StatusUnprocessableEntity,
	"{dir} on the old server can be changed by users other than root, so {item} isn't read there as root: choose the user its files are read as on the mapping screen.")

// Key returns an item's key: its type and the name that tells it apart,
// such as site:example.com.
func Key(t capabilities.ItemType, name string) string { return string(t) + ":" + name }

// DecodeSettings reads a migration's settings.
func DecodeSettings(raw json.RawMessage) (Settings, error) {
	var s Settings
	if len(raw) == 0 {
		return s, nil
	}
	err := json.Unmarshal(raw, &s)
	return s, err
}

// Runtimes are what sites run on, as archive items name them.
var Runtimes = slices.Clone(capabilities.SiteRuntimes)

// ReadsHtaccess has a site whose .htaccess files say things only Apache
// does run where they are read: on the Apache-compatible stack, which is
// PHP's here, so a static site becomes a PHP one, of the version given.
// Node, Python and Ruby sites don't read .htaccess files here and keep
// their runtime. It reports whether the site reads them.
func ReadsHtaccess(s *capabilities.SiteItem, php string) bool {
	switch s.Runtime {
	case "php":
	case "static", "":
		s.Runtime, s.RuntimeVersion = "php", php
	default:
		return false
	}
	s.Htaccess = true
	return true
}
