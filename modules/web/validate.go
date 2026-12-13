package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var (
	domainPattern   = lazyregexp.New(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	branchPattern   = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	branchGlob      = lazyregexp.New(`^[A-Za-z0-9*][A-Za-z0-9._/*-]{0,199}$`)
	envKeyPattern   = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	imagePattern    = lazyregexp.New(`^[a-z0-9]+([._-][a-z0-9]+)*(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[0-9a-f]{64})?$`)
	timezonePattern = lazyregexp.New(`^(UTC|[A-Z][A-Za-z_+-]+(/[A-Za-z0-9_+-]+){1,2})$`)
	iniLinePattern  = lazyregexp.New(`^\s*([A-Za-z_][A-Za-z0-9_.]*\s*=.*|\[[A-Za-z0-9 _.-]+\]|[;#].*|)\s*$`)
	gitSSHPattern   = lazyregexp.New(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[A-Za-z0-9._~/-]+$`)
	headerPattern   = lazyregexp.New(`^[A-Za-z0-9-]{1,64}$`)
)

// reservedPorts are what sites' applications can't listen on: Racksail's
// own and those below 1024.
var reservedPorts = []int{8443, 8444}

// Ports are handed out in blocks, one port for each copy of a web
// process.
const (
	portFirst = 30000
	portLast  = 45999
	portBlock = 16
)

// needsPort reports whether a stack's application listens on a loopback
// port.
func needsPort(s Stack) bool {
	switch s {
	case StackStatic, StackPHP, StackIncus, "":
		return false
	}
	return true
}

// stackOf is the stack a spec asks for, its preset's when it names none.
func stackOf(spec SiteSpec) Stack {
	if spec.Stack != "" {
		return spec.Stack
	}
	if p, ok := presetByID(spec.Framework); ok {
		return p.Stack
	}
	return StackStatic
}

// runtimeNameOf is the runtime a site runs or is built on, if any.
func runtimeNameOf(spec SiteSpec) string {
	if name, ok := stackRuntime[stackOf(spec)]; ok {
		return name
	}
	if p, ok := presetByID(spec.Framework); ok {
		return p.Runtime
	}
	return ""
}

// defaultSite fills in what a site's settings leave out. The runtime's
// release line and the port chosen when the site was made stay when new
// settings leave them out, rather than the line that is the default now and
// whichever port is free.
func defaultSite(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus]) error {
	s := &obj.Spec
	s.Name = strings.ToLower(strings.TrimSpace(s.Name))
	for i := range s.Domains {
		s.Domains[i].Name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s.Domains[i].Name)), ".")
	}
	if s.Stack == "" {
		s.Stack = stackOf(*s)
	}
	if was, ok := store.Previous(ctx, obj); ok {
		if name := runtimeNameOf(*s); name != "" && name == runtimeNameOf(was) && s.Runtime.Version == "" && s.Runtime.Build == "" {
			s.Runtime.Version = was.Runtime.Version
		}
		if needsPort(s.Stack) && s.Port == 0 {
			s.Port = was.Port
		}
	}
	if name := runtimeNameOf(*s); name != "" && s.Runtime.Version == "" && s.Runtime.Build == "" {
		if info, ok := runtimeInfo(name); ok {
			s.Runtime.Version = info.defaultLine().Version
		}
	}
	if s.Source.Type == "" {
		s.Source.Type = SourceDirect
	}
	if s.Source.Type == SourceGit && s.Source.Git.Branch == "" {
		s.Source.Git.Branch = "main"
	}
	if needsPort(s.Stack) && s.Port == 0 {
		port, err := freePort(ctx, obj.ID)
		if err != nil {
			return err
		}
		s.Port = port
	}
	return nil
}

// freePort finds a block of ports no other site has, reading the state the
// change set leaves.
func freePort(ctx context.Context, self store.ID) (int, error) {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return portFirst, nil
	}
	used, err := usedPorts(ctx, rd, siteKind, self)
	if err != nil {
		return 0, err
	}
	for p := portFirst; p+portBlock-1 <= portLast; p += portBlock {
		if !used[p] {
			return p, nil
		}
	}
	return 0, fmt.Errorf("every port block for sites is taken")
}

// checkHost checks a domain a site answers on.
func checkHost(name string) error {
	if len(name) > 253 || !domainPattern.MatchString(name) {
		return fmt.Errorf("%q isn't a domain name in lowercase letters, digits and dashes", name)
	}
	if strings.HasSuffix(name, ".localhost") || name == "localhost" {
		return fmt.Errorf("%s is this machine's own name", name)
	}
	return nil
}

// checkGitURL checks a repository's address: HTTPS, SSH or scp style.
func checkGitURL(u string) error {
	switch {
	case strings.ContainsAny(u, " \t\r\n\x00") || strings.HasPrefix(u, "-"):
		return fmt.Errorf("the address has spaces or starts with a dash")
	case strings.HasPrefix(u, "https://"), strings.HasPrefix(u, "ssh://"):
		rest := strings.SplitN(strings.SplitN(u, "://", 2)[1], "/", 2)
		if len(rest) < 2 || rest[0] == "" || rest[1] == "" {
			return fmt.Errorf("the address needs a host and a repository path")
		}
		return nil
	case gitSSHPattern.MatchString(u):
		return nil
	}
	return fmt.Errorf("use an https:// or ssh:// address, or user@host:path")
}

var (
	// builderVersionPattern is a version the builder may build: a line or
	// a release.
	builderVersionPattern = lazyregexp.New(`^[0-9]{1,2}(\.[0-9]{1,2}(\.[0-9]{1,3})?)?$`)
	// builderExtensionPattern is the name of an extension the builder
	// may build in.
	builderExtensionPattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,31}$`)
)

func validateSite(ctx context.Context, obj, old *store.Object[SiteSpec, SiteStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	bad := func(path, reason string, args ...any) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", fmt.Sprintf(reason, args...)))
	}
	if old != nil {
		if old.Spec.Name != s.Name {
			fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
		}
		if (old.Spec.Staging == nil) != (s.Staging == nil) || old.Spec.Staging != nil && s.Staging != nil && old.Spec.Staging.Of != s.Staging.Of {
			fields = append(fields, i18n.Field("spec.staging", i18n.ErrImmutable))
		}
	}
	if !slices.Contains(Stacks, s.Stack) {
		bad("stack", "use one of %s", stackList())
	}
	seen := map[string]bool{}
	for i, d := range s.Domains {
		if err := checkHost(d.Name); err != nil {
			bad(fmt.Sprintf("domains[%d].name", i), "%v", err)
			continue
		}
		if seen[d.Name] {
			bad(fmt.Sprintf("domains[%d].name", i), "%s is listed twice", d.Name)
		}
		seen[d.Name] = true
		if i == 0 && d.Redirect {
			bad("domains[0].redirect", "the main domain can't redirect to itself")
		}
	}
	switch s.WWW {
	case "", WWWApex, WWWPrefer, WWWBoth, WWWOff:
	default:
		bad("www", "use apex, www, both or off")
	}
	if s.Framework != "" && s.Framework != "auto" {
		p, ok := presetByID(s.Framework)
		switch {
		case !ok:
			bad("framework", "use auto or one of %s", presetList())
		case p.Stack != s.Stack && !(p.Stack == StackPHP && s.Stack == StackApache):
			bad("framework", "%s runs on the %s stack, not %s", p.Title, p.Stack, s.Stack)
		}
	}
	if name := runtimeNameOf(s); name != "" {
		info, _ := runtimeInfo(name)
		switch {
		case s.Runtime.Builder && !info.Build:
			bad("runtime.builder", "the builder doesn't build %s", info.Title)
		case s.Runtime.Builder && s.Runtime.Build != "":
			bad("runtime.build", "a site runs on the build the builder makes for it or on one it names, not both")
		case s.Runtime.Builder:
			// The builder says which of its versions and extensions it
			// builds, as the site's hook asks it for the build.
			if !builderVersionPattern.MatchString(s.Runtime.Version) {
				bad("runtime.version", "use a line such as 8.4, or 24 for Node.js, or a release such as 8.4.26")
			}
		case s.Runtime.Build != "" && !info.Build:
			bad("runtime.build", "%s has no custom builds", info.Title)
		case s.Runtime.Build == "":
			if _, ok := info.line(s.Runtime.Version); !ok {
				bad("runtime.version", "%s has the lines %s", info.Title, lineList(info))
			}
		}
	} else if s.Runtime.Version != "" || s.Runtime.Build != "" || s.Runtime.Builder {
		bad("runtime", "the %s stack has no runtime", s.Stack)
	}
	if _, err := cleanRelative(s.Root); err != nil {
		bad("root", "%v", err)
	}
	for i, p := range s.Shared {
		if c, err := cleanRelative(p); err != nil || c == "" {
			bad(fmt.Sprintf("shared[%d]", i), "use a path within the site's files")
		}
	}
	switch s.Source.Type {
	case SourceGit:
		if err := checkGitURL(s.Source.Git.URL); err != nil {
			bad("source.git.url", "%v", err)
		}
		if !branchPattern.MatchString(s.Source.Git.Branch) || strings.Contains(s.Source.Git.Branch, "..") {
			bad("source.git.branch", "use a branch name")
		}
		if _, err := cleanRelative(s.Source.Git.Path); err != nil {
			bad("source.git.path", "%v", err)
		}
		if s.Source.Archive != nil {
			bad("source.archive", "a site deployed from Git takes its files from the repository")
		}
	case SourceUpload, SourceArchive, SourceDirect:
		if s.Source.Git.URL != "" {
			bad("source.git", "only sites deployed from Git have a repository")
		}
		switch {
		case s.Source.Type == SourceUpload && s.Source.Archive != nil:
			bad("source.archive", "a site deployed from uploads takes its files from them")
		case s.Source.Type == SourceArchive && s.Source.Archive == nil:
			bad("source.archive", "name the app's release to deploy")
		}
	default:
		bad("source.type", "use git, upload, archive or direct")
	}
	if a := s.Source.Archive; a != nil {
		if err := a.check(); err != nil {
			bad("source.archive", "%v", err)
		}
	}
	if s.Source.Type == SourceDirect && s.Release != "" {
		bad("release", "a site edited in place has no releases")
	}
	if s.Source.Type == SourceDirect && (len(s.Build.Commands) > 0 || len(s.Hooks.Before) > 0 || len(s.Hooks.After) > 0) {
		bad("build", "a site edited in place isn't built; deploy from Git or uploads to build it")
	}
	for i, c := range s.Build.Commands {
		if _, err := checkCommand(c); err != nil {
			bad(fmt.Sprintf("build.commands[%d]", i), "%v", err)
		}
	}
	for i, c := range s.Hooks.Before {
		if _, err := checkCommand(c); err != nil {
			bad(fmt.Sprintf("hooks.before[%d]", i), "%v", err)
		}
	}
	for i, c := range s.Hooks.After {
		if _, err := checkCommand(c); err != nil {
			bad(fmt.Sprintf("hooks.after[%d]", i), "%v", err)
		}
	}
	names := map[string]bool{}
	webs := 0
	for i, p := range s.Processes {
		if names[p.Name] {
			bad(fmt.Sprintf("processes[%d].name", i), "%s is listed twice", p.Name)
		}
		names[p.Name] = true
		if processType(p) == ProcessWeb {
			webs++
			if !hasApp(s.Stack) {
				bad(fmt.Sprintf("processes[%d]", i), "the %s stack's requests don't go to a process of the site", s.Stack)
			}
		}
		if p.Command != "" {
			if _, err := checkCommand(p.Command); err != nil {
				bad(fmt.Sprintf("processes[%d].command", i), "%v", err)
			}
		} else if processType(p) == ProcessWorker {
			if _, ok := presetWorker(s.Framework, p.Name); !ok {
				bad(fmt.Sprintf("processes[%d].command", i), "a worker needs a command")
			}
		}
		if p.Instances > 1 && processType(p) == ProcessWeb && s.Stack == StackContainer {
			bad(fmt.Sprintf("processes[%d].instances", i), "a container site runs one copy")
		}
	}
	if webs > 1 {
		bad("processes", "a site has one web process")
	}
	for k, v := range s.Env {
		if !envKeyPattern.MatchString(k) {
			bad("env", "%q isn't a variable name", k)
		}
		if strings.ContainsAny(v, "\x00\r\n") || len(v) > 4096 {
			bad("env", "the value of %s must be one line of at most 4096 characters", k)
		}
	}
	for _, name := range s.SecretNames {
		if !envKeyPattern.MatchString(name) {
			bad("secretNames", "%q isn't a variable name", name)
		}
		if _, clash := s.Env[name]; clash {
			bad("secretNames", "%s is also a plain variable", name)
		}
	}
	if len(s.SecretNames) > 0 && s.Secrets == "" {
		bad("secrets", "the encrypted variables have no values")
	}
	checkPHP(s.PHP, s.Runtime.Builder, bad)
	jobs := map[string]bool{}
	for i, j := range s.Schedules {
		if jobs[j.Name] {
			bad(fmt.Sprintf("schedules[%d].name", i), "%s is listed twice", j.Name)
		}
		jobs[j.Name] = true
		if _, err := calendarEvents(j.When); err != nil {
			bad(fmt.Sprintf("schedules[%d].when", i), "%v", err)
		}
		if _, err := checkCommand(j.Command); err != nil {
			bad(fmt.Sprintf("schedules[%d].command", i), "%v", err)
		}
	}
	checkRules(s.Rules, s.Framework, bad)
	switch s.Stack {
	case StackContainer:
		if s.Container.Image == "" || len(s.Container.Image) > 300 || !imagePattern.MatchString(s.Container.Image) {
			bad("container.image", "name an image such as ghcr.io/example/app:1.2")
		}
		if s.Container.Command != "" {
			if _, err := checkCommand(s.Container.Command); err != nil {
				bad("container.command", "%v", err)
			}
		}
	case StackIncus:
		if s.Incus.Instance == "" {
			bad("incus.instance", "name the Incus instance that serves the site")
		}
	}
	if s.Port != 0 && (s.Port < 1024 || s.Port+portBlock-1 > 65535 || slices.Contains(reservedPorts, s.Port)) {
		bad("port", "use a port from 1024 up that isn't one of Racksail's")
	}
	for i, b := range s.Previews.Branches {
		if !branchGlob.MatchString(b) {
			bad(fmt.Sprintf("previews.branches[%d]", i), "use a branch name, with * as a wildcard")
		}
	}
	if s.Previews.Enabled && s.Source.Type != SourceGit {
		bad("previews.enabled", "previews come from the branches of a Git repository")
	}
	if s.Database != "" && !s.Database.Valid() {
		bad("database", "it isn't a database's ID")
	}
	if s.Staging != nil && !s.Staging.Of.Valid() {
		bad("staging.of", "it isn't a site's ID")
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	if err := checkReferences(ctx, obj, old); err != nil {
		return err
	}
	return checkWWWNames(ctx, obj)
}

// checkReferences holds what a site names to resources of its own account:
// its database, whose password its processes get, and the production site
// of a staging copy, whose files and data it copies and pushes over. Like
// containers' checkShare, it reads only what every resource has, its kind,
// scope and whether it is being deleted, never the database's settings,
// which are the databases module's own. A database a site already names
// may go away under it, which the site's reconcile reports.
func checkReferences(ctx context.Context, obj, old *store.Object[SiteSpec, SiteStatus]) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	if db := obj.Spec.Database; db != "" {
		changed := old == nil || old.Spec.Database != db
		r, err := rd.Get(ctx, db)
		switch {
		case store.ErrNotFound.Is(err):
			if changed {
				bad("spec.database", "there is no such database")
			}
		case err != nil:
			return err
		case r.Kind != databaseKind:
			bad("spec.database", "it isn't a database")
		case r.Scope != obj.Scope:
			fields = append(fields, i18n.Field("spec.database", ErrDatabaseElsewhere, "database", string(db)))
		case changed && r.Deleted():
			bad("spec.database", "the database is being deleted")
		}
	}
	// What a staging copy is a copy of can't change, so it is checked once.
	if link := obj.Spec.Staging; link != nil && old == nil {
		r, err := rd.Get(ctx, link.Of)
		switch {
		case store.ErrNotFound.Is(err):
			bad("spec.staging.of", "there is no such site")
		case err != nil:
			return err
		case r.Kind != siteKind:
			bad("spec.staging.of", "it isn't a site")
		case r.Scope != obj.Scope:
			fields = append(fields, i18n.Field("spec.staging.of", ErrStagingElsewhere, "site", string(link.Of)))
		case r.Deleted():
			bad("spec.staging.of", "the site is being deleted")
		default:
			var prod SiteSpec
			if err := json.Unmarshal(r.Spec, &prod); err != nil {
				return err
			}
			if prod.Staging != nil {
				bad("spec.staging.of", "it is itself a staging copy")
			}
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// maxArchive bounds an app's release.
const maxArchive = 2 << 30

var sha256Hex = lazyregexp.New(`^[0-9a-f]{64}$`)

// archiveFormat is a release's format, as given or from its address.
func (a ArchiveSource) archiveFormat() string {
	if a.Format != "" {
		return a.Format
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return ""
	}
	p := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(p, ".zip"):
		return "zip"
	case strings.HasSuffix(p, ".tar.gz"), strings.HasSuffix(p, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(p, ".tar.zst"), strings.HasSuffix(p, ".tzst"):
		return "tar.zst"
	case strings.HasSuffix(p, ".tar"):
		return "tar"
	}
	return ""
}

// check checks a release before anything is downloaded. The server fetches
// it, so its address must name a public host by name: never an address or
// a name that only means something on this machine or its network.
func (a ArchiveSource) check() error {
	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.ContainsAny(a.URL, " \t\r\n") {
		return fmt.Errorf("use an https:// address without a username or spaces")
	}
	// A name may end with the root's dot, which changes nothing it names.
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	switch {
	case net.ParseIP(host) != nil:
		return fmt.Errorf("name the release's host rather than its address")
	case !strings.Contains(host, "."), host == "localhost", strings.HasSuffix(host, ".localhost"),
		strings.HasSuffix(host, ".local"), strings.HasSuffix(host, ".internal"), strings.HasSuffix(host, ".lan"):
		return fmt.Errorf("%s isn't a public host", host)
	}
	if !sha256Hex.MatchString(a.SHA256) {
		return fmt.Errorf("give the release's SHA-256 checksum, 64 hexadecimal digits")
	}
	if a.Size < 1 || a.Size > maxArchive {
		return fmt.Errorf("give the release's size in bytes, at most 2 GiB")
	}
	switch a.archiveFormat() {
	case "zip", "tar.gz", "tar.zst", "tar":
	default:
		return fmt.Errorf("say the release's format: zip, tar.gz, tar.zst or tar")
	}
	if a.Strip < 0 || a.Strip > 5 {
		return fmt.Errorf("drop at most 5 leading folders")
	}
	return nil
}

// checkWWWNames makes sure the www names a site serves or redirects aren't
// another site's domains, which the unique index can't see.
func checkWWWNames(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus]) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || obj.Spec.WWW == WWWOff {
		return nil
	}
	for i, d := range obj.Spec.Domains {
		other := alternateName(d.Name)
		if other == "" {
			continue
		}
		page, err := rd.List(ctx, store.Query{Kind: siteKind, Index: map[string]string{"domain": other}, Limit: 1})
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			if r.ID != obj.ID && !r.Deleted() {
				return i18n.Invalid(i18n.Field(fmt.Sprintf("spec.domains[%d].name", i), ErrDomainTaken, "value", other))
			}
		}
	}
	return nil
}

// alternateName is the www name of a bare domain, or the bare domain of a
// www name; "" for other names, such as subdomains.
func alternateName(name string) string {
	if strings.HasPrefix(name, "www.") {
		return strings.TrimPrefix(name, "www.")
	}
	if strings.Count(name, ".") == 1 {
		return "www." + name
	}
	return ""
}

// checkPHP checks a site's PHP settings. The extensions of a PHP the
// builder makes are the builder's to check, from what it can build.
func checkPHP(p PHPSettings, builder bool, bad func(path, reason string, args ...any)) {
	if p.PostMaxMB != 0 && p.UploadMaxMB > p.PostMaxMB {
		bad("php.postMaxMB", "a form must be able to carry the largest upload")
	}
	for i, ext := range p.Extensions {
		switch {
		case builder && !builderExtensionPattern.MatchString(ext):
			bad(fmt.Sprintf("php.extensions[%d]", i), "%q isn't an extension's name, such as intl or redis", ext)
		case !builder && !slices.Contains(phpExtensions, ext):
			bad(fmt.Sprintf("php.extensions[%d]", i), "%q isn't an extension Racksail installs", ext)
		}
	}
	if p.Timezone != "" && !timezonePattern.MatchString(p.Timezone) {
		bad("php.timezone", "use a time zone such as Europe/Berlin")
	}
	for n, line := range strings.Split(p.INI, "\n") {
		if strings.ContainsRune(line, 0) || !iniLinePattern.MatchString(line) {
			bad("php.ini", "line %d isn't a php.ini directive such as memory_limit = 512M", n+1)
			break
		}
	}
}

func checkRules(r SiteRules, framework string, bad func(path, reason string, args ...any)) {
	switch r.SecurityHeaders {
	case "", "basic", "strict", "off":
	default:
		bad("rules.securityHeaders", "use basic, strict or off")
	}
	for i, h := range r.Headers {
		if !headerPattern.MatchString(h.Name) || strings.ContainsAny(h.Value, "\x00\r\n") {
			bad(fmt.Sprintf("rules.headers[%d]", i), "a header needs a name of letters, digits and dashes and a value on one line")
		}
	}
	switch r.WAF {
	case "", "off", "detect", "block":
	default:
		bad("rules.waf", "use off, detect or block")
	}
	paths := map[string]bool{}
	for i, p := range r.Protected {
		if paths[p.Path] {
			bad(fmt.Sprintf("rules.protected[%d].path", i), "%s is protected twice", p.Path)
		}
		paths[p.Path] = true
		users := map[string]bool{}
		for _, u := range p.Users {
			if u == "" || strings.ContainsAny(u, ": \t") || len(u) > 64 || users[u] {
				bad(fmt.Sprintf("rules.protected[%d].users", i), "usernames are unique, without colons or spaces")
			}
			users[u] = true
		}
	}
	if m := r.Maintenance; m != nil {
		for _, a := range m.AllowFrom {
			if _, err := netip.ParsePrefix(a); err != nil {
				if _, err := netip.ParseAddr(a); err != nil {
					bad("rules.maintenance.allowFrom", "%q isn't an address or network", a)
				}
			}
		}
	}
	if b := r.Robots; b != nil {
		switch b.Mode {
		case "", "site", "block-ai", "block-all", "custom":
		default:
			bad("rules.robots.mode", "use site, block-ai, block-all or custom")
		}
	}
	if b := r.Bots; b != nil {
		for _, class := range []struct {
			name  string
			names []string
		}{{"search", b.UserAgents.Search}, {"ai", b.UserAgents.AI}, {"other", b.UserAgents.Other}} {
			for i, name := range class.names {
				if !edge.ValidBotUserAgent(name) {
					bad(fmt.Sprintf("rules.bots.userAgents.%s[%d]", class.name, i), "%q isn't a name user agents hold: use 3 to 64 letters, digits, spaces, dots, dashes, underscores, plus signs or slashes", name)
				}
			}
		}
	}
	// The edge checks the rest as it will serve it, with what the site's
	// framework adds, such as the paths it closes, which count toward the
	// edge's limits too. Protected paths are checked with a stand-in hash,
	// since their users' hashes are secrets.
	probe := ruleContext{SiteName: "site", Now: time.Now(), Credentials: credentials{}}
	for _, p := range r.Protected {
		probe.Credentials[p.Path] = map[string]string{}
		for _, u := range p.Users {
			probe.Credentials[p.Path][u] = "$2a$10$" + strings.Repeat("a", 53)
		}
	}
	for _, preset := range rulePresets(framework) {
		probe.Preset = preset
		if _, err := edgeRules(r, probe); err != nil {
			bad("rules", "%v", err)
			return
		}
	}
}

// rulePresets are the presets a site's rules may be served with: its
// framework's, or none without one. One detected from the site's files
// may turn out to be any of them, or none, as the files change.
func rulePresets(framework string) []*Preset {
	if framework == "auto" {
		out := []*Preset{nil}
		for i := range Presets {
			out = append(out, &Presets[i])
		}
		return out
	}
	if p, ok := presetByID(framework); ok {
		return []*Preset{&p}
	}
	return []*Preset{nil}
}

func validateRuntime(ctx context.Context, obj, old *store.Object[RuntimeSpec, RuntimeStatusFull]) error {
	s := obj.Spec
	info, ok := runtimeInfo(s.Name)
	var fields []i18n.FieldError
	bad := func(path, reason string, args ...any) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", fmt.Sprintf(reason, args...)))
	}
	if !ok {
		bad("name", "unknown runtime")
		return i18n.Invalid(fields...)
	}
	if s.Build != "" {
		if !info.Build {
			bad("build", "%s has no custom builds", info.Title)
		}
	} else if _, ok := info.line(s.Version); !ok {
		bad("version", "%s has the lines %s", info.Title, lineList(info))
	}
	for i, ext := range s.Extensions {
		if s.Name != RuntimePHP || !slices.Contains(phpExtensions, ext) {
			bad(fmt.Sprintf("extensions[%d]", i), "%q isn't an extension Racksail installs", ext)
		}
	}
	if old != nil && (old.Spec.Name != s.Name || old.Spec.Version != s.Version || old.Spec.Build != s.Build) {
		fields = append(fields, i18n.Field("spec.version", i18n.ErrImmutable))
	}
	if s.Patch != "" && s.Name != RuntimeNode {
		bad("patch", "only Node.js takes patch releases newer than Racksail's pins")
	}
	if s.Patch != "" && !strings.HasPrefix(s.Patch, s.Version+".") {
		bad("patch", "%s isn't a release of the %s line", s.Patch, s.Version)
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func defaultRuntime(_ context.Context, obj *store.Object[RuntimeSpec, RuntimeStatusFull]) error {
	obj.Spec.Ref = runtimeRef(obj.Spec.Name, obj.Spec.Version, obj.Spec.Build)
	slices.Sort(obj.Spec.Extensions)
	obj.Spec.Extensions = slices.Compact(obj.Spec.Extensions)
	return nil
}

// runtimeRef identifies a runtime: php/8.4, or php/build-<hash>.
func runtimeRef(name, version, build string) string {
	if build != "" {
		return name + "/build-" + build
	}
	return name + "/" + version
}

func validatePreview(ctx context.Context, obj, old *store.Object[PreviewSpec, PreviewStatus]) error {
	var fields []i18n.FieldError
	if !obj.Spec.Site.Valid() {
		fields = append(fields, i18n.Field("spec.site", i18n.ErrBadValue, "reason", "it isn't a site's ID"))
	}
	if !branchPattern.MatchString(obj.Spec.Branch) || strings.Contains(obj.Spec.Branch, "..") {
		fields = append(fields, i18n.Field("spec.branch", i18n.ErrBadValue, "reason", "use a branch name"))
	}
	if old != nil && (old.Spec.Site != obj.Spec.Site || old.Spec.Branch != obj.Spec.Branch) {
		fields = append(fields, i18n.Field("spec.branch", i18n.ErrImmutable))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	site, err := Site.Get(ctx, rd, obj.Spec.Site)
	if err != nil {
		return i18n.Invalid(i18n.Field("spec.site", i18n.ErrBadValue, "reason", "there is no such site"))
	}
	if site.Scope != obj.Scope {
		return i18n.Invalid(i18n.Field("spec.site", i18n.ErrBadValue, "reason", "the site belongs to another account"))
	}
	if site.Spec.Source.Type != SourceGit {
		return i18n.Invalid(i18n.Field("spec.site", i18n.ErrBadValue, "reason", "previews come from sites deployed from Git"))
	}
	// A preview made for a site that doesn't deploy them would go at its
	// branch's next push, so only a site that does gets new ones.
	if old == nil && !site.Spec.Previews.Enabled {
		return i18n.Invalid(i18n.Field("spec.site", ErrPreviewsOff, "site", site.Spec.Name))
	}
	return nil
}

// hasApp reports whether a stack's requests go to a process of the site.
func hasApp(s Stack) bool {
	switch s {
	case StackStatic, StackPHP, StackApache, StackIncus:
		return false
	}
	return true
}

// processType is a process's type, web for one named web.
func processType(p Process) ProcessType {
	if p.Type != "" {
		return p.Type
	}
	if p.Name == "web" {
		return ProcessWeb
	}
	return ProcessWorker
}

// presetWorker finds a worker of a framework's preset.
func presetWorker(framework, name string) (Process, bool) {
	p, ok := presetByID(framework)
	if !ok {
		return Process{}, false
	}
	i := slices.IndexFunc(p.Workers, func(w Process) bool { return w.Name == name })
	if i < 0 {
		return Process{}, false
	}
	return p.Workers[i], true
}

func stackList() string {
	out := make([]string, len(Stacks))
	for i, s := range Stacks {
		out[i] = string(s)
	}
	return strings.Join(out, ", ")
}

func presetList() string {
	out := make([]string, len(Presets))
	for i, p := range Presets {
		out[i] = p.ID
	}
	return strings.Join(out, ", ")
}

func lineList(info RuntimeInfo) string {
	out := make([]string, len(info.Lines))
	for i, l := range info.Lines {
		out[i] = l.Version
	}
	return strings.Join(out, ", ")
}

// Kind names for the defaults, which can't refer to the kinds they
// belong to.
const (
	siteKind    = "web.site"
	previewKind = "web.preview"
)

// usedPorts are the ports the resources of a kind have, besides self's.
func usedPorts(ctx context.Context, rd store.Reader, kind string, self store.ID) (map[int]bool, error) {
	used := map[int]bool{}
	q := store.Query{Kind: kind, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			var spec struct {
				Port int `json:"port"`
			}
			if r.ID == self || json.Unmarshal(r.Spec, &spec) != nil {
				continue
			}
			if spec.Port > 0 {
				used[spec.Port] = true
			}
		}
		if page.Next == "" {
			return used, nil
		}
		q.Cursor = page.Next
	}
}
