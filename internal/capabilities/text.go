package capabilities

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Archives and migrations bring text from other servers and from
// importers, add-ons' among them, and the modules that import it hand it
// to programs and configuration files. These checks keep it to what its
// field holds: one line of text without control characters, or a name of
// the shape the field names.

// Lengths of text fields, in characters.
const (
	maxTitle   = 255
	maxName    = 200
	maxVersion = 64
	maxKey     = 255
)

// textOf reports whether s is one line of at most max characters, without
// control characters, which a line break or a NUL would smuggle into what
// it is written to.
func textOf(s string, max int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && !strings.ContainsFunc(s, unicode.IsControl)
}

// lineOf is textOf for text that has to say something.
func lineOf(s string, max int) bool {
	return strings.TrimSpace(s) != "" && textOf(s, max)
}

// proseOf reports whether s is text of at most max bytes whose only control
// characters are line breaks and tabs, such as an automatic reply's body.
func proseOf(s string, max int) bool {
	return utf8.ValidString(s) && len(s) <= max && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	})
}

// ValidItemKey reports whether key is an archive item's key, by which
// items, contents, secrets and transfers refer to one another: up to 255
// characters without spaces or control characters, not starting with a
// dot or a dash. A key is never a path; whoever stores data by item names
// its files otherwise.
func ValidItemKey(key string) bool {
	return key != "" && len(key) <= maxKey && utf8.ValidString(key) &&
		!strings.ContainsFunc(key, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) &&
		!strings.HasPrefix(key, ".") && !strings.HasPrefix(key, "-")
}

var dataNamePattern = lazyregexp.New(`^[a-z][a-z0-9_-]{0,62}$`)

// ValidDataName reports whether name names some of an item's data, such as
// files or dump.
func ValidDataName(name string) bool { return dataNamePattern.MatchString(name) }

// domainPattern is a host name in lowercase without the final dot, of
// labels of letters, digits and hyphens, as mail domains and sites have.
var domainPattern = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

// validDomain reports whether name is a domain such as example.com.
func validDomain(name string) bool { return len(name) <= 253 && domainPattern.MatchString(name) }

// ValidEmail reports whether s is an email address as mail servers take
// it: a local part of up to 64 bytes without spaces, control characters or
// the characters that need quoting, which doesn't start or end with a dot
// or have two in a row, an @, and a domain name in any case.
func ValidEmail(s string) bool {
	if len(s) > 254 || !utf8.ValidString(s) {
		return false
	}
	at := strings.LastIndexByte(s, '@')
	if at <= 0 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	if len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return false
	}
	if strings.ContainsFunc(local, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || strings.ContainsRune(`"(),:;<>@[\]`, r)
	}) {
		return false
	}
	return validDomain(strings.ToLower(domain))
}
