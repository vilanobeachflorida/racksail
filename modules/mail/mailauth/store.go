package mailauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Where the service and the tool find what they need on a server.
const (
	// DataDir holds what the panel's reconcilers write for the service:
	// root's, readable by the racksail-mail group.
	DataDir = "/etc/racksail/generated/mail/db"
	// StateDir is the service's own: counters, sign-in times and the
	// reports it received.
	StateDir = "/var/lib/racksail-mail"
	// ReportsDir is where received DMARC and TLS reports wait for the
	// panel.
	ReportsDir = StateDir + "/reports"
	// RuntimeDir holds the sockets systemd listens on for the service.
	RuntimeDir = "/run/racksail-mail"
	// ServiceUser runs the service and the tool.
	ServiceUser = "racksail-mail"
	// AdminUser is the name Racksail signs in to Cyrus IMAP with, as its
	// administrator.
	AdminUser = "racksail-admin"
	// AdminSecretFile holds the administrator's password for the tool;
	// the service only keeps its hash.
	AdminSecretFile = "/etc/racksail/generated/mail/private/admin.secret"
)

// The services a password is checked for, as Postfix and Cyrus name them.
const (
	ServiceSMTP  = "smtp"
	ServiceIMAP  = "imap"
	ServicePOP3  = "pop"
	ServiceSieve = "sieve"
	ServiceHTTP  = "http"
)

// Services lists the services an app password may be kept to.
var Services = []string{ServiceSMTP, ServiceIMAP, ServicePOP3, ServiceSieve, ServiceHTTP}

// Server is what the service needs to know of the whole server, written
// to server.json.
type Server struct {
	// Hostname is the mail server's name: Postfix's HELO, the MX of the
	// domains and the domain of the addresses below.
	Hostname string `json:"hostname"`
	// SRSDomain is the domain forwarded mail's rewritten senders use.
	SRSDomain string `json:"srsDomain"`
	// SRSSecrets sign rewritten senders; the first signs and every one of
	// them is accepted, so a secret can be replaced without bounces to
	// mail forwarded before going astray.
	SRSSecrets []string `json:"srsSecrets"`
	// TokenKeys sign webmail sign-in tokens, the first one new ones.
	TokenKeys []string `json:"tokenKeys"`
	// FingerprintKey keys the fingerprints that find which app password
	// someone signs in with, without trying each.
	FingerprintKey string `json:"fingerprintKey"`
	// AdminHash is the hash of the Cyrus administrator's password.
	AdminHash string `json:"adminHash"`
	// Platform is how the panel signs in to send its own mail.
	Platform PlatformSender `json:"platform"`
	// Cyrus is how Cyrus IMAP signs in to send its mailboxes' mail.
	Cyrus CyrusSenders `json:"cyrus"`
	// ReportsAddress is where DMARC and TLS reports are sent.
	ReportsAddress string `json:"reportsAddress"`
	// Postmaster are where mail to postmaster@ and abuse@ the hostname
	// goes.
	Postmaster []string `json:"postmaster,omitempty"`
	Limits     Limits   `json:"limits"`
	// Relay is the provider all outgoing mail goes through, when set.
	Relay *Relay `json:"relay,omitempty"`
	// Transport is the Postfix transport of the server's address for
	// outgoing mail, which mail of senders whose domain has none of its
	// own leaves by; the default route's address when empty.
	Transport string `json:"transport,omitempty"`
}

// PlatformSender is the panel's own sign-in for sending its mail.
type PlatformSender struct {
	Username string `json:"username"`
	Hash     string `json:"hash"`
	// From are the addresses it may send as.
	From []string `json:"from"`
}

// The names Cyrus IMAP signs in to Postfix with, on the loopback port it
// sends its mailboxes' mail through: one for what filters and automatic
// replies send, one for what mail apps submit over JMAP. Cyrus names the
// mailbox it sends for in each message's MAIL FROM, as AUTH=.
const (
	SieveSender = "racksail-sieve"
	JMAPSender  = "racksail-jmap"
)

// CyrusSenders are Cyrus IMAP's sign-ins for sending.
type CyrusSenders struct {
	Sieve Login `json:"sieve"`
	JMAP  Login `json:"jmap"`
}

// Login is one of the server's own sign-ins: a name and its password's
// hash.
type Login struct {
	Username string `json:"username"`
	Hash     string `json:"hash"`
}

// login is the sign-in user names, if it is one of Cyrus's.
func (c CyrusSenders) login(user string) (Login, bool) {
	for _, l := range []Login{c.Sieve, c.JMAP} {
		if l.Username != "" && user == l.Username {
			return l, true
		}
	}
	return Login{}, false
}

// Limits are how much mail may go out in an hour.
type Limits struct {
	// MailboxPerHour and AccountPerHour cap the messages one mailbox, and
	// all of an account's mailboxes together, send in an hour; zero means
	// no cap.
	MailboxPerHour int `json:"mailboxPerHour,omitempty"`
	AccountPerHour int `json:"accountPerHour,omitempty"`
	// RecipientsPerMessage caps the recipients of one message.
	RecipientsPerMessage int `json:"recipientsPerMessage,omitempty"`
}

// Relay is a provider mail goes out through.
type Relay struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// Next is the relay as Postfix names it, [host]:port.
func (r Relay) Next() string { return fmt.Sprintf("[%s]:%d", r.Host, r.Port) }

// Domain is a mail domain, written to domains/<domain>.json.
type Domain struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Account string `json:"account"`
	// Suspended domains keep receiving mail, but nobody signs in to their
	// mailboxes or sends from them.
	Suspended bool `json:"suspended,omitempty"`
	// CatchAll is where mail to addresses nobody has goes; refused when
	// empty.
	CatchAll string `json:"catchAll,omitempty"`
	// Transport is the Postfix transport mail from the domain leaves by,
	// such as smtp-mail1: for a dedicated address; the default when empty.
	Transport string `json:"transport,omitempty"`
	// Relay overrides the server's relay for the domain's mail.
	Relay *Relay `json:"relay,omitempty"`
	// PerHour caps what each of the domain's mailboxes sends in an hour,
	// over the server's default; zero keeps the default.
	PerHour int `json:"perHour,omitempty"`
}

// Mailbox is a mailbox and how its owner signs in, written to
// users/<domain>/<local>/mailbox.json.
type Mailbox struct {
	Address string `json:"address"`
	ID      string `json:"id"`
	Account string `json:"account"`
	// Hash is the password's hash: Racksail's own Argon2id, or one
	// imported from another server, such as {SHA512-CRYPT}$6$....
	Hash      string `json:"hash,omitempty"`
	Suspended bool   `json:"suspended,omitempty"`
	// PerHour caps what the mailbox sends in an hour; zero keeps the
	// domain's or the server's.
	PerHour int `json:"perHour,omitempty"`
	// Forward are addresses that get a copy of every message; DropCopy
	// keeps none in the mailbox itself.
	Forward  []string `json:"forward,omitempty"`
	DropCopy bool     `json:"dropCopy,omitempty"`
}

// AppPassword is a password for one device or app, kept to some
// services, written beside its mailbox as app-<id>.json.
type AppPassword struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Hash string `json:"hash"`
	// Fingerprint finds the app password among a mailbox's.
	Fingerprint string `json:"fingerprint"`
	// Services it may sign in to; all of them when empty.
	Services []string `json:"services,omitempty"`
	// Expires ends it; never when zero.
	Expires time.Time `json:"expires,omitzero"`
}

// Alias forwards mail for an address, written to
// aliases/<domain>/<local>.json.
type Alias struct {
	Address      string   `json:"address"`
	ID           string   `json:"id"`
	Account      string   `json:"account"`
	Destinations []string `json:"destinations"`
}

// Account is what the service needs of an account, written to
// accounts/<id>.json.
type Account struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	UID  int    `json:"uid,omitempty"`
	// PerHour caps what all of the account's mailboxes send together in an
	// hour, over the server's default; zero keeps the default.
	PerHour int `json:"perHour,omitempty"`
}

var (
	localPattern  = lazyregexp.New(`^[a-z0-9!#$%&'*+/=?^_{|}~-]+(\.[a-z0-9!#$%&'*+/=?^_{|}~-]+)*$`)
	domainPattern = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	idPattern     = lazyregexp.New(`^[a-z][a-z0-9]{0,15}_[0-9a-z]{26}$`)
)

// SplitAddress lowercases an address and splits it at its last @. ok is
// false for anything that isn't an address mail can be kept for: it then
// can't name a file either.
func SplitAddress(address string) (local, domain string, ok bool) {
	address = strings.ToLower(strings.TrimSpace(address))
	at := strings.LastIndexByte(address, '@')
	if at <= 0 || at == len(address)-1 || len(address) > 254 {
		return "", "", false
	}
	local, domain = address[:at], address[at+1:]
	if len(local) > 64 || !localPattern.MatchString(local) || !ValidDomain(domain) || strings.Contains(local, "/") {
		return "", "", false
	}
	return local, domain, true
}

// ValidAddress reports whether address is one mail can be kept for.
func ValidAddress(address string) bool {
	_, _, ok := SplitAddress(address)
	return ok && address == strings.ToLower(address)
}

// ValidDomain reports whether name is a domain name in lowercase.
func ValidDomain(name string) bool {
	return len(name) <= 253 && domainPattern.MatchString(name)
}

// ValidID reports whether id looks like a resource's ID.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Paths of the files under a data directory.

// ServerFile is server.json.
func ServerFile(dir string) string { return filepath.Join(dir, "server.json") }

// DomainFile is a domain's file.
func DomainFile(dir, domain string) string { return filepath.Join(dir, "domains", domain+".json") }

// MailboxDir is the directory of a mailbox's files.
func MailboxDir(dir, address string) string {
	local, domain, _ := SplitAddress(address)
	return filepath.Join(dir, "users", domain, local)
}

// MailboxFile is a mailbox's file.
func MailboxFile(dir, address string) string {
	return filepath.Join(MailboxDir(dir, address), "mailbox.json")
}

// AppPasswordFile is the file of one of a mailbox's app passwords.
func AppPasswordFile(dir, address, id string) string {
	return filepath.Join(MailboxDir(dir, address), "app-"+id+".json")
}

// AliasFile is an alias's file.
func AliasFile(dir, address string) string {
	local, domain, _ := SplitAddress(address)
	return filepath.Join(dir, "aliases", domain, local+".json")
}

// AccountFile is an account's file.
func AccountFile(dir, id string) string { return filepath.Join(dir, "accounts", id+".json") }

// maxFile bounds what the service reads of any one file.
const maxFile = 1 << 20

// Store reads the data directory, keeping what it read until a file
// changes, so a busy server checks the disk rather than parsing JSON for
// every lookup.
type Store struct {
	dir string

	mu    sync.Mutex
	cache map[string]cachedFile
}

type cachedFile struct {
	mod   time.Time
	size  int64
	value any
}

// NewStore reads the data directory dir.
func NewStore(dir string) *Store { return &Store{dir: dir, cache: map[string]cachedFile{}} }

// Dir is the data directory.
func (s *Store) Dir() string { return s.dir }

// read decodes a file into a value of T, from the cache while the file
// keeps its size and modification time. ok is false when the file isn't
// there.
func read[T any](s *Store, path string) (T, bool, error) {
	var zero T
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		s.mu.Lock()
		delete(s.cache, path)
		s.mu.Unlock()
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	s.mu.Lock()
	c, hit := s.cache[path]
	s.mu.Unlock()
	if hit && c.mod.Equal(info.ModTime()) && c.size == info.Size() {
		return c.value.(T), true, nil
	}
	if info.Size() > maxFile || !info.Mode().IsRegular() {
		return zero, false, fmt.Errorf("%s isn't a file the mail service reads", path)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, err
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return zero, false, fmt.Errorf("reading %s: %w", path, err)
	}
	s.mu.Lock()
	if len(s.cache) > 100_000 {
		clear(s.cache)
	}
	s.cache[path] = cachedFile{mod: info.ModTime(), size: info.Size(), value: v}
	s.mu.Unlock()
	return v, true, nil
}

// ErrNoServer says server.json isn't there yet, as before the panel first
// configured the server.
var ErrNoServer = errors.New("the mail server isn't set up yet")

// Server reads server.json.
func (s *Store) Server() (*Server, error) {
	v, ok, err := read[Server](s, ServerFile(s.dir))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNoServer
	}
	return &v, nil
}

// Domain reads a domain.
func (s *Store) Domain(name string) (*Domain, bool, error) {
	if !ValidDomain(name) {
		return nil, false, nil
	}
	v, ok, err := read[Domain](s, DomainFile(s.dir, name))
	return &v, ok, err
}

// Mailbox reads a mailbox.
func (s *Store) Mailbox(address string) (*Mailbox, bool, error) {
	if !ValidAddress(address) {
		return nil, false, nil
	}
	v, ok, err := read[Mailbox](s, MailboxFile(s.dir, address))
	return &v, ok, err
}

// AppPasswords reads a mailbox's app passwords, ordered by ID.
func (s *Store) AppPasswords(address string) ([]AppPassword, error) {
	if !ValidAddress(address) {
		return nil, nil
	}
	dir := MailboxDir(s.dir, address)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []AppPassword
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "app-") || !strings.HasSuffix(name, ".json") || !e.Type().IsRegular() {
			continue
		}
		v, ok, err := read[AppPassword](s, filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b AppPassword) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// Alias reads an alias.
func (s *Store) Alias(address string) (*Alias, bool, error) {
	if !ValidAddress(address) {
		return nil, false, nil
	}
	v, ok, err := read[Alias](s, AliasFile(s.dir, address))
	return &v, ok, err
}

// Account reads an account.
func (s *Store) Account(id string) (*Account, bool, error) {
	if !ValidID(id) {
		return nil, false, nil
	}
	v, ok, err := read[Account](s, AccountFile(s.dir, id))
	return &v, ok, err
}

// Domains lists the names of the domains in the data directory.
func (s *Store) Domains() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "domains"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok && ValidDomain(name) {
			out = append(out, name)
		}
	}
	return out, nil
}
