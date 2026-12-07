package ai

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Secrets never reach a model: whatever looks like one is replaced with a
// placeholder before a message, a page's context or a tool's result is
// sent, whoever wrote it, and so is every secret found once wherever it
// turns up again, such as a join token a command repeats.

// wholeSecrets are secrets matched whole.
var wholeSecrets = []*lazyregexp.Regexp{
	// Private keys of any kind.
	lazyregexp.New(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	// API keys with prefixes their issuers give them.
	lazyregexp.New(`\b(sk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	lazyregexp.New(`\b(sk|pk|rk)_(live|test)_[A-Za-z0-9]{16,}`),
	lazyregexp.New(`\bgh[pousr]_[A-Za-z0-9]{30,}`),
	lazyregexp.New(`\bgithub_pat_[A-Za-z0-9_]{30,}`),
	lazyregexp.New(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	lazyregexp.New(`\bAKIA[0-9A-Z]{16}\b`),
	lazyregexp.New(`\bAIza[0-9A-Za-z_-]{35}\b`),
	lazyregexp.New(`\bglpat-[A-Za-z0-9_-]{20,}`),
	lazyregexp.New(`\brs_[A-Za-z0-9]{24,}`),
	// Racksail's own: API tokens, sessions, devices, and the codes of
	// sign-in links, such as an account's owner's, wherever they are in
	// the link.
	lazyregexp.New(`\b(?:` + auth.TokenPrefix + `|` + auth.SessionPrefix + `|` + auth.DevicePrefix + `|` + auth.InvitePrefix + `)[A-Za-z0-9_-]{32,}`),
	// JSON web tokens.
	lazyregexp.New(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
	// Files given inline, such as a QR code of a VPN's configuration with
	// its keys, which a model can't read anyway.
	lazyregexp.New(`\bdata:[a-z]+/[a-z0-9.+-]+(;[a-z0-9=.-]+)*;base64,[A-Za-z0-9+/=]{16,}`),
}

var (
	// Passwords in URLs: the user stays.
	urlPassword = lazyregexp.New(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]+):[^\s@/]+@`)
	// Authorization headers and bearer tokens: the scheme stays.
	authScheme = lazyregexp.New(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`)
	// Secrets commands are given, such as tailscale's --auth-key: the flag
	// stays. A flag starts a word, so hyphenated words in prose aren't
	// taken for one.
	flagSecret = lazyregexp.New(`(?i)(^|[\s"'(\[=])(--?[a-z0-9-]*(?:auth-?key|token|password|passwd|secret|api-?key|private-?key|pre-?shared-?key)[a-z0-9-]*)(=|\s+)([^\s"'<>]{8,})`)
	// Secrets in links, such as a sign-in ticket: the parameter stays.
	querySecret = lazyregexp.New(`(?i)([?&][a-z0-9_.-]*(?:ticket|token|password|passwd|secret|signature|api_?key|auth)[a-z0-9_.-]*=)([^&#\s"'<>]+)`)
	// Assignments of secrets in configuration files and environments,
	// WireGuard's PrivateKey and PresharedKey among them: the name stays.
	assignment = lazyregexp.New(`(?i)\b([A-Z0-9_]*(PASSWORD|PASSWD|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY|PRESHARED_?KEY|AUTH_?KEY)[A-Z0-9_]*)\s*[=:]\s*("[^"\n]*"|'[^'\n]*'|[^\s"',;]+)`)
)

// secretFields are names of JSON fields whose values are secrets.
var secretFields = lazyregexp.New(`(?i)^(password|passwd|secret|token|apikey|api_key|privatekey|private_key|accesskey|secretaccesskey|clientsecret|passphrase|key)$|password|secret|token$|privatekey`)

// knownSecret says which secrets found once are looked for wherever text
// goes on: long enough, with a digit, and on one line, so the value of a
// field that only shares a secret's name, such as a setting's key, isn't.
var knownSecret = lazyregexp.New(`^[^\s]{16,}$`)

// redactor replaces secrets with numbered placeholders, the same secret
// with the same placeholder for as long as the redactor is kept: the
// engine keeps one for each conversation while the panel runs.
type redactor struct {
	mu   sync.Mutex
	seen map[string]string
}

func newRedactor() *redactor { return &redactor{seen: map[string]string{}} }

func (r *redactor) placeholder(secret string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.seen[secret]; ok {
		return p
	}
	p := "[secret-" + itoa(len(r.seen)+1) + "]"
	r.seen[secret] = p
	return p
}

// placeholderOf replaces a secret, unless it is already a placeholder.
func (r *redactor) placeholderOf(secret string) string {
	if strings.HasPrefix(secret, "[secret-") {
		return secret
	}
	return r.placeholder(secret)
}

// Text redacts free text.
func (r *redactor) Text(s string) string {
	for _, re := range wholeSecrets {
		s = re.ReplaceAllStringFunc(s, r.placeholder)
	}
	s = urlPassword.ReplaceAllStringFunc(s, func(m string) string {
		return urlPassword.FindStringSubmatch(m)[1] + ":" + r.placeholder(m) + "@"
	})
	s = authScheme.ReplaceAllStringFunc(s, func(m string) string {
		return strings.Fields(m)[0] + " " + r.placeholder(m)
	})
	s = flagSecret.ReplaceAllStringFunc(s, func(m string) string {
		sub := flagSecret.FindStringSubmatch(m)
		return sub[1] + sub[2] + sub[3] + r.placeholderOf(sub[4])
	})
	s = querySecret.ReplaceAllStringFunc(s, func(m string) string {
		sub := querySecret.FindStringSubmatch(m)
		return sub[1] + r.placeholderOf(sub[2])
	})
	s = assignment.ReplaceAllStringFunc(s, func(m string) string {
		sub := assignment.FindStringSubmatch(m)
		value := strings.Trim(sub[3], `"'`)
		if value == "" || strings.HasPrefix(value, "[secret-") {
			return m
		}
		return sub[1] + "=" + r.placeholder(value)
	})
	return r.known(s)
}

// known replaces the secrets found so far wherever they are in text, the
// longest first, so one that holds another goes whole.
func (r *redactor) known(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []string
	for secret := range r.seen {
		if knownSecret.MatchString(secret) && strings.ContainsAny(secret, "0123456789") && strings.Contains(s, secret) {
			found = append(found, secret)
		}
	}
	slices.SortFunc(found, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, secret := range found {
		s = strings.ReplaceAll(s, secret, r.seen[secret])
	}
	return s
}

// JSON redacts a JSON document: the values of fields named like secrets,
// those values wherever else they turn up, and secrets in every string.
// A secret one string gave away, such as a key a command was given, goes
// from the strings read before it too.
func (r *redactor) JSON(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return []byte(r.Text(string(raw)))
	}
	r.collect("", v)
	out, err := json.Marshal(r.value("", v))
	if err != nil {
		return []byte(r.Text(string(raw)))
	}
	return []byte(r.known(string(out)))
}

// collect gives the values of fields named like secrets their
// placeholders before anything is replaced, so the same values elsewhere
// in the document go too, whichever comes first.
func (r *redactor) collect(field string, v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			r.collect(k, val)
		}
	case []any:
		for _, val := range t {
			r.collect(field, val)
		}
	case string:
		if field != "" && secretFields.MatchString(field) && t != "" {
			r.placeholderOf(t)
		}
	}
}

func (r *redactor) value(field string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			t[k] = r.value(k, val)
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = r.value(field, val)
		}
		return t
	case string:
		if field != "" && secretFields.MatchString(field) && t != "" {
			return r.placeholderOf(t)
		}
		return r.Text(t)
	}
	return v
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
