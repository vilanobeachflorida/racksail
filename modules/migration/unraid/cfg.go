package unraid

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"
)

// maxConfigFile bounds a configuration file read from the flash drive.
// Unraid's are a few kilobytes; anything larger isn't one of them.
const maxConfigFile = 1 << 20

// parseCfg reads a file in the format Unraid keeps its settings in on the
// flash drive, such as config/ident.cfg or config/shares/media.cfg: one
// KEY="value" per line, values quoted or not, comments starting with #.
// Keys keep their case and their index, such as IPADDR[0] or diskFsType.1.
// Lines that aren't settings are left out, so a damaged file reads as far
// as it makes sense.
func parseCfg(data []byte) map[string]string {
	out := map[string]string{}
	if len(data) > maxConfigFile {
		data = data[:maxConfigFile]
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), maxConfigFile)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !validKey(key) {
			continue
		}
		out[key] = unquote(strings.TrimSpace(value))
	}
	return out
}

// validKey reports whether s is a setting's name as Unraid writes them:
// letters, digits, _, . and an index in brackets.
func validKey(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '.', r == '[', r == ']', r == '-':
		default:
			return false
		}
	}
	return true
}

// unquote takes the quotes off a value, as the shell Unraid's scripts
// source these files with would: "..." with backslash escapes, '...' as it
// is, or a bare word up to a comment.
func unquote(v string) string {
	switch {
	case len(v) >= 2 && v[0] == '"':
		if end := closingQuote(v); end > 0 {
			if s, err := strconv.Unquote(v[:end+1]); err == nil {
				return s
			}
			return strings.ReplaceAll(v[1:end], `\"`, `"`)
		}
		return strings.Trim(v, `"`)
	case len(v) >= 2 && v[0] == '\'':
		if end := strings.IndexByte(v[1:], '\''); end >= 0 {
			return v[1 : end+1]
		}
		return strings.Trim(v, "'")
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// closingQuote finds the quote that closes a double-quoted value, past
// those a backslash escapes.
func closingQuote(v string) int {
	for i := 1; i < len(v); i++ {
		switch v[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// iniSection is one section of a file in the format emhttp keeps its view
// of the server in, such as /var/local/emhttp/disks.ini.
type iniSection struct {
	Name   string
	Values map[string]string
}

// parseIni reads a file of sections, each a ["name"] line followed by
// key="value" lines, in their order. Settings before the first section
// are left out.
func parseIni(data []byte) []iniSection {
	if len(data) > maxConfigFile {
		data = data[:maxConfigFile]
	}
	var out []iniSection
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), maxConfigFile)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := unquote(strings.TrimSpace(line[1 : len(line)-1]))
			out = append(out, iniSection{Name: name, Values: map[string]string{}})
			continue
		}
		if len(out) == 0 {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if ok && validKey(key) {
			out[len(out)-1].Values[key] = unquote(strings.TrimSpace(value))
		}
	}
	return out
}

// splitList splits a comma-separated list, as Unraid keeps shares' lists
// of disks and users, leaving out empty entries.
func splitList(s string) []string {
	var out []string
	for part := range strings.SplitSeq(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// yes reads a setting Unraid writes as yes or no, or true or false.
func yes(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "yes", "true", "1", "on", "enabled":
		return true
	}
	return false
}
