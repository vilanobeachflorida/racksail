package security

import (
	"bytes"
	"path"
	"regexp/syntax"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// The web-shell rules find PHP files that let whoever reaches them run
// commands, change files or upload more: the known shells by the marks
// their authors leave in them, and the constructs every shell is built
// from, such as running what a request sent. They run inside Racksail, in
// the panel for scans and in the agent for deploys, so they need nothing
// installed.

// Severity says how sure a rule is that a file is a web shell.
type Severity string

// Severities, from the surest.
const (
	// SeverityCritical is a known web shell.
	SeverityCritical Severity = "critical"
	// SeverityHigh is code that runs what a request sends, which nothing
	// but a back door does.
	SeverityHigh Severity = "high"
	// SeverityMedium is code hidden the way shells hide, which some
	// legitimate plugins do too.
	SeverityMedium Severity = "medium"
)

// blocks reports whether findings of the severity stop a deploy: only
// known shells and code that runs what a request sends, never what is
// merely hidden.
func (s Severity) blocks() bool { return s == SeverityCritical || s == SeverityHigh }

// rank orders severities, the surest first.
func (s Severity) rank() int {
	switch s {
	case SeverityCritical:
		return 0
	case SeverityHigh:
		return 1
	}
	return 2
}

// Rule is one web-shell rule.
type Rule struct {
	ID       string   `json:"id" doc:"The rule's id" example:"php.shell.wso"`
	Title    string   `json:"title" doc:"What the rule finds"`
	Severity Severity `json:"severity" enum:"critical,high,medium" doc:"How sure the rule is: critical for a known shell, high for code that runs what a request sends, medium for code hidden the way shells hide"`
	// re reads content whose ASCII letters were lowered; a rule without
	// one finds its match with find, in the content as it is.
	re   *lazyregexp.Regexp
	find func(content []byte) []int
	// needs is what content holds wherever the rule matches.
	needs *cond
}

// request is what a request sends PHP, by every name shells reach it.
const request = `\$_(?:GET|POST|REQUEST|COOKIE|SERVER\s*\[\s*['"]HTTP_|FILES)|getallheaders\s*\(|php://input`

// rule makes a rule of a case-insensitive pattern, which it matches
// against lowered content, and works out what that content must hold.
func rule(id, title string, sev Severity, pattern string) Rule {
	tree, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		panic("rule " + id + ": " + err.Error())
	}
	if err := lowerPattern(tree); err != nil {
		panic("rule " + id + ": " + err.Error())
	}
	return Rule{ID: id, Title: title, Severity: sev, re: lazyregexp.New(tree.String()), needs: needOf(tree).cond()}
}

// imageMagic are how GIF, PNG and JPEG files start. They are raw bytes,
// which a regular expression can't match, since it reads text as UTF-8.
var imageMagic = [][]byte{[]byte("GIF87a"), []byte("GIF89a"), []byte("\x89PNG\r\n\x1a\n"), []byte("\xff\xd8\xff")}

// phpInImage finds a PHP opening tag within the first bytes after an
// image's magic, where a shell hidden in an image puts it.
func phpInImage(content []byte) []int {
	for _, magic := range imageMagic {
		if !bytes.HasPrefix(content, magic) {
			continue
		}
		window := content[len(magic):min(len(content), len(magic)+512+len("<?php"))]
		if i := bytes.Index(bytes.ToLower(window), []byte("<?php")); i >= 0 {
			return []int{len(magic) + i, len(magic) + i + len("<?php")}
		}
	}
	return nil
}

// rules are the web-shell rules, the surest first.
var rules = []Rule{
	rule("php.shell.c99", "The c99 web shell", SeverityCritical, `(?i)c99(?:shell|_buff_prepare|_sess_put|ftpbrutecheck)|c99sh_(?:surl|updatefurl)`),
	rule("php.shell.r57", "The r57 web shell", SeverityCritical, `(?i)r57(?:shell|_pwd_hash)|\$_POST\[\s*['"]r57`),
	rule("php.shell.wso", "The WSO (Web Shell by oRb) shell", SeverityCritical, `(?i)Web Shell by oRb|\bwso_version\b|function\s+wsoEx\s*\(|\$auth_pass\s*=\s*['"][0-9a-f]{32}['"]\s*;\s*\$color`),
	rule("php.shell.filesman", "The FilesMan shell", SeverityCritical, `(?i)\$default_action\s*=\s*['"]FilesMan['"]|['"]FilesMan['"]\s*;`),
	rule("php.shell.b374k", "The b374k shell", SeverityCritical, `(?i)b374k|\$GLOBALS\[\s*['"]module_to_load['"]\s*\]`),
	rule("php.shell.indoxploit", "The IndoXploit shell", SeverityCritical, `(?i)IndoXploit|Indonesian\s*Code\s*Party`),
	rule("php.shell.alfa", "The ALFA Team shell", SeverityCritical, `(?i)ALFA_DATA|AlfaTeam|~\s*ALFA\s*TEaM|\$__ALFA_SHELL`),
	rule("php.shell.weevely", "A Weevely back door", SeverityCritical, `(?i)str_replace\(\s*['"]\w{1,4}['"]\s*,\s*['"]['"]\s*,\s*['"]\w{15,}['"]\s*\)\s*;\s*\$\w+\s*=\s*\$\w+\(\s*['"]['"]\s*,`),
	rule("php.shell.phpspy", "The PhpSpy shell", SeverityCritical, `(?i)phpspy|Security\s+Angel\s+Team`),
	rule("php.shell.adminer_exploit", "A file manager shell that signs in with a hard-coded hash", SeverityCritical, `(?i)if\s*\(\s*md5\(\s*\$_(?:POST|GET|REQUEST)\[[^\]]+\]\s*\)\s*[!=]==?\s*['"][0-9a-f]{32}['"]\s*\)`),
	rule("php.exec.request", "Runs a command a request sends", SeverityHigh, `(?i)\b(?:system|exec|passthru|shell_exec|popen|proc_open|pcntl_exec)\s*\(\s*(?:@?\s*(?:base64_decode|urldecode|stripslashes|trim)\s*\(\s*)*@?\s*(?:`+request+`)`),
	rule("php.eval.request", "Runs PHP code a request sends", SeverityHigh, `(?i)\b(?:eval|assert)\s*\(\s*(?:@?\s*(?:base64_decode|gzinflate|gzuncompress|str_rot13|stripslashes|urldecode|hex2bin|trim)\s*\(\s*)*@?\s*(?:`+request+`)`),
	rule("php.eval.dynamic", "Calls a function named by a request", SeverityHigh, `(?i)\$_(?:GET|POST|REQUEST|COOKIE)\s*\[[^\]]+\]\s*\(\s*\$_(?:GET|POST|REQUEST|COOKIE)`),
	rule("php.preg.eval", "Runs a request through preg_replace's eval modifier", SeverityHigh, `(?i)preg_replace\s*\(\s*['"][^'"]*[/#~|!@][a-df-z]*e[a-z]*['"]\s*,\s*[^,]*(?:`+request+`)`),
	rule("php.create_function.request", "Builds a function from what a request sends", SeverityHigh, `(?i)create_function\s*\([^;]*(?:`+request+`)`),
	rule("php.upload.anywhere", "Saves an uploaded file wherever the request says", SeverityHigh, `(?i)move_uploaded_file\s*\(\s*\$_FILES\[[^\]]+\]\s*\[\s*['"]tmp_name['"]\s*\]\s*,\s*\$_(?:GET|POST|REQUEST)`),
	rule("php.write.request", "Writes what a request sends into a file the request names", SeverityHigh, `(?i)(?:file_put_contents|fwrite)\s*\(\s*\$_(?:GET|POST|REQUEST)\[[^\]]+\]\s*,\s*\$_(?:GET|POST|REQUEST)`),
	rule("php.obfuscated.eval", "Runs code it unpacks from an encoded string", SeverityMedium, `(?i)\beval\s*\(\s*(?:@?\s*(?:base64_decode|gzinflate|gzuncompress|gzdecode|str_rot13|strrev|hex2bin|convert_uudecode)\s*\(\s*){2,}`),
	rule("php.obfuscated.blob", "Runs code hidden in a long encoded string", SeverityMedium, `(?i)\b(?:eval|assert)\s*\(\s*(?:base64_decode|gzinflate|gzuncompress)\s*\(\s*['"][A-Za-z0-9+/=]{1000,}['"]`),
	rule("php.obfuscated.chr", "Builds the names of what it runs from character codes", SeverityMedium, `(?i)(?:chr\(\s*\d{2,3}\s*\)\s*\.\s*){8,}`),
	{ID: "php.hidden.image", Title: "PHP code inside an image", Severity: SeverityMedium, find: phpInImage, needs: alwaysTrue},
}

// needles finds the strings the rules need, which the rules' conditions
// refer to by their place in it. It is built when content is first
// scanned, rather than in every process the binary starts.
var needles = sync.OnceValue(func() *automaton {
	var strs []string
	for _, r := range rules {
		strs = r.needs.strings(strs)
	}
	strs = unique(strs)
	of := make(map[string]int, len(strs))
	for i, s := range strs {
		of[s] = i
	}
	for _, r := range rules {
		r.needs.index(of)
	}
	return newAutomaton(strs)
})

// lowered holds the buffers content is lowered into, as large as the
// largest file the rules read.
var lowered = sync.Pool{New: func() any { return new([]byte) }}

// Rules lists the web-shell rules.
func Rules() []Rule { return append([]Rule(nil), rules...) }

// Match is a rule that matched a file.
type Match struct {
	Rule     string   `json:"rule" doc:"The rule's id"`
	Title    string   `json:"title" doc:"What the rule finds"`
	Severity Severity `json:"severity" enum:"critical,high,medium" doc:"How sure the rule is"`
	// Line is where it matched first, counting from 1.
	Line int `json:"line" doc:"The line it matched first, counting from 1"`
}

// phpExtensions are the names PHP runs files by, on Debian and on the
// web servers Racksail sets up.
var phpExtensions = map[string]bool{
	".php": true, ".php3": true, ".php4": true, ".php5": true, ".php7": true, ".php8": true,
	".phtml": true, ".pht": true, ".phps": true, ".inc": true, ".module": true,
}

// MaxRuleBytes bounds what the rules read of one file; shells are small,
// and what is larger is left to ClamAV.
const MaxRuleBytes = 4 << 20

// Scannable reports whether the rules look at a file of the name and size:
// PHP by its name, and any small file whose start shows PHP, as a shell
// hidden in an image does.
func Scannable(name string, size int64) bool {
	if size <= 0 || size > MaxRuleBytes {
		return false
	}
	return phpExtensions[strings.ToLower(path.Ext(name))] || size <= 1<<20
}

// LooksLikePHP reports whether content holds PHP at all; content without
// an opening tag never runs as PHP.
func LooksLikePHP(name string, content []byte) bool {
	if namedPHP(name) {
		return true
	}
	return hasOpenTag(content)
}

// namedPHP reports whether a file's name is one PHP runs files by.
func namedPHP(name string) bool { return phpExtensions[strings.ToLower(path.Ext(name))] }

// hasOpenTag reports whether content holds a PHP opening tag, <?php in any
// case, as PHP reads it, or <?=.
func hasOpenTag(content []byte) bool {
	for i := 0; ; {
		j := bytes.Index(content[i:], []byte("<?"))
		if j < 0 {
			return false
		}
		k := i + j + 2
		if k < len(content) && content[k] == '=' {
			return true
		}
		if k+3 <= len(content) && bytes.EqualFold(content[k:k+3], []byte("php")) {
			return true
		}
		i = k
	}
}

// ScanContent runs the rules over a file's contents and returns what
// matched, the surest first. Content that holds no PHP matches nothing.
// Only the rules whose strings the content holds run their expressions,
// over a lowered copy made once one does.
func ScanContent(name string, content []byte) []Match {
	if len(content) > MaxRuleBytes {
		content = content[:MaxRuleBytes]
	}
	if !LooksLikePHP(name, content) {
		return nil
	}
	n := needles()
	found := make([]bool, n.count)
	n.find(content, found)
	var out []Match
	var low *[]byte
	for _, r := range rules {
		if !r.needs.holds(found) {
			continue
		}
		var loc []int
		if r.re != nil {
			if low == nil {
				low = lowered.Get().(*[]byte)
				*low = lowerASCII(*low, content)
			}
			loc = r.re.FindIndex(*low)
		} else {
			loc = r.find(content)
		}
		if loc == nil {
			continue
		}
		out = append(out, Match{Rule: r.ID, Title: r.Title, Severity: r.Severity, Line: 1 + bytes.Count(content[:loc[0]], []byte("\n"))})
	}
	if low != nil {
		lowered.Put(low)
	}
	return out
}

// worst returns the surest of matches.
func worst(matches []Match) Match {
	best := matches[0]
	for _, m := range matches[1:] {
		if m.Severity.rank() < best.Severity.rank() {
			best = m
		}
	}
	return best
}

// ruleByID returns a rule by its id.
func ruleByID(id string) (Rule, bool) {
	for _, r := range rules {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
}
