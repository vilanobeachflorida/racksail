package sim

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

// The simulated Apache reads a configuration as the real one does, when it
// is asked to check it and when a service starts with it. It knows the
// directives Racksail writes and the module each comes from, and refuses any
// other, so a configuration that needs a module loads it.

const apachePath = "/usr/sbin/apache2"

// apacheModuleDir is where Debian's Apache has its modules.
const apacheModuleDir = "/usr/lib/apache2/modules/"

// apacheDirectives are the directives and sections the simulated Apache
// knows, each with the module that brings it, which is empty for what is
// built in.
var apacheDirectives = map[string]string{
	"AccessFileName": "", "AddDefaultCharset": "", "AllowOverride": "", "DefaultRuntimeDir": "", "DocumentRoot": "", "ErrorDocument": "",
	"ErrorLog": "", "ErrorLogFormat": "", "KeepAlive": "", "KeepAliveTimeout": "", "LimitRequestBody": "", "LoadModule": "",
	"LogLevel": "", "Mutex": "", "Options": "", "ServerAlias": "", "ServerName": "", "ServerRoot": "", "ServerSignature": "",
	"ServerTokens": "", "SetHandler": "", "Timeout": "", "TraceEnable": "",
	"<Directory": "", "<Files": "", "<FilesMatch": "", "<Limit": "", "<LimitExcept": "", "<Location": "", "<LocationMatch": "", "<VirtualHost": "",

	"Listen": "mpm_event", "MaxRequestWorkers": "mpm_event", "MaxSpareThreads": "mpm_event", "MinSpareThreads": "mpm_event",
	"PidFile": "mpm_event", "ServerLimit": "mpm_event", "StartServers": "mpm_event", "ThreadsPerChild": "mpm_event",

	"Alias": "alias", "AuthBasicProvider": "auth_basic", "AuthGroupFile": "authz_groupfile", "AuthName": "authn_core", "AuthType": "authn_core",
	"AuthUserFile": "authn_file", "AuthzSendForbiddenOnFailure": "authz_core", "BrowserMatch": "setenvif", "Dav": "dav", "DavLockDB": "dav_fs",
	"DirectoryIndex": "dir", "ProxySet": "proxy", "<Proxy": "proxy", "RemoteIPHeader": "remoteip", "RemoteIPInternalProxy": "remoteip",
	"Require": "authz_core", "SetEnvIf": "setenvif", "TypesConfig": "mime",
}

func init() {
	RegisterProgram(apachePath, simApache)
	RegisterServiceCheck(apacheStarts)
}

// simApache answers apache2 -t -f, which checks a configuration.
func simApache(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) != 3 || cmd.Args[0] != "-t" || cmd.Args[1] != "-f" {
		return system.Output{ExitCode: 1, Stderr: []byte("usage: apache2 -t -f <config file>\n")}, nil
	}
	conf, err := m.Backend().Files.ReadFile(ctx, cmd.Args[2], 0)
	if err == nil {
		err = checkApache(cmd.Args[2], conf)
	} else {
		err = fmt.Errorf("apache2: Could not open configuration file %s: No such file or directory", cmd.Args[2])
	}
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
	}
	return system.Output{Stderr: []byte("Syntax OK\n")}, nil
}

// apacheStarts is the ServiceCheck of services that run Apache with a
// configuration of their own.
func apacheStarts(s ServiceStart) error {
	args := s.Args()
	if len(args) < 3 || args[0] != apachePath || args[1] != "-f" {
		return nil
	}
	conf, err := s.ReadFile(args[2])
	if err != nil {
		return fmt.Errorf("apache2: Could not open configuration file %s: No such file or directory", args[2])
	}
	return checkApache(args[2], conf)
}

// checkApache returns what Apache refuses in a configuration.
func checkApache(name string, conf []byte) error {
	lines := strings.Split(string(conf), "\n")
	refuse := func(i int, format string, args ...any) error {
		return fmt.Errorf("AH00526: Syntax error on line %d of %s: %s", i+1, name, fmt.Sprintf(format, args...))
	}
	// Apache loads the modules as it reads the file and looks at the other
	// directives once it has read all of it, so they may come first.
	loaded := map[string]bool{"": true}
	for i, line := range lines {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "LoadModule ")
		if !ok {
			continue
		}
		args := strings.Fields(rest)
		if len(args) != 2 {
			return refuse(i, "LoadModule takes two arguments, a module name and the name of a shared object file to load it from")
		}
		module, ok := strings.CutPrefix(args[1], apacheModuleDir+"mod_")
		module, isFile := strings.CutSuffix(module, ".so")
		if !ok || !isFile || !debian.HasApacheModule(module) {
			return refuse(i, "Cannot load %s into server: %s: cannot open shared object file: No such file or directory", args[1], args[1])
		}
		loaded[module] = true
	}
	var open []string
	listens := false
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		word, rest, _ := strings.Cut(line, " ")
		if section, ok := strings.CutPrefix(word, "</"); ok {
			section = strings.TrimSuffix(section, ">")
			if len(open) == 0 || open[len(open)-1] != section {
				return refuse(i, "</%s> without matching <%s> section", section, section)
			}
			open = open[:len(open)-1]
			continue
		}
		module, known := apacheDirectives[word]
		if !known || !loaded[module] {
			return refuse(i, "Invalid command '%s', perhaps misspelled or defined by a module not included in the server configuration", word)
		}
		switch word {
		case "Listen":
			listens = true
		case "ErrorLog":
			if log := strings.Trim(rest, `" `); LeadsToJournal(log) {
				return refuse(i, "AH02291: Cannot access directory '%s/' for main error log", path.Dir(log))
			}
		}
		if section, ok := strings.CutPrefix(word, "<"); ok {
			open = append(open, section)
		}
	}
	switch {
	case len(open) > 0:
		return fmt.Errorf("AH00526: Syntax error in %s: <%s> was not closed", name, open[len(open)-1])
	case !loaded["mpm_event"]:
		return errors.New("AH00534: apache2: Configuration error: No MPM loaded")
	case !listens:
		return errors.New("no listening sockets available, shutting down")
	}
	return nil
}
