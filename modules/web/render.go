package web

import (
	"bytes"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Rendering is pure: a site's configuration in, the files, units and
// routes that make it run out. Golden files in testdata keep it honest.

// startTimeout is how long a sleeping site may take to start on the first
// request.
const startTimeout = 90 * time.Second

// alwaysIdle keeps the wake proxy of an always-on site from ever exiting.
const alwaysIdle = 8760 * time.Hour

// rendered is what a site needs on the server.
type rendered struct {
	Files []renderedFile
	// Units are unit files by name.
	Units map[string][]byte
	// Enable and Start are the units to start at boot and now.
	Enable []string
	Start  []string
	// Routes are the site's edge routes.
	Routes []edge.Route
}

// renderedFile is a configuration file.
type renderedFile struct {
	Path    string
	Content []byte
	Mode    uint32
	Group   string
}

// allowsWriteExecute reports whether a site's sandbox allows memory that is
// both writable and executable, which what compiles code as it runs needs: its
// runtime, or PHP with its JIT compiler on.
func (c *siteConfig) allowsWriteExecute() bool {
	return c.Runtime != nil && c.Runtime.JIT || c.PHP != nil && c.PHP.JIT
}

// sandboxFor is the confinement of a site's processes: its account's user,
// its own directory and its runtime's. It hides the system's spool, where
// Postfix's queue is, so Postfix's own sendmail, which can't hand mail over
// from inside the sandbox, says so at once rather than trying again every
// few seconds; the site sends with Racksail's.
func sandboxFor(c *siteConfig, port int) *system.Sandbox {
	s := &system.Sandbox{User: c.Account, Group: c.Account, BindPaths: []string{c.Dir}, Hidden: []string{spoolDir}, Legacy: c.Legacy, AllowWriteExecute: c.allowsWriteExecute()}
	if c.Runtime != nil && c.Runtime.Dir != "/usr" {
		s.BindReadOnlyPaths = append(s.BindReadOnlyPaths, c.Runtime.Dir)
	}
	if port > 0 {
		s.SocketBindAllow = []string{"tcp:" + strconv.Itoa(port)}
	}
	return s
}

// envFile is the site's environment, which systemd reads as root, so its
// secrets stay out of unit files and away from other accounts.
func renderEnvFile(env map[string]string) []byte {
	var b bytes.Buffer
	b.WriteString(system.GeneratedHeader + "\n")
	for _, k := range slices.Sorted(maps.Keys(env)) {
		v := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ", "\r", " ", "$", `\$`, "`", "\\`").Replace(env[k])
		fmt.Fprintf(&b, "%s=\"%s\"\n", k, v)
	}
	return b.Bytes()
}

// envFilePath is where a site's environment is.
func (c *siteConfig) envFilePath() string { return path.Join(c.ConfigDir, "env") }

// resolveArgv turns a command's first word into the program to run: a path
// within the live release, a tool of the site's runtime, or a program of
// the system.
func (c *siteConfig) resolveArgv(words []string) []string {
	if len(words) == 0 {
		return nil
	}
	prog, rest := words[0], words[1:]
	php := c.phpProgram()
	tool := func(name, file string) string {
		if t := c.Tools[name]; t != nil {
			return path.Join(t.Dir, file)
		}
		return path.Join(runtimeDir(name, "2"), file)
	}
	switch {
	case strings.HasPrefix(prog, "/"):
		return words
	case strings.Contains(prog, "/"):
		return append([]string{path.Join(c.Live, prog)}, rest...)
	}
	switch prog {
	case "php":
		return append([]string{php}, rest...)
	case "composer":
		return append([]string{php, tool(RuntimeComposer, "composer.phar")}, rest...)
	case "wp":
		return append([]string{php, tool(RuntimeWPCLI, "wp-cli.phar"), "--path=" + c.Root}, rest...)
	case "artisan":
		return append([]string{php, path.Join(c.Live, "artisan")}, rest...)
	case "node", "npm", "npx":
		if c.Runtime != nil && c.Runtime.Name == RuntimeNode {
			return append([]string{path.Join(c.Runtime.Dir, "bin", prog)}, rest...)
		}
	case "bun", "bunx":
		if c.Runtime != nil && c.Runtime.Name == RuntimeBun {
			return append([]string{path.Join(c.Runtime.Dir, "bun")}, rest...)
		}
	case "deno":
		if c.Runtime != nil && c.Runtime.Name == RuntimeDeno {
			return append([]string{path.Join(c.Runtime.Dir, "deno")}, rest...)
		}
	case "python", "python3":
		if c.Runtime != nil && c.Runtime.Name == RuntimePython {
			return append([]string{pythonOf(c.Runtime)}, rest...)
		}
	case "uv":
		return append([]string{tool(RuntimeUV, "uv")}, rest...)
	case "ruby", "bundle", "gem", "rake":
		if c.Runtime != nil && c.Runtime.Build != "" {
			return append([]string{path.Join(c.Runtime.Dir, "bin", prog)}, rest...)
		}
		if prog == "ruby" {
			prog = "ruby3.3"
		}
		return append([]string{"/usr/bin/" + prog}, rest...)
	}
	return append([]string{"/usr/bin/" + prog}, rest...)
}

// commandOf expands a process's placeholders and resolves its program.
func (c *siteConfig) commandOf(words []string, socket string, port int) []string {
	values := map[string]string{"socket": socket, "port": strconv.Itoa(port)}
	for k, v := range c.Hints {
		values[k] = v
	}
	for _, k := range []string{"wsgi", "asgi", "main"} {
		if _, ok := values[k]; !ok {
			values[k] = map[string]string{"wsgi": "app:app", "asgi": "main:app", "main": "index.js"}[k]
		}
	}
	return c.resolveArgv(expand(words, values))
}

// processEnv are the variables of one copy of the web process: where it
// listens, which the preset's variables may name too.
func processEnv(c *siteConfig, socket string, port int) map[string]string {
	env := map[string]string{}
	if port > 0 {
		env["PORT"] = strconv.Itoa(port)
	}
	if socket != "" {
		env["SOCKET"] = socket
	}
	if c.Preset != nil {
		for k, v := range c.Preset.Env {
			if strings.Contains(v, "{socket}") || strings.Contains(v, "{port}") {
				env[k] = strings.NewReplacer("{socket}", socket, "{port}", strconv.Itoa(port)).Replace(v)
			}
		}
	}
	return env
}

// renderSite renders what a site needs on the server.
func renderSite(c *siteConfig) (*rendered, error) {
	r := &rendered{Units: map[string][]byte{}}
	r.Files = append(r.Files, renderedFile{Path: c.envFilePath(), Content: renderEnvFile(c.Env), Mode: 0o600})
	if c.PHP != nil {
		fpm, ini := renderPHP(c)
		r.Files = append(r.Files,
			renderedFile{Path: path.Join(c.ConfigDir, "php-fpm.conf"), Content: fpm, Mode: 0o640, Group: c.Account},
			renderedFile{Path: path.Join(c.ConfigDir, "php.ini"), Content: ini, Mode: 0o640, Group: c.Account},
		)
		r.Files = append(r.Files, renderedFile{Path: path.Join(c.phpIniDir(), sandboxINI), Content: renderSandboxINI(c), Mode: 0o640, Group: c.Account})
		if c.packagedPHP() {
			r.Files = append(r.Files, renderedFile{Path: path.Join(c.binDir(), "php"), Content: renderPHPCommand(c), Mode: 0o750, Group: c.Account})
		}
	}
	r.Files = append(r.Files, renderedFile{Path: path.Join(c.binDir(), "sendmail"), Content: renderSendmailCommand(c), Mode: 0o750, Group: c.Account})
	if !c.Suspended {
		if err := renderProcesses(c, r); err != nil {
			return nil, err
		}
		if err := renderJobs(c, r); err != nil {
			return nil, err
		}
	}
	routes, err := siteRoutes(c)
	if err != nil {
		return nil, err
	}
	r.Routes = routes
	return r, nil
}

// phpFPM renders the PHP-FPM service of a PHP or Apache site.
func phpService(c *siteConfig) system.ServiceSpec {
	bin := "/usr/sbin/php-fpm" + c.Runtime.Version
	if c.Runtime.Build != "" {
		bin = path.Join(c.Runtime.Dir, "sbin", "php-fpm")
	}
	args := []string{bin, "--nodaemonize"}
	if !c.PHP.before(forceStderrSince) {
		args = append(args, "--force-stderr")
	}
	if c.PHP.JIT {
		// The settings in Debian's package of OPcache say off, and PHP reads
		// them after the site's php.ini.
		args = append(args, "--define", "opcache.jit="+jitMode)
	}
	return system.ServiceSpec{
		Description: "PHP for site " + c.Name + " of " + c.Account,
		Type:        "notify",
		ExecStart: append(args, "--fpm-config", path.Join(c.ConfigDir, "php-fpm.conf"),
			"--php-ini", path.Join(c.ConfigDir, "php.ini")),
		ReloadSignal: system.SIGUSR2, StopSignal: system.SIGQUIT, RuntimeDirectory: c.runDir(0),
		EnvironmentFiles: []string{c.envFilePath()}, WorkingDirectory: c.Dir,
		Slice: system.AccountSlice(c.Account), Restart: "on-failure", RestartDelay: 2 * time.Second,
		StopTimeout: 30 * time.Second, LogNamespace: c.Account, SyslogIdentifier: c.Stem,
		Limits: c.Limits, Sandbox: sandboxFor(c, 0),
	}
}

// renderProcesses renders the web process and the workers.
func renderProcesses(c *siteConfig, r *rendered) error {
	switch c.Stack {
	case StackPHP:
		// PHP-FPM is the web process; workers, such as Laravel's queue,
		// follow below.
		if err := addWake(c, r, c.Base, phpService(c), c.edgeSocket(0), c.appSocket(0, "php.sock")); err != nil {
			return err
		}
	case StackApache:
		// The account's Apache pulls the site's PHP in when it starts.
		svc := phpService(c)
		svc.StopWhenUnneeded = true
		svc.PartOf = []string{apacheBase(c.Account) + ".service"}
		unit, err := svc.Render()
		if err != nil {
			return err
		}
		r.Units[c.Base+".service"] = unit
	}
	for _, p := range c.Processes {
		for i := 0; i < p.Instances; i++ {
			name := c.unitName(p, i)
			if p.Type == ProcessWeb {
				socket, port := "", c.portOf(i)
				if p.Listen == "socket" {
					socket, port = c.appSocket(i, "app.sock"), 0
				}
				svc, err := appService(c, p, i, socket, port)
				if err != nil {
					return err
				}
				upstream := socket
				if upstream == "" {
					upstream = "127.0.0.1:" + strconv.Itoa(port)
				}
				if err := addWake(c, r, name, svc, c.edgeSocket(i), upstream); err != nil {
					return err
				}
				continue
			}
			svc := system.ServiceSpec{
				Description: "Worker " + p.Name + " of site " + c.Name + " of " + c.Account,
				ExecStart:   c.commandOf(p.Command, "", 0), EnvironmentFiles: []string{c.envFilePath()},
				WorkingDirectory: c.Live, Slice: system.AccountSlice(c.Account), Restart: "always", RestartDelay: 5 * time.Second,
				StopTimeout: 60 * time.Second, LogNamespace: c.Account, SyslogIdentifier: c.Stem + "-" + p.Name,
				Limits: c.Limits, Sandbox: sandboxFor(c, 0), WantedBy: []string{"multi-user.target"},
			}
			unit, err := svc.Render()
			if err != nil {
				return fmt.Errorf("worker %s: %w", p.Name, err)
			}
			r.Units[name+".service"] = unit
			r.Enable = append(r.Enable, name+".service")
			r.Start = append(r.Start, name+".service")
		}
	}
	return nil
}

// appService is the service of one copy of an application's web process.
func appService(c *siteConfig, p procConfig, instance int, socket string, port int) (system.ServiceSpec, error) {
	svc := system.ServiceSpec{
		Description: "Site " + c.Name + " of " + c.Account,
		ExecStart:   c.commandOf(p.Command, socket, port), Environment: processEnv(c, socket, port),
		EnvironmentFiles: []string{c.envFilePath()}, WorkingDirectory: c.Live, RuntimeDirectory: c.runDir(instance),
		Slice: system.AccountSlice(c.Account), Restart: "on-failure", RestartDelay: 2 * time.Second, StopTimeout: 30 * time.Second,
		LogNamespace: c.Account, SyslogIdentifier: c.Stem, Limits: c.Limits, Sandbox: sandboxFor(c, port),
	}
	if c.Stack == StackContainer {
		return containerService(c, svc, port)
	}
	if len(svc.ExecStart) == 0 {
		return svc, fmt.Errorf("the site's web process has no command")
	}
	return svc, nil
}

// containerService runs a container site's image with rootless Podman as
// the account. Podman needs the user namespaces the sandbox otherwise
// forbids, so the container's own isolation takes their place: the image
// runs without capabilities, read-only, with its port on loopback only.
func containerService(c *siteConfig, svc system.ServiceSpec, port int) (system.ServiceSpec, error) {
	inner := c.Container.Port
	if inner == 0 {
		inner = 8080
	}
	argv := []string{"/usr/bin/podman", "run", "--rm", "--replace", "--name", c.Stem, "--pull=newer",
		"--publish", "127.0.0.1:" + strconv.Itoa(port) + ":" + strconv.Itoa(inner),
		"--env-file", c.envFilePath(), "--cap-drop=all", "--security-opt=no-new-privileges", "--read-only",
		"--read-only-tmpfs", "--volume", path.Join(c.Dir, "shared") + ":/data:Z", "--sdnotify=conmon", c.Container.Image}
	if c.Container.Command != "" {
		words, err := checkCommand(c.Container.Command)
		if err != nil {
			return svc, err
		}
		argv = append(argv, words...)
	}
	svc.ExecStart, svc.Type = argv, "notify"
	return svc, nil
}

// addWake adds the socket, the wake proxy and the application of a process
// that sleeps when idle, or that runs all the time.
func addWake(c *siteConfig, r *rendered, name string, app system.ServiceSpec, edgeSocket, upstream string) error {
	idle := c.Idle
	if c.AlwaysOn {
		idle = alwaysIdle
	}
	units, err := system.WakeSpec{
		Name: name, Description: app.Description, Socket: edgeSocket, SocketGroup: edgeGroup, Upstream: upstream,
		IdleTimeout: idle, StartTimeout: startTimeout, Binary: c.Binary, App: app,
	}.Units()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if c.AlwaysOn {
		// An always-on application starts at boot and stays up whether or
		// not anyone uses it.
		app.Restart, app.WantedBy = "always", []string{"multi-user.target"}
		unit, err := app.Render()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		units[name+".service"] = unit
		r.Enable = append(r.Enable, name+".service")
		r.Start = append(r.Start, name+".service")
	}
	maps.Copy(r.Units, units)
	r.Enable = append(r.Enable, name+".socket")
	r.Start = append(r.Start, name+".socket")
	return nil
}

// renderJobs renders the scheduled jobs as services with timers.
func renderJobs(c *siteConfig, r *rendered) error {
	for _, j := range c.Jobs {
		name := c.Base + "-job-" + j.Name
		argv := c.commandOf(j.Command, "", 0)
		svc := system.ServiceSpec{
			Description: "Scheduled job " + j.Name + " of site " + c.Name + " of " + c.Account,
			Type:        "oneshot", ExecStart: argv, EnvironmentFiles: []string{c.envFilePath()},
			WorkingDirectory: c.Live, Slice: system.AccountSlice(c.Account), LogNamespace: c.Account,
			SyslogIdentifier: c.Stem + "-" + j.Name, Limits: c.Limits, Sandbox: sandboxFor(c, 0),
		}
		u, err := svc.Unit()
		if err != nil {
			return fmt.Errorf("job %s: %w", j.Name, err)
		}
		if j.Preset && strings.HasPrefix(argv[0], c.Live+"/") {
			// Not every site of the framework has the program, as Drupal's
			// don't all have Drush, and nobody asked for the job, so it's
			// skipped without it rather than failing every time.
			u.Section("Unit").Add("ConditionPathExists", argv[0])
		}
		u.Section("Service").Add("TimeoutStartSec", system.Seconds(j.Timeout))
		unit, err := u.Render()
		if err != nil {
			return err
		}
		timer, err := system.TimerSpec{
			Description: "Runs " + j.Name + " of site " + c.Name, OnCalendar: j.Events, Persistent: true,
			RandomizedDelay: 10 * time.Second, Unit: name + ".service", WantedBy: []string{"timers.target"},
		}.Render()
		if err != nil {
			return fmt.Errorf("job %s: %w", j.Name, err)
		}
		r.Units[name+".service"] = unit
		r.Units[name+".timer"] = timer
		r.Enable = append(r.Enable, name+".timer")
		r.Start = append(r.Start, name+".timer")
	}
	return nil
}

// routeTLS is how a set of hosts gets certificates.
func routeTLS(ask bool) edge.TLS {
	if ask {
		return edge.TLS{Mode: edge.TLSOnDemand, Ask: true}
	}
	return edge.TLS{Mode: edge.TLSAuto}
}

// within is the directory the edge keeps the files it serves for a site
// in: its account's own, which the account can't replace, while it can
// make anything below it, its site's root included, a link to anywhere.
func (c *siteConfig) within() string { return system.AccountDir(c.Account) }

// siteHandler is how the edge answers a site's requests.
func siteHandler(c *siteConfig) (edge.Handler, error) {
	switch c.Stack {
	case StackStatic:
		return edge.Handler{Type: edge.HandleStatic, Root: c.Root, Within: c.within()}, nil
	case StackPHP:
		h := edge.Handler{
			Type: edge.HandleFastCGI, Root: c.Root, Within: c.within(), Index: "index.php", WakeTimeout: startTimeout,
			Upstreams: []edge.Upstream{{Network: "unix", Address: c.edgeSocket(0)}},
		}
		if c.Preset != nil {
			for _, f := range c.Preset.Fronts {
				h.Fronts = append(h.Fronts, edge.Front{Path: f.Path, Index: f.Script})
			}
		}
		return h, nil
	case StackApache:
		return edge.Handler{
			Type: edge.HandleProxy, WakeTimeout: startTimeout,
			Upstreams: []edge.Upstream{{Network: "unix", Address: path.Join(edgeSocketDir, "apache-"+c.Account+".sock")}},
		}, nil
	case StackIncus:
		if c.IncusAddress == "" {
			return edge.Handler{Type: edge.HandleRespond, Code: 503, Body: "The site's Incus instance has no address yet."}, nil
		}
		port := c.Incus.Port
		if port == 0 {
			port = 80
		}
		return edge.Handler{Type: edge.HandleProxy, Upstreams: []edge.Upstream{{Network: "tcp", Address: joinHostPort(c.IncusAddress, port)}}}, nil
	}
	h := edge.Handler{Type: edge.HandleProxy, WakeTimeout: startTimeout}
	for _, p := range c.Processes {
		if p.Type != ProcessWeb {
			continue
		}
		for i := 0; i < p.Instances; i++ {
			h.Upstreams = append(h.Upstreams, edge.Upstream{Network: "unix", Address: c.edgeSocket(i)})
		}
	}
	if len(h.Upstreams) == 0 {
		return h, fmt.Errorf("the site has no web process")
	}
	return h, nil
}

func joinHostPort(host string, port int) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + strconv.Itoa(port)
	}
	return host + ":" + strconv.Itoa(port)
}

// siteRoutes are a site's edge routes: its names served and redirected,
// each set split by how its certificates come, and the directories the
// edge serves itself.
func siteRoutes(c *siteConfig) ([]edge.Route, error) {
	h, err := siteHandler(c)
	if err != nil {
		return nil, err
	}
	if c.Suspended {
		// What the rules' page says is all visitors see.
		h = edge.Handler{Type: edge.HandleRespond, Code: 503}
	}
	var routes []edge.Route
	add := func(id string, hosts []string, ask bool, route edge.Route) {
		// Names an uploaded certificate is for are served with it, in a
		// route for each certificate, since a route's hosts share its TLS.
		hosts, uploaded := byCertificate(c.Certificates, hosts)
		for i, name := range slices.Sorted(maps.Keys(uploaded)) {
			r := route
			r.ID, r.Hosts, r.TLS = fmt.Sprintf("%s-cert-%d", id, i+1), uploaded[name], uploadedTLS(name)
			if ask {
				r.ID = fmt.Sprintf("%s-ask-cert-%d", id, i+1)
			}
			routes = append(routes, r)
		}
		if len(hosts) == 0 {
			return
		}
		if ask {
			id += "-ask"
		}
		route.ID, route.Hosts, route.TLS = id, hosts, routeTLS(ask)
		routes = append(routes, route)
	}
	main := edge.Route{Handler: h, Headers: c.Headers, Rules: c.Rules}
	add("main", c.Hosts.Serve, false, main)
	add("main", c.Hosts.ServeAsk, true, main)
	redirect := edge.Route{Handler: edge.Handler{Type: edge.HandleRedirect, To: "https://" + c.Primary + "{uri}", Code: 301}}
	add("redirect", c.Hosts.Redirect, false, redirect)
	add("redirect", c.Hosts.RedirectAsk, true, redirect)
	if !c.Suspended && c.Rules.Maintenance == nil {
		// A framework's files are part of the site, so the site's rules
		// hold for them too: who may reach them, its protected paths, bots
		// and firewall, and the look of the edge's own pages.
		for i, s := range c.Static {
			static := edge.Route{
				Path: s.Path, Priority: 1, Headers: c.Headers, Rules: c.Rules,
				Handler: edge.Handler{Type: edge.HandleStatic, Root: path.Join(c.Live, s.Dir), Within: c.within(), StripPath: true},
			}
			add("static-"+strconv.Itoa(i), c.Hosts.Serve, false, static)
			add("static-"+strconv.Itoa(i), c.Hosts.ServeAsk, true, static)
		}
	}
	for i := range routes {
		routes[i].Owner = c.ID
		if err := routes[i].Validate(); err != nil {
			return nil, err
		}
	}
	return routes, nil
}
