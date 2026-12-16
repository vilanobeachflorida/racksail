package web

import (
	"bytes"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Sites that rely on .htaccess files are served by an Apache of their
// account's own, running as the account in its sandbox behind the edge,
// with each site's PHP in its own PHP-FPM as for every PHP site. Apache
// sleeps when idle like a site and pulls in its sites' PHP when it wakes.

// apacheModules are the modules the account's Apache loads: what .htaccess
// files commonly use, and what reaches PHP-FPM. Debian builds in some that
// others have to load, such as unixd and log_config, and has no files for
// them.
var apacheModules = []string{
	"mpm_event", "mime", "dir", "alias", "env", "setenvif", "headers", "expires", "rewrite",
	"authz_core", "authz_host", "authz_user", "authz_groupfile", "authn_core", "authn_file", "auth_basic",
	"access_compat", "filter", "deflate", "proxy", "proxy_fcgi", "remoteip", "negotiation",
}

// apacheConfig is an account's Apache: its port and its sites.
type apacheConfig struct {
	Account string
	Port    int
	Sites   []*siteConfig
	// Binary is the server's racksail executable, which the wake proxy
	// in front of Apache runs.
	Binary string
}

// apacheRunDir is the Apache's runtime directory, relative to /run.
func apacheRunDir(account string) string { return "racksail-sites/apache-" + account }

// apacheLogName is the name the account's Apache logs under.
func apacheLogName(account string) string { return "apache-" + account }

// apacheEdgeSocket is the socket the edge reaches the account's Apache at.
func apacheEdgeSocket(account string) string {
	return path.Join(edgeSocketDir, "apache-"+account+".sock")
}

// renderApacheConf renders the account's Apache configuration.
func renderApacheConf(a apacheConfig) []byte {
	run := path.Join("/run", apacheRunDir(a.Account))
	listen := "127.0.0.1:" + strconv.Itoa(a.Port)
	var b bytes.Buffer
	fmt.Fprintf(&b, "# %s\n", system.GeneratedHeader)
	fmt.Fprintf(&b, "ServerRoot /etc/apache2\nDefaultRuntimeDir %s\nPidFile %s/apache2.pid\nMutex file:%s default\n", run, run, run)
	fmt.Fprintf(&b, "Listen %s\nServerName %s.localhost\nServerTokens Prod\nServerSignature Off\nTraceEnable Off\n", listen, a.Account)
	for _, m := range apacheModules {
		fmt.Fprintf(&b, "LoadModule %s_module /usr/lib/apache2/modules/mod_%s.so\n", m, m)
	}
	// The journal takes the log through syslog: a service's error output
	// leads there too, but has no path Apache could open.
	fmt.Fprintf(&b, "ErrorLog syslog:daemon:%s\nLogLevel warn\nTypesConfig /etc/mime.types\nAddDefaultCharset UTF-8\n", apacheLogName(a.Account))
	b.WriteString("StartServers 1\nServerLimit 4\nThreadsPerChild 25\nMinSpareThreads 5\nMaxSpareThreads 50\nMaxRequestWorkers 100\n")
	b.WriteString("Timeout 300\nKeepAlive On\nKeepAliveTimeout 5\n")
	b.WriteString("RemoteIPHeader X-Forwarded-For\nRemoteIPInternalProxy 127.0.0.1 ::1\n")
	b.WriteString("SetEnvIf X-Forwarded-Proto https HTTPS=on\n")
	b.WriteString("AccessFileName .htaccess\n<Directory />\n    AllowOverride None\n    Require all denied\n</Directory>\n")
	b.WriteString("<FilesMatch \"^\\.(ht|git|env)\">\n    Require all denied\n</FilesMatch>\n")
	for _, s := range a.Sites {
		names := append(append(slices.Clone(s.Hosts.Serve), s.Hosts.ServeAsk...), s.Hosts.Redirect...)
		names = append(names, s.Hosts.RedirectAsk...)
		fmt.Fprintf(&b, "\n<VirtualHost %s>\n", listen)
		fmt.Fprintf(&b, "    ServerName %s\n", s.Primary)
		for _, n := range names {
			if n != s.Primary {
				fmt.Fprintf(&b, "    ServerAlias %s\n", n)
			}
		}
		fmt.Fprintf(&b, "    DocumentRoot %s\n    DirectoryIndex index.php index.html index.htm\n", s.Root)
		fmt.Fprintf(&b, "    <Directory %s>\n        Options SymLinksIfOwnerMatch\n        AllowOverride All\n        Require all granted\n    </Directory>\n", s.Live)
		fmt.Fprintf(&b, "    <FilesMatch \"\\.php$\">\n        SetHandler \"proxy:unix:%s|fcgi://%s/\"\n    </FilesMatch>\n", s.appSocket(0, "php.sock"), s.Stem)
		// Every request gets a connection of its own: PHP-FPM gives each one
		// a process for as long as it is open, so kept connections would hold
		// them all, and more visitors at once than that would wait in vain.
		fmt.Fprintf(&b, "    <Proxy \"fcgi://%s/\">\n        ProxySet timeout=%d\n    </Proxy>\n", s.Stem, s.PHP.MaxExecutionS+30)
		b.WriteString("</VirtualHost>\n")
	}
	return b.Bytes()
}

// apacheUnits renders the account's Apache, which sleeps when idle. It starts
// its sites' PHP first, and without the PHP of one that fails, so that a
// broken site leaves the others alone.
func apacheUnits(a apacheConfig) (map[string][]byte, []string, error) {
	base := apacheBase(a.Account)
	var fpm []string
	for _, s := range a.Sites {
		fpm = append(fpm, s.Base+".service")
	}
	conf := path.Join(generatedDir, "apache", a.Account, "apache2.conf")
	sandbox := &system.Sandbox{User: a.Account, Group: a.Account, SocketBindAllow: []string{"tcp:" + strconv.Itoa(a.Port)}}
	for _, s := range a.Sites {
		if s.Legacy {
			sandbox.Legacy = true
		}
	}
	app := system.ServiceSpec{
		Description: "Apache for the .htaccess sites of " + a.Account,
		Wants:       fpm, After: fpm,
		ExecStart:    []string{"/usr/sbin/apache2", "-f", conf, "-D", "FOREGROUND"},
		ReloadSignal: system.SIGUSR1, RuntimeDirectory: apacheRunDir(a.Account),
		WorkingDirectory: system.AccountDir(a.Account), Slice: system.AccountSlice(a.Account), Restart: "on-failure",
		RestartDelay: 2 * time.Second, LogNamespace: a.Account, SyslogIdentifier: apacheLogName(a.Account), Sandbox: sandbox,
	}
	units, err := system.WakeSpec{
		Name: base, Description: app.Description, Socket: apacheEdgeSocket(a.Account), SocketGroup: edgeGroup,
		Upstream: "127.0.0.1:" + strconv.Itoa(a.Port), IdleTimeout: idleDefault, StartTimeout: startTimeout,
		Binary: a.Binary, App: app,
	}.Units()
	if err != nil {
		return nil, nil, err
	}
	return units, []string{base + ".socket"}, nil
}

// apacheConfPath is where an account's Apache configuration is.
func apacheConfPath(account string) string {
	return path.Join(generatedDir, "apache", account, "apache2.conf")
}

// apachePort is the port of an account's Apache: the lowest of its .htaccess
// sites', so it stays put while they do.
func apachePort(sites []*siteConfig) int {
	port := 0
	for _, s := range sites {
		if s.Port > 0 && (port == 0 || s.Port < port) {
			port = s.Port
		}
	}
	return port
}

// sortSites orders sites by name, so the configuration doesn't change with
// the order they were read in.
func sortSites(sites []*siteConfig) {
	slices.SortFunc(sites, func(a, b *siteConfig) int { return strings.Compare(a.Name, b.Name) })
}
