package ai

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// Secrets never reach a model: whatever looks like one is replaced with a
// placeholder before a message, a page's context or a tool's result is
// sent, whoever wrote it.

// privateKeys find private keys of any kind, whole.
var privateKeys = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)

// secretPatterns find secrets that are replaced whole: API keys with the
// prefixes their issuers give them, and JSON web tokens.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\b(sk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\b(sk|pk|rk)_(live|test)_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\brs_[A-Za-z0-9]{24,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
}

var (
	// urlPassword finds passwords in URLs, keeping the scheme and user.
	urlPassword = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]+):[^\s@/]+@`)
	// authHeader finds authorization headers and bearer tokens.
	authHeader = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`)
	// secretAssignment finds secrets assigned in configuration files and
	// environments, such as the private key of a WireGuard configuration.
	secretAssignment = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(PASSWORD|PASSWD|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY|PRESHARED_?KEY|AUTH_?KEY)[A-Z0-9_]*)\s*[=:]\s*("[^"\n]*"|'[^'\n]*'|[^\s"',;&]+)`)
	// secretParameter finds secrets in the query of an address, such as the
	// ticket of a link that signs in once.
	secretParameter = regexp.MustCompile(`(?i)([?&][a-z0-9_.-]*(?:token|ticket|code|key|sig|signature|auth|secret|password|passwd)[a-z0-9_.-]*=)([^&#\s"'<>]+)`)
	// secretFlag finds secrets given to a command as flags, such as the key
	// after --auth-key in the command that joins a device to the mesh.
	secretFlag = regexp.MustCompile(`(?i)(--?[a-z0-9-]*(?:password|passwd|secret|token|auth-?key|api-?key|private-?key)[a-z0-9-]*)(\s*=\s*|\s+)("[^"\n]*"|'[^'\n]*'|[^\s"'-][^\s"']*)`)
)

// secretFields are names of JSON fields whose values are secrets, a QR
// code that carries a configuration with a key among them.
var secretFields = regexp.MustCompile(`(?i)^(password|passwd|secret|token|apikey|api_key|privatekey|private_key|accesskey|secretaccesskey|clientsecret|passphrase|key|presharedkey|preauthkey|authkey|qr|qrcode)$|password|secret|token$|privatekey`)

// minEcho is the shortest value of a field named like a secret that is
// also replaced wherever else its document holds it: a shorter one, such
// as a name some field called key holds, would take words out of the text
// around it.
const minEcho = 12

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

// redacted reports whether a value is already a placeholder.
func redacted(s string) bool { return strings.HasPrefix(s, "[secret-") }

// Text redacts free text.
func (r *redactor) Text(s string) string {
	s = privateKeys.ReplaceAllStringFunc(s, r.placeholder)
	s = urlPassword.ReplaceAllStringFunc(s, func(m string) string {
		return urlPassword.FindStringSubmatch(m)[1] + ":" + r.placeholder(m) + "@"
	})
	s = authHeader.ReplaceAllStringFunc(s, func(m string) string {
		return strings.Fields(m)[0] + " " + r.placeholder(m)
	})
	for _, re := range secretPatterns {
		s = re.ReplaceAllStringFunc(s, r.placeholder)
	}
	s = secretAssignment.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretAssignment.FindStringSubmatch(m)
		value := strings.Trim(sub[3], `"'`)
		if value == "" || redacted(value) {
			return m
		}
		return sub[1] + "=" + r.placeholder(value)
	})
	s = secretParameter.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretParameter.FindStringSubmatch(m)
		if redacted(sub[2]) {
			return m
		}
		return sub[1] + r.placeholder(sub[2])
	})
	return secretFlag.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretFlag.FindStringSubmatch(m)
		value := strings.Trim(sub[3], `"'`)
		// A flag's value is taken for a secret when it looks like a key or a
		// token, so the words after a flag named in prose stay.
		if len(value) < 8 || redacted(value) || !strings.ContainsFunc(value, unicode.IsDigit) {
			return m
		}
		return sub[1] + sub[2] + r.placeholder(value)
	})
}

// JSON redacts a JSON document: the values of fields named like secrets,
// wherever else the document holds them too, such as a key in the command
// that uses it or a token in a link, and secrets in every string.
func (r *redactor) JSON(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return []byte(r.Text(string(raw)))
	}
	var echoes []string
	secretValues("", v, &echoes)
	// The longest first, so a secret that holds another goes whole, and
	// the same secret twice side by side, for Compact.
	slices.SortFunc(echoes, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })
	out, err := json.Marshal(r.value("", v, slices.Compact(echoes)))
	if err != nil {
		return []byte(r.Text(string(raw)))
	}
	return out
}

// secretValues lists the values of a document's fields named like secrets
// that are long enough to replace wherever else the document holds them.
func secretValues(field string, v any, out *[]string) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			secretValues(k, val, out)
		}
	case []any:
		for _, val := range t {
			secretValues(field, val, out)
		}
	case string:
		if field != "" && secretFields.MatchString(field) && len(t) >= minEcho && !redacted(t) && !strings.ContainsFunc(t, unicode.IsSpace) {
			*out = append(*out, t)
		}
	}
}

func (r *redactor) value(field string, v any, echoes []string) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			t[k] = r.value(k, val, echoes)
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = r.value(field, val, echoes)
		}
		return t
	case string:
		if field != "" && secretFields.MatchString(field) && t != "" && !redacted(t) {
			return r.placeholder(t)
		}
		for _, secret := range echoes {
			if strings.Contains(t, secret) {
				t = strings.ReplaceAll(t, secret, r.placeholder(secret))
			}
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
