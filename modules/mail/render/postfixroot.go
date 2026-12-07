package render

import (
	"errors"
	"fmt"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Postfix's master process and the postfix command run as root, and what
// they run, load and write as root is decided by main.cf and master.cf:
// the directories programs and libraries come from, the environment its
// processes get, a debugger command, the users its services become and the
// files root logs to. Racksail never changes those, so neither a hook's
// patch nor the files the agent is given may: the agent writes Postfix's
// directory only once these checks pass.

// protectedSettings are the main.cf settings that decide what Postfix runs
// or writes as root, with the one value each may have, "" meaning the
// setting stays out of main.cf.
var protectedSettings = map[string]string{
	"alternate_config_directories": "",
	"command_directory":            "",
	"config_directory":             "",
	"daemon_directory":             "",
	"data_directory":               "",
	"debugger_command":             "",
	"default_privs":                "",
	"export_environment":           "",
	"html_directory":               "",
	"import_environment":           "",
	"mail_owner":                   "",
	"maillog_file":                 "",
	"maillog_file_compressor":      "",
	"maillog_file_permissions":     "",
	"maillog_file_prefixes":        "",
	"mailq_path":                   "",
	"manpage_directory":            "",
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
	"sample_directory":             "",
	"sendmail_path":                "",
	"setgid_group":                 "",
	"shlib_directory":              "",
	"virtual_minimum_uid":          "",
}

// checkSetting refuses a protected setting at a value of its own, in
// main.cf or as a service's -o option.
func checkSetting(what, name, value string) error {
	want, ok := protectedSettings[name]
	if !ok || (want != "" && value == want) {
		return nil
	}
	if want == "" {
		return fmt.Errorf("%s: %s decides what Postfix runs or writes as root, so Racksail leaves it as Postfix has it", what, name)
	}
	return fmt.Errorf("%s: %s decides what Postfix runs or writes as root, so it stays %q", what, name, want)
}

// commandPattern is a program of Postfix's own, which master runs from
// its daemon directory.
var commandPattern = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)

// postfixFiles are the files of Postfix's directory Racksail writes:
// main.cf, master.cf, its own lookup tables and Cyrus SASL's settings.
// Postfix loads libraries dynamicmaps.cf names and the postfix command
// sets permissions as postfix-files says, both as root, so those and every
// other file there stay the package's.
var postfixFiles = lazyregexp.New(`^(main\.cf|master\.cf|racksail-[a-z0-9-]{1,64}\.[a-z]{1,16}|sasl/[a-z0-9_-]{1,64}\.conf)$`)

// CheckPostfixFile checks a file the agent writes into Postfix's directory,
// named relative to it: only the files Racksail writes there, and main.cf
// and master.cf with nothing in them that decides what Postfix runs or
// writes as root.
func CheckPostfixFile(name string, content []byte) error {
	if !postfixFiles.MatchString(name) {
		return fmt.Errorf("%s/%s isn't a file Racksail writes for Postfix", PostfixDir, name)
	}
	switch name {
	case "main.cf":
		return checkMainText(string(content))
	case "master.cf":
		return checkMasterText(string(content))
	}
	return nil
}

// logicalLines joins Postfix's continuation lines, which start with white
// space, to the line before, leaving out comments and blank lines.
func logicalLines(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" || strings.HasPrefix(trimmed, "#"):
			continue
		case line[0] == ' ' || line[0] == '\t':
			if len(out) > 0 {
				out[len(out)-1] += " " + trimmed
				continue
			}
		}
		out = append(out, trimmed)
	}
	return out
}

func checkMainText(text string) error {
	var errs []error
	for _, line := range logicalLines(text) {
		name, value, ok := strings.Cut(line, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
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
		fields := strings.Fields(line)
		if len(fields) < 8 {
			errs = append(errs, fmt.Errorf("master.cf: %q isn't a service", line))
			continue
		}
		errs = append(errs, checkService(fields[0]+"/"+fields[1], fields[7], fields[8:]))
	}
	return errors.Join(errs...)
}

// checkService checks a master.cf service's program and the settings its
// -o options override, in either of Postfix's ways of writing them.
func checkService(name, command string, args []string) error {
	what := "service " + name
	if !commandPattern.MatchString(command) {
		return fmt.Errorf("%s: %q isn't one of Postfix's programs", what, command)
	}
	var errs []error
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var opt string
		switch {
		case arg == "-o" && i+1 < len(args) && args[i+1] == "{":
			var words []string
			for i += 2; i < len(args) && args[i] != "}"; i++ {
				words = append(words, args[i])
			}
			opt = strings.Join(words, " ")
		case arg == "-o" && i+1 < len(args):
			i++
			opt = args[i]
		case strings.HasPrefix(arg, "-o") && len(arg) > 2:
			opt = arg[2:]
		case arg == "-o":
			errs = append(errs, fmt.Errorf("%s: -o needs a setting", what))
			continue
		default:
			continue
		}
		key, value, _ := strings.Cut(opt, "=")
		errs = append(errs, checkSetting(what, strings.TrimSpace(key), strings.TrimSpace(value)))
	}
	return errors.Join(errs...)
}
