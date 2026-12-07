package render

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Postfix's master process, the postfix command and the local and virtual
// delivery agents run as root, and every daemon opens its lookup tables
// and settings files as root before it drops root's rights. What all of
// them run, load and write that way is decided by main.cf and master.cf:
// the directories programs and libraries come from, the environment
// processes get, a debugger command, the daemons services run and with
// which rights, the users Postfix runs and delivers as, where local and
// virtual deliver and what they run, the aliases local reads, the lookup
// tables root opens, the files they come from and the settings files of
// the libraries it loads.
// Racksail keeps all of that as Postfix or the module has it, so a hook's
// patch can't change it, and the agent writes Postfix's directory only
// from settings and services that pass these checks, in files that pass
// them too as Postfix reads them (mail.ConfigurePostfix).

// protectedSettings are the main.cf settings that decide what Postfix
// runs, loads or writes as root or as the users mail is for, with the one
// value each may have, "" meaning the setting stays out of main.cf.
var protectedSettings = map[string]string{
	// Where Postfix's programs, libraries, queue and logs are, the
	// environment and debugger its processes get and the users it runs as.
	"alternate_config_directories": "",
	"command_directory":            "",
	"config_directory":             "",
	"daemon_directory":             "",
	"data_directory":               "",
	"debugger_command":             "",
	"default_privs":                "",
	"export_environment":           "",
	"html_directory":               "no",
	"import_environment":           "",
	"mail_owner":                   "",
	"maillog_file":                 "",
	"maillog_file_compressor":      "",
	"maillog_file_permissions":     "",
	"maillog_file_prefixes":        "",
	"mailq_path":                   "",
	"manpage_directory":            "no",
	"meta_directory":               "",
	"multi_instance_directories":   "",
	"multi_instance_enable":        "",
	"multi_instance_group":         "",
	"multi_instance_name":          "",
	"multi_instance_wrapper":       "",
	"newaliases_path":              "",
	"process_id_directory":         "",
	"queue_directory":              "",
	"readme_directory":             "no",
	"sample_directory":             "no",
	"sendmail_path":                "",
	"setgid_group":                 "",
	"shlib_directory":              "",
	"virtual_minimum_uid":          "",

	// Where local delivers and what it runs, as root for root's mail and
	// as each user for theirs, and the aliases it reads as root, which
	// newaliases also rebuilds as root.
	"alias_database":              "hash:/etc/aliases",
	"alias_maps":                  "hash:/etc/aliases",
	"allow_mail_to_commands":      "",
	"allow_mail_to_files":         "",
	"command_execution_directory": "",
	"command_expansion_filter":    "",
	"forward_path":                "",
	"home_mailbox":                "",
	"local_command_shell":         "",
	"mail_spool_directory":        "",
	"mailbox_command":             "",
	"mailbox_command_maps":        "",
	"strict_mailbox_ownership":    "",

	// Where virtual delivers and as whom.
	"virtual_gid_maps":     "",
	"virtual_mailbox_base": "",
	"virtual_uid_maps":     "",

	// The settings files of OpenSSL and Cyrus SASL, which daemons read as
	// root and which can have the library load a module.
	"cyrus_sasl_config_path": SASLDir,
	"smtpd_sasl_type":        "cyrus",
	"tls_config_file":        "",
	"tls_config_name":        "",
}

// shape is what a shaped setting may hold, with an example.
type shape struct {
	pattern *lazyregexp.Regexp
	example string
}

// saslName is the name of a SASL application, whose settings are a file
// of that name in cyrus_sasl_config_path.
var saslName = shape{lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`), "smtpd"}

// shapedSettings may change only within a shape: the SASL paths name
// Cyrus SASL's settings in the sasl directory, which daemons read as root,
// so they are names rather than paths, and the type of the caches, which
// their values may name (cacheValue), is one the caches take, never a
// table whose library reads settings of its own.
var shapedSettings = map[string]shape{
	"smtpd_sasl_path":       saslName,
	"smtp_sasl_path":        saslName,
	"lmtp_sasl_path":        saslName,
	"default_cache_db_type": {lazyregexp.New(`^(btree|lmdb|hash|sdbm)$`), "btree"},
}

// Every other setting of a directory or a program's path, the environment
// and the instances and log files of Postfix's own keeps Postfix's
// default, whatever new settings of those Postfix comes to have.
var (
	rootSuffixes = []string{"_directory", "_directories", "_path", "_environment"}
	rootPrefixes = []string{"multi_instance_", "maillog_file"}
)

// The caches verify(8), postscreen(8) and tlsmgr(8) open, making them if
// need be, before they drop root's rights, and the random state tlsmgr(8)
// writes as root: a .db or .lmdb file, or any file, elsewhere would be
// made or overwritten as root, so they stay files of Postfix's data
// directory, under a name of their own, given as $data_directory/name, as
// Postfix's defaults are, or by its path.
var (
	rootCaches      = []string{"address_verify_map"}
	rootCacheSuffix = []string{"_cache_map", "_cache_database", "_cache_name"}
	cacheValue      = lazyregexp.New(`^(proxy:)?(btree|lmdb|hash|sdbm|` + postfixVariable("default_cache_db_type") + `):` + dataFile + `$`)
	randomState     = "tls_random_exchange_name"
	randomValue     = lazyregexp.New(`^` + dataFile + `$`)
)

// dataFile is a file of Postfix's data directory, by a name of its own.
var dataFile = `(` + postfixVariable("data_directory") + `|` + postfixDataDir + `)/[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}`

// postfixVariable matches a setting's value named as Postfix expands it:
// $name, ${name} or $(name).
func postfixVariable(name string) string {
	return `\$(` + name + `|\{` + name + `\}|\(` + name + `\))`
}

// unsafeTables are the lookup tables whose libraries read settings of
// their own, which can have them load a module or create a file: MySQL's
// option files and plugins, PostgreSQL's service files and URIs, LDAP's
// and MongoDB's settings, SQLite's databases and memcache's backup
// tables. Daemons open their tables as root, and local and virtual keep
// root's rights, so no value names one, behind proxy: and the like too.
var unsafeTables = lazyregexp.New(`(?i)(^|[^a-z0-9_])(mysql|pgsql|ldap|sqlite|memcache|mongodb)[ \t]*:`)

// fileTables find the lookup tables Postfix reads from a file, and the
// file each names. Daemons open their tables as root, and a
// table of keys and values answers with what its file says, in where mail
// goes, in what clients are told and in the password the SMTP client
// signs in to a relay with, so a table's file is one of Postfix's own
// (tableFile), never one root keeps from the panel. Rules given in braces,
// as in pcre:{ {/^x/ REJECT} }, read no file.
var fileTables = lazyregexp.New(`(?i)(^|[^a-z0-9_])(btree|cdb|cidr|dbm|hash|lmdb|pcre|regexp|sdbm|texthash)[ \t]*:(\{|[^, \t\r\n{}]*)`)

// postfixDataDir is Postfix's data directory, where its caches are;
// data_directory stays as Postfix has it.
const postfixDataDir = "/var/lib/postfix"

// tableFile reports whether a lookup table may come from a file: one in
// Postfix's directory, which only the package and ConfigurePostfix write,
// one in its data directory, or root's aliases.
func tableFile(name string) bool {
	if name == "/etc/aliases" {
		return true
	}
	return path.Clean(name) == name && (strings.HasPrefix(name, PostfixDir+"/") || strings.HasPrefix(name, postfixDataDir+"/"))
}

// reference is another setting's value, named on its own. Postfix puts it
// in before it reads the tables in a value, so a reference run together
// with other text could piece together a table no value names.
var reference = lazyregexp.New(`^\$([A-Za-z0-9_]+|\{[A-Za-z0-9_]+\}|\([A-Za-z0-9_]+\))$`)

// checkSetting checks a setting of main.cf, or one a service's -o option
// overrides: a cache or the random state only in Postfix's data
// directory, a protected setting only at its own value, a shaped one
// within its shape, no other setting that decides where Postfix's
// programs, environment, instances or logs are, and every value without a
// table root mustn't open, another setting run together with other text,
// or a table of a file root mustn't read.
func checkSetting(what, name, value string) error {
	if name == randomState {
		if value == "" || randomValue.MatchString(value) {
			return nil
		}
		return fmt.Errorf("%s: %s is a file tlsmgr writes as root, so it stays in Postfix's data directory, such as $data_directory/prng_exch, not %q", what, name, value)
	}
	if slices.Contains(rootCaches, name) || slices.ContainsFunc(rootCacheSuffix, func(s string) bool { return strings.HasSuffix(name, s) }) {
		if value == "" || cacheValue.MatchString(value) {
			return nil
		}
		return fmt.Errorf("%s: %s is a cache Postfix opens as root, so it stays in Postfix's data directory, such as btree:$data_directory/verify_cache, not %q", what, name, value)
	}
	if want, ok := protectedSettings[name]; ok && (want == "" || value != want) {
		if want == "" {
			return fmt.Errorf("%s: %s decides what Postfix runs, loads or writes as root or as the users mail is for, so Racksail leaves it as Postfix has it", what, name)
		}
		return fmt.Errorf("%s: %s decides what Postfix runs, loads or writes as root or as the users mail is for, so it stays %q", what, name, want)
	}
	_, protected := protectedSettings[name]
	shaped, ok := shapedSettings[name]
	switch {
	case ok && !shaped.pattern.MatchString(value):
		return fmt.Errorf("%s: %s names what root reads, so it is a name such as %s, not %q", what, name, shaped.example, value)
	case !protected && !ok && (slices.ContainsFunc(rootSuffixes, func(s string) bool { return strings.HasSuffix(name, s) }) ||
		slices.ContainsFunc(rootPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })):
		return fmt.Errorf("%s: %s decides what Postfix runs, loads or writes as root, so Racksail leaves it as Postfix has it", what, name)
	}
	if m := unsafeTables.FindStringSubmatch(value); m != nil {
		return fmt.Errorf("%s: %s opens a %s: table, whose library reads settings of its own as root, so Racksail doesn't let Postfix open one", what, name, strings.ToLower(m[2]))
	}
	for _, word := range strings.FieldsFunc(value, listSeparator) {
		if strings.Contains(word, "$") && !reference.MatchString(word) {
			return fmt.Errorf("%s: %s runs %q together with other text; name another setting only on its own, as in $myhostname", what, name, word)
		}
	}
	for _, m := range fileTables.FindAllStringSubmatch(value, -1) {
		if m[3] != "{" && !tableFile(m[3]) {
			return fmt.Errorf("%s: %s reads %q as root and answers with what it says, so its tables are files of %s or %s, or /etc/aliases", what, name, m[3], PostfixDir, postfixDataDir)
		}
	}
	return nil
}

// listSeparator separates the parts of a Postfix list.
func listSeparator(r rune) bool { return strings.ContainsRune(","+blanks, r) }

// daemons are the programs master.cf may run, true for those that keep
// root's rights: Postfix's own daemons, which drop them as they start,
// and local and virtual, which deliver as the users mail is for and so
// are the only ones whose unpriv may be n. Postfix's other programs stay
// out: pipe and spawn run whatever command master.cf gives them as a user
// it names, and post-install, postfix-script and the like change
// Postfix's files as root.
var daemons = map[string]bool{
	"anvil": false, "bounce": false, "cleanup": false, "discard": false, "dnsblog": false, "error": false,
	"flush": false, "lmtp": false, "oqmgr": false, "pickup": false, "postlogd": false, "postscreen": false,
	"proxymap": false, "qmgr": false, "qmqpd": false, "scache": false, "showq": false, "smtp": false,
	"smtpd": false, "tlsmgr": false, "tlsproxy": false, "trivial-rewrite": false, "verify": false,
	"local": true, "virtual": true,
}

// masterService is a service of master.cf: its name and type, the columns
// between them and its daemon, and the daemon with its arguments, as
// Postfix's master splits them.
type masterService struct {
	name, typ                                string
	private, unpriv, chroot, wakeup, maxproc string
	command                                  string
	args                                     []string
}

// check checks a service: one of the daemons, keeping root's rights only
// where it needs them, and given nothing but -v and -o settings checked as
// main.cf's are.
func (s masterService) check() error {
	what := "service " + s.name + "/" + s.typ
	var errs []error
	if !servicePattern.MatchString(s.name + "/" + s.typ) {
		errs = append(errs, fmt.Errorf("%q isn't a Postfix service and type", s.name+"/"+s.typ))
	}
	for _, c := range [][2]string{{"private", s.private}, {"unpriv", s.unpriv}, {"chroot", s.chroot}} {
		if !flagPattern.MatchString(c[1]) {
			errs = append(errs, fmt.Errorf("%s: %s is y, n or -, not %q", what, c[0], c[1]))
		}
	}
	if !wakeupPattern.MatchString(s.wakeup) {
		errs = append(errs, fmt.Errorf("%s: wakeup is - or a number of seconds, not %q", what, s.wakeup))
	}
	if !maxprocPattern.MatchString(s.maxproc) {
		errs = append(errs, fmt.Errorf("%s: maxproc is - or a number, not %q", what, s.maxproc))
	}
	root, ok := daemons[s.command]
	switch {
	case s.command == "pipe" || s.command == "spawn":
		errs = append(errs, fmt.Errorf("%s: %s runs whatever command master.cf gives it, as a user master.cf names, so Racksail doesn't run it", what, s.command))
	case !ok:
		errs = append(errs, fmt.Errorf("%s: %q isn't one of the Postfix daemons Racksail runs", what, s.command))
	case !root && s.unpriv == "n":
		errs = append(errs, fmt.Errorf("%s: %s drops root's rights as it starts, so its unpriv stays - or y", what, s.command))
	}
	for i := 0; i < len(s.args); i++ {
		var opt string
		switch arg := s.args[i]; {
		case arg == "-v":
			continue
		case arg == "-o" && i+1 < len(s.args):
			i++
			opt = s.args[i]
		case strings.HasPrefix(arg, "-o") && len(arg) > 2:
			opt = arg[2:]
		default:
			errs = append(errs, fmt.Errorf("%s: %q isn't an argument Racksail gives Postfix's daemons", what, arg))
			continue
		}
		name, value, ok := strings.Cut(opt, "=")
		name, value = strings.Trim(name, space), strings.Trim(value, space)
		if !ok || !settingPattern.MatchString(name) {
			errs = append(errs, fmt.Errorf("%s: -o %q isn't a setting and its value", what, opt))
			continue
		}
		errs = append(errs, checkSetting(what, name, value))
	}
	return errors.Join(errs...)
}

// blanks separate master.cf's columns and arguments, and the parts of
// Postfix's lists.
const blanks = " \t\r\n"

// space is what Postfix and Cyrus SASL take for white space where a line,
// a setting's name or its value starts and ends: the C library's, not
// Unicode's.
const space = " \t\n\v\f\r"

// masterFields splits a service of master.cf as Postfix's master does:
// eight columns at white space, then the daemon's arguments.
func masterFields(line string) (cols, args []string, err error) {
	rest := line
	for len(cols) < 8 {
		rest = strings.TrimLeft(rest, blanks)
		if rest == "" {
			return cols, nil, nil
		}
		end := strings.IndexAny(rest, blanks)
		if end < 0 {
			end = len(rest)
		}
		cols, rest = append(cols, rest[:end]), rest[end:]
	}
	args, err = postfixArgs(rest)
	return cols, args, err
}

// postfixArgs splits a daemon's arguments as Postfix's master does: at
// white space outside { } groups, an argument that starts with { being
// what its braces hold, trimmed, as in -o { smtpd_banner = $myhostname }.
func postfixArgs(s string) ([]string, error) {
	var out []string
	for {
		s = strings.TrimLeft(s, blanks)
		if s == "" {
			return out, nil
		}
		level, end := 0, len(s)
		for i := 0; i < len(s) && end == len(s); i++ {
			switch c := s[i]; {
			case c == '{':
				level++
			case c == '}' && level > 0:
				level--
			case level == 0 && strings.IndexByte(blanks, c) >= 0:
				end = i
			}
		}
		arg := s[:end]
		s = s[end:]
		if strings.HasPrefix(arg, "{") {
			if !closedAtEnd(arg) {
				return out, fmt.Errorf("%q needs the } of its { at its end", arg)
			}
			arg = strings.Trim(arg[1:len(arg)-1], space)
		}
		out = append(out, arg)
	}
}

// closedAtEnd reports whether the { that starts s is closed by its last
// character.
func closedAtEnd(s string) bool {
	level := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			level++
		case '}':
			if level--; level == 0 {
				return i == len(s)-1
			}
		}
	}
	return false
}

// postfixFiles are the files of Postfix's directory Racksail writes:
// main.cf, master.cf, its own lookup tables, in formats that hold keys and
// values and nothing else, and Cyrus SASL's settings. Postfix loads
// libraries dynamicmaps.cf names and the postfix command sets permissions
// as postfix-files says, both as root, so those and every other file
// there stay the package's.
var postfixFiles = lazyregexp.New(`^(main\.cf|master\.cf|racksail-[a-z0-9-]{1,64}\.(cidr|regexp|pcre|texthash)|sasl/[a-z0-9_-]{1,64}\.conf)$`)

// CheckPostfixFile checks a file the agent writes into Postfix's directory,
// named relative to it: only the files Racksail writes there, main.cf and
// master.cf with nothing in them that changes what Postfix runs, loads or
// writes as root, and Cyrus SASL's settings with only what Racksail gives
// it.
func CheckPostfixFile(name string, content []byte) error {
	if !postfixFiles.MatchString(name) {
		return fmt.Errorf("%s/%s isn't a file Racksail writes for Postfix", PostfixDir, name)
	}
	switch {
	case name == "main.cf":
		return checkMainText(string(content))
	case name == "master.cf":
		return checkMasterText(string(content))
	case strings.HasPrefix(name, "sasl/"):
		return checkSASLText(name, string(content))
	}
	return nil
}

// logicalLines reads Postfix's files as Postfix does: a line that starts
// with white space continues the one before, joined to it as it is, and
// comments and lines of nothing but white space are left out, between the
// parts of one line too.
func logicalLines(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		if rest := strings.TrimLeft(line, space); rest == "" || rest[0] == '#' {
			continue
		}
		if strings.IndexByte(space, line[0]) >= 0 && len(out) > 0 {
			out[len(out)-1] += line
			continue
		}
		out = append(out, line)
	}
	for i, line := range out {
		out[i] = strings.Trim(line, space)
	}
	return out
}

func checkMainText(text string) error {
	var errs []error
	for _, line := range logicalLines(text) {
		name, value, ok := strings.Cut(line, "=")
		name, value = strings.Trim(name, space), strings.Trim(value, space)
		if !ok || !settingPattern.MatchString(name) {
			errs = append(errs, fmt.Errorf("main.cf: %q isn't a Postfix setting", line))
			continue
		}
		errs = append(errs, checkSetting("main.cf", name, value))
	}
	return errors.Join(errs...)
}

func checkMasterText(text string) error {
	var errs []error
	for _, line := range logicalLines(text) {
		cols, args, err := masterFields(line)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("master.cf: %w", err))
		case len(cols) < 8:
			errs = append(errs, fmt.Errorf("master.cf: %q isn't a service", line))
		default:
			errs = append(errs, masterService{
				name: cols[0], typ: cols[1], private: cols[2], unpriv: cols[3], chroot: cols[4], wakeup: cols[5], maxproc: cols[6],
				command: cols[7], args: args,
			}.check())
		}
	}
	return errors.Join(errs...)
}

// saslSettings are what Racksail gives Cyrus SASL, which smtpd reads as
// root: passwords checked over saslauthd's protocol on a socket, and the
// mechanisms offered. Options that pick plugins or name other files stay
// out.
var saslSettings = map[string]*lazyregexp.Regexp{
	"pwcheck_method": lazyregexp.New(`^saslauthd$`),
	"saslauthd_path": lazyregexp.New(`^/[A-Za-z0-9_./-]{1,200}$`),
	"mech_list":      lazyregexp.New(`^[A-Za-z0-9_-]{1,20}( [A-Za-z0-9_-]{1,20}){0,15}$`),
	"log_level":      lazyregexp.New(`^[0-7]$`),
}

// checkSASLText checks Cyrus SASL's settings line by line, as the library
// reads them: a name right before its colon, and a line longer than its
// buffer read as two.
func checkSASLText(name, text string) error {
	var errs []error
	for line := range strings.SplitSeq(text, "\n") {
		if len(line) > 1000 {
			errs = append(errs, fmt.Errorf("%s: a line is longer than Cyrus SASL reads at once", name))
			continue
		}
		line = strings.TrimLeft(line, space)
		if line == "" || line[0] == '#' {
			continue
		}
		key, value, _ := strings.Cut(line, ":")
		value = strings.Trim(value, space)
		if shape, ok := saslSettings[key]; !ok || !shape.MatchString(value) {
			errs = append(errs, fmt.Errorf("%s: %q isn't a setting Racksail gives Cyrus SASL", name, line))
		}
	}
	return errors.Join(errs...)
}
