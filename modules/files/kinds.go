package files

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// SSHKey is an SSH public key someone signs in with.
type SSHKey struct {
	Name      string `json:"name" minLength:"1" maxLength:"64" doc:"What the key is for, such as the laptop it's on" example:"laptop"`
	PublicKey string `json:"publicKey" minLength:"1" maxLength:"16384" doc:"The public key, as one line of authorized_keys without options" example:"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 ada@laptop"`
}

// SFTPUserSpec is a user who reaches some of an account's files over
// SFTP, kept to its folder.
type SFTPUserSpec struct {
	// Name is the user's own part of its sign-in name, which is the
	// account's slug, a dash and the name.
	Name string `json:"name" minLength:"1" maxLength:"15" pattern:"^[a-z0-9][a-z0-9_-]*$" doc:"The user's own name: people sign in as the account's short name, a dash and this, such as acme-designer. Lowercase letters, digits, dashes and underscores; it can't be changed." example:"designer"`
	// Directory is relative to the account's directory.
	Directory string `json:"directory,omitempty" maxLength:"1024" doc:"The folder the user is kept to, within the account's files, such as sites/example.com; the account's whole folder when empty. It is made when it isn't there." example:"sites/example.com"`
	ReadOnly  bool   `json:"readOnly,omitempty" doc:"Let the user read and download files but not change them"`
	// Password is a reference to the user's password, or to a crypt(3)
	// hash of it, as users brought from other servers have.
	Password string   `json:"password,omitempty" doc:"A reference to the user's password, set through the change's secrets; a user without one signs in with SSH keys alone"`
	SSHKeys  []SSHKey `json:"sshKeys,omitempty" maxItems:"50" doc:"SSH public keys the user signs in with; the account's plan must include SSH keys"`
	Disabled bool     `json:"disabled,omitempty" doc:"Keep the user from signing in without removing it"`
	// Description says who or what the user is for.
	Description string `json:"description,omitempty" maxLength:"200" doc:"Who or what the user is for" example:"The designer's uploads"`
}

// SFTPUserStatus is what the reconciler last made of an SFTP user.
type SFTPUserStatus struct {
	store.Status
	// Login is the name the user signs in with.
	Login string `json:"login,omitempty" doc:"The name the user signs in with" example:"acme-designer"`
	// Folder is the user's folder on the server.
	Folder string `json:"folder,omitempty" doc:"The folder on the server the user is kept to"`
	// Shown is what the user sees its folder as, at the top of what it
	// reaches.
	Shown string `json:"shown,omitempty" doc:"What the user sees its folder as when it signs in"`
	// SignIn says how the user signs in: password, keys, both, or none
	// while it can't.
	SignIn string `json:"signIn,omitempty" enum:"password,keys,both,none" doc:"How the user signs in: with its password, its keys, either, or not at all while it is turned off, its account is suspended or it has neither"`
}

// ShellSpec is shell access for an account: a shell in its sandbox, in the
// panel's terminal and, when SSH is on, over SSH.
type ShellSpec struct {
	SSH bool `json:"ssh,omitempty" doc:"Let the people and keys below sign in over SSH to the same shell, as the account's short name followed by -shell; the account's plan must include SSH keys"`
	// People are users of the panel who sign in with the keys of their
	// own profile.
	People []store.ID `json:"people,omitempty" maxItems:"100" doc:"People of the panel who sign in over SSH with the SSH keys of their own profile; each must be allowed to, by files.shell.sign_in on the account"`
	Keys   []SSHKey   `json:"keys,omitempty" maxItems:"50" doc:"Further SSH keys that sign in over SSH, such as a deploy key"`
}

// ShellStatus is what the reconciler last made of an account's shell
// access.
type ShellStatus struct {
	store.Status
	// Login is the name people sign in with over SSH.
	Login string `json:"login,omitempty" doc:"The name people sign in with over SSH" example:"acme-shell"`
	Keys  int    `json:"keys,omitempty" doc:"How many SSH keys sign in"`
	// Left out are the people listed whose keys don't sign in.
	LeftOut []store.ID `json:"leftOut,omitempty" doc:"People listed whose keys don't sign in: they aren't allowed to any more, are turned off or are gone"`
}

// The module's permissions beyond its kinds' operations.
var (
	PermRead = auth.RegisterPermission("files.file.read",
		"Browse, preview, download and search an account's files, and compare them with snapshots.", store.ScopeAccount)
	PermWrite = auth.RegisterPermission("files.file.write",
		"Upload, edit, make folders, move, copy, rename, compress, extract, change permissions of and delete an account's files.", store.ScopeAccount)
	PermTerminal = auth.RegisterPermission("files.shell.terminal",
		"Open a shell in an account's sandbox in the panel's terminal.", store.ScopeAccount)
	PermSignIn = auth.RegisterPermission("files.shell.sign_in",
		"Sign in to an account's shell over SSH with the SSH keys of one's own profile, once its shell access lists them.", store.ScopeAccount)
	PermRootTerminal = auth.RegisterPermission("files.terminal.root",
		"Open the server's sign-in prompt in the panel's terminal, after confirming it's you.", store.ScopeServer)
	PermSessions = auth.RegisterPermission("files.session.read",
		"See who opened terminals and when, and read what root terminals showed.", store.ScopeServer, store.ScopeAccount)
)

// Kind names.
const (
	kindSFTPUser = "files.sftp_user"
	kindShell    = "files.shell"
)

// SFTPUser is the files.sftp_user kind.
var SFTPUser = store.Define[SFTPUserSpec, SFTPUserStatus](store.KindInfo{
	Name: kindSFTPUser, Prefix: "sftpu", Scope: store.ScopeAccount,
	Title: "SFTP user", Plural: "sftp-users",
	Description: "Someone who reaches some of an account's files over SFTP, kept to one folder: they sign in as the account's short name, a dash and " +
		"the user's name, with a password or SSH keys, and see nothing above the folder. What they write is the account's. There is no FTP; " +
		"FTP users brought from other servers become SFTP users.",
	Actions: []store.Action{{
		Name: "disconnect", Title: "Disconnect", Summary: "End the user's open sessions",
		Description: "Ends every SFTP session the user has open now, as after changing its password or removing a key.",
		Risk:        store.RiskLow, Past: "disconnected",
	}},
	Indexes: []store.Index{{Name: "name", Path: "name"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "folder-key", TitleField: "name", SubtitleField: "directory",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.directory"}, {Field: "spec.readOnly"}, {Field: "status.signIn"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":        {Order: 0, CreateOnly: true},
			"directory":   {Order: 1},
			"readOnly":    {Order: 2},
			"password":    {Order: 3, Sensitive: true, Widget: "password"},
			"sshKeys":     {Order: 4},
			"description": {Order: 5},
			"disabled":    {Order: 6, Advanced: true},
		},
	},
})

// Shell is the files.shell kind.
var Shell = store.Define[ShellSpec, ShellStatus](store.KindInfo{
	Name: kindShell, Prefix: "shell", Scope: store.ScopeAccount, Singleton: true,
	Title: "Shell access", Plural: "shells",
	Description: "A shell in an account's sandbox, as its own user and with what its sites see: in the panel's terminal and, when SSH is on, over SSH " +
		"for the people and keys listed, whose sign-ins also copy files with scp, rsync and SFTP. The account's plan must include shell access, and " +
		"SSH keys for SSH.",
	Actions: []store.Action{{
		Name: "disconnect", Title: "Disconnect", Summary: "End the open SSH sessions",
		Description: "Ends every SSH session open to the account's shell now, as after removing someone's key. Terminals open in the panel stay.",
		Risk:        store.RiskLow, Past: "disconnected",
	}},
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "square-terminal", TitleField: "status.login",
		Columns: []store.Column{{Field: "spec.ssh"}, {Field: "status.login"}, {Field: "status.keys"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"ssh":    {Order: 0},
			"people": {Order: 1, Widget: "resource", Kind: "core.user"},
			"keys":   {Order: 2},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

var kinds = []store.Kind{SFTPUser, Shell}

func init() {
	SFTPUser.WithDefaults(defaultSFTPUser).WithValidator(validateSFTPUser)
	Shell.WithDefaults(defaultShell).WithValidator(validateShell)
}

// Errors.
var (
	ErrNameTaken     = i18n.Define("files.name_taken", http.StatusConflict, "The account already has an SFTP user called {name}.")
	ErrNameReserved  = i18n.Define("files.name_reserved", http.StatusUnprocessableEntity, "{name} is kept for the account's shell. Choose another name.")
	ErrSSHKey        = i18n.Define("files.ssh_key", http.StatusUnprocessableEntity, "This isn't an SSH public key Racksail takes: {reason}.")
	ErrSSHKeyTwice   = i18n.Define("files.ssh_key_twice", http.StatusUnprocessableEntity, "This key is on the list already, as {name}.")
	ErrNotPerson     = i18n.Define("files.not_person", http.StatusUnprocessableEntity, "{id} isn't a person of the panel who may sign in to this account.")
	ErrSuspended     = i18n.Define("files.suspended", http.StatusConflict, "The account is {state, select, terminated {terminated} other {suspended}}, so its files and shell are closed until it is back.")
	ErrNoShell       = i18n.Define("files.no_shell", http.StatusConflict, "The account has no shell access. Turn it on first; its plan must include it.")
	ErrRootTerminal  = i18n.Define("files.root_terminal_off", http.StatusConflict, "The root terminal is turned off in the settings of Files and terminal.")
	ErrTicket        = i18n.Define("files.ticket", http.StatusNotFound, "That terminal is gone: it was opened by someone else, used already or not used within a minute. Open it again.")
	ErrTerminalAgent = i18n.Define("files.terminal_agent", http.StatusServiceUnavailable, "The server's agent can't open terminals: {reason}.")
)

// reservedNames are SFTP users' names kept for the module's own logins.
var reservedNames = []string{shellLoginName}

// shellLoginName is the name of an account's shell login after its slug.
const shellLoginName = "shell"

// sftpNamePattern is an SFTP user's own name.
var sftpNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,14}$`)

func defaultSFTPUser(ctx context.Context, obj *store.Object[SFTPUserSpec, SFTPUserStatus]) error {
	obj.Spec.Name = strings.ToLower(strings.TrimSpace(obj.Spec.Name))
	obj.Spec.Directory = strings.Trim(strings.TrimSpace(obj.Spec.Directory), "/")
	obj.Spec.Description = strings.TrimSpace(obj.Spec.Description)
	obj.Spec.SSHKeys = cleanKeys(obj.Spec.SSHKeys)
	return nil
}

func defaultShell(ctx context.Context, obj *store.Object[ShellSpec, ShellStatus]) error {
	obj.Spec.Keys = cleanKeys(obj.Spec.Keys)
	slices.Sort(obj.Spec.People)
	obj.Spec.People = slices.Compact(obj.Spec.People)
	return nil
}

// cleanKeys trims keys' names and lines.
func cleanKeys(keys []SSHKey) []SSHKey {
	for i := range keys {
		keys[i].Name = strings.TrimSpace(keys[i].Name)
		keys[i].PublicKey = strings.TrimSpace(keys[i].PublicKey)
	}
	return keys
}

func validateSFTPUser(ctx context.Context, obj, old *store.Object[SFTPUserSpec, SFTPUserStatus]) error {
	var fields []i18n.FieldError
	switch {
	case !sftpNamePattern.MatchString(obj.Spec.Name):
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason", "use up to 15 lowercase letters, digits, dashes and underscores, starting with a letter or digit"))
	case slices.Contains(reservedNames, obj.Spec.Name):
		fields = append(fields, i18n.Field("spec.name", ErrNameReserved, "name", obj.Spec.Name))
	case old != nil && old.Spec.Name != obj.Spec.Name:
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	if _, err := cleanDir(obj.Spec.Directory); err != nil {
		fields = append(fields, i18n.Field("spec.directory", i18n.ErrBadValue, "reason", "use a folder within the account's files, such as sites/example.com"))
	}
	fields = append(fields, checkKeys("spec.sshKeys", obj.Spec.SSHKeys)...)
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	// Two users of one account can't have one name; other accounts' users
	// sign in with their own slug in front.
	if rd, ok := store.ReaderFrom(ctx); ok && (old == nil || old.Spec.Name != obj.Spec.Name) {
		page, err := rd.List(ctx, store.Query{Kind: kindSFTPUser, Scope: &obj.Scope, Limit: 1000})
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			other, err := SFTPUser.Decode(r)
			if err == nil && other.ID != obj.ID && !other.Deleted() && other.Spec.Name == obj.Spec.Name {
				return i18n.Invalid(i18n.Field("spec.name", ErrNameTaken, "name", obj.Spec.Name))
			}
		}
	}
	return nil
}

func validateShell(ctx context.Context, obj, old *store.Object[ShellSpec, ShellStatus]) error {
	var fields []i18n.FieldError
	for i, id := range obj.Spec.People {
		if !id.Valid() || !strings.HasPrefix(string(id), "user_") {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.people[%d]", i), ErrNotPerson, "id", string(id)))
		}
	}
	fields = append(fields, checkKeys("spec.keys", obj.Spec.Keys)...)
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// checkKeys checks SSH keys: one public key a line, without the options
// that would decide what it may do, each once and with a name.
func checkKeys(at string, keys []SSHKey) []i18n.FieldError {
	var fields []i18n.FieldError
	seen := map[string]string{}
	for i, k := range keys {
		where := fmt.Sprintf("%s[%d]", at, i)
		if k.Name == "" {
			fields = append(fields, i18n.Field(where+".name", i18n.ErrRequired))
		}
		fp, err := keyFingerprint(k.PublicKey)
		if err != nil {
			fields = append(fields, i18n.Field(where+".publicKey", ErrSSHKey, "reason", err.Error()))
			continue
		}
		if name, ok := seen[fp]; ok {
			fields = append(fields, i18n.Field(where+".publicKey", ErrSSHKeyTwice, "name", name))
			continue
		}
		seen[fp] = k.Name
	}
	return fields
}

// keyFingerprint parses an SSH public key as an authorized_keys line has it
// and returns its SHA256 fingerprint.
func keyFingerprint(line string) (string, error) {
	if strings.ContainsAny(line, "\r\n\x00") {
		return "", fmt.Errorf("a key is one line")
	}
	pub, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	switch {
	case err != nil:
		return "", fmt.Errorf("it can't be read as a public key")
	case len(options) > 0:
		return "", fmt.Errorf("it has options in front of it")
	case strings.TrimSpace(string(rest)) != "":
		return "", fmt.Errorf("another key follows it")
	}
	switch pub.Type() {
	case ssh.KeyAlgoRSA:
		if cp, ok := pub.(ssh.CryptoPublicKey); ok {
			if k, ok := cp.CryptoPublicKey().(interface{ Size() int }); ok && k.Size()*8 < 2048 {
				return "", fmt.Errorf("an RSA key needs at least 2048 bits")
			}
		}
	case keyAlgoDSA:
		return "", fmt.Errorf("DSA keys aren't safe any more")
	}
	return ssh.FingerprintSHA256(pub), nil
}

// keyAlgoDSA names DSA keys, which OpenSSH no longer takes; the ssh
// package's own name for it is deprecated with them.
const keyAlgoDSA = "ssh-dss"

// authorizedLine is a key as the keys file of a login has it: the key
// alone, without its comment, which only the panel shows.
func authorizedLine(line string) (string, error) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), nil
}

// cleanDir cleans a folder within an account's files: "" for the whole
// account directory.
func cleanDir(dir string) (string, error) {
	clean, err := capabilities.CleanRelativePath(dir)
	if err != nil {
		return "", err
	}
	if clean != "" {
		if _, err := system.CleanTreeName(clean); err != nil {
			return "", err
		}
	}
	return clean, nil
}

// loginOf is the sign-in name of an account's SFTP user or shell.
func loginOf(slug, name string) string { return slug + "-" + name }
