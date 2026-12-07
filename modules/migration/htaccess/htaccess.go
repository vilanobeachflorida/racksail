// Package htaccess reads the .htaccess files of a site that comes from a
// server running Apache and decides how the site runs here: on the native
// stack, when everything they say is what that stack does anyway, such as
// a framework's front controller, a redirect to HTTPS or caching headers
// the edge sends itself; or on the Apache-compatible stack, which reads
// .htaccess files as Apache does, as soon as one line says something only
// Apache does, such as a rewrite of its own, a password-protected
// directory or a header it sets. Every line gets its outcome, which the
// migration's plan shows.
package htaccess

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Outcome is what becomes of a line here.
type Outcome string

// Outcomes.
const (
	// Native lines say what the native stack does without them.
	Native Outcome = "native"
	// Ignored lines change nothing that matters here, such as a module's
	// caching or compression, which the edge does itself.
	Ignored Outcome = "ignored"
	// Setting lines are PHP settings, which belong in the site's settings
	// here, where PHP-FPM doesn't read .htaccess files.
	Setting Outcome = "setting"
	// Apache lines only Apache does, so the site goes on the
	// Apache-compatible stack.
	Apache Outcome = "apache"
)

// File is a .htaccess file of a site, by its path within the document
// root.
type File struct {
	Path string
	Data []byte
}

// Line is a directive and what becomes of it.
type Line struct {
	File    string  `json:"file" doc:"The .htaccess file, within the site's document root" example:".htaccess"`
	Line    int     `json:"line" doc:"Where the directive starts in it"`
	Text    string  `json:"text" doc:"The directive, as written"`
	Outcome Outcome `json:"outcome" enum:"native,ignored,setting,apache" doc:"What becomes of it here"`
	// Reason says why, as a code the screens translate: front_controller,
	// https_redirect, rewrite, access, password, headers, redirect,
	// error_page, php_setting, caching, compression, listing, handler,
	// options, unknown.
	Reason string `json:"reason" doc:"Why, as a code the screens translate"`
	// Value is what a PHP setting sets, such as upload_max_filesize 64M.
	Value string `json:"value,omitempty" doc:"What a PHP setting sets"`
}

// Result is what a site's .htaccess files come to.
type Result struct {
	// Apache says the site needs the Apache-compatible stack.
	Apache bool   `json:"apache" doc:"Whether the site needs the Apache-compatible stack"`
	Lines  []Line `json:"lines,omitempty" doc:"Every directive and what becomes of it"`
	// PasswordFiles are the files AuthUserFile and AuthGroupFile name, as
	// written, which password-protected directories read their users and
	// groups from.
	PasswordFiles []string `json:"passwordFiles,omitempty" doc:"The files password-protected directories read their users and groups from, as the .htaccess files name them"`
	// Home and User are what the source that read the files says of them:
	// a password file comes over only from within Home on the source, such
	// as the home of the site's account, and is read there as User, the
	// account's own user, so nothing comes over that its account couldn't
	// read on the old server. Files elsewhere are set by hand.
	Home string `json:"home,omitempty" doc:"The directory on the source a password file must be in to come over, such as the home of the site's account"`
	User string `json:"user,omitempty" doc:"The user on the source the password files are read as, such as the site's account's own"`
}

// Limits of what is read.
const (
	maxFileSize = 256 << 10
	maxLines    = 4000
	maxText     = 300
)

// directive is a line of an .htaccess file once continuations are joined.
type directive struct {
	line int
	name string
	args []string
	text string
	// sections are the sections around it, innermost last.
	sections []section
}

// section is a section a directive is in, such as files or ifmodule.
type section struct {
	name string
	// hidden says a files section only matches hidden and configuration
	// files, which the native stack never serves.
	hidden bool
}

// parse reads the directives of a file: comments and blank lines left
// out, lines ending with a backslash joined to the next, and sections
// tracked so their contents know where they are.
func parse(data []byte) []directive {
	if len(data) > maxFileSize {
		data = data[:maxFileSize]
	}
	var out []directive
	var stack []section
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), maxFileSize+1)
	n, start := 0, 0
	var cur strings.Builder
	for sc.Scan() && len(out) < maxLines {
		n++
		raw := strings.TrimRight(sc.Text(), "\r")
		if !utf8.ValidString(raw) {
			raw = strings.ToValidUTF8(raw, "?")
		}
		if cur.Len() == 0 {
			start = n
		}
		if strings.HasSuffix(raw, "\\") {
			cur.WriteString(strings.TrimSuffix(raw, "\\"))
			cur.WriteByte(' ')
			continue
		}
		cur.WriteString(raw)
		text := strings.TrimSpace(cur.String())
		cur.Reset()
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if strings.HasPrefix(text, "</") {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		words := split(text)
		if len(words) == 0 {
			continue
		}
		name := strings.ToLower(words[0])
		d := directive{line: start, name: name, args: words[1:], text: clip(text), sections: slices.Clone(stack)}
		if strings.HasPrefix(name, "<") {
			d.name = strings.TrimPrefix(name, "<")
			if len(d.args) > 0 {
				d.args[len(d.args)-1] = strings.TrimSuffix(d.args[len(d.args)-1], ">")
			} else {
				d.name = strings.TrimSuffix(d.name, ">")
			}
			stack = append(stack, section{name: d.name, hidden: (d.name == "files" || d.name == "filesmatch") && protectsHidden(d.args)})
			d.name = "<" + d.name
		}
		out = append(out, d)
	}
	return out
}

func clip(s string) string {
	if len(s) <= maxText {
		return s
	}
	s = s[:maxText]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

// split splits a directive into words, keeping what quotes hold together.
func split(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQuote != 0:
			if c == inQuote {
				inQuote = 0
				continue
			}
			if c == '\\' && i+1 < len(s) && s[i+1] == inQuote {
				i++
				c = s[i]
			}
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			inQuote, inWord = c, true
		case c == ' ' || c == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}

var (
	frontTarget = lazyregexp.New(`^/?index\.php(/\$1|\?.*)?$`)
	anyPattern  = lazyregexp.New(`^(\^|\.|\.\*|\.\+|\^\(\.\*\)\$|\^\(\.\+\)\$|\^\.\*\$|\(\.\*\)|\^\(\.\*\)|\.\?|\^/?\(\.\*\)\$?)$`)
	fileCond    = lazyregexp.New(`^%\{(REQUEST_FILENAME|SCRIPT_FILENAME)\}$`)
	notFile     = lazyregexp.New(`^!-[fdl]$`)
	httpsOff    = lazyregexp.New(`(?i)^(off|!on|!=on|!https|^off$)$`)
	httpsTarget = lazyregexp.New(`^https://%\{(HTTP_HOST|SERVER_NAME)\}(/\$1|%\{REQUEST_URI\}|\$1|/%1)?$`)
	securityHdr = []string{"x-content-type-options", "x-frame-options", "strict-transport-security", "referrer-policy", "x-xss-protection"}
	indexFiles  = []string{"index.php", "index.html", "index.htm"}
	// trailingSlash is Laravel's rule that sends /path/ to /path.
	trailingSlash = lazyregexp.New(`^%1$`)
)

// rule is a RewriteRule with the conditions before it.
type rule struct {
	conds []directive
	rule  directive
}

// Translate decides how a site with these .htaccess files runs here.
func Translate(files []File) Result {
	var res Result
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	for _, f := range files {
		name := path.Clean("/" + f.Path)[1:]
		var conds []directive
		for _, d := range parse(f.Data) {
			mark := func(o Outcome, reason string, value ...string) {
				l := Line{File: name, Line: d.line, Text: d.text, Outcome: o, Reason: reason}
				if len(value) > 0 {
					l.Value = value[0]
				}
				res.Lines = append(res.Lines, l)
				if o == Apache {
					res.Apache = true
				}
			}
			if d.name == "rewritecond" {
				conds = append(conds, d)
				continue
			}
			if d.name == "rewriterule" {
				o, reason := classifyRule(rule{conds: conds, rule: d})
				for _, c := range conds {
					l := Line{File: name, Line: c.line, Text: c.text, Outcome: o, Reason: reason}
					res.Lines = append(res.Lines, l)
				}
				mark(o, reason)
				conds = nil
				continue
			}
			// Conditions without a rule after them do nothing.
			for _, c := range conds {
				res.Lines = append(res.Lines, Line{File: name, Line: c.line, Text: c.text, Outcome: Ignored, Reason: "rewrite"})
			}
			conds = nil
			o, reason, value := classify(d)
			mark(o, reason, value)
			if (d.name == "authuserfile" || d.name == "authgroupfile") && len(d.args) > 0 && !slices.Contains(res.PasswordFiles, d.args[0]) {
				res.PasswordFiles = append(res.PasswordFiles, d.args[0])
			}
		}
		for _, c := range conds {
			res.Lines = append(res.Lines, Line{File: name, Line: c.line, Text: c.text, Outcome: Ignored, Reason: "rewrite"})
		}
	}
	return res
}

// within reports whether a directive is inside a section of a name.
func (d directive) within(name string) bool {
	return slices.ContainsFunc(d.sections, func(s section) bool { return s.name == name })
}

// inHidden reports whether the innermost files section around a directive
// only matches hidden and configuration files.
func (d directive) inHidden() bool {
	for i := len(d.sections) - 1; i >= 0; i-- {
		if s := d.sections[i]; s.name == "files" || s.name == "filesmatch" {
			return s.hidden
		}
	}
	return false
}

// classify decides on a directive other than the rewrite rules.
func classify(d directive) (Outcome, string, string) {
	arg := func(i int) string {
		if i < len(d.args) {
			return d.args[i]
		}
		return ""
	}
	switch d.name {
	case "<ifmodule", "<ifdefine":
		return Ignored, "options", ""
	case "rewriteengine", "rewritebase", "rewriteoptions":
		return Native, "rewrite", ""
	case "php_value", "php_flag", "php_admin_value", "php_admin_flag":
		return Setting, "php_setting", strings.TrimSpace(arg(0) + " " + arg(1))
	case "options":
		for _, o := range d.args {
			if strings.EqualFold(strings.TrimPrefix(o, "+"), "indexes") && !strings.HasPrefix(o, "-") {
				return Apache, "listing", ""
			}
			if strings.EqualFold(strings.TrimLeft(o, "+-"), "execcgi") || strings.EqualFold(strings.TrimLeft(o, "+-"), "includes") {
				if !strings.HasPrefix(o, "-") {
					return Apache, "handler", ""
				}
			}
		}
		return Native, "options", ""
	case "directoryindex":
		for _, a := range d.args {
			if !slices.Contains(indexFiles, strings.ToLower(a)) {
				return Apache, "options", ""
			}
		}
		return Native, "options", ""
	case "expiresactive", "expiresbytype", "expiresdefault", "fileetag", "serversignature", "adddefaultcharset", "<ifversion":
		return Ignored, "caching", ""
	case "addoutputfilterbytype", "setoutputfilter", "addoutputfilter", "browsermatch", "deflatecompressionlevel":
		return Ignored, "compression", ""
	case "addhandler", "sethandler", "removehandler", "action":
		// A panel's PHP version picker, such as AddHandler
		// application/x-httpd-php81 .php: the site's settings pick it here.
		if strings.Contains(strings.ToLower(arg(0)), "php") {
			return Ignored, "handler", ""
		}
		return Apache, "handler", ""
	case "header":
		h := strings.ToLower(arg(1))
		if strings.EqualFold(arg(0), "always") {
			h = strings.ToLower(arg(2))
		}
		if slices.Contains(securityHdr, h) {
			return Ignored, "headers", ""
		}
		if d.within("filesmatch") || d.within("files") {
			// Caching headers for kinds of files are the edge's own.
			if strings.EqualFold(h, "cache-control") || strings.EqualFold(h, "expires") || strings.EqualFold(h, "pragma") {
				return Ignored, "caching", ""
			}
		}
		return Apache, "headers", ""
	case "<files", "<filesmatch":
		if protectsHidden(d.args) {
			return Native, "access", ""
		}
		return Apache, "access", ""
	case "require", "order", "deny", "allow", "satisfy":
		if d.inHidden() {
			return Native, "access", ""
		}
		return Apache, "access", ""
	case "authtype", "authname", "authuserfile", "authgroupfile", "authbasicprovider":
		return Apache, "password", ""
	case "redirect", "redirectmatch", "redirectpermanent", "redirecttemp":
		return Apache, "redirect", ""
	case "errordocument":
		return Apache, "error_page", ""
	case "<requireall", "<requireany", "<requirenone", "<limit", "<limitexcept":
		return Apache, "access", ""
	}
	return Apache, "unknown", ""
}

// hiddenPatterns are what <Files> sections that only keep hidden and
// configuration files from visitors match, which the native stack never
// serves anyway.
var hiddenPatterns = lazyregexp.New(`(?i)^(\^?\\?\.(ht|user\.ini|env|git).*|\.ht\*|\.htaccess|\.htpasswd|\.user\.ini|\.env|\^\\\.)$`)

func protectsHidden(args []string) bool {
	if len(args) == 0 {
		return false
	}
	p := strings.Trim(strings.Join(args, " "), "\"'~ ")
	return hiddenPatterns.MatchString(p)
}

// classifyRule decides on a rewrite rule with its conditions.
func classifyRule(r rule) (Outcome, string) {
	args := r.rule.args
	if len(args) < 2 {
		return Apache, "rewrite"
	}
	pattern, target := args[0], args[1]
	flags := ""
	if len(args) > 2 {
		flags = strings.ToUpper(args[2])
	}
	// RewriteRule ^index\.php$ - [L], which stops index.php itself from
	// being rewritten again.
	if target == "-" && len(r.conds) == 0 && (pattern == `^index\.php$` || pattern == `^index\.php`) {
		return Native, "front_controller"
	}
	// Passing the Authorization header to PHP, as Laravel does: PHP-FPM
	// gets it here.
	if target == "-" && strings.Contains(flags, "E=HTTP_AUTHORIZATION:%{HTTP:AUTHORIZATION}") {
		return Native, "front_controller"
	}
	// What isn't a file or a directory goes to index.php: the PHP
	// stack's front controller does that for every framework.
	if frontTarget.MatchString(target) && anyPattern.MatchString(pattern) && !strings.Contains(flags, "R") {
		ok := true
		for _, c := range r.conds {
			if len(c.args) < 2 || !fileCond.MatchString(c.args[0]) || !notFile.MatchString(c.args[1]) {
				ok = false
			}
		}
		if ok {
			return Native, "front_controller"
		}
	}
	// Laravel's rule that drops a trailing slash, which its router does
	// as well.
	if pattern == "^" && trailingSlash.MatchString(target) && strings.Contains(flags, "R=301") && len(r.conds) == 2 {
		return Native, "front_controller"
	}
	// HTTP to HTTPS, which the edge does for every site.
	if httpsTarget.MatchString(target) && strings.Contains(flags, "R") && len(r.conds) >= 1 {
		ok := true
		for _, c := range r.conds {
			if len(c.args) < 2 {
				ok = false
				continue
			}
			switch strings.ToUpper(c.args[0]) {
			case "%{HTTPS}":
				ok = ok && httpsOff.MatchString(c.args[1])
			case "%{SERVER_PORT}":
				ok = ok && (c.args[1] == "80" || c.args[1] == "^80$" || c.args[1] == "!443" || c.args[1] == "!^443$")
			case "%{HTTP:X-FORWARDED-PROTO}":
				ok = ok && strings.EqualFold(strings.TrimPrefix(c.args[1], "!"), "https")
			default:
				ok = false
			}
		}
		if ok {
			return Native, "https_redirect"
		}
	}
	if strings.Contains(flags, "R") {
		return Apache, "redirect"
	}
	if strings.Contains(flags, "F") || strings.Contains(flags, "G") {
		return Apache, "access"
	}
	return Apache, "rewrite"
}

// MaxPasswordFile is the largest password file that comes over.
const MaxPasswordFile = 256 << 10

// passwordName is a user's or a group's name in a password file: no
// spaces, colons or control characters.
var passwordName = lazyregexp.New(`^[^\s:#]{1,255}$`)

// digestHash is the hash of a line of htdigest's files: the MD5 of the
// user, the realm and the password, in hexadecimal.
var digestHash = lazyregexp.New(`^[0-9a-f]{32}$`)

// CheckPasswordFile reports whether data is what AuthUserFile or
// AuthGroupFile read: text whose every line but comments and blank ones
// is a user and a hash, user:hash, a user of digest authentication, its
// realm and their hash, user:realm:hash, or a group and its members,
// group: user user. Nothing else comes over as one, such as a system's
// shadow file, whose lines have more fields, or a program's settings.
func CheckPasswordFile(data []byte) error {
	switch {
	case len(data) == 0:
		return errors.New("the file is empty")
	case len(data) > MaxPasswordFile:
		return fmt.Errorf("the file is larger than %d KiB", MaxPasswordFile>>10)
	case !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0:
		return errors.New("the file isn't text")
	}
	entries := 0
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest, ok := strings.Cut(line, ":")
		if realm, hash, digest := strings.Cut(rest, ":"); ok && digest && passwordName.MatchString(name) && realm != "" &&
			!strings.ContainsFunc(realm, unicode.IsControl) && digestHash.MatchString(hash) {
			entries++
			continue
		}
		if !ok || !passwordName.MatchString(name) || strings.Contains(rest, ":") ||
			strings.ContainsFunc(rest, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) {
			return fmt.Errorf("line %d isn't a user and a hash or a group and its members", n+1)
		}
		members := strings.Fields(rest)
		// A hash has no spaces; a group lists its members after a space.
		if len(members) > 1 || len(members) == 1 && rest != members[0] {
			for _, m := range members {
				if !passwordName.MatchString(m) {
					return fmt.Errorf("line %d lists %q as a member", n+1, m)
				}
			}
		} else if len(members) == 0 {
			return fmt.Errorf("line %d has nothing after its name", n+1)
		}
		entries++
	}
	if entries == 0 {
		return errors.New("the file names no user or group")
	}
	return nil
}

// passwordDirective matches the lines that name a password file, with the
// indentation before them and the directive's name.
var passwordDirective = lazyregexp.New(`(?i)^([ \t]*)(AuthUserFile|AuthGroupFile)[ \t]+(.*)$`)

// RewritePasswordFiles returns a .htaccess file whose AuthUserFile and
// AuthGroupFile lines name the files to says instead of those they named,
// and whether it changed any; every other line stays as it was written.
func RewritePasswordFiles(data []byte, to map[string]string) ([]byte, bool) {
	lines := strings.SplitAfter(string(data), "\n")
	changed := false
	for i, l := range lines {
		body := strings.TrimRight(l, "\r\n")
		m := passwordDirective.FindStringSubmatch(body)
		if m == nil {
			continue
		}
		words := split(m[3])
		if len(words) == 0 {
			continue
		}
		dest, ok := to[words[0]]
		if !ok {
			continue
		}
		rest := ""
		if len(words) > 1 {
			rest = " " + strings.Join(words[1:], " ")
		}
		lines[i] = m[1] + m[2] + " " + strconv.Quote(dest) + rest + l[len(body):]
		changed = true
	}
	return []byte(strings.Join(lines, "")), changed
}
