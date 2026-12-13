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

// settingForms are the forms in which configuration files and
// environments give settings: NAME=value and name: value, as .env, INI,
// YAML and WireGuard files write them, and => and := too; a quoted name,
// as JSON, YAML, PHP arrays and Python dictionaries write it, PHP's
// $settings['hash_salt'] = among them; PHP's define('DB_PASSWORD', …); and
// XML: an element named for the setting, with its value as its text, and
// one whose key or name attribute names it, with its value in its value
// attribute or its text, as .NET's appSettings and PHPUnit's env elements
// give them. Each finds where a setting starts, its head, and reads the
// setting from there. whatNameSays says which settings hold secrets; only
// their values are replaced.
var settingForms = []settingForm{
	{lazyregexp.New(`(?i:define)[ \t]*\([ \t]*("[^"\n]{1,128}"|'[^'\n]{1,128}')[ \t]*,[ \t]*`), valueAfter},
	{lazyregexp.New(`<([A-Za-z_][\w.:-]*)((?:\s+[^\s"'<>=/]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'<>=]+))?)*)\s*/?>`), (*settingText).element},
	{lazyregexp.New(`("[^"\n]{1,128}"|'[^'\n]{1,128}')(?:[ \t]*\])?[ \t]*(?:=>|:|=)[ \t]*(?:\n[ \t]+)?`), valueAfter},
	{lazyregexp.New(`(?:^|[^\w.$])\$?([A-Za-z_][\w.-]*)[ \t]*(?:=>|:=|=|:)[ \t]*(?:\n[ \t]+)?`), valueAfter},
}

// xmlAttribute is an attribute of an XML element's start tag: its name,
// then its value.
var xmlAttribute = lazyregexp.New(`([^\s"'<>=/]+)\s*=\s*("[^"]*"|'[^']*'|[^\s"'<>=]+)`)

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

const (
	// spreadKey is how many of a secret's first bytes it is looked for by:
	// every known secret has as many.
	spreadKey = 16
	// spreadMaxBytes is the longest a known secret is: longer ones are
	// blobs, such as a signed token or a file given inline, which their
	// shape finds wherever they are.
	spreadMaxBytes = 512
	// spreadAlike is how many known secrets may start with the same
	// spreadKey bytes, which keys and passwords seldom do: what text
	// costs to read stays in proportion to its length, however many
	// secrets a planted file brings. Further ones are replaced where they
	// are found.
	spreadAlike = 4
)

// redactor replaces secrets with numbered placeholders, the same secret
// with the same placeholder for as long as the redactor is kept: the
// engine keeps one for each conversation while the panel runs.
type redactor struct {
	mu   sync.Mutex
	seen map[string]string
	// spread are the secrets replaced wherever they turn up, by their
	// first spreadKey bytes, the longest first.
	spread map[string][]string
}

func newRedactor() *redactor {
	return &redactor{seen: map[string]string{}, spread: map[string][]string{}}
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
	if len(secret) <= spreadMaxBytes && knownSecret.MatchString(secret) && strings.ContainsAny(secret, "0123456789") {
		r.mu.Lock()
		key := secret[:spreadKey]
		if alike := r.spread[key]; len(alike) < spreadAlike && !slices.Contains(alike, secret) {
			alike = append(alike, secret)
			slices.SortStableFunc(alike, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
			r.spread[key] = alike
		}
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
	if len(s) > shapedBytes {
		return false
	}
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

// A settingForm finds the settings of one form: head matches where one
// starts, with the setting's name in its first group, and read reads the
// setting from there, or says there is none that may hold a secret.
type settingForm struct {
	head *lazyregexp.Regexp
	read func(t *settingText, head []int) (setting, bool)
}

// setting is a setting a form read: what its name says of it, and where
// its value is, within its quotes when it was quoted.
type setting struct {
	says       nameSays
	start, end int
	quoted     bool
}

// settings replaces the secrets that settings of one form hold in s. The
// next setting is looked for from the end of each one's head, so one
// within the value of another that holds no secret, as in a connection
// string, is still read. Only heads are matched, never values, so a long
// run of settings with no spaces, whose values each go on to its end, is
// read once rather than once for each setting in it.
func (r *redactor) settings(form settingForm, s string) string {
	t := &settingText{s: s}
	var b strings.Builder
	kept := 0
	for pos := 0; pos < len(s); {
		m := form.head.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += pos
			}
		}
		pos = m[1]
		set, ok := form.read(t, m)
		if !ok {
			continue
		}
		secret, spread := set.holdsSecret(s)
		if !secret {
			continue
		}
		b.WriteString(s[kept:set.start])
		if spread {
			b.WriteString(r.spreadOf(s[set.start:set.end]))
		} else {
			b.WriteString(r.placeholderOf(s[set.start:set.end]))
		}
		kept, pos = set.end, max(pos, set.end)
	}
	if kept == 0 {
		// Nothing was replaced.
		return s
	}
	b.WriteString(s[kept:])
	return b.String()
}

// settingText is the text settings are read from, with where what ends a
// value was found next, kept for the next value read: the values of a run
// of settings with no spaces all end where the run does.
type settingText struct {
	s string
	// valueEnd is where an unquoted value next ends, textEnd an element's
	// text, cdataEnd a CDATA section and lineEnd a line.
	valueEnd, textEnd, cdataEnd, lineEnd nextStop
}

// nextStop is where something is next in a text from a point, kept for
// the next point asked from: settings are read from the start of a text
// on, and a point before where the stop is finds it there again without
// reading the text between.
type nextStop struct {
	known    bool
	from, at int
}

// find returns where in s the stop next is from p, or len(s) when there is
// none; index says where it is in what follows p, or -1.
func (n *nextStop) find(s string, p int, index func(string) int) int {
	if n.known && n.from <= p && p <= n.at {
		return n.at
	}
	n.known, n.from, n.at = true, p, len(s)
	if i := index(s[p:]); i >= 0 {
		n.at = p + i
	}
	return n.at
}

// valueStops end an unquoted value: a space, a quote, and what starts a
// link's next parameter or a list's next item.
const valueStops = " \t\n\f\r\"',;&"

// startsValue says whether an unquoted value may start with c: not with
// what ends one, nor with what makes the separator => or a comparison, ==.
func startsValue(c byte) bool { return strings.IndexByte(valueStops+"=>", c) < 0 }

// valueAfter reads a setting whose name, quoted or not, is the head's first
// group and whose value comes right after the head.
func valueAfter(t *settingText, head []int) (setting, bool) {
	says := whatNameSays(unquote(t.s[head[2]:head[3]]))
	if says == saysNothing {
		return setting{}, false
	}
	start, end, quoted, ok := t.valueAt(head[1])
	return setting{says: says, start: start, end: end, quoted: quoted}, ok
}

// valueAt is where the value that starts at p is: within its quotes, read
// with backslash escapes or, when those leave it open on its line,
// without; or unquoted, up to the next of valueStops, starting with what
// startsValue allows after one = at most.
func (t *settingText) valueAt(p int) (start, end int, quoted, ok bool) {
	s := t.s
	if p >= len(s) {
		return 0, 0, false, false
	}
	if q := s[p]; q == '"' || q == '\'' {
		if e := closingQuote(s, p, true); e >= 0 {
			return p + 1, e, true, true
		}
		if e := closingQuote(s, p, false); e >= 0 {
			return p + 1, e, true, true
		}
		return 0, 0, false, false
	}
	first := p
	if s[p] == '=' && p+1 < len(s) && startsValue(s[p+1]) {
		first++
	}
	if !startsValue(s[first]) {
		return 0, 0, false, false
	}
	end = t.valueEnd.find(s, first, func(rest string) int { return strings.IndexAny(rest, valueStops) })
	return p, end, false, true
}

// closingQuote is where the quote at p closes on its line, or -1: past
// every backslash and the character after it with escapes, and at the
// next quote like it without.
func closingQuote(s string, p int, escapes bool) int {
	q := s[p]
	if !escapes {
		i := strings.IndexByte(s[p+1:], q)
		if i < 0 || strings.IndexByte(s[p+1:p+1+i], '\n') >= 0 {
			return -1
		}
		return p + 1 + i
	}
	for i := p + 1; i < len(s); i++ {
		switch s[i] {
		case q:
			return i
		case '\n':
			return -1
		case '\\':
			if i+1 == len(s) || s[i+1] == '\n' {
				return -1
			}
			i++
		}
	}
	return -1
}

// element reads the setting an XML element gives: named by its key or
// name attribute, in its value attribute or its text, as .NET's
// appSettings and applicationSettings and PHPUnit's env elements give
// them, or named by the element itself, in its text.
func (t *settingText) element(head []int) (setting, bool) {
	s := t.s
	tag := s[head[2]:head[3]]
	open := s[head[1]-2] != '/'
	var named, value []int
	if head[4] < head[5] {
		for _, a := range xmlAttribute.FindAllStringSubmatchIndex(s[head[4]:head[5]], -1) {
			for i := range a {
				a[i] += head[4]
			}
			switch name := strings.ToLower(s[a[2]:a[3]]); {
			case (name == "key" || name == "name") && named == nil:
				named = a[4:6]
			case name == "value" && value == nil:
				value = a[4:6]
			}
		}
	}
	if named != nil {
		if says := whatNameSays(unquote(s[named[0]:named[1]])); says != saysNothing {
			if value != nil {
				start, end, quoted := valueSpan(s, value[0], value[1])
				return setting{says: says, start: start, end: end, quoted: quoted}, true
			}
			if open {
				if start, end, quoted, ok := t.elementText(head[1], tag, true); ok {
					return setting{says: says, start: start, end: end, quoted: quoted}, true
				}
			}
		}
	}
	says := whatNameSays(tag)
	if says == saysNothing || !open {
		return setting{}, false
	}
	start, end, quoted, ok := t.elementText(head[1], tag, false)
	return setting{says: says, start: start, end: end, quoted: quoted}, ok
}

// elementText is where the text of an element whose start tag ends at p
// is, up to its closing tag on the same line: a CDATA section's, or text
// with no markup; with valueChild, that of a value element right inside it
// too, as .NET's applicationSettings give a setting's.
func (t *settingText) elementText(p int, tag string, valueChild bool) (start, end int, quoted, ok bool) {
	if valueChild {
		k := p
		for k < len(t.s) && isSpace(t.s[k]) {
			k++
		}
		if strings.HasPrefix(t.s[k:], "<value>") {
			if start, end, quoted, ok := t.textUntil(k+len("<value>"), "value"); ok {
				return start, end, quoted, true
			}
		}
	}
	return t.textUntil(p, tag)
}

// textUntil is where the text from p up to the closing tag of tag on the
// same line is: within its CDATA section, or without the spaces around
// it.
func (t *settingText) textUntil(p int, tag string) (start, end int, quoted, ok bool) {
	s := t.s
	var after int
	if strings.HasPrefix(s[p:], "<![CDATA[") {
		from := p + len("<![CDATA[")
		closes := t.cdataEnd.find(s, from, func(rest string) int { return strings.Index(rest, "]]>") })
		if closes == len(s) || t.lineEnd.find(s, from, func(rest string) int { return strings.IndexByte(rest, '\n') }) < closes {
			return 0, 0, false, false
		}
		start, end, quoted, after = from, closes, true, closes+len("]]>")
	} else {
		after = t.textEnd.find(s, p, func(rest string) int { return strings.IndexAny(rest, "<\n") })
		if after == p {
			return 0, 0, false, false
		}
		start, end, quoted = valueSpan(s, p, after)
	}
	rest := s[after:]
	if !strings.HasPrefix(rest, "</") || !strings.HasPrefix(rest[2:], tag) {
		return 0, 0, false, false
	}
	k := after + 2 + len(tag)
	if k < len(s) && isNameByte(s[k]) {
		return 0, 0, false, false
	}
	for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
		k++
	}
	if k == len(s) || s[k] != '>' {
		return 0, 0, false, false
	}
	return start, end, quoted, true
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }

// isNameByte says whether c may be in an XML name after its first
// character.
func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_.:-", c) >= 0
}

// valueSpan is where a value is in s[start:end], within its quotes or
// without the spaces around it, and whether it was quoted.
func valueSpan(s string, start, end int) (int, int, bool) {
	if v := s[start:end]; len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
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

// shapedBytes is as much of a value as is read for its shape. What says a
// value holds no secret, a resource's ID, a reference to a secret, code
// that reads one from elsewhere or no value at all, is shorter, and a
// longer value that starts as a key does is taken for one. The values of a
// run of settings with no spaces each go on to its end, so reading each
// whole would read the run again for every setting in it.
const shapedBytes = 256

// holdsSecret says whether a setting holds a secret in s, and whether it
// is one to look for wherever text goes on. What is a placeholder already,
// a resource's ID, a reference to a secret or no value, and code that
// reads a secret from somewhere, is never one.
func (set setting) holdsSecret(s string) (secret, spread bool) {
	value := s[set.start:set.end]
	if value == "" || isPlaceholder(value) {
		return false, false
	}
	if len(value) <= shapedBytes {
		if notSecret(value) || !set.quoted && holdsNoSecret(value) {
			return false, false
		}
		if readsSecret.MatchString(value) {
			switch {
			case strings.HasPrefix(value, "${"):
				return false, false
			case set.quoted:
				// Quoted, it is what it says, but for a variable to expand.
			case !strings.HasSuffix(value, "(") && !strings.HasSuffix(value, "["):
				return false, false
			case set.end < len(s) && (s[set.end] == '"' || s[set.end] == '\''):
				// A call or an element, given where the secret is.
				return false, false
			}
		}
	}
	switch set.says {
	case saysSecret:
		return true, true
	case saysPassword:
		return !strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "~"), true
	case saysKey:
		return looksLikeKey(value), false
	}
	return false, false
}

// nameSays is what a setting's name says of its value.
type nameSays int

const (
	saysNothing nameSays = iota
	// saysSecret is a name of what holds nothing but a secret.
	saysSecret
	// saysPassword is pwd, which may name a password or the folder a shell
	// is in: its value is a password unless it is a path.
	saysPassword
	// saysKey is a key, an access key or auth alone, which may as well
	// name a page or a cache entry: its value is a secret when it looks
	// like a key, and goes no further, as the value of a field so named
	// doesn't.
	saysKey
)

// whatNameSays reads a setting's name by its words.
func whatNameSays(name string) nameSays {
	w := words(name)
	if len(w) == 0 {
		return saysNothing
	}
	flat := strings.Join(w, "")
	last := w[len(w)-1]
	switch {
	case slices.ContainsFunc(secretWords, func(word string) bool { return strings.Contains(flat, word) }),
		slices.ContainsFunc(secretKeys, func(key string) bool { return strings.HasSuffix(flat, key) }),
		last == "salt",
		strings.HasSuffix(last, "pass") && !slices.Contains(notPasswords, last),
		last == "pwd" && len(w) > 1:
		return saysSecret
	case flat == "pwd":
		return saysPassword
	case flat == "key" || flat == "accesskey" || flat == "auth":
		return saysKey
	}
	return saysNothing
}

// looksLikeKey says whether a value looks like a key rather than a word,
// a name or a path: long, written with the characters keys are, and with
// letters and digits both, as far as shapedBytes reads it.
func looksLikeKey(v string) bool {
	if len(v) < 16 {
		return false
	}
	letter, digit := false, false
	for _, c := range v[:min(len(v), shapedBytes)] {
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
// text: at each place, the longest of those that start there, so one that
// holds another goes whole. Text is read once whatever the number of
// secrets, which are looked up by their first bytes.
func (r *redactor) known(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.spread) == 0 {
		return s
	}
	var b strings.Builder
	kept := 0
	for i := 0; i+spreadKey <= len(s); {
		found := ""
		for _, secret := range r.spread[s[i:i+spreadKey]] {
			if strings.HasPrefix(s[i:], secret) {
				found = secret
				break
			}
		}
		if found == "" {
			i++
			continue
		}
		b.WriteString(s[kept:i])
		b.WriteString(r.seen[found])
		i += len(found)
		kept = i
	}
	if kept == 0 {
		return s
	}
	b.WriteString(s[kept:])
	return b.String()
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
