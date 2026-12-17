package source

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// Reach is how a source is reached.
type Reach string

// How sources are reached. A source declares the ones it takes, and a
// migration's settings choose one of them, with the settings block of
// that reach; add-ons' importers are reached as their add-on says.
const (
	// ReachSSH reads the source over SSH, its host key pinned.
	ReachSSH Reach = "ssh"
	// ReachUpload reads an archive a person uploaded to the migration,
	// such as a panel's backup.
	ReachUpload Reach = "upload"
	// ReachDownload reads an archive the migration fetches over HTTPS.
	ReachDownload Reach = "download"
	// ReachAPI asks the source's HTTPS API, signed in with a token.
	ReachAPI Reach = "api"
	// ReachMounted reads a path mounted on this server, such as the old
	// server's disk plugged in here.
	ReachMounted Reach = "mounted"
	// ReachAddon is an add-on's importer, which takes the settings its
	// add-on describes.
	ReachAddon Reach = "addon"
)

// Reaches lists every reach, the ones sources the module comes with take
// first.
var Reaches = []Reach{ReachSSH, ReachUpload, ReachDownload, ReachAPI, ReachMounted, ReachAddon}

// builtReaches are the reaches the migration connects itself.
var builtReaches = []Reach{ReachSSH, ReachUpload, ReachDownload, ReachAPI, ReachMounted}

// UploadSettings describe the archive a person uploads to the migration.
type UploadSettings struct {
	// Name is the file's name, whose ending says how it is packed.
	Name      string `json:"name" maxLength:"255" doc:"The archive's file name, ending in .tar, .tar.gz, .tgz, .tar.zst or .zip" example:"backup-acme.tar.gz"`
	SizeBytes int64  `json:"sizeBytes" minimum:"1" doc:"Its size, in bytes"`
	// SHA256 is checked once every byte is there, when it is given.
	SHA256 string `json:"sha256,omitempty" doc:"Its SHA-256 in hex, checked once it is all uploaded"`
}

// DownloadSettings describe an archive the migration fetches over HTTPS.
type DownloadSettings struct {
	URL string `json:"url" maxLength:"2048" doc:"Where the archive is, over HTTPS" example:"https://old.example.com/backups/full.tar.gz"`
	// CertSHA256 pins a certificate no authority signed by the SHA-256 of
	// its DER, in hex; the system's authorities check it otherwise.
	CertSHA256 string `json:"certSha256,omitempty" doc:"The SHA-256 of the server's certificate in hex, for one no authority signed"`
	SHA256     string `json:"sha256,omitempty" doc:"The archive's SHA-256 in hex, checked once it is fetched"`
	// Header and Prefix sign the request in with Token, when it is given:
	// Authorization and "Bearer " when left out.
	Header string `json:"header,omitempty" maxLength:"64" doc:"The header that signs the request in; Authorization when left out" example:"Authorization"`
	Prefix string `json:"prefix,omitempty" maxLength:"256" doc:"What the header holds before the token; Bearer and a space when left out"`
	Token  string `json:"token,omitempty" doc:"The token that signs the request in"`
}

// APISettings describe the source's HTTPS API.
type APISettings struct {
	URL        string `json:"url" maxLength:"2048" doc:"Where the API is, over HTTPS" example:"https://old.example.com:2087/json-api/"`
	CertSHA256 string `json:"certSha256,omitempty" doc:"The SHA-256 of the server's certificate in hex, for one no authority signed"`
	Header     string `json:"header,omitempty" maxLength:"64" doc:"The header that signs requests in; Authorization when left out" example:"Authorization"`
	Prefix     string `json:"prefix,omitempty" maxLength:"256" doc:"What the header holds before the token; Bearer and a space when left out" example:"whm root:"`
	Token      string `json:"token,omitempty" doc:"The API token that signs requests in"`
}

// MountedSettings name a path mounted on this server.
type MountedSettings struct {
	Path string `json:"path" maxLength:"4096" doc:"The directory the source's files are in on this server, under /mnt or /media" example:"/mnt/old-server"`
}

// Secret settings, by their paths in Settings. The migration kind marks
// each sensitive, so its value goes to the migration's secrets and the
// settings keep a reference, which the API never turns back into the
// value.
const (
	SettingSSHPassword   hooks.SecretSetting = "ssh.password"
	SettingSSHKey        hooks.SecretSetting = "ssh.key"
	SettingMailPasswords hooks.SecretSetting = "mail.passwords"
	SettingDownloadToken hooks.SecretSetting = "download.token"
	SettingAPIToken      hooks.SecretSetting = "api.token"
)

// SecretOptions are the names of the secret options any source may have
// besides its own secret fields, and the only ones an add-on's importer
// has: the kind marks its sensitive settings when it is defined, before
// any add-on is known.
var SecretOptions = []string{"password", "passphrase", "key", "token", "secret"}

// OptionSecret is the secret setting of a source's secret field.
func OptionSecret(name string) hooks.SecretSetting { return hooks.SecretSetting("options." + name) }

// maxSecretField bounds a secret field's name, which becomes part of the
// name of the secret that holds its value.
const maxSecretField = 31

// SensitiveSettings are the paths below a migration's settings that hold
// secrets, for the kind's hints: the reaches' secrets, and the options
// named in SecretOptions or as a registered source's secret field. Taking
// them seals those names, since the kind marks no others: a source that
// registers later can only have secret fields of names already marked.
func SensitiveSettings() []string {
	mu.Lock()
	defer mu.Unlock()
	sealed = true
	out := []string{string(SettingSSHPassword), string(SettingSSHKey), string(SettingMailPasswords), string(SettingDownloadToken), string(SettingAPIToken)}
	for _, n := range secretNamesLocked() {
		out = append(out, string(OptionSecret(n)))
	}
	return out
}

// SecretFieldNames are the names of the options that hold secrets,
// whatever the source: those of SecretOptions and of the registered
// sources' secret fields, sorted.
func SecretFieldNames() []string {
	mu.RLock()
	defer mu.RUnlock()
	return secretNamesLocked()
}

func secretNamesLocked() []string {
	set := map[string]bool{}
	for _, n := range SecretOptions {
		set[n] = true
	}
	for _, s := range sources {
		for _, f := range s.Fields {
			if f.Secret {
				set[f.Name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// MultilineSecret reports whether the secret option name takes several
// lines, such as a key, in a source that has it.
func MultilineSecret(name string) bool {
	mu.RLock()
	defer mu.RUnlock()
	if name == "key" {
		return true
	}
	for _, s := range sources {
		for _, f := range s.Fields {
			if f.Name == name && f.Secret && f.Multiline {
				return true
			}
		}
	}
	return false
}

// checkSecretNames panics on a source whose fields the kind can't keep as
// it says, among the sources registered: a field of a name another source
// keeps secret, or SecretOptions name, that isn't secret here, a secret
// field of a name another source has in the clear, and, once the kind
// took its sensitive settings, a secret field of a name it doesn't mark.
// mu is held.
func checkSecretNames(s Source) {
	secret := secretNamesLocked()
	for _, f := range s.Fields {
		switch {
		case !f.Secret && slices.Contains(secret, f.Name):
			panic(fmt.Sprintf("migration source %s has the field %q, a name only secret fields have, without marking it secret", s.Name, f.Name))
		case f.Secret && sealed && !slices.Contains(secret, f.Name):
			panic(fmt.Sprintf("migration source %s registered after the migration kind marked its secret settings, with the secret field %q it doesn't mark: "+
				"register it from a package the migration module imports", s.Name, f.Name))
		}
		if !f.Secret {
			continue
		}
		for _, other := range sources {
			for _, g := range other.Fields {
				if g.Name == f.Name && !g.Secret {
					panic(fmt.Sprintf("migration source %s has the secret field %q, which the source %s has in the clear", s.Name, f.Name, other.Name))
				}
			}
		}
	}
}

// Field is one of a source's own settings, kept in Settings.Options by
// its name.
type Field struct {
	Name        string `json:"name" doc:"The setting's name in the options"`
	Title       string `json:"title" doc:"What it is called"`
	Description string `json:"description,omitempty" doc:"What it is for"`
	// Secret keeps the value in the migration's secrets, under a name of
	// up to 31 characters that every source keeps secret.
	Secret   bool `json:"secret,omitempty" doc:"Whether the value is a secret, kept apart and never shown again"`
	Required bool `json:"required,omitempty" doc:"Whether it has to be given"`
	// Choices are the values it takes; one line of text when empty.
	Choices []string `json:"choices,omitempty" doc:"The values it takes, when they are few"`
	// Multiline takes several lines, such as a key.
	Multiline bool `json:"multiline,omitempty" doc:"Whether it takes several lines"`
	// Reaches limit it to some of the source's reaches; all when empty.
	Reaches []Reach `json:"reaches,omitempty" doc:"The reaches it applies to; all of the source's when left out"`
}

var fieldName = lazyregexp.New(`^[a-z][A-Za-z0-9]{0,31}$`)

// Limits of a source's options.
const (
	maxOption          = 4096
	maxMultilineOption = 64 << 10
)

// MaxUploadBytes bounds an archive uploaded to a migration.
const MaxUploadBytes = 1 << 40

// sha256Pattern is a SHA-256 in hex, as sha256sum prints it.
var sha256Pattern = lazyregexp.New(`^[0-9a-f]{64}$`)

// headerName is a header's name as HTTP allows it.
var headerName = lazyregexp.New("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,64}$")

// uploadName is an uploaded archive's file name.
var uploadName = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._ ()+-]{0,254}$`)

// MountedPlace is the name mounted transfers' paths start with for the
// path a mounted source's settings give, as a pool's name starts them for
// disks the storage module took in.
const MountedPlace = "mounted"

// ReachOf is the reach a migration's settings choose for s: the one they
// name, or the source's first.
func (s Source) ReachOf(set Settings) Reach {
	if set.Reach != "" {
		return set.Reach
	}
	return s.Reaches[0]
}

// Takes reports whether s is reached by r.
func (s Source) Takes(r Reach) bool { return slices.Contains(s.Reaches, r) }

// fieldsFor are the source's fields that apply to a reach.
func (s Source) fieldsFor(r Reach) []Field {
	var out []Field
	for _, f := range s.Fields {
		if len(f.Reaches) == 0 || slices.Contains(f.Reaches, r) {
			out = append(out, f)
		}
	}
	return out
}

// checkSource panics on a source that declares what it can't have, at
// registration.
func checkSource(s Source) {
	if len(s.Reaches) == 0 {
		panic("migration source " + s.Name + " takes no reach")
	}
	for i, r := range s.Reaches {
		if !slices.Contains(builtReaches, r) || slices.Index(s.Reaches, r) != i {
			panic(fmt.Sprintf("migration source %s takes the reach %q, which it can't, or twice", s.Name, r))
		}
	}
	seen := map[string]bool{}
	for _, f := range s.Fields {
		switch {
		case !fieldName.MatchString(f.Name) || seen[f.Name] || f.Title == "":
			panic(fmt.Sprintf("migration source %s has a field %q without a name of its own or a title", s.Name, f.Name))
		case f.Secret && len(f.Name) > maxSecretField:
			panic(fmt.Sprintf("migration source %s has the secret field %q, whose name is longer than %d characters", s.Name, f.Name, maxSecretField))
		case !f.Secret && slices.Contains(SecretOptions, f.Name):
			// The kind keeps a setting of that name as a secret whatever
			// the source says, so the source has to say so too.
			panic(fmt.Sprintf("migration source %s has the field %q, a name only secret fields have, without marking it secret", s.Name, f.Name))
		case f.Secret && len(f.Choices) > 0:
			panic(fmt.Sprintf("migration source %s has the secret field %q with choices", s.Name, f.Name))
		}
		for _, r := range f.Reaches {
			if !s.Takes(r) {
				panic(fmt.Sprintf("migration source %s has the field %q for the reach %q, which it doesn't take", s.Name, f.Name, r))
			}
		}
		seen[f.Name] = true
	}
}

// Check validates a migration's settings for s, as the source declares
// them: the reach is one it takes, that reach's block is complete, the
// options are its fields and the source's own Validate agrees. Paths
// start below spec.settings.
func (s Source) Check(set Settings) []i18n.FieldError {
	r := s.ReachOf(set)
	if !s.Takes(r) {
		names := make([]string, len(s.Reaches))
		for i, x := range s.Reaches {
			names[i] = string(x)
		}
		return []i18n.FieldError{fieldError("reach", "this source is reached by "+strings.Join(names, ", "))}
	}
	out := CheckReach(r, set)
	out = append(out, CheckOptions(s.fieldsFor(r), set.Options)...)
	if s.Validate != nil && len(out) == 0 {
		out = append(out, s.Validate(set)...)
	}
	return out
}

func fieldError(p, reason string) i18n.FieldError {
	return i18n.Field("spec.settings."+p, i18n.ErrBadValue, "reason", reason)
}

// CheckReach validates the settings block of a reach, and that the blocks
// of other reaches, but for mail, are left out.
func CheckReach(r Reach, s Settings) []i18n.FieldError {
	var out []i18n.FieldError
	present := map[Reach]bool{ReachSSH: s.SSH != nil, ReachUpload: s.Upload != nil, ReachDownload: s.Download != nil, ReachAPI: s.API != nil, ReachMounted: s.Mounted != nil}
	for _, other := range builtReaches {
		if other != r && present[other] {
			out = append(out, fieldError(string(other), "only the settings of the reach chosen, "+string(r)+", are given"))
		}
	}
	switch r {
	case ReachSSH:
		out = append(out, checkSSH(s.SSH)...)
	case ReachUpload:
		out = append(out, checkUpload(s.Upload)...)
	case ReachDownload:
		if s.Download == nil {
			return append(out, fieldError("download.url", "give the archive's https URL"))
		}
		d := s.Download
		out = append(out, checkHTTPS("download", d.URL, d.CertSHA256, d.Header, d.Prefix)...)
		if d.SHA256 != "" && !sha256Pattern.MatchString(d.SHA256) {
			out = append(out, fieldError("download.sha256", "use the 64 hex digits sha256sum prints"))
		}
	case ReachAPI:
		if s.API == nil {
			return append(out, fieldError("api.url", "give the API's https URL"))
		}
		out = append(out, checkHTTPS("api", s.API.URL, s.API.CertSHA256, s.API.Header, s.API.Prefix)...)
		if s.API.Token == "" {
			out = append(out, fieldError("api.token", "give the API token"))
		}
	case ReachMounted:
		if s.Mounted == nil || s.Mounted.Path == "" {
			return append(out, fieldError("mounted.path", "give the directory the source's files are in"))
		}
		if err := CheckMountedPath(s.Mounted.Path); err != nil {
			out = append(out, fieldError("mounted.path", err.Error()))
		}
	}
	return out
}

func checkSSH(ssh *SSHSettings) []i18n.FieldError {
	var out []i18n.FieldError
	switch {
	case ssh == nil || ssh.Host == "":
		return []i18n.FieldError{fieldError("ssh.host", "give the source's name or address")}
	case len(ssh.Host) > 253 || strings.ContainsAny(ssh.Host, " /@\t\n"):
		out = append(out, fieldError("ssh.host", "use a host name or an address"))
	}
	if ssh.HostKey != "" && !hooks.ValidHostKey(ssh.HostKey) {
		out = append(out, fieldError("ssh.hostKey", "use the SHA256 fingerprint ssh-keygen -l prints"))
	}
	return out
}

func checkUpload(u *UploadSettings) []i18n.FieldError {
	if u == nil || u.Name == "" {
		return []i18n.FieldError{fieldError("upload.name", "give the archive's file name")}
	}
	var out []i18n.FieldError
	if !uploadName.MatchString(u.Name) || system.FormatOf(u.Name) == "" {
		out = append(out, fieldError("upload.name", "use a file name ending in .tar, .tar.gz, .tgz, .tar.zst or .zip"))
	}
	if u.SizeBytes <= 0 || u.SizeBytes > MaxUploadBytes {
		out = append(out, fieldError("upload.sizeBytes", "give the archive's size, up to 1 TiB"))
	}
	if u.SHA256 != "" && !sha256Pattern.MatchString(u.SHA256) {
		out = append(out, fieldError("upload.sha256", "use the 64 hex digits sha256sum prints"))
	}
	return out
}

func checkHTTPS(block, raw, cert, header, prefix string) []i18n.FieldError {
	var out []i18n.FieldError
	if err := CheckHTTPSURL(raw); err != nil {
		out = append(out, fieldError(block+".url", err.Error()))
	}
	if cert != "" && !sha256Pattern.MatchString(cert) {
		out = append(out, fieldError(block+".certSha256", "use the 64 hex digits of the certificate's SHA-256"))
	}
	if header != "" && !headerName.MatchString(header) {
		out = append(out, fieldError(block+".header", "use a header's name"))
	}
	if !plainLine(prefix) {
		out = append(out, fieldError(block+".prefix", "use one line of text"))
	}
	return out
}

// CheckHTTPSURL checks a URL the migration fetches or asks: https, with a
// host and no credentials or fragment in it.
func CheckHTTPSURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("give its https URL")
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || !plainLine(raw) || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("use an https URL without a user, a password or a fragment in it")
	}
	return nil
}

// CheckMountedPath checks the path a mounted source's settings give: a
// clean absolute path below one of remote.MountRoots, where the agent
// reads mounted sources.
func CheckMountedPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || !plainLine(p) || len(p) > 4096 {
		return fmt.Errorf("use a clean absolute path")
	}
	if remote.CheckMounted(p) != nil {
		return fmt.Errorf("use a directory below %s, where disks and shares are mounted", strings.Join(remote.MountRoots, " or "))
	}
	return nil
}

// CheckOptions validates a source's options against its fields: each is
// a field of the source, the required ones are given, and each value is
// one of its choices, or text of the shape it takes. Secret fields hold
// the references the change pipeline puts there, which it checks itself.
func CheckOptions(fields []Field, options map[string]string) []i18n.FieldError {
	var out []i18n.FieldError
	for _, name := range slices.Sorted(maps.Keys(options)) {
		if !slices.ContainsFunc(fields, func(f Field) bool { return f.Name == name }) {
			out = append(out, fieldError("options."+name, "this source has no setting called "+name))
		}
	}
	for _, f := range fields {
		v, ok := options[f.Name]
		switch {
		case !ok || v == "":
			if f.Required {
				out = append(out, fieldError("options."+f.Name, "give "+strings.ToLower(f.Title)))
			}
		case f.Secret:
		case len(f.Choices) > 0 && !slices.Contains(f.Choices, v):
			out = append(out, fieldError("options."+f.Name, "use one of "+strings.Join(f.Choices, ", ")))
		case f.Multiline && (len(v) > maxMultilineOption || !utf8.ValidString(v)):
			out = append(out, fieldError("options."+f.Name, "use text of up to 64 KiB"))
		case !f.Multiline && (len(v) > maxOption || !plainLine(v)):
			out = append(out, fieldError("options."+f.Name, "use one line of text of up to 4096 bytes"))
		}
	}
	return out
}

// CheckAddonOptions validates the options of an add-on's importer, whose
// fields the migration doesn't know: names as a source's fields have them,
// and text of up to 64 KiB. Those named as secret fields hold the
// references the change pipeline puts there, which it checks itself.
func CheckAddonOptions(options map[string]string) []i18n.FieldError {
	var out []i18n.FieldError
	secret := SecretFieldNames()
	for _, name := range slices.Sorted(maps.Keys(options)) {
		v := options[name]
		switch {
		case !fieldName.MatchString(name):
			out = append(out, fieldError("options", fmt.Sprintf("%q isn't a setting's name: use a small letter, then letters and digits, 32 at most", name)))
		case slices.Contains(secret, name):
		case len(v) > maxMultilineOption || !utf8.ValidString(v):
			out = append(out, fieldError("options."+name, "use text of up to 64 KiB"))
		}
	}
	return out
}

// plainLine reports whether s is one line of text without control
// characters.
func plainLine(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// Defaults fills in what a reach's block leaves out: the user an SSH
// source signs in as, and the header that carries a token.
func (s *Settings) Defaults() {
	if ssh := s.SSH; ssh != nil {
		ssh.Host = strings.TrimSpace(ssh.Host)
		if ssh.User == "" {
			ssh.User = "root"
		}
	}
	// The token is put in after the defaults, as a secret, so the header
	// it goes in is there whether a token is or not; only a fetch with a
	// token sends it.
	if d := s.Download; d != nil {
		d.URL = strings.TrimSpace(d.URL)
		if d.Header == "" {
			d.Header = "Authorization"
			if d.Prefix == "" {
				d.Prefix = "Bearer "
			}
		}
	}
	if a := s.API; a != nil {
		a.URL = strings.TrimSpace(a.URL)
		if a.Header == "" {
			a.Header = "Authorization"
			if a.Prefix == "" {
				a.Prefix = "Bearer "
			}
		}
	}
	if m := s.Mounted; m != nil {
		m.Path = strings.TrimSpace(m.Path)
	}
}

// DownloadEndpoint is what a download reach fetches, as transfers name it.
func (s Settings) DownloadEndpoint() *hooks.HTTPEndpoint {
	d := s.Download
	if d == nil {
		return nil
	}
	ep := &hooks.HTTPEndpoint{URL: d.URL, CertSHA256: d.CertSHA256, SHA256: d.SHA256}
	if d.Token != "" {
		ep.Header, ep.Prefix, ep.Secret = d.Header, d.Prefix, SettingDownloadToken
	}
	return ep
}

// Reacher is what the migration lends a source's connect step: the
// shared helpers that open each reach, which use the migration's secrets
// and its staging directory.
type Reacher interface {
	// SSH opens a session to an endpoint, signed in with its secret.
	SSH(ctx context.Context, ep *hooks.SSHEndpoint) (*remote.Session, error)
	// Uploaded opens the archive uploaded to the migration, once every
	// byte of it is there.
	Uploaded(ctx context.Context) (*remote.Archive, error)
	// Fetch fetches a file over HTTPS into the migration's staging
	// directory under name, carrying on with a fetch cut off and checking
	// its SHA-256 when it is given, and opens it as an archive. A file
	// fetched whole before isn't fetched again.
	Fetch(ctx context.Context, ep hooks.HTTPEndpoint, name string) (*remote.Archive, error)
	// API makes a client of the source's HTTPS API, signed in with the
	// token's value.
	API(ctx context.Context, s APISettings) (*APIClient, error)
	// Mount opens a directory mounted on this server, to read alone.
	Mount(ctx context.Context, path string) (*remote.Mounted, error)
}

// ConnectReach is the shared connect step: it opens what the reach of the
// migration needs and keeps it in env.
func ConnectReach(ctx context.Context, env *Env, r Reacher) error {
	var err error
	switch env.Reach {
	case ReachSSH:
		env.Session, err = r.SSH(ctx, env.Settings.Endpoint())
	case ReachUpload:
		env.Archive, err = r.Uploaded(ctx)
	case ReachDownload:
		ep := env.Settings.DownloadEndpoint()
		if ep == nil {
			return fmt.Errorf("the source has no download settings")
		}
		env.Archive, err = r.Fetch(ctx, *ep, "source")
	case ReachAPI:
		if env.Settings.API == nil {
			return fmt.Errorf("the source has no API settings")
		}
		env.API, err = r.API(ctx, *env.Settings.API)
	case ReachMounted:
		if env.Settings.Mounted == nil {
			return fmt.Errorf("the source has no mounted path")
		}
		env.Mounted, err = r.Mount(ctx, env.Settings.Mounted.Path)
	default:
		err = fmt.Errorf("the migration doesn't connect the reach %q itself", env.Reach)
	}
	return err
}

// Copier is implemented by importers that copy some transfers themselves,
// such as a source whose data is in a format of its own: Copies says
// which, before anything is copied, and Copy fills to.Dest, in the
// migration's staging directory, with the transfer's data, or with the
// archive a download or archive transfer with an ID keeps. The framework
// copies the rest. The archives the source copies itself are had after
// every download, whatever order the transfers come in, and before the
// migration's archive transfers run, so they read the archive the source
// was reached by, or one a download keeps.
type Copier interface {
	Copies(t hooks.ImportTransfer) bool
	Copy(ctx context.Context, t hooks.ImportTransfer, to CopyTarget) (CopyStats, error)
}

// OwnerKeeper is implemented by importers whose copies keep the numeric
// owners files have on the source, such as an app's data, which the app
// runs as the user that owns it: KeepsOwners says which transfers. After
// an rsync or mounted copy of one, the framework gives what it wrote those
// owners (migration.KeepOwners), but those this server keeps for itself,
// and gives it back to the migration's user before rsync copies it again
// (migration.ReclaimCopy).
type OwnerKeeper interface {
	KeepsOwners(t hooks.ImportTransfer) bool
}

// PoolTaker is implemented by importers of servers whose disks move into
// this one: TakesPools says whether the pools that come over are taken in
// with the first copy, every one of them, also one no item's data is read
// from, and whether they stay as this server's. The source is then read
// again, with its disks here to look at, before anything is copied.
type PoolTaker interface {
	TakesPools() (take, keep bool)
}

// CopyTarget is where a source's own copy goes, with what the migration
// lends it to read from.
type CopyTarget struct {
	// Dest is the directory to fill, for files and mailboxes, or the file
	// to write.
	Dest      string
	Directory bool
	// MaxBytes is the most the copy may write: the room the staging
	// directory's disk has.
	MaxBytes int64
	// BandwidthKiB is what the migration's copies are kept to, in KiB a
	// second, 0 for no limit.
	BandwidthKiB int
	// Archive opens what archive transfers take data out of: the archive
	// the source was reached by for "", and the one a download or archive
	// transfer with that ID keeps, once it is had.
	Archive func(id string) (*remote.Archive, error)
	// Open opens a file in the migration's staging directory as an
	// archive, such as one the copy staged; remote.Archive.Extract takes
	// data out of it, decompressing a file kept compressed when asked.
	Open func(ctx context.Context, path string) (*remote.Archive, error)
	// Write writes Dest, a file, whole, with what the source worked out
	// rather than copied, such as a certificate's chain joined from the
	// files it is kept in; up to remote.MaxWriteBytes.
	Write func(ctx context.Context, data []byte) error
}

// CopyStats is what a copy brought.
type CopyStats struct {
	Files int64
	Bytes int64
}
