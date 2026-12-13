package ai

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Secrets never reach a model: whatever looks like one is replaced with a
// placeholder before a message, a page's context or a tool's result is
// sent, whoever wrote it. A secret known by its shape, such as a token
// given to a command's flag, or by the field that holds it, such as a
// password, is replaced wherever it turns up again too, such as a join
// token a command repeats. A field that may hold one but as often holds
// something else, such as a key, which may name a page or a service, is
// replaced where it is and nowhere else, so what it names stays nameable.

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
	urlPassword = lazyregexp.New(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]+):([^\s@/]+)@`)
	// Authorization headers and bearer tokens: the scheme stays.
	authScheme = lazyregexp.New(`(?i)\b(bearer|basic)\s+([A-Za-z0-9._~+/=-]{12,})`)
	// Secrets commands are given, such as tailscale's --auth-key, quoted
	// or not: the flag stays. A flag starts a word, so hyphenated words in
	// prose aren't taken for one, and a value doesn't start with a dash,
	// so the flag after one is never taken for its secret; flagNamesWhere
	// passes over flags that say where the secret is rather than what it
	// is.
	flagSecret = lazyregexp.New(`(?i)(^|[\s"'(\[=])(--?[a-z0-9-]*(?:auth-?key|token|password|passwd|secret|api-?key|private-?key|pre-?shared-?key)[a-z0-9-]*)(=|\s+)("[^"\n]*"|'[^'\n]*'|[^\s"'<>-][^\s"'<>]*)`)
	// Secrets in links, such as a sign-in ticket: the parameter stays.
	// These are the parameters that may hold one; secretParam says which
	// do.
	querySecret = lazyregexp.New(`(?i)([?&]([a-z0-9_.-]*(?:ticket|token|password|passwd|secret|sig|key|code|auth)[a-z0-9_.-]*)=)([^&#\s"'<>]+)`)
)

// settingValue is a setting's value: quoted, or unquoted up to where a
// link's next parameter starts. An unquoted one doesn't start with what
// makes the separator => or a comparison, ==.
const settingValue = `"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|"[^"\n]*"|'[^'\n]*'|=?[^\s"',;&=>][^\s"',;&]*`

// settingForms are the forms in which configuration files and
// environments give settings, each matching a setting's name, quoted or
// not, then its value: NAME=value and name: value, as .env, INI, YAML and
// WireGuard files write them, and => and := too; a quoted name, as JSON,
// YAML, PHP arrays and Python dictionaries write it, PHP's
// $settings['hash_salt'] = among them; PHP's define('DB_PASSWORD', …);
// and an XML element, whose closing tag names it again. secretSetting
// says which settings hold secrets; only their values are replaced.
var settingForms = []*lazyregexp.Regexp{
	lazyregexp.New(`(?i:define)[ \t]*\([ \t]*("[^"\n]{1,128}"|'[^'\n]{1,128}')[ \t]*,[ \t]*(` + settingValue + `)`),
	lazyregexp.New(`<([A-Za-z_][\w.:-]*)(?:[ \t][^<>\n]*)?>(<!\[CDATA\[[^\n]*?\]\]>|[^<\n]+)</([A-Za-z_][\w.:-]*)[ \t]*>`),
	lazyregexp.New(`("[^"\n]{1,128}"|'[^'\n]{1,128}')(?:[ \t]*\])?[ \t]*(?:=>|:|=)[ \t]*(?:\n[ \t]+)?(` + settingValue + `)`),
	lazyregexp.New(`(?:^|[^\w.$])\$?([A-Za-z_][\w.-]*)[ \t]*(?:=>|:=|=|:)[ \t]*(?:\n[ \t]+)?(` + settingValue + `)`),
}

// readsSecret is code that reads a secret from somewhere rather than the
// secret: an environment variable a shell or Compose expands,
// ${DB_PASSWORD}; a call or an element given the quoted name of where the
// secret is, env('DB_PASSWORD') or $_ENV['DB_PASSWORD'], which ends the
// unquoted value at its quote; and a PHP object's property,
// $this->password.
var readsSecret = lazyregexp.New(`^\$\{[A-Za-z_]\w*\}$|^[A-Za-z_$\\][\w.:>$\\-]*[(\[]$|^\$[A-Za-z_]\w*(?:->|::)`)

// secretWords are what the names of settings that hold nothing but
// secrets have in them: a password, a secret, a token, and the keys whose
// names say they are secret.
var secretWords = []string{"password", "passwd", "passphrase", "secret", "token", "apikey", "privatekey", "presharedkey", "authkey"}

// secretKeys are how the names of the other keys that are secrets end,
// such as Laravel's APP_KEY and WordPress's NONCE_KEY and LOGGED_IN_KEY.
var secretKeys = []string{"appkey", "noncekey", "loggedinkey", "encryptionkey", "encryptkey", "decryptionkey", "signingkey", "signkey",
	"masterkey", "hmackey", "sharedkey", "cryptkey", "cryptokey", "cookiekey", "sessionkey", "jwtkey", "licensekey", "accountkey", "storagekey"}

// notPasswords are words that end like a password's short name, pass, but
// aren't one.
var notPasswords = []string{"bypass", "compass", "encompass", "overpass", "surpass", "trespass", "underpass"}

// spreadFields are names of JSON fields that hold nothing but secrets,
// such as a password, a client's secret, an access token or a secret,
// signing or API key, whose values are looked for wherever text goes on
// as well.
var spreadFields = lazyregexp.New(`(?i)(password|passwd|passphrase|secret|token|(private|api|auth|pre[_-]?shared|shared|secret|secret[_-]?access|signing|encryption|master|hmac)[_-]?key|secret[_-]?value)$`)

// secretFields are names of the other fields whose values may be secrets,
// which are replaced where they are alone: a key is as often a page's
// path, a service's unit or a resource's ID, and a field named for
// passwords or secrets may only list their names. A QR code carries what
// it encodes, such as a VPN's configuration with its keys.
var secretFields = lazyregexp.New(`(?i)^(accesskey|key|qr|qrcode)$|password|secret|privatekey`)

// knownSecret says which secrets found by their shape or their field are
// looked for wherever text goes on: long enough, with a digit, and on one
// line, so a word that only stands where a secret would, such as what
// prose says after a flag's name, doesn't go from everything else.
var knownSecret = lazyregexp.New(`^[^\s]{16,}$`)

// redactor replaces secrets with numbered placeholders, the same secret
// with the same placeholder for as long as the redactor is kept: the
// engine keeps one for each conversation while the panel runs.
type redactor struct {
	mu   sync.Mutex
	seen map[string]string
	// spread are the secrets replaced wherever they turn up.
	spread map[string]bool
}

func newRedactor() *redactor {
	return &redactor{seen: map[string]string{}, spread: map[string]bool{}}
}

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
	if isPlaceholder(secret) {
		return secret
	}
	return r.placeholder(secret)
}

// spreadOf replaces a secret and, when it is a known one, looks for it
// wherever text goes on.
func (r *redactor) spreadOf(secret string) string {
	if isPlaceholder(secret) {
		return secret
	}
	p := r.placeholder(secret)
	if knownSecret.MatchString(secret) && strings.ContainsAny(secret, "0123456789") {
		r.mu.Lock()
		r.spread[secret] = true
		r.mu.Unlock()
	}
	return p
}

func isPlaceholder(s string) bool { return strings.HasPrefix(s, "[secret-") }

// placeholderShape finds a placeholder as a model writes one back, in
// any case and with spaces inside its brackets.
var placeholderShape = lazyregexp.New(`(?i)\[\s*secret-[0-9]+\s*\]`)

// placeholderIn returns the first placeholder in what a call would send,
// as text or in any string of a JSON document, whose escapes can spell
// one too, or "" when it holds none. A placeholder stands for a secret
// the model was never shown, so a call that sends one would write that
// text where the secret was, as saving a configuration file read with
// its passwords replaced would.
func placeholderIn(s string) string {
	if p := placeholderShape.FindString(s); p != "" {
		return p
	}
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return ""
	}
	found := ""
	eachString(v, func(x string) string {
		if found == "" {
			found = placeholderShape.FindString(x)
		}
		return x
	})
	return found
}

// placeholderRefusal says why a call that sends a placeholder didn't run.
func placeholderRefusal(p string) string {
	return p + " is a placeholder for a secret you weren't shown, not the secret itself, so the call would have written " + p +
		" where the secret was; it didn't run. Make the change without the secret, or tell the person what to change themselves in the panel"
}

// notSecret says what is never a secret whatever field holds it: a
// resource's ID and a reference to a secret, which name what they stand
// for in links, previews and change sets.
func notSecret(s string) bool {
	if strings.Contains(s, "_") && store.ID(s).Valid() {
		return true
	}
	_, _, err := secrets.Ref(s).Parse()
	return err == nil
}

// Text redacts free text.
func (r *redactor) Text(s string) string {
	return r.known(r.shapes(s))
}

// shapes replaces the secrets known by their shape, which go wherever
// they turn up from then on.
func (r *redactor) shapes(s string) string {
	for _, re := range wholeSecrets {
		s = re.ReplaceAllStringFunc(s, r.spreadOf)
	}
	s = urlPassword.ReplaceAllStringFunc(s, func(m string) string {
		sub := urlPassword.FindStringSubmatch(m)
		return sub[1] + ":" + r.spreadOf(sub[2]) + "@"
	})
	s = authScheme.ReplaceAllStringFunc(s, func(m string) string {
		sub := authScheme.FindStringSubmatch(m)
		return sub[1] + " " + r.spreadOf(sub[2])
	})
	s = flagSecret.ReplaceAllStringFunc(s, func(m string) string {
		sub := flagSecret.FindStringSubmatch(m)
		value := strings.Trim(sub[4], `"'`)
		// What follows a flag after a space, unquoted, is taken for its
		// secret only when it looks like a key or a token, so the word
		// after a flag prose names, as in "pass the --password argument",
		// stays.
		prose := sub[3] != "=" && value == sub[4] && !strings.ContainsFunc(value, unicode.IsDigit)
		if flagNamesWhere(sub[2]) || len(value) < 8 || prose {
			return m
		}
		return sub[1] + sub[2] + sub[3] + r.spreadOf(value)
	})
	s = querySecret.ReplaceAllStringFunc(s, func(m string) string {
		sub := querySecret.FindStringSubmatch(m)
		if !secretParam(sub[2]) {
			return m
		}
		return sub[1] + r.spreadOf(sub[3])
	})
	for _, form := range settingForms {
		s = r.settings(form, s)
	}
	return s
}

// settings replaces the secrets that settings of one form hold in s. A
// setting that holds none is passed over from the end of its name, so a
// setting within its value, as in a connection string, is still read.
func (r *redactor) settings(form *lazyregexp.Regexp, s string) string {
	var b strings.Builder
	kept := 0
	for pos := 0; pos < len(s); {
		m := form.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += pos
			}
		}
		// The first group is the name and the second the value; a third,
		// an XML element's closing tag, names the element again.
		if len(m) > 6 && s[m[2]:m[3]] != s[m[6]:m[7]] {
			pos = m[3]
			continue
		}
		start, end, quoted := valueSpan(s, m[4], m[5])
		if secret, spread := r.holdsSecret(unquote(s[m[2]:m[3]]), s, start, end, quoted); secret {
			b.WriteString(s[kept:start])
			if spread {
				b.WriteString(r.spreadOf(s[start:end]))
			} else {
				b.WriteString(r.placeholderOf(s[start:end]))
			}
			kept, pos = end, m[1]
			continue
		}
		pos = m[3]
	}
	if kept == 0 {
		// Nothing was replaced.
		return s
	}
	b.WriteString(s[kept:])
	return b.String()
}

// valueSpan is where a setting's value is in s, within its quotes or an
// XML element's CDATA section and without the spaces around it, and
// whether it was quoted.
func valueSpan(s string, start, end int) (int, int, bool) {
	v := s[start:end]
	switch {
	case strings.HasPrefix(v, "<![CDATA["):
		return start + len("<![CDATA["), end - len("]]>"), true
	case len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0]:
		return start + 1, end - 1, true
	}
	for start < end && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return start, end, false
}

// unquote takes a setting's name out of its quotes.
func unquote(name string) string {
	if len(name) >= 2 && (name[0] == '"' || name[0] == '\'') && name[len(name)-1] == name[0] {
		return name[1 : len(name)-1]
	}
	return name
}

// holdsSecret says whether the setting named name holds a secret in
// s[start:end], and whether it is one to look for wherever text goes on.
// What is a placeholder already, a resource's ID or a reference to a
// secret, and code that reads a secret from somewhere, is never one.
func (r *redactor) holdsSecret(name, s string, start, end int, quoted bool) (secret, spread bool) {
	value := s[start:end]
	if value == "" || isPlaceholder(value) || notSecret(value) || !quoted && holdsNoSecret(value) {
		return false, false
	}
	if readsSecret.MatchString(value) {
		switch {
		case strings.HasPrefix(value, "${"):
			return false, false
		case quoted:
			// Quoted, it is what it says, but for a variable to expand.
		case !strings.HasSuffix(value, "(") && !strings.HasSuffix(value, "["):
			return false, false
		case end < len(s) && (s[end] == '"' || s[end] == '\''):
			// A call or an element, given where the secret is.
			return false, false
		}
	}
	return secretSetting(name, value)
}

// secretSetting says whether a setting holds a secret, by its name, and
// whether that secret is one to look for wherever text goes on. A name
// that holds a secret as often as something else, a key, an access key
// or auth alone, which may name a page or a cache entry, holds one only
// when its value looks like a key, and that secret goes no further, as
// the value of a field so named doesn't; pwd, which may name a password
// or the folder a shell is in, holds one unless its value is a path.
func secretSetting(name, value string) (secret, spread bool) {
	w := words(name)
	if len(w) == 0 {
		return false, false
	}
	flat := strings.Join(w, "")
	last := w[len(w)-1]
	switch {
	case slices.ContainsFunc(secretWords, func(word string) bool { return strings.Contains(flat, word) }),
		slices.ContainsFunc(secretKeys, func(key string) bool { return strings.HasSuffix(flat, key) }),
		last == "salt",
		strings.HasSuffix(last, "pass") && !slices.Contains(notPasswords, last):
		return true, true
	case last == "pwd":
		return len(w) > 1 || !strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "~"), true
	case flat == "key" || flat == "accesskey" || flat == "auth":
		return looksLikeKey(value), false
	}
	return false, false
}

// looksLikeKey says whether a value looks like a key rather than a word,
// a name or a path: long, written with the characters keys are, and with
// letters and digits both.
func looksLikeKey(v string) bool {
	if len(v) < 16 {
		return false
	}
	letter, digit := false, false
	for _, c := range v {
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letter = true
		case strings.ContainsRune("+/=_-", c):
		default:
			return false
		}
	}
	return letter && digit
}

// noSecretValue is what an assignment holds when it gives no secret: no
// value, or a reference to a variable that holds it, as a compose file's
// ${DB_PASSWORD} is.
var noSecretValue = lazyregexp.New(`(?i)^(null|nil|none|~|\$\{[A-Za-z_][A-Za-z0-9_]*\})$`)

func holdsNoSecret(value string) bool { return noSecretValue.MatchString(value) }

// flagNamesWhere says whether a flag names where a secret is, such as
// --token-file, --passwordfile or --password-stdin, rather than giving
// it.
func flagNamesWhere(flag string) bool {
	parts := strings.Split(strings.ToLower(flag), "-")
	last := parts[len(parts)-1]
	switch last {
	case "dir", "fd", "env", "stdin":
		return true
	}
	return strings.HasSuffix(last, "file") || strings.HasSuffix(last, "path")
}

// secretParam says whether a link's parameter holds a secret: one named
// for a ticket, a token, a password, a secret, a signature or an API key,
// one with a word that is code, key or sig, as an authorization code, an
// access key and a shared access signature are given, or with a word that
// starts with auth, as auth, x-auth-key, authKey and authcode have, but
// for author and authority, which name a writer and a certificate's
// issuer.
func secretParam(name string) bool {
	lower := strings.ToLower(name)
	for _, w := range []string{"ticket", "token", "password", "passwd", "secret", "signature", "apikey", "api_key", "api-key"} {
		if strings.Contains(lower, w) {
			return true
		}
	}
	for _, w := range words(name) {
		switch {
		case w == "code" || w == "key" || w == "sig":
			return true
		case strings.HasPrefix(w, "auth") && (!strings.HasPrefix(w, "author") || strings.HasPrefix(w, "authoriz")):
			return true
		}
	}
	return false
}

// words splits a name into its words, in lowercase: at anything but a
// letter or a digit, and where a capital follows a small letter or a
// digit, as in authKey.
func words(name string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	prev := rune(0)
	for _, c := range name {
		switch {
		case unicode.IsUpper(c):
			if unicode.IsLower(prev) || unicode.IsDigit(prev) {
				flush()
			}
			b.WriteRune(unicode.ToLower(c))
		case unicode.IsLetter(c) || unicode.IsDigit(c):
			b.WriteRune(c)
		default:
			flush()
		}
		prev = c
	}
	flush()
	return out
}

// known replaces the secrets found so far that go wherever they are in
// text, the longest first, so one that holds another goes whole.
func (r *redactor) known(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []string
	for secret := range r.spread {
		if strings.Contains(s, secret) {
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
// and secrets in every string. A secret found anywhere in it that goes
// wherever it turns up, such as a key a command was given, goes from every
// string of the document, those before it too.
func (r *redactor) JSON(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return []byte(r.Text(string(raw)))
	}
	v = r.value("", v)
	out, err := json.Marshal(eachString(v, r.known))
	if err != nil {
		return []byte(r.Text(string(raw)))
	}
	return out
}

// value replaces the values of fields named like secrets and the secrets
// in other strings, the names of fields among them, by their shape.
func (r *redactor) value(field string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[r.shapes(k)] = r.value(k, val)
		}
		return out
	case []any:
		for i, val := range t {
			t[i] = r.value(field, val)
		}
		return t
	case string:
		switch {
		case field == "" || t == "" || notSecret(t):
			return r.shapes(t)
		case spreadFields.MatchString(field):
			return r.spreadOf(t)
		case secretFields.MatchString(field):
			return r.placeholderOf(t)
		}
		return r.shapes(t)
	}
	return v
}

// eachString applies f to every string of a JSON document, the names of
// its fields among them, which may be secrets too, such as the tokens a
// list of them is keyed by.
func eachString(v any, f func(string) string) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[f(k)] = eachString(val, f)
		}
		return out
	case []any:
		for i, val := range t {
			t[i] = eachString(val, f)
		}
	case string:
		return f(t)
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
