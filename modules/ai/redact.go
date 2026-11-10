package ai

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync"
)

// Secrets never reach a model: whatever looks like one is replaced with a
// placeholder before a message, a page's context or a tool's result is
// sent, whoever wrote it.

var secretPatterns = []*regexp.Regexp{
	// Private keys of any kind, whole.
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	// Passwords in URLs.
	regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]+):[^\s@/]+@`),
	// Authorization headers and bearer tokens.
	regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`),
	// API keys with prefixes their issuers give them.
	regexp.MustCompile(`\b(sk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\b(sk|pk|rk)_(live|test)_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\brs_[A-Za-z0-9]{24,}`),
	// JSON web tokens.
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
	// Assignments of secrets in configuration files and environments.
	regexp.MustCompile(`(?i)\b([A-Z0-9_]*(PASSWORD|PASSWD|SECRET|TOKEN|API_KEY|APIKEY|PRIVATE_KEY)[A-Z0-9_]*)\s*[=:]\s*("[^"\n]*"|'[^'\n]*'|[^\s"',;]+)`),
}

// secretFields are names of JSON fields whose values are secrets.
var secretFields = regexp.MustCompile(`(?i)^(password|passwd|secret|token|apikey|api_key|privatekey|private_key|accesskey|secretaccesskey|clientsecret|passphrase|key)$|password|secret|token$|privatekey`)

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

// Text redacts free text.
func (r *redactor) Text(s string) string {
	for i, re := range secretPatterns {
		switch i {
		case 1:
			s = re.ReplaceAllStringFunc(s, func(m string) string {
				sub := re.FindStringSubmatch(m)
				return sub[1] + ":" + r.placeholder(m) + "@"
			})
		case 2:
			s = re.ReplaceAllStringFunc(s, func(m string) string {
				fields := strings.Fields(m)
				return fields[0] + " " + r.placeholder(m)
			})
		case len(secretPatterns) - 1:
			s = re.ReplaceAllStringFunc(s, func(m string) string {
				sub := re.FindStringSubmatch(m)
				value := strings.Trim(sub[3], `"'`)
				if value == "" || strings.HasPrefix(value, "[secret-") {
					return m
				}
				return sub[1] + "=" + r.placeholder(value)
			})
		default:
			s = re.ReplaceAllStringFunc(s, r.placeholder)
		}
	}
	return s
}

// JSON redacts a JSON document: the values of fields named like secrets,
// and secrets in every string.
func (r *redactor) JSON(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return []byte(r.Text(string(raw)))
	}
	out, err := json.Marshal(r.value("", v))
	if err != nil {
		return []byte(r.Text(string(raw)))
	}
	return out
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
		if field != "" && secretFields.MatchString(field) && t != "" && !strings.HasPrefix(t, "[secret-") {
			return r.placeholder(t)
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
