package capabilities

import (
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
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/spec"
)

// Archive is accounts.archive: what each module puts in an account's
// portable archive and takes back from one. Every module whose kinds hold
// an account's things provides it for them. Backups and customer downloads
// export and import the archives; migration imports what it reads from
// other panels in the same items, so one importer per module serves both.
var Archive = Define[AccountArchive](Info{
	Name: "accounts.archive", Title: "Portable account archive", Many: true,
	Description: "Turns an account's resources into the items and contents of a portable archive, and items from an archive or a migration back into resources.",
})

// AccountArchive is one module's part of the portable account archive.
type AccountArchive interface {
	// Kinds are the module's kinds Export takes.
	Kinds() []string
	// Types are the item types Import takes.
	Types() []ItemType
	// Export turns a resource of one of its kinds into what an archive
	// keeps of it while the archive is made in dir, a directory on the
	// server: the items, the contents that hold their data with the steps
	// that write those under dir, and the secret values the items need.
	// The archive quiesces the resource's data around the steps, as
	// core.data says.
	Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (ArchiveExport, error)
	// Import returns the changes that recreate items of the types it takes
	// in an account, and the steps that put their data in place once the
	// changes have applied.
	Import(ctx context.Context, rd store.Reader, req ArchiveImport) (ArchivePlan, error)
}

// ArchiveItemChecker is the part of a module's archive that says, before
// an import plans anything, which of the items it takes it would leave
// out and why, as Import's Skipped would, such as a scheduled job whose
// command needs a shell. A migration's plan warns of them. Modules whose
// importers leave items out for what the items say implement it beside
// AccountArchive.
type ArchiveItemChecker interface {
	// CheckItems returns the items of those an import would bring, of
	// every type, that Import would leave out for what they say.
	CheckItems(items []ArchiveItem) []SkippedItem
}

// ArchivePlanChecker is the part of a module's archive that says what the
// plan an account goes on here holds back of the items it takes, as
// Import's Skipped would, such as cron jobs on a plan without scheduled
// jobs. A migration copies the source's plans with the features their
// accounts' items need, since the source let those accounts have them,
// and its plan warns of what the plans the accounts go on still hold
// back. Modules whose importers hold items back by the account's plan
// implement it beside AccountArchive.
type ArchivePlanChecker interface {
	// PlanFeatures returns the plan features the items need here, of those
	// CheckItems doesn't leave out, such as FeatureCron for cron jobs.
	PlanFeatures(items []ArchiveItem) []string
	// CheckPlanItems returns the items of one account's import, of every
	// type, that Import would leave out on plan, apart from those
	// CheckItems leaves out for what they say.
	CheckPlanItems(plan AccountPlan, items []ArchiveItem) []SkippedItem
}

// ArchiveRestorer is the part of a module's archive that puts the settings
// of a resource still there back as an archive has them, such as a zone's
// records, which restoring its data from a backup leaves as they are now.
// Modules whose resources keep settings worth putting back implement it
// beside AccountArchive.
type ArchiveRestorer interface {
	// Restore returns the changes that put the settings of the resource an
	// item was exported from back as the item has them: what was deleted
	// since comes back and, with Replace, what changed is set back and what
	// was added since goes.
	Restore(ctx context.Context, rd store.Reader, req ArchiveRestore) ([]changeset.Change, error)
}

// ArchiveRestore is what ArchiveRestorer.Restore puts back.
type ArchiveRestore struct {
	// Resource is the resource as it is now.
	Resource *store.Resource
	// Item is what the archive has of it.
	Item ArchiveItem
	// Resources are the archive's resources by ID, the item's own and
	// those of what it holds, such as a zone's records.
	Resources map[store.ID]ArchivedResource
	// Replace sets back what changed and takes away what was added since;
	// otherwise only what is missing comes back.
	Replace bool
}

// ArchiveFormat is the version of the archive's layout this binary writes
// and reads, manifest.json's format.
const ArchiveFormat = 1

// The files at the top of an archive. Contents are under data/, at the
// paths the manifest names.
const (
	ManifestFile = "manifest.json"
	// SecretsFile holds the secret values the items need, as an
	// ArchiveSecretsFile, and SecretsFileAge is that file encrypted with
	// age to the manifest's recipients.
	SecretsFile    = "secrets.json"
	SecretsFileAge = "secrets.json.age"
)

// ArchiveManifest is manifest.json, as spec/schemas/archive.schema.json
// describes it, which Validate checks: what made the archive, the account,
// its resources with their settings, its items in terms every module and
// migration source shares, the contents that hold the items' data with
// their checksums, and how the secrets beside them are protected. Secret
// values are never in the manifest.
type ArchiveManifest struct {
	Format    int             `json:"format" doc:"The version of the archive's layout" example:"1"`
	CreatedAt time.Time       `json:"createdAt" doc:"When the archive was made"`
	Source    ArchiveSource   `json:"source" doc:"What made the archive"`
	Account   ArchivedAccount `json:"account" doc:"The account the archive holds"`
	// Resources are every resource of the account, with their settings,
	// which an importer that knows a kind recreates as they were.
	Resources []ArchivedResource `json:"resources" doc:"Every resource of the account, with its settings"`
	// Items describe what the account has in terms every module and every
	// migration source understands, in the order they are imported.
	Items    []ArchiveItem    `json:"items,omitempty" doc:"What the account has, in terms every module and migration source shares"`
	Contents []ArchiveContent `json:"contents" doc:"The files in the archive that hold the items' data"`
	// Secrets is how the secrets file beside the manifest is protected;
	// an archive without it carries no secret values.
	Secrets *ArchiveSecrets `json:"secrets,omitempty" doc:"How the secrets beside the manifest are protected; none are in the archive when left out"`
}

// MarshalJSON writes empty lists as such, since the schema requires
// resources and contents.
func (m ArchiveManifest) MarshalJSON() ([]byte, error) {
	type plain ArchiveManifest
	if m.Resources == nil {
		m.Resources = []ArchivedResource{}
	}
	if m.Contents == nil {
		m.Contents = []ArchiveContent{}
	}
	return json.Marshal(plain(m))
}

// ArchiveSource is what made an archive, or holds what a migration reads.
type ArchiveSource struct {
	// Product is racksail, or the name of the migration source, such as
	// cwp, cpanel, unraid or an add-on's.
	Product  string `json:"product" doc:"racksail, or the migration source it comes from" example:"racksail"`
	Version  string `json:"version,omitempty" maxLength:"64" doc:"The product's version" example:"1.0.0"`
	Hostname string `json:"hostname,omitempty" maxLength:"253" doc:"The server it ran on" example:"old.example.com"`
}

// ProductRacksail is the source of the archives Racksail makes.
const ProductRacksail = "racksail"

var (
	productPattern  = lazyregexp.New(`^[a-z][a-z0-9-]{0,62}$`)
	hostnamePattern = lazyregexp.New(`^[A-Za-z0-9_.:\[\]-]{1,253}$`)
)

// Validate checks that a source names its product, and that its version
// and hostname are one line each.
func (s ArchiveSource) Validate() error {
	switch {
	case !productPattern.MatchString(s.Product):
		return fmt.Errorf("the source's product %q isn't a name like racksail or cwp", s.Product)
	case !textOf(s.Version, maxVersion):
		return fmt.Errorf("the source's version %q isn't one line of up to %d characters", s.Version, maxVersion)
	case s.Hostname != "" && !hostnamePattern.MatchString(s.Hostname):
		return fmt.Errorf("the source's hostname %q isn't a host name or an address", s.Hostname)
	}
	return nil
}

// ArchivedAccount is the account an archive's items belong to.
type ArchivedAccount struct {
	// Slug is the account's name on its server, which importing keeps when
	// it is free. In an archive it is a Racksail slug; a migration's
	// inventory has the source's own name, which its mapping may change.
	Slug  string `json:"slug" maxLength:"64" doc:"The account's name on the server it comes from" example:"acme"`
	Name  string `json:"name,omitempty" maxLength:"200" doc:"The account's display name"`
	Email string `json:"email,omitempty" maxLength:"254" doc:"Its owner's email address"`
	// Plan is the key of the plan item the account is on.
	Plan string `json:"plan,omitempty" maxLength:"255" doc:"The key of the plan item the account is on"`
}

// slugPattern is a Racksail account's slug (decision D3).
var slugPattern = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)

// Validate checks the account of an archive Racksail reads: a slug of this
// server's, and its display name, owner's address and plan.
func (a ArchivedAccount) Validate() error {
	if !slugPattern.MatchString(a.Slug) {
		return fmt.Errorf("the account %q isn't a slug of lowercase letters and digits, 3 to 16 long, starting with a letter", a.Slug)
	}
	return a.validateRest()
}

// ValidateSource checks an account as a migration's inventory describes
// it: by its name on the source, up to 64 characters of one word without
// slashes, which the migration maps to a slug here, and its display name,
// owner's address and plan.
func (a ArchivedAccount) ValidateSource() error {
	if a.Slug == "" || utf8.RuneCountInString(a.Slug) > 64 || !textOf(a.Slug, 64) || strings.ContainsFunc(a.Slug, unicode.IsSpace) ||
		strings.ContainsAny(a.Slug, `/\`) || strings.HasPrefix(a.Slug, "-") || strings.HasPrefix(a.Slug, ".") {
		return fmt.Errorf("the account %q needs a name of up to 64 characters without spaces, slashes or control characters", a.Slug)
	}
	return a.validateRest()
}

func (a ArchivedAccount) validateRest() error {
	switch {
	case !textOf(a.Name, maxName):
		return fmt.Errorf("the account %s has a display name that isn't one line of up to %d characters", a.Slug, maxName)
	case a.Email != "" && !ValidEmail(a.Email):
		return fmt.Errorf("the account %s has the owner's address %q, which isn't an email address", a.Slug, a.Email)
	case a.Plan != "" && !ValidItemKey(a.Plan):
		return fmt.Errorf("the account %s is on %q, which isn't an item's key", a.Slug, a.Plan)
	}
	return nil
}

// ArchivedResource is a resource as an archive keeps it.
type ArchivedResource struct {
	Kind   string            `json:"kind" doc:"The resource's kind" example:"web.site"`
	ID     store.ID          `json:"id" doc:"Its ID on the server it comes from"`
	Labels map[string]string `json:"labels,omitempty" doc:"Its labels"`
	// Spec is its settings with its secret fields emptied; their values
	// travel in the archive's secrets, as spec.<field> of the item
	// exported from it.
	Spec json.RawMessage `json:"spec" doc:"Its settings, with the fields that hold secrets emptied"`
}

// ContentType is what an archive's content, or an item's data, is.
type ContentType string

// Content types.
const (
	ContentFiles       ContentType = "files"
	ContentDatabase    ContentType = "database"
	ContentMailbox     ContentType = "mailbox"
	ContentDNSZone     ContentType = "dns-zone"
	ContentCertificate ContentType = "certificate"
	ContentAppData     ContentType = "app-data"
	ContentVMDisk      ContentType = "vm-disk"
)

// ContentTypes lists every content type.
var ContentTypes = []ContentType{ContentFiles, ContentDatabase, ContentMailbox, ContentDNSZone, ContentCertificate, ContentAppData, ContentVMDisk}

// ContentFormat is how a content's file is written. Every content is one
// file, so its checksum covers it whole.
type ContentFormat string

// Content formats.
const (
	// FormatTar is a tar of a directory, compressed as its name says
	// (.tar, .tar.gz or .tar.zst), as system.FormatOf reads it.
	FormatTar ContentFormat = "tar"
	// FormatSQL is a dump a database engine loads, with the engine and
	// its version in the content's Engine.
	FormatSQL ContentFormat = "sql"
	// FormatMaildir is a tar, as FormatTar, of a mailbox in Maildir
	// layout.
	FormatMaildir ContentFormat = "maildir"
	// FormatZone is a zone file.
	FormatZone ContentFormat = "zone"
	// FormatPEM is certificates in PEM, never a private key, which is a
	// secret.
	FormatPEM ContentFormat = "pem"
	// FormatRaw is a file as it is, such as a VM's raw or qcow2 disk.
	FormatRaw ContentFormat = "raw"
)

// ContentFormats lists every content format.
var ContentFormats = []ContentFormat{FormatTar, FormatSQL, FormatMaildir, FormatZone, FormatPEM, FormatRaw}

// ItemData is some of an item's data: what an archive's content holds of
// it, or what a migration's transfers fill. It says what the data is, never
// where; ArchiveContent says where it is in an archive, and ImportData
// where it is on the server for an import.
type ItemData struct {
	// Name tells the item's data apart, such as files, dump or disk0.
	Name   string        `json:"name" doc:"What the data is, among the item's" example:"files"`
	Type   ContentType   `json:"type" enum:"files,database,mailbox,dns-zone,certificate,app-data,vm-disk" doc:"What the data is"`
	Format ContentFormat `json:"format" enum:"tar,sql,maildir,zone,pem,raw" doc:"How the data is written"`
	// Engine is the database engine and version a dump comes from.
	Engine string `json:"engine,omitempty" doc:"The database engine and version a dump comes from" example:"mariadb 11.4"`
	// SizeBytes estimates the data, for plans and progress.
	SizeBytes int64 `json:"sizeBytes,omitempty" doc:"About how much the data takes, in bytes"`
}

// Validate checks that data has a name, a type and a format, and that its
// engine is one line.
func (d ItemData) Validate() error {
	switch {
	case !ValidDataName(d.Name):
		return fmt.Errorf("data name %q isn't lowercase letters, digits, - and _", d.Name)
	case !slices.Contains(ContentTypes, d.Type):
		return fmt.Errorf("data %s has the type %q", d.Name, d.Type)
	case !slices.Contains(ContentFormats, d.Format):
		return fmt.Errorf("data %s has the format %q", d.Name, d.Format)
	case d.SizeBytes < 0:
		return fmt.Errorf("data %s has a negative size", d.Name)
	case !textOf(d.Engine, maxVersion):
		return fmt.Errorf("data %s comes from the engine %q, which isn't one line of up to %d characters", d.Name, d.Engine, maxVersion)
	}
	return nil
}

// ArchiveContent is one file of an archive and what it holds: data of an
// item, by its key and the data's name, or of a resource.
type ArchiveContent struct {
	Type ContentType `json:"type" enum:"files,database,mailbox,dns-zone,certificate,app-data,vm-disk" doc:"What the content is"`
	// Resource is the ID of the resource the data belongs to, among the
	// manifest's resources.
	Resource store.ID `json:"resource,omitempty" doc:"The resource the data belongs to"`
	// Item and Name are the key of the item whose data it is, and that
	// data's name; Racksail's archives always set them.
	Item string `json:"item,omitempty" doc:"The key of the item whose data it is" example:"site:example.com"`
	Name string `json:"name,omitempty" doc:"The name of the item's data it is" example:"files"`
	// Path is where the file is in the archive, relative to its top and
	// under data/, such as data/web/example.com.tar.zst.
	Path   string        `json:"path" doc:"Where the file is in the archive" example:"data/web/example.com.tar.zst"`
	Format ContentFormat `json:"format,omitempty" enum:"tar,sql,maildir,zone,pem,raw" doc:"How the file is written"`
	Engine string        `json:"engine,omitempty" doc:"The database engine and version a dump comes from" example:"mariadb 11.4"`
	// SHA256 and Size are the file's checksum, in hex, and its size in
	// bytes, which Verify checks before anything is imported from it.
	SHA256 string `json:"sha256" doc:"The SHA-256 of the file, in hex"`
	Size   int64  `json:"size" doc:"The file's size, in bytes"`
}

var sha256Pattern = lazyregexp.New(`^[0-9a-f]{64}$`)

// CleanArchivePath checks a path inside an archive: relative, clean, and
// made of the characters the schema allows, so it can't leave the archive
// or the directory it is unpacked in.
func CleanArchivePath(name string) error {
	clean, err := CleanRelativePath(name)
	switch {
	case err != nil:
		return err
	case clean == "" || clean != name:
		return fmt.Errorf("%q isn't a clean path inside the archive: %w", name, ErrLeavesDirectory)
	case !archivePathPattern.MatchString(name):
		return fmt.Errorf("%q has characters an archive's paths can't have: %w", name, fs.ErrInvalid)
	}
	return nil
}

// archivePathPattern is the schema's pattern for contents' paths.
var archivePathPattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)

// Validate checks a content on its own: its type, format, path and
// checksum.
func (c ArchiveContent) Validate() error {
	var errs []error
	if !slices.Contains(ContentTypes, c.Type) {
		errs = append(errs, fmt.Errorf("content %s has the type %q", c.Path, c.Type))
	}
	if c.Format != "" && !slices.Contains(ContentFormats, c.Format) {
		errs = append(errs, fmt.Errorf("content %s has the format %q", c.Path, c.Format))
	}
	if err := CleanArchivePath(c.Path); err != nil {
		errs = append(errs, err)
	}
	if !sha256Pattern.MatchString(c.SHA256) || c.Size < 0 {
		errs = append(errs, fmt.Errorf("content %s needs its SHA-256 in hex and its size", c.Path))
	}
	if (c.Item == "") != (c.Name == "") {
		errs = append(errs, fmt.Errorf("content %s names an item without its data, or the other way round", c.Path))
	}
	if c.Item != "" && (!ValidItemKey(c.Item) || !ValidDataName(c.Name)) {
		errs = append(errs, fmt.Errorf("content %s is the data %q of %q, which aren't a data's name and an item's key", c.Path, c.Name, c.Item))
	}
	if c.Item == "" && c.Resource == "" {
		errs = append(errs, fmt.Errorf("content %s belongs to no item or resource", c.Path))
	}
	if !textOf(c.Engine, maxVersion) {
		errs = append(errs, fmt.Errorf("content %s comes from the engine %q, which isn't one line of up to %d characters", c.Path, c.Engine, maxVersion))
	}
	return errors.Join(errs...)
}

// ErrContentChanged is what Verify answers for a file that isn't the one
// the manifest describes.
var ErrContentChanged = errors.New("the file isn't the one the archive's manifest describes")

// Verify reads a content's file and checks its size and checksum against
// the manifest's, reading no more than one byte past the size it should
// have.
func (c ArchiveContent) Verify(r io.Reader) error {
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, c.Size+1))
	if err != nil {
		return fmt.Errorf("reading %s: %w", c.Path, err)
	}
	if n != c.Size || hex.EncodeToString(h.Sum(nil)) != c.SHA256 {
		return fmt.Errorf("%s: %w", c.Path, ErrContentChanged)
	}
	return nil
}

// SecretEncryption is how an archive's secrets file is protected.
type SecretEncryption string

// Secret encryptions.
const (
	// SecretsNone keeps secrets.json in plain text, for archives that stay
	// on the server, such as a migration's staging, or that a person
	// downloads asking for it.
	SecretsNone SecretEncryption = "none"
	// SecretsAge encrypts it with age to the recipients, as
	// secrets.json.age: backups to their repository's keys, downloads to
	// the person's own.
	SecretsAge SecretEncryption = "age"
)

// ArchiveSecrets says how the secrets beside an archive's manifest are
// protected.
type ArchiveSecrets struct {
	Encryption SecretEncryption `json:"encryption" enum:"none,age" doc:"none, or age to the recipients"`
	// Recipients are the age recipients the secrets file is encrypted to:
	// X25519 keys (age1...) or SSH public keys.
	Recipients []string `json:"recipients,omitempty" doc:"The age recipients the secrets are encrypted to"`
}

var agePattern = lazyregexp.New(`^(age1[02-9ac-hj-np-z]{20,}|ssh-ed25519 [A-Za-z0-9+/=]+|ssh-rsa [A-Za-z0-9+/=]+)( .*)?$`)

// File is the name of the secrets file the encryption keeps.
func (s ArchiveSecrets) File() string {
	if s.Encryption == SecretsAge {
		return SecretsFileAge
	}
	return SecretsFile
}

// Validate checks the encryption, and that age has recipients to encrypt
// to.
func (s ArchiveSecrets) Validate() error {
	switch s.Encryption {
	case SecretsNone:
		if len(s.Recipients) > 0 {
			return errors.New("secrets kept in plain text have no recipients")
		}
	case SecretsAge:
		if len(s.Recipients) == 0 {
			return errors.New("secrets encrypted with age need a recipient")
		}
		for _, r := range s.Recipients {
			if !agePattern.MatchString(r) {
				return fmt.Errorf("%q isn't an age recipient or an SSH public key", r)
			}
		}
	default:
		return fmt.Errorf("secrets encryption %q", s.Encryption)
	}
	return nil
}

// ArchiveSecretsFile is secrets.json: the secret values an archive's items
// need to work again elsewhere.
type ArchiveSecretsFile struct {
	Format  int             `json:"format" doc:"The version of the archive's layout" example:"1"`
	Secrets []ArchiveSecret `json:"secrets" doc:"The secret values, by item"`
}

// ArchiveSecret is a secret value an item needs to work again elsewhere.
type ArchiveSecret struct {
	// Item is the key of the item it belongs to.
	Item string `json:"item" doc:"The key of the item it belongs to" example:"mailbox:jo@example.com"`
	// Name is which of the item's secrets it is: passwordHash, key or
	// chain, as the item types say, or spec.<field path> for a secret field
	// of the resource the item was exported from.
	Name string `json:"name" doc:"Which of the item's secrets it is" example:"passwordHash"`
	// Value is the secret. Password hashes keep the scheme they were made
	// with, written as {SCHEME}hash the way Dovecot writes them, or in a
	// database engine's own form for database users.
	Value string `json:"value" doc:"The secret's value"`
}

var secretNamePattern = lazyregexp.New(`^(passwordHash|key|chain|spec(\.[A-Za-z][A-Za-z0-9_-]*)+)$`)

// maxSecretValue bounds a secret value, which a private key's PEM fits in
// many times over.
const maxSecretValue = 1 << 20

// Validate checks every item, content and secret of a manifest against
// spec/schemas/archive.schema.json and against each other: unique item
// keys and content paths, contents that are the data an item says it has,
// and items and contents that belong to the resources listed.
func (m *ArchiveManifest) Validate() error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := spec.ValidateJSON(spec.Archive, raw); err != nil {
		return err
	}
	var errs []error
	if m.Format != ArchiveFormat {
		errs = append(errs, fmt.Errorf("archive format %d; this server reads %d", m.Format, ArchiveFormat))
	}
	if err := m.Source.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := m.Account.Validate(); err != nil {
		errs = append(errs, err)
	}
	resources := map[store.ID]bool{}
	for _, r := range m.Resources {
		if !r.ID.Valid() {
			errs = append(errs, fmt.Errorf("the archive has a resource of %s whose ID %q isn't one", r.Kind, r.ID))
		}
		if resources[r.ID] {
			errs = append(errs, fmt.Errorf("the archive has the resource %s twice", r.ID))
		}
		resources[r.ID] = true
	}
	items, err := checkItems(resources, m.Items, m.Contents)
	if err != nil {
		errs = append(errs, err)
	}
	if plan := m.Account.Plan; plan != "" && items[plan].Type != ItemPlan {
		errs = append(errs, fmt.Errorf("the account is on %s, which isn't a plan among the archive's items", plan))
	}
	if m.Secrets != nil {
		if err := m.Secrets.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// checkItems checks items and contents of an archive by themselves and
// against each other and the resources they come from, and returns the items
// by their keys.
func checkItems(resources map[store.ID]bool, list []ArchiveItem, contents []ArchiveContent) (map[string]ArchiveItem, error) {
	var errs []error
	items := map[string]ArchiveItem{}
	for _, it := range list {
		if err := it.Validate(); err != nil {
			errs = append(errs, err)
		}
		if _, dup := items[it.Key]; dup {
			errs = append(errs, fmt.Errorf("two items are %s", it.Key))
		}
		items[it.Key] = it
		if it.Resource != "" && !resources[it.Resource] {
			errs = append(errs, fmt.Errorf("item %s comes from %s, which isn't among the archive's resources", it.Key, it.Resource))
		}
		// An account's archive holds its things and the plan it is on.
		if it.Type != ItemPlan && !it.Type.At(store.ScopeAccount) {
			errs = append(errs, fmt.Errorf("item %s is a %s, which an account's archive doesn't hold", it.Key, it.Type))
		}
	}
	paths := map[string]bool{}
	for _, c := range contents {
		if err := c.Validate(); err != nil {
			errs = append(errs, err)
			continue
		}
		if paths[c.Path] {
			errs = append(errs, fmt.Errorf("two contents are at %s", c.Path))
		}
		paths[c.Path] = true
		if !strings.HasPrefix(c.Path, "data/") {
			errs = append(errs, fmt.Errorf("content %s isn't under data/", c.Path))
		}
		if c.Resource != "" && !resources[c.Resource] {
			errs = append(errs, fmt.Errorf("content %s belongs to %s, which isn't among the archive's resources", c.Path, c.Resource))
		}
		if c.Item == "" {
			continue
		}
		it, ok := items[c.Item]
		if !ok {
			errs = append(errs, fmt.Errorf("content %s is data of %s, which isn't among the archive's items", c.Path, c.Item))
			continue
		}
		d, ok := it.DataNamed(c.Name)
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("content %s is the %s data of %s, which has none of that name", c.Path, c.Name, c.Item))
		case d.Type != c.Type || d.Format != c.Format || d.Engine != c.Engine:
			errs = append(errs, fmt.Errorf("content %s isn't written as the %s data of %s says", c.Path, c.Name, c.Item))
		}
	}
	return items, errors.Join(errs...)
}

// ValidateSecrets checks the secrets file read beside the manifest: every
// secret belongs to one of its items, once, by a name items use.
func (m *ArchiveManifest) ValidateSecrets(f ArchiveSecretsFile) error {
	if m.Secrets == nil {
		return errors.New("the manifest says the archive carries no secrets")
	}
	if f.Format != m.Format {
		return fmt.Errorf("the secrets file has the format %d, and the manifest %d", f.Format, m.Format)
	}
	keys := map[string]bool{}
	for _, it := range m.Items {
		keys[it.Key] = true
	}
	seen := map[string]bool{}
	var errs []error
	for _, s := range f.Secrets {
		switch id := s.Item + " " + s.Name; {
		case !keys[s.Item]:
			errs = append(errs, fmt.Errorf("a secret belongs to %q, which isn't among the archive's items", s.Item))
		case !secretNamePattern.MatchString(s.Name):
			errs = append(errs, fmt.Errorf("item %s has a secret called %q", s.Item, s.Name))
		case len(s.Value) > maxSecretValue || !utf8.ValidString(s.Value) || strings.ContainsRune(s.Value, 0):
			errs = append(errs, fmt.Errorf("the %s of item %s isn't text of up to 1 MiB", s.Name, s.Item))
		case seen[id]:
			errs = append(errs, fmt.Errorf("item %s has its %s twice", s.Item, s.Name))
		default:
			seen[id] = true
		}
	}
	return errors.Join(errs...)
}

// ImportData returns where the contents of the manifest are once the
// archive is unpacked in dir, an absolute directory on the server. Each
// content's path is checked again before it is joined, so none leaves dir.
func (m *ArchiveManifest) ImportData(dir string) ([]ImportData, error) {
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return nil, fmt.Errorf("the archive's directory %q isn't a clean absolute path", dir)
	}
	out := make([]ImportData, 0, len(m.Contents))
	for _, c := range m.Contents {
		if err := CleanArchivePath(c.Path); err != nil {
			return nil, err
		}
		out = append(out, ImportData{
			Item: c.Item, Name: c.Name, Resource: c.Resource, Type: c.Type, Format: c.Format, Engine: c.Engine,
			Path: path.Join(dir, c.Path),
		})
	}
	return out, nil
}

// ArchiveExport is what Export answers for a resource. The archive lists
// the resource itself among its resources.
type ArchiveExport struct {
	// Items are what the archive keeps of the resource, each with the
	// resource's ID in Resource.
	Items []ArchiveItem
	// Contents hold the items' data at paths under data/ that Steps write
	// them to under the archive's directory; the archive fills in their
	// SHA256 and Size once the steps have run.
	Contents []ArchiveContent
	// Steps write the contents, such as packing a site's files with
	// CreateArchive or dumping its database.
	Steps []agent.Step
	// Secrets are the values the items need to work again elsewhere,
	// which the archive keeps in its secrets file, or leaves out of an
	// archive without secrets.
	Secrets []ArchiveSecret
}

// Validate checks what a module says of a resource by itself, as an archive's
// manifest and secrets are checked once they are whole, so that whoever makes
// the archive can go without that resource rather than without them all. Its
// contents have no checksums and sizes yet.
func (ex ArchiveExport) Validate(resource store.ID) error {
	contents := slices.Clone(ex.Contents)
	for i := range contents {
		contents[i].SHA256, contents[i].Size = strings.Repeat("0", sha256.Size*2), 0
	}
	if _, err := checkItems(map[store.ID]bool{resource: true}, ex.Items, contents); err != nil {
		return err
	}
	m := ArchiveManifest{Format: ArchiveFormat, Items: ex.Items, Secrets: &ArchiveSecrets{}}
	return m.ValidateSecrets(ArchiveSecretsFile{Format: ArchiveFormat, Secrets: ex.Secrets})
}

// StaysBehindError is what an Export answers for a resource that can't go
// into an account's archive for what it is, such as an alert rule that watches
// something of the server's. The archive says why; it isn't any less complete
// for it.
type StaysBehindError struct {
	// Reason is why, as people read it.
	Reason string
}

func (e StaysBehindError) Error() string { return e.Reason }

// ArchiveImport asks a module to import items into one scope.
type ArchiveImport struct {
	// Scope is where the items go, and every item is of a type imported at
	// its level (ItemType.At): an account's for its items; the server's or
	// a reseller's for plans, which belong to whoever sells them; and the
	// server's for what a source holds besides its accounts, such as a home
	// server's shares, users, apps and VMs. Whoever builds imports makes one
	// per scope, plans first: an account archive's plan goes to the
	// account's reseller, or the server, and the account's items then refer
	// to it through IDs.
	Scope store.Scope
	// Source is what the items come from.
	Source ArchiveSource
	// Items are those of the types the module takes, in ItemOrder.
	Items []ArchiveItem
	// Resources are the resources the items were exported from, by ID, in
	// archives Racksail made, for importers that recreate their kinds'
	// settings as they were.
	Resources map[store.ID]ArchivedResource
	// Data is where the items' data is on the server.
	Data []ImportData
	// Secrets are the values the items need, from the archive's secrets
	// file or what a migration read; an importer that finds none for an
	// item makes new ones, such as a password people then set.
	Secrets []ArchiveSecret
	// IDs are the resources earlier importers make for the items they
	// took, by key, so an item refers to them: a site to its database.
	IDs map[string]store.ID
	// Domains renames domains of the items, for an import under other
	// names; a domain it doesn't name keeps its name.
	Domains map[string]string
}

// Validate checks that an import has a scope and that every item is valid
// and of a type imported at the scope's level. Importers check it first.
func (req ArchiveImport) Validate() error {
	if err := req.Scope.Validate(); err != nil {
		return fmt.Errorf("the import's scope: %w", err)
	}
	var errs []error
	for _, it := range req.Items {
		if err := it.Validate(); err != nil {
			errs = append(errs, err)
			continue
		}
		if !it.Type.At(req.Scope.Level) {
			errs = append(errs, fmt.Errorf("item %s is a %s, which isn't imported at the %s level", it.Key, it.Type, req.Scope.Level))
		}
	}
	return errors.Join(errs...)
}

// Domain returns the name a domain of the items is imported as.
func (req ArchiveImport) Domain(name string) string {
	if to, ok := req.Domains[name]; ok {
		return to
	}
	return name
}

// DataOf returns where an item's data of a name is.
func (req ArchiveImport) DataOf(item, name string) (ImportData, bool) {
	i := slices.IndexFunc(req.Data, func(d ImportData) bool { return d.Item == item && d.Name == name })
	if i < 0 {
		return ImportData{}, false
	}
	return req.Data[i], true
}

// Secret returns the value of an item's secret of a name.
func (req ArchiveImport) Secret(item, name string) (string, bool) {
	i := slices.IndexFunc(req.Secrets, func(s ArchiveSecret) bool { return s.Item == item && s.Name == name })
	if i < 0 {
		return "", false
	}
	return req.Secrets[i].Value, true
}

// ImportData is where some of an item's data is on the server for an
// import. Whoever builds the import resolves it from paths it checked, so
// importers use Path as it is.
type ImportData struct {
	// Item and Name are the key of the item and the name of its data, or
	// Resource the resource it belongs to, for a content of an archive
	// that names no item.
	Item     string
	Name     string
	Resource store.ID
	Type     ContentType
	Format   ContentFormat
	Engine   string
	// Path is the data's absolute path on the server: a file in Format in
	// the unpacked archive or the migration's staging directory, or,
	// Unpacked, a directory holding what such a file holds.
	Path string
	// Unpacked says Path is a directory of what the format holds, such as
	// a site's files or a Maildir that a migration copied over, rather
	// than a file of it.
	Unpacked bool
	// InPlace says the data stays where it is, as data a migration adopts
	// on disks that become this server's does: the import takes it there,
	// such as a share at its directory, rather than copying or moving it.
	InPlace bool
}

// ArchivePlan is what Import answers.
type ArchivePlan struct {
	Changes []changeset.Change
	// IDs are the resources the changes make, by the key of the item each
	// is for, for later importers to refer to.
	IDs map[string]store.ID
	// Steps put the items' data in place once the changes have applied:
	// files unpacked, dumps loaded, maildirs moved.
	Steps []agent.Step
	// Skipped are the items it didn't import, with why.
	Skipped []SkippedItem
	// Notes say what of the items it imported comes over otherwise than
	// the archive has it, with why.
	Notes []ItemNote
}

// SkippedItem is an item an import left out.
type SkippedItem struct {
	Key    string `json:"key" doc:"The item's key"`
	Reason string `json:"reason" doc:"Why it was left out"`
}

// ItemNote is something an import made otherwise than the archive has it,
// such as a VM's network card it couldn't bridge.
type ItemNote struct {
	Key string `json:"key" doc:"The item's key"`
	// Code says what it is, which the screens translate with Params.
	Code    string            `json:"code" doc:"What it is, as a code the screens translate"`
	Params  map[string]string `json:"params,omitempty" doc:"What the note names"`
	Message string            `json:"message" doc:"What came over otherwise and what to do about it, in English"`
}
