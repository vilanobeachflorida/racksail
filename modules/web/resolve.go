package web

import (
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// siteConfig is a site as rendering needs it: its settings with its
// preset's filled in, its account, its runtime and tools, and where
// everything is on the server. Rendering is pure; whatever it needs from
// the store or the secrets is gathered into this first.
type siteConfig struct {
	ID        store.ID
	Account   string
	Name      string
	Base      string
	Stem      string
	Dir       string
	ConfigDir string
	Stack     Stack
	Source    SourceType
	Preset    *Preset
	Framework string
	Runtime   *resolvedRuntime
	Tools     map[string]*resolvedRuntime
	// Live is the directory the live files are in: the current release's
	// link, or the files people edit in place.
	Live string
	// Root is the directory served.
	Root string
	// Env is every environment variable the site's processes get, secrets
	// and the database's connection included.
	Env       map[string]string
	Processes []procConfig
	Jobs      []jobConfig
	PHP       *phpConfig
	// Pool is the PHP-FPM pool as system hooks patched it; nil renders
	// the module's own.
	Pool      map[string]any
	Temp      string
	Primary   string
	Hosts     hostSets
	AlwaysOn  bool
	Idle      time.Duration
	Port      int
	Legacy    bool
	Suspended bool
	Limits    system.ResourceLimits
	Rules     *edge.Rules
	Headers   []edge.Header
	Static    []StaticDir
	Hints     map[string]string
	Release   string
	Keep      int
	// Container and Incus are the settings of those stacks; IncusAddress
	// is where the instance answers, once known.
	Container    ContainerSettings
	Incus        IncusSettings
	IncusAddress string
	// Sub is the directory of a preview within its site's.
	Sub string
	// Binary is the racksail executable of the server the site runs on,
	// which its wake proxies run.
	Binary string
	// Certificates are the account's uploaded ones, which serve the names
	// they are for in place of the edge's own.
	Certificates []installedCert
}

// siteDir names the site's directory for the agent's operations.
func (c *siteConfig) siteDir() SiteDir { return SiteDir{Account: c.Account, Name: c.Name, Sub: c.Sub} }

// hostSets are a site's names, split by how they get certificates:
// verified domains are certified before anyone visits; the others only
// when a request comes and the panel agrees.
type hostSets struct {
	Serve, ServeAsk       []string
	Redirect, RedirectAsk []string
}

// without returns the sets without the names drop says.
func (h hostSets) without(drop func(string) bool) hostSets {
	keep := func(names []string) []string { return slices.DeleteFunc(slices.Clone(names), drop) }
	return hostSets{Serve: keep(h.Serve), ServeAsk: keep(h.ServeAsk), Redirect: keep(h.Redirect), RedirectAsk: keep(h.RedirectAsk)}
}

// resolvedRuntime is a runtime as a site uses it.
type resolvedRuntime struct {
	Name    string
	Version string
	Patch   string
	// Dir is the line's directory, which stays put as patch releases
	// come and go.
	Dir    string
	Bin    []string
	JIT    bool
	Legacy bool
	EOL    string
	Build  string
	// Recipe is the builder's recipe made for the site, for a runtime the
	// builder makes, whose link Dir is; Active is the build the link leads
	// to, empty until the first is in place.
	Recipe store.ID
	Active string
}

// waiting reports whether the runtime is the builder's and its first build
// isn't in place yet, so nothing runs from it.
func (rt *resolvedRuntime) waiting() bool { return rt != nil && rt.Recipe != "" && rt.Active == "" }

// procConfig is a process of a site.
type procConfig struct {
	Name      string
	Type      ProcessType
	Command   []string
	Instances int
	// Listen is how the web process listens: socket or port.
	Listen string
}

// jobConfig is a scheduled job.
type jobConfig struct {
	Name    string
	Events  []string
	Command []string
	Timeout time.Duration
	// Preset says the job is the framework's, not one the site names.
	Preset bool
}

// siteInputs is what resolving a site reads besides its spec.
type siteInputs struct {
	Account  string
	Runtimes map[string]*resolvedRuntime
	// Secrets are the site's encrypted variables, and Database the
	// connection variables of its database.
	Secrets     map[string]string
	Database    map[string]string
	Credentials credentials
	FQDN        string
	Address     string
	// PanelHost is the panel's host name, which no site serves.
	PanelHost string
	// Binary is the racksail executable of the server the site runs on.
	Binary string
	Now    time.Time
	// Missing are the runtimes and tools the site needs that aren't
	// installed yet, as when they come in the same change as the site.
	Missing []RuntimeSpec
	// Theme and Brand are whoever hosts the site's, for the pages its
	// visitors see instead of it: the theme's package, with its templates
	// and logo.
	Theme *theme.Package
	Brand string
	// Certificates are the account's uploaded certificates that are valid.
	Certificates []installedCert
}

// idleDefault is how long a sleeping site waits after its last request.
const idleDefault = 15 * time.Minute

// resolveSite works out a site's configuration.
func resolveSite(id store.ID, spec SiteSpec, st SiteStatus, in siteInputs) (*siteConfig, error) {
	c := &siteConfig{
		ID: id, Account: in.Account, Name: spec.Name, Base: unitBase(in.Account, spec.Name), Stem: stem(in.Account, spec.Name),
		Dir: siteDirOf(in.Account, spec.Name), ConfigDir: configDirOf(id), Stack: spec.Stack, Source: spec.Source.Type,
		Tools: map[string]*resolvedRuntime{}, Port: spec.Port, AlwaysOn: spec.AlwaysOn, Suspended: spec.Suspended != nil,
		Release: spec.Release, Container: spec.Container, Incus: spec.Incus, Hints: st.Hints(), Binary: in.Binary,
		Certificates: in.Certificates,
	}
	c.Framework = spec.Framework
	if c.Framework == "auto" {
		c.Framework = st.Detected
	}
	if p, ok := presetByID(c.Framework); ok {
		c.Preset = &p
	}
	c.Keep = spec.Source.Keep
	if c.Keep == 0 {
		c.Keep = 5
	}
	c.Idle = time.Duration(spec.IdleMinutes) * time.Minute
	if c.Idle == 0 {
		c.Idle = idleDefault
	}
	if name := runtimeNameOf(spec); name != "" {
		rt := in.Runtimes[siteRuntimeRef(spec)]
		if rt == nil {
			rt = stockRuntime(name, spec.Runtime.Version, spec.Runtime.Build, in.Now)
		}
		c.Runtime = rt
		c.Legacy = rt.Legacy
	}
	for _, tool := range siteTools(spec, c.Preset) {
		ref := runtimeRef(tool.Name, tool.Version, "")
		rt := in.Runtimes[ref]
		if rt == nil {
			rt = stockRuntime(tool.Name, tool.Version, "", in.Now)
		}
		c.Tools[tool.Name] = rt
	}
	c.Live = path.Join(c.Dir, "current")
	if spec.Source.Type == SourceDirect || spec.Source.Type == "" {
		c.Live = path.Join(c.Dir, "files")
	}
	root := spec.Root
	if root == "" && c.Preset != nil {
		root = c.Preset.Root
	}
	root, _ = cleanRelative(root)
	c.Root = path.Join(c.Live, root)
	if spec.Stack == StackPHP || spec.Stack == StackApache {
		c.PHP = phpOf(spec.PHP, c.Preset, c.Runtime)
	}
	c.Env = siteEnv(c, spec, in)
	c.Processes = siteProcesses(c, spec)
	jobs, err := siteJobs(spec, c.Preset)
	if err != nil {
		return nil, err
	}
	c.Jobs = jobs
	label := spec.Name + "-" + in.Account
	if spec.Staging != nil {
		label = spec.Name + "-staging-" + in.Account
	}
	c.Temp = temporaryHost(label, in.FQDN, in.Address)
	// The server's own names are never a site's to serve, but for its
	// temporary address: one a site had before sites were held to that
	// stays unserved.
	own := ownNames(in.FQDN, in.PanelHost)
	c.Hosts = siteHosts(spec, st).without(func(h string) bool { return reservedName(h, own) })
	c.Hosts.ServeAsk = append(c.Hosts.ServeAsk, c.Temp)
	c.Primary = c.Temp
	if len(spec.Domains) > 0 {
		if p := canonicalHost(spec.Domains[0].Name, spec.WWW); !reservedName(p, own) {
			c.Primary = p
		}
	}
	c.Limits = system.ResourceLimits{
		MemoryMaxBytes: int64(spec.Limits.MemoryMB) << 20, CPUQuotaPercent: spec.Limits.CPUPercent, TasksMax: spec.Limits.Tasks,
	}
	var tokens []string
	for _, d := range spec.Domains {
		tokens = append(tokens, verificationToken(id, d.Name))
	}
	rules, err := edgeRules(spec.Rules, ruleContext{
		SiteName: siteTitle(spec), Preset: c.Preset, Legacy: c.Legacy, Credentials: in.Credentials, Tokens: tokens,
		Suspended: spec.Suspended, Now: in.Now, Theme: in.Theme, Brand: in.Brand,
	})
	if err != nil {
		return nil, err
	}
	c.Rules = rules
	c.Headers = routeHeaders(spec.Rules)
	if c.Preset != nil {
		c.Static = c.Preset.Static
	}
	return c, nil
}

// Hints returns what the site's files said about their entry points.
func (st SiteStatus) Hints() map[string]string {
	return maps.Clone(st.EntryPoints)
}

// siteTitle names a site in pages its visitors see.
func siteTitle(spec SiteSpec) string {
	if len(spec.Domains) > 0 {
		return spec.Domains[0].Name
	}
	return spec.Name
}

// stockRuntime is where a runtime that comes with Racksail is installed,
// which doesn't depend on what is installed yet, so a preview plans the
// paths the apply will use.
func stockRuntime(name, version, build string, now time.Time) *resolvedRuntime {
	info, _ := runtimeInfo(name)
	line, _ := info.line(version)
	rt := &resolvedRuntime{Name: name, Version: version, Patch: line.Patch, JIT: info.compiles(build != ""), EOL: line.EOL, Legacy: line.Legacy(now), Build: build}
	switch {
	case build != "":
		rt.Dir = path.Join(buildsDir, build)
		rt.Bin = []string{path.Join(rt.Dir, "bin"), path.Join(rt.Dir, "sbin")}
	case info.Source == "apt":
		rt.Dir = "/usr"
		rt.Bin = nil
	default:
		rt.Dir = runtimeDir(name, version)
		rt.Bin = binDirs(name, rt.Dir)
	}
	return rt
}

// toolRef is a tool a site needs, at a line.
type toolRef struct {
	Name, Version string
}

// siteTools lists the tools a site's deploys and stack need.
func siteTools(spec SiteSpec, preset *Preset) []toolRef {
	var out []toolRef
	add := func(name string) {
		if slices.ContainsFunc(out, func(t toolRef) bool { return t.Name == name }) {
			return
		}
		info, ok := runtimeInfo(name)
		if !ok {
			return
		}
		version := info.defaultLine().Version
		if name == RuntimeComposer && phpBefore725(spec) {
			version = "2.2"
		}
		out = append(out, toolRef{Name: name, Version: version})
	}
	if spec.Source.Type == SourceGit {
		add(RuntimeGit)
	}
	switch spec.Stack {
	case StackApache:
		add(RuntimeApache)
	case StackPython:
		add(RuntimeUV)
	case StackContainer:
		add(RuntimePodman)
	}
	if spec.Stack == StackPHP || spec.Stack == StackApache {
		// Every PHP site may run Composer and, being WordPress, WP-CLI.
		add(RuntimeComposer)
	}
	if preset != nil {
		for _, t := range preset.Tools {
			add(t)
		}
	}
	return out
}

// phpBefore725 reports whether a site's PHP is older than Composer 2's
// minimum.
func phpBefore725(spec SiteSpec) bool {
	v := spec.Runtime.Version
	return strings.HasPrefix(v, "5.") || v == "7.0" || v == "7.1" || strings.HasPrefix(v, "7.0.") || strings.HasPrefix(v, "7.1.") ||
		strings.HasPrefix(v, "7.2.") && newerVersion("7.2.5", v)
}

// siteHosts splits a site's names by what each does and how it gets its
// certificate.
func siteHosts(spec SiteSpec, st SiteStatus) hostSets {
	verified := map[string]bool{}
	for _, d := range st.Domains {
		if d.Verified {
			verified[d.Name] = true
		}
	}
	var h hostSets
	add := func(name string, serve, ok bool) {
		switch {
		case serve && ok:
			h.Serve = append(h.Serve, name)
		case serve:
			h.ServeAsk = append(h.ServeAsk, name)
		case ok:
			h.Redirect = append(h.Redirect, name)
		default:
			h.RedirectAsk = append(h.RedirectAsk, name)
		}
	}
	for _, d := range spec.Domains {
		ok := verified[d.Name]
		if d.Redirect {
			add(d.Name, false, ok)
			if alt := alternateName(d.Name); alt != "" && spec.WWW != WWWOff {
				add(alt, false, ok)
			}
			continue
		}
		canonical := canonicalHost(d.Name, spec.WWW)
		add(canonical, true, ok)
		alt := alternateName(d.Name)
		switch {
		case alt == "" || spec.WWW == WWWOff:
		case spec.WWW == WWWBoth:
			add(alt, true, ok)
		default:
			// The other name redirects to the canonical one.
			if alt == canonical {
				alt = d.Name
			}
			add(alt, false, ok)
		}
	}
	return h
}

// canonicalHost is the name a domain is served at: with or without www, as
// the site prefers.
func canonicalHost(name string, mode WWWMode) string {
	alt := alternateName(name)
	switch {
	case alt == "" || mode == WWWOff || mode == WWWBoth:
		return name
	case mode == WWWPrefer && !strings.HasPrefix(name, "www."):
		return alt
	case (mode == WWWApex || mode == "") && strings.HasPrefix(name, "www."):
		return alt
	}
	return name
}

// pathEnv is the PATH of a site's processes: its runtime's and tools'
// programs first.
func pathEnv(c *siteConfig) string {
	var dirs []string
	if c.Runtime != nil {
		dirs = append(dirs, c.Runtime.Bin...)
	}
	if c.packagedPHP() {
		dirs = append(dirs, c.phpBinDir())
	}
	for _, name := range slices.Sorted(maps.Keys(c.Tools)) {
		dirs = append(dirs, c.Tools[name].Bin...)
	}
	dirs = append(dirs, "/usr/local/bin", "/usr/bin", "/bin")
	return strings.Join(slices.Compact(dirs), ":")
}

// siteEnv is a site's environment: Racksail's own variables, the
// preset's, the site's, its database's and its secrets, later ones
// winning.
func siteEnv(c *siteConfig, spec SiteSpec, in siteInputs) map[string]string {
	env := map[string]string{
		"PATH": pathEnv(c), "HOME": path.Join(c.Dir, ".home"), "TMPDIR": path.Join(c.Dir, "tmp"),
		"RACKSAIL_SITE": spec.Name, "RACKSAIL_ACCOUNT": in.Account,
	}
	if c.PHP != nil && !c.allowsWriteExecute() {
		env[phpScanVar] = c.phpScanDirs()
	}
	if c.Preset != nil {
		for k, v := range c.Preset.Env {
			// Where a copy of the web process listens is its own, so
			// processEnv sets it on the unit; in the env file, which
			// systemd reads over the unit's variables, it would stay
			// unexpanded.
			if strings.Contains(v, "{socket}") || strings.Contains(v, "{port}") {
				continue
			}
			env[k] = v
		}
	}
	maps.Copy(env, spec.Env)
	maps.Copy(env, in.Database)
	maps.Copy(env, in.Secrets)
	return env
}

// siteProcesses lists what runs for a site: the web process of the
// stacks that have one, and the workers.
func siteProcesses(c *siteConfig, spec SiteSpec) []procConfig {
	var out []procConfig
	var web *Process
	for i := range spec.Processes {
		if processType(spec.Processes[i]) == ProcessWeb {
			web = &spec.Processes[i]
		}
	}
	if hasApp(spec.Stack) {
		p := procConfig{Name: "web", Type: ProcessWeb, Instances: 1, Listen: "port"}
		cmd := defaultWebCommand(c, spec)
		if web != nil {
			if web.Command != "" {
				cmd = web.Command
			}
			if web.Instances > 0 {
				p.Instances = web.Instances
			}
		}
		if strings.Contains(cmd, "{socket}") || c.Preset != nil && slices.ContainsFunc(slices.Collect(maps.Values(c.Preset.Env)), func(v string) bool { return v == "{socket}" }) {
			p.Listen = "socket"
		}
		words, _ := checkCommand(cmd)
		p.Command = words
		out = append(out, p)
	}
	add := func(w Process) {
		if processType(w) != ProcessWorker {
			return
		}
		cmd := w.Command
		if cmd == "" {
			if pw, ok := presetWorker(spec.Framework, w.Name); ok {
				cmd = pw.Command
			}
		}
		words, err := checkCommand(cmd)
		if err != nil {
			return
		}
		n := w.Instances
		if n == 0 {
			n = 1
		}
		out = append(out, procConfig{Name: w.Name, Type: ProcessWorker, Command: words, Instances: n})
	}
	for _, w := range spec.Processes {
		add(w)
	}
	if c.Preset != nil {
		for _, w := range c.Preset.Workers {
			if !slices.ContainsFunc(spec.Processes, func(p Process) bool { return p.Name == w.Name }) {
				add(w)
			}
		}
	}
	return out
}

// defaultWebCommand is a stack's web process when the site and its preset
// name none.
func defaultWebCommand(c *siteConfig, spec SiteSpec) string {
	if c.Preset != nil && c.Preset.Web != "" {
		return c.Preset.Web
	}
	switch spec.Stack {
	case StackNode:
		return "node {main}"
	case StackPython:
		return ".venv/bin/gunicorn {wsgi} --bind unix:{socket} --workers 3 --access-logfile -"
	case StackRuby:
		return "bundle exec puma -b unix://{socket}"
	case StackBun:
		return "bun run {main}"
	case StackDeno:
		return "deno run --allow-net --allow-read --allow-env main.ts"
	case StackBinary:
		return "./server"
	case StackContainer:
		return "podman"
	}
	return ""
}

// siteJobs lists a site's scheduled jobs: the preset's and the site's,
// the site's winning by name.
func siteJobs(spec SiteSpec, preset *Preset) ([]jobConfig, error) {
	all := slices.Clone(spec.Schedules)
	named := func(name string) bool {
		return slices.ContainsFunc(spec.Schedules, func(s Schedule) bool { return s.Name == name })
	}
	if preset != nil {
		for _, j := range preset.Schedules {
			if !named(j.Name) {
				all = append(all, j)
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	var out []jobConfig
	for _, j := range all {
		if j.Disabled {
			continue
		}
		events, err := calendarEvents(j.When)
		if err != nil {
			return nil, err
		}
		words, err := checkCommand(j.Command)
		if err != nil {
			return nil, err
		}
		timeout := time.Duration(j.TimeoutMinutes) * time.Minute
		if timeout == 0 {
			timeout = time.Hour
		}
		out = append(out, jobConfig{Name: j.Name, Events: events, Command: words, Timeout: timeout, Preset: !named(j.Name)})
	}
	return out, nil
}

// portOf is the port of a web process's copy.
func (c *siteConfig) portOf(instance int) int {
	if c.Port == 0 {
		return 0
	}
	return c.Port + instance
}

// unitName names the unit of a copy of a process: the web process's first
// copy is the site's base name.
func (c *siteConfig) unitName(p procConfig, instance int) string {
	if p.Type == ProcessWeb {
		if instance == 0 {
			return c.Base
		}
		return c.Base + "-web-" + strconv.Itoa(instance+1)
	}
	if p.Instances <= 1 {
		return c.Base + "-worker-" + p.Name
	}
	return c.Base + "-worker-" + p.Name + "-" + strconv.Itoa(instance+1)
}

// runDir is the runtime directory of a copy of the web process, relative
// to /run.
func (c *siteConfig) runDir(instance int) string {
	if instance == 0 {
		return "racksail-sites/" + c.Stem
	}
	return "racksail-sites/" + c.Stem + "-web-" + strconv.Itoa(instance+1)
}

// appSocket is where a copy of the web process listens, when it listens on
// a socket.
func (c *siteConfig) appSocket(instance int, file string) string {
	return path.Join("/run", c.runDir(instance), file)
}

// edgeSocket is the socket systemd holds for a copy of the web process,
// which the edge connects to.
func (c *siteConfig) edgeSocket(instance int) string {
	if instance == 0 {
		return path.Join(edgeSocketDir, c.Stem+".sock")
	}
	return path.Join(edgeSocketDir, c.Stem+"-web-"+strconv.Itoa(instance+1)+".sock")
}
