package i18n

import (
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// SystemLocaleFile is where Debian keeps the server's own locale, which the
// installer writes and logins read.
const SystemLocaleFile = "/etc/default/locale"

// TerminalLocale picks which of the available locales a program in a
// terminal speaks: the language the environment names, as gettext reads it,
// with the languages LANGUAGE lists ahead of the first of LC_ALL,
// LC_MESSAGES and LANG; else the server's own, from /etc/default/locale;
// else English. C and POSIX name no language, so a program started with
// them, such as the server's console or the SSH login message, which
// pam_motd runs with an empty environment, speaks the server's language.
// A language without a translation falls back as Negotiate does: to
// another of the same language, then English.
func TerminalLocale(getenv func(string) string, readFile func(string) ([]byte, error), available []Locale) Locale {
	prefs := languagesOf(getenv)
	if len(prefs) == 0 && readFile != nil {
		if data, err := readFile(SystemLocaleFile); err == nil {
			vars := shellAssignments(string(data))
			prefs = languagesOf(func(k string) string { return vars[k] })
		}
	}
	if len(prefs) == 0 {
		return English
	}
	return Negotiate(strings.Join(prefs, ","), available)
}

// languagesOf lists the languages a locale environment names, most wanted
// first, or none when it names none.
func languagesOf(getenv func(string) string) []string {
	var current string
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := getenv(name); v != "" {
			current = v
			break
		}
	}
	tag, ok := posixLocale(current)
	if !ok {
		return nil
	}
	var out []string
	for _, l := range strings.Split(getenv("LANGUAGE"), ":") {
		if t, ok := posixLocale(l); ok {
			out = append(out, t)
		}
	}
	return append(out, tag)
}

var languageTag = lazyregexp.New(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// posixLocale turns a POSIX locale name, such as de_DE.UTF-8 or
// sr_RS@latin, into its language tag, de-DE or sr-RS; false for C, POSIX
// and what isn't a locale name.
func posixLocale(name string) (string, bool) {
	name, _, _ = strings.Cut(name, "@")
	name, _, _ = strings.Cut(name, ".")
	if name == "" || name == "C" || name == "POSIX" {
		return "", false
	}
	tag := strings.ReplaceAll(name, "_", "-")
	if !languageTag.MatchString(tag) {
		return "", false
	}
	return tag, true
}

// shellAssignments reads the NAME=value lines of a file like
// /etc/default/locale, quoted or not.
func shellAssignments(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}
