package web

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Stack is what serves a site.
type Stack string

// Stacks.
const (
	// StackStatic serves files as they are.
	StackStatic Stack = "static"
	// StackPHP runs PHP-FPM for the site, with the edge serving its files.
	StackPHP Stack = "php"
	// StackApache runs the account's Apache in front of PHP-FPM, for sites
	// that rely on .htaccess files.
	StackApache Stack = "apache"
	StackNode   Stack = "node"
	// StackPython runs a WSGI or ASGI server from a uv environment.
	StackPython Stack = "python"
	StackRuby   Stack = "ruby"
	// StackBinary runs a program the site ships, such as a Go server.
	StackBinary Stack = "binary"
	StackBun    Stack = "bun"
	StackDeno   Stack = "deno"
	// StackContainer runs a container image with rootless Podman.
	StackContainer Stack = "container"
	// StackIncus sends requests to an Incus system container or VM.
	StackIncus Stack = "incus"
)

// Stacks lists every stack.
var Stacks = []Stack{StackStatic, StackPHP, StackApache, StackNode, StackPython, StackRuby, StackBinary, StackBun, StackDeno, StackContainer, StackIncus}

// WWWMode says what happens to the www name of a site's domains.
type WWWMode string

// What the www name does.
const (
	// WWWApex sends www.example.com to example.com.
	WWWApex WWWMode = "apex"
	// WWWPrefer sends example.com to www.example.com.
	WWWPrefer WWWMode = "www"
	// WWWBoth serves the site at both names.
	WWWBoth WWWMode = "both"
	// WWWOff leaves the www name alone.
	WWWOff WWWMode = "off"
)

// SiteSpec is what a site should be.
type SiteSpec struct {
	Name string `json:"name" minLength:"1" maxLength:"32" pattern:"^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$" doc:"The site's short name within its account, which names its directory and services; it can't be changed" example:"blog"`
	// Domains are the names the site answers on; the first is its main
	// domain, which the others can redirect to.
	Domains []SiteDomain `json:"domains,omitempty" maxItems:"100" doc:"The domains the site answers on; the first is the main one. Without any, the site has its temporary address only"`
	WWW     WWWMode      `json:"www,omitempty" enum:"apex,www,both,off" doc:"What the www name of each domain does: apex sends it to the bare domain, www sends the bare domain to it, both serves both, off leaves it alone"`
	Stack   Stack        `json:"stack,omitempty" enum:"static,php,apache,node,python,ruby,binary,bun,deno,container,incus" doc:"What serves the site; the framework preset's, or static, when left out"`
	Runtime RuntimeRef   `json:"runtime,omitzero" doc:"The runtime and version that run the site, for the stacks that have one"`
	// Framework picks a preset of settings, such as wordpress or laravel;
	// auto takes what the site's files look like.
	Framework string `json:"framework,omitempty" doc:"The framework preset whose settings the site starts from: one of the presets, auto to detect it from the site's files, or empty for none" example:"wordpress"`
	// Root is the directory of the site's files the edge serves, such as
	// public or dist.
	Root   string        `json:"root,omitempty" maxLength:"200" doc:"The directory, within the site's files, that is served; the files' top when empty" example:"public"`
	Source SiteSource    `json:"source,omitzero" doc:"Where the site's files come from"`
	Build  BuildSettings `json:"build,omitzero" doc:"How a release is built after its files arrive"`
	Hooks  DeployHooks   `json:"hooks,omitzero" doc:"Commands run around switching to a new release"`
	// Shared are paths kept from one release to the next, such as uploads.
	Shared []string `json:"shared,omitempty" maxItems:"50" doc:"Paths kept from one release to the next, such as uploads, relative to the site's files" example:"wp-content/uploads"`
	// Release is the release that should be live; deploying and rolling
	// back change it.
	Release   string    `json:"release,omitempty" pattern:"^(r[0-9]{1,9})?$" doc:"The release that should be live; deploys and rollbacks set it"`
	Processes []Process `json:"processes,omitempty" maxItems:"20" doc:"What runs for the site: the web process and any workers"`
	// AlwaysOn keeps the site running; otherwise it sleeps when idle and
	// wakes on the next request.
	AlwaysOn    bool `json:"alwaysOn,omitempty" doc:"Keep the site running even when nobody visits; otherwise it sleeps when idle and wakes on the next request"`
	IdleMinutes int  `json:"idleMinutes,omitempty" minimum:"0" maximum:"1440" doc:"How long a sleeping site waits after its last request before it stops; 15 minutes when left out"`
	// Port is where the site's application listens on the loopback
	// address, for the stacks that can't listen on a socket. It is chosen
	// when the site is created.
	Port int               `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The loopback port the site's application listens on, for applications that need one; chosen when the site is created"`
	Env  map[string]string `json:"env,omitempty" doc:"Environment variables of the site's processes, builds and scheduled jobs"`
	// SecretNames lists the encrypted variables, whose values are kept in
	// Secrets.
	SecretNames []string    `json:"secretNames,omitempty" maxItems:"100" doc:"The names of the site's encrypted environment variables, whose values are never shown"`
	Secrets     string      `json:"secrets,omitempty" doc:"A reference to the site's encrypted environment variables"`
	PHP         PHPSettings `json:"php,omitzero" doc:"PHP's settings, for PHP and Apache sites"`
	Schedules   []Schedule  `json:"schedules,omitempty" maxItems:"50" doc:"Commands run on a schedule, as systemd timers"`
	Rules       SiteRules   `json:"rules,omitzero" doc:"What the edge does with requests before the site answers: redirects, rewrites, headers, protected paths, address rules, CORS, hotlinking, error pages, maintenance, the firewall, bots and the page cache"`
	// Suspended takes the site offline with a page saying why.
	Suspended *Suspension `json:"suspended,omitempty" doc:"Whether the site is suspended, which stops it and shows visitors a page instead"`
	// Staging marks a staging copy of another site.
	Staging   *StagingLink      `json:"staging,omitempty" doc:"The site this one is a staging copy of; it can't be changed"`
	Previews  PreviewSettings   `json:"previews,omitzero" doc:"Preview deployments of other branches, each at an address of its own"`
	Database  store.ID          `json:"database,omitempty" doc:"The database the site uses, whose connection its processes get as environment variables"`
	Container ContainerSettings `json:"container,omitzero" doc:"The image a container site runs"`
	Incus     IncusSettings     `json:"incus,omitzero" doc:"The Incus instance an Incus site sends requests to"`
	Limits    SiteLimits        `json:"limits,omitzero" doc:"What the site's processes may use, within what the account may"`
}

// SiteDomain is a name a site answers on.
type SiteDomain struct {
	Name string `json:"name" maxLength:"253" doc:"The domain, in lowercase" example:"example.com"`
	// Redirect sends requests for the domain to the site's main domain
	// instead of serving them.
	Redirect bool `json:"redirect,omitempty" doc:"Send visitors of this domain to the main domain instead of serving it"`
}

// RuntimeRef names the runtime version a site runs on.
type RuntimeRef struct {
	// Version is a release line, such as 8.3 for PHP or 22 for Node.
	Version string `json:"version,omitempty" maxLength:"16" doc:"The runtime's release line, such as 8.4 for PHP or 24 for Node; patch releases follow automatically. With the builder, also an exact release such as 8.4.26, and the lines no package offers any more, such as 5.6" example:"8.4"`
	// Build is the hash of a builder recipe whose bundle runs the site
	// instead of the stock runtime.
	Build string `json:"build,omitempty" pattern:"^([0-9a-f]{16,64})?$" doc:"The recipe hash of a custom build from the builder, used instead of the stock runtime"`
	// Builder has the builder make the site's runtime: a recipe of its
	// version with its PHP extensions, made for the site through
	// builder.runtimes, whose link its units run from, so a change of
	// either rebuilds it and switches the site to the new build, back
	// again when the site's services don't start on it.
	Builder bool `json:"builder,omitempty" doc:"Have the builder make the site's runtime, at its version and with its PHP extensions: changing either builds it again and switches the site to the new build once it is ready, back to the build before when the site doesn't start on it. Needs the builder module"`
}

// SourceType is where a site's files come from.
type SourceType string

// Sources.
const (
	SourceGit    SourceType = "git"
	SourceUpload SourceType = "upload"
	// SourceArchive deploys an app's release, such as WordPress's zip, as
	// apps from the catalog install: it deploys again whenever the release
	// it names changes.
	SourceArchive SourceType = "archive"
	// SourceDirect keeps one copy of the files that people edit in place,
	// over SFTP or the file manager, with no releases.
	SourceDirect SourceType = "direct"
)

// SiteSource is where a site's files come from.
type SiteSource struct {
	Type SourceType `json:"type,omitempty" enum:"git,upload,archive,direct" doc:"git deploys from a repository, upload from zip files, archive from an app's release, direct keeps one copy edited in place; direct when left out"`
	Git  GitSource  `json:"git,omitzero" doc:"The repository of a site deployed from Git"`
	// Archive is the app's release an archive site deploys, and the one a
	// site edited in place starts from.
	Archive *ArchiveSource `json:"archive,omitempty" doc:"An app's release, checked against its pinned checksum: what an archive site deploys, or what a site edited in place starts from"`
	// Keep is how many releases are kept for rolling back.
	Keep int `json:"keep,omitempty" minimum:"0" maximum:"50" doc:"How many releases are kept to roll back to; 5 when left out"`
}

// ArchiveSource is an app's release, pinned by its checksum.
type ArchiveSource struct {
	URL    string `json:"url" minLength:"1" maxLength:"2048" doc:"Where the release is, over HTTPS" example:"https://wordpress.org/wordpress-6.8.3.zip"`
	SHA256 string `json:"sha256" pattern:"^[0-9a-f]{64}$" doc:"Its SHA-256 checksum, which the download must match"`
	Size   int64  `json:"size" minimum:"1" maximum:"2147483648" doc:"Its size in bytes, which the download must match"`
	// Format is zip, tar.gz, tar.zst or tar; the address's ending says
	// when it is left out.
	Format string `json:"format,omitempty" enum:",zip,tar.gz,tar.zst,tar" doc:"The archive's format; worked out from the address when left out"`
	// Strip drops leading directories, as WordPress's zip keeps its files
	// in wordpress/.
	Strip int `json:"strip,omitempty" minimum:"0" maximum:"5" doc:"How many leading folders of the archive's paths to drop, as for an archive with everything in one folder"`
}

// GitSource is a repository a site deploys from.
type GitSource struct {
	URL string `json:"url,omitempty" maxLength:"500" doc:"The repository's address, over HTTPS or SSH" example:"git@github.com:example/site.git"`
	// Branch is what production deploys; other branches deploy previews.
	Branch string `json:"branch,omitempty" maxLength:"200" doc:"The branch production deploys; main when left out" example:"main"`
	// Path is a directory of the repository the site is in.
	Path string `json:"path,omitempty" maxLength:"200" doc:"The directory of the repository that holds the site; the top when empty"`
	// DeployKey refers to the private key the server reads the repository
	// with; PublicKey is what to add to the repository.
	DeployKey string `json:"deployKey,omitempty" doc:"A reference to the private key that reads the repository"`
	PublicKey string `json:"publicKey,omitempty" maxLength:"1000" doc:"The deploy key's public half, to add to the repository as a read-only deploy key"`
	// WebhookSecret refers to the secret pushes are signed with.
	WebhookSecret string `json:"webhookSecret,omitempty" doc:"A reference to the secret webhooks are signed with"`
	AutoDeploy    bool   `json:"autoDeploy,omitempty" doc:"Deploy production when a push to its branch arrives through the webhook"`
}

// BuildSettings say how a release is built.
type BuildSettings struct {
	// Commands run in order in the release's directory, each one program
	// and its arguments, without a shell.
	Commands []string `json:"commands,omitempty" maxItems:"20" doc:"Commands run in order in the new release, such as npm ci. Each is one program with its arguments, quoted as in a shell but without a shell's other features" example:"npm ci"`
	// Timeout, Memory and CPU cap the build.
	TimeoutMinutes int `json:"timeoutMinutes,omitempty" minimum:"0" maximum:"240" doc:"How long a build may take, in minutes; 20 when left out"`
	MemoryMB       int `json:"memoryMB,omitempty" minimum:"0" maximum:"65536" doc:"The memory a build may use, in MiB; 2048 when left out"`
	CPUPercent     int `json:"cpuPercent,omitempty" minimum:"0" maximum:"6400" doc:"The CPU time a build may use, as a percentage of one CPU; 100 when left out"`
}

// DeployHooks are commands run around switching releases.
type DeployHooks struct {
	// Before run in the new release before it goes live, such as database
	// migrations; After run once it is live.
	Before []string `json:"before,omitempty" maxItems:"20" doc:"Commands run in the new release just before it goes live, such as database migrations"`
	After  []string `json:"after,omitempty" maxItems:"20" doc:"Commands run once the new release is live, such as warming a cache"`
}

// ProcessType tells a site's processes apart.
type ProcessType string

// Process types.
const (
	// ProcessWeb answers the site's requests.
	ProcessWeb ProcessType = "web"
	// ProcessWorker runs in the background, such as a queue worker.
	ProcessWorker ProcessType = "worker"
)

// Process is something that runs for a site.
type Process struct {
	Name    string      `json:"name" minLength:"1" maxLength:"24" pattern:"^[a-z][a-z0-9-]{0,23}$" doc:"The process's name, such as web or queue" example:"queue"`
	Type    ProcessType `json:"type,omitempty" enum:"web,worker" doc:"web answers the site's requests; worker runs in the background. web when the name is web, worker otherwise"`
	Command string      `json:"command,omitempty" maxLength:"1000" doc:"The program and its arguments, quoted as in a shell; the framework's or stack's own when left out" example:"php artisan queue:work --sleep=3"`
	// Instances is how many copies run; the edge spreads requests across
	// a web process's copies.
	Instances int `json:"instances,omitempty" minimum:"0" maximum:"16" doc:"How many copies run; 1 when left out"`
}

// PHPSettings are a PHP site's settings.
type PHPSettings struct {
	MemoryLimitMB int             `json:"memoryLimitMB,omitempty" minimum:"0" maximum:"8192" doc:"The memory one PHP request may use, in MiB; 256 when left out"`
	UploadMaxMB   int             `json:"uploadMaxMB,omitempty" minimum:"0" maximum:"4096" doc:"The largest file a form may upload, in MiB; 64 when left out"`
	PostMaxMB     int             `json:"postMaxMB,omitempty" minimum:"0" maximum:"4096" doc:"The largest form a request may send, in MiB; the upload size when left out"`
	MaxExecutionS int             `json:"maxExecutionSeconds,omitempty" minimum:"0" maximum:"3600" doc:"How long a script may run, in seconds; 60 when left out"`
	MaxInputVars  int             `json:"maxInputVars,omitempty" minimum:"0" maximum:"100000" doc:"How many form fields a request may send; 3000 when left out"`
	Workers       int             `json:"workers,omitempty" minimum:"0" maximum:"256" doc:"How many requests PHP handles at once; 5 when left out"`
	OPcache       OPcacheSettings `json:"opcache,omitzero" doc:"The OPcache, which keeps compiled scripts in memory"`
	Extensions    []string        `json:"extensions,omitempty" maxItems:"60" doc:"Extensions beyond the ones every PHP site gets, such as redis or imagick" example:"imagick"`
	Timezone      string          `json:"timezone,omitempty" maxLength:"64" doc:"PHP's time zone; UTC when left out" example:"Europe/Berlin"`
	DisplayErrors bool            `json:"displayErrors,omitempty" doc:"Show errors in pages, for development; they always go to the site's PHP error log"`
	// INI is more php.ini settings, for what the fields above don't cover.
	INI string `json:"ini,omitempty" maxLength:"20000" doc:"More php.ini settings, one directive a line, applied after the ones above"`
}

// OPcacheSettings tune the OPcache.
type OPcacheSettings struct {
	Disabled          bool `json:"disabled,omitempty" doc:"Turn the OPcache off"`
	MemoryMB          int  `json:"memoryMB,omitempty" minimum:"0" maximum:"4096" doc:"The memory the OPcache takes, in MiB; 128 when left out"`
	CheckFiles        bool `json:"checkFiles,omitempty" doc:"Check scripts for changes as requests arrive, for sites edited in place; deploys clear the cache either way"`
	RevalidateSeconds int  `json:"revalidateSeconds,omitempty" minimum:"0" maximum:"86400" doc:"How often changed scripts are noticed when checking files, in seconds; 2 when left out"`
	MaxFiles          int  `json:"maxFiles,omitempty" minimum:"0" maximum:"1000000" doc:"How many scripts the OPcache holds; 20000 when left out"`
	JIT               bool `json:"jit,omitempty" doc:"Turn on PHP's JIT compiler, which needs memory that is both writable and executable; versions past their end of life run without it"`
}

// Schedule is a command run on a schedule.
type Schedule struct {
	Name string `json:"name" minLength:"1" maxLength:"32" pattern:"^[a-z][a-z0-9-]{0,31}$" doc:"The job's name" example:"cleanup"`
	// When is five crontab fields, a shortcut such as @daily, or a systemd
	// calendar event.
	When    string `json:"when" minLength:"1" maxLength:"128" doc:"When the job runs: five crontab fields such as */15 * * * *, a shortcut such as @daily, or a systemd calendar event" example:"*/15 * * * *"`
	Command string `json:"command" minLength:"1" maxLength:"1000" doc:"The program and its arguments, quoted as in a shell" example:"php artisan schedule:run"`
	// TimeoutMinutes stops a run that takes too long.
	TimeoutMinutes int  `json:"timeoutMinutes,omitempty" minimum:"0" maximum:"1440" doc:"How long a run may take, in minutes; 60 when left out"`
	Disabled       bool `json:"disabled,omitempty" doc:"Keep the job from running"`
}

// SiteRules are what the edge does with a site's requests before the site
// answers.
type SiteRules struct {
	Redirects []RedirectRule `json:"redirects,omitempty" maxItems:"200" doc:"Paths sent elsewhere"`
	Rewrites  []RewriteRule  `json:"rewrites,omitempty" maxItems:"200" doc:"Paths served from other paths without the browser seeing it"`
	Headers   []HeaderRule   `json:"headers,omitempty" maxItems:"40" doc:"Headers added to every answer"`
	// SecurityHeaders adds a preset of security headers.
	SecurityHeaders string           `json:"securityHeaders,omitempty" enum:"basic,strict,off" doc:"Security headers added to every answer: basic stops sniffing and framing by other sites, strict also sends a content security policy; basic when left out"`
	HSTS            *HSTSRule        `json:"hsts,omitempty" doc:"Tell browsers to only ever use HTTPS for the site, at its names on the internet"`
	Protected       []ProtectedPath  `json:"protected,omitempty" maxItems:"50" doc:"Paths that ask for a username and password"`
	Credentials     string           `json:"credentials,omitempty" doc:"A reference to the passwords of the protected paths, hashed"`
	Access          []AccessRule     `json:"access,omitempty" maxItems:"200" doc:"Addresses let in or kept out, on the whole site or under a path"`
	CORS            *CORSRule        `json:"cors,omitempty" doc:"Pages of other origins allowed to call the site from browsers"`
	Hotlink         *HotlinkRule     `json:"hotlink,omitempty" doc:"Keep other sites from showing the site's images and media"`
	ErrorPages      []ErrorPage      `json:"errorPages,omitempty" maxItems:"20" doc:"Pages shown instead of the site's own for errors"`
	Maintenance     *MaintenanceRule `json:"maintenance,omitempty" doc:"Show a maintenance page instead of the site"`
	WAF             string           `json:"waf,omitempty" enum:"off,detect,block" doc:"The web application firewall: detect logs attacks, block also refuses them; off when left out, and always block for end-of-life runtimes"`
	Bots            *BotRules        `json:"bots,omitempty" doc:"What happens to search engines, AI crawlers and other bots"`
	Robots          *RobotsRule      `json:"robots,omitempty" doc:"The site's robots.txt"`
	Cache           *CacheRule       `json:"cache,omitempty" doc:"The page cache, which answers anonymous visitors without asking the site"`
}

// RedirectRule sends a path elsewhere.
type RedirectRule struct {
	From string `json:"from" minLength:"1" maxLength:"256" doc:"The path, or a prefix ending in /*" example:"/old/*"`
	To   string `json:"to" minLength:"1" maxLength:"2048" doc:"Where to send it; {uri}, {path} and {query} stand for parts of the request" example:"https://example.com{uri}"`
	Code int    `json:"code,omitempty" enum:"0,301,302,303,307,308" doc:"The redirect's status; 301 when left out"`
}

// RewriteRule serves a path from another one.
type RewriteRule struct {
	From string `json:"from" minLength:"1" maxLength:"256" doc:"The path, or a pattern with *" example:"/blog/*"`
	To   string `json:"to" minLength:"1" maxLength:"2048" doc:"The path served instead; {path} and {query} stand for the request's" example:"/index.php?{query}"`
}

// HeaderRule is a header added to answers.
type HeaderRule struct {
	Name  string `json:"name" minLength:"1" maxLength:"64" pattern:"^[A-Za-z0-9-]+$" doc:"The header's name" example:"X-Robots-Tag"`
	Value string `json:"value" maxLength:"4096" doc:"Its value"`
}

// HSTSRule tells browsers to use HTTPS only.
type HSTSRule struct {
	MaxAgeSeconds     int  `json:"maxAgeSeconds,omitempty" minimum:"0" maximum:"63072000" doc:"How long browsers remember, in seconds; a year when left out"`
	IncludeSubdomains bool `json:"includeSubdomains,omitempty" doc:"Cover the domains' subdomains too"`
	Preload           bool `json:"preload,omitempty" doc:"Ask to be on the browsers' built-in list"`
}

// ProtectedPath asks for a username and password under a path.
type ProtectedPath struct {
	Path  string   `json:"path" minLength:"1" maxLength:"256" doc:"The path, which covers what is below it" example:"/staff"`
	Realm string   `json:"realm,omitempty" maxLength:"64" doc:"The name browsers show when they ask"`
	Users []string `json:"users" maxItems:"200" doc:"Who may open it; their passwords are set separately" example:"jo"`
}

// AccessRule lets addresses in or keeps them out.
type AccessRule struct {
	Path  string   `json:"path,omitempty" maxLength:"256" doc:"The path it applies to; the whole site when left out"`
	Allow []string `json:"allow,omitempty" maxItems:"200" doc:"Only these addresses or networks get in" example:"203.0.113.0/24"`
	Deny  []string `json:"deny,omitempty" maxItems:"200" doc:"These addresses or networks are kept out"`
}

// CORSRule lets pages of other origins call the site.
type CORSRule struct {
	Origins     []string `json:"origins" maxItems:"50" doc:"The origins allowed, such as https://app.example.com, or * for any" example:"https://app.example.com"`
	Methods     []string `json:"methods,omitempty" maxItems:"10" doc:"The methods allowed; the usual ones when left out"`
	Headers     []string `json:"headers,omitempty" maxItems:"30" doc:"The request headers allowed"`
	Credentials bool     `json:"credentials,omitempty" doc:"Let browsers send cookies along"`
	MaxAgeSec   int      `json:"maxAgeSeconds,omitempty" minimum:"0" maximum:"86400" doc:"How long browsers remember the answer, in seconds"`
}

// HotlinkRule keeps other sites from showing the site's files.
type HotlinkRule struct {
	Extensions []string `json:"extensions,omitempty" maxItems:"50" doc:"The file types protected; images, video and audio when left out" example:"jpg"`
	Allow      []string `json:"allow,omitempty" maxItems:"50" doc:"Other sites allowed to show them, such as *.example.com"`
}

// ErrorPage replaces the page of an error.
type ErrorPage struct {
	Status int    `json:"status" minimum:"400" maximum:"599" doc:"The status the page is for" example:"404"`
	Body   string `json:"body" maxLength:"65536" doc:"The page, as HTML"`
}

// MaintenanceRule shows a page instead of the site.
type MaintenanceRule struct {
	Enabled   bool       `json:"enabled,omitempty" doc:"Show the maintenance page now"`
	Message   string     `json:"message,omitempty" maxLength:"2000" doc:"What the page says; a short note that the site will be back soon when left out"`
	Until     *time.Time `json:"until,omitempty" doc:"When the site should be back, which the page shows"`
	AllowFrom []string   `json:"allowFrom,omitempty" maxItems:"50" doc:"Addresses that still see the site, such as yours" example:"203.0.113.7"`
}

// BotRules say what happens to each class of bot.
type BotRules struct {
	Search string `json:"search,omitempty" enum:"allow,limit,block" doc:"Search engines such as Google and Bing"`
	AI     string `json:"ai,omitempty" enum:"allow,limit,block" doc:"AI crawlers, which collect pages for training and answering questions. Racksail knows many by their user agents but not every one: add others to userAgents.ai"`
	Other  string `json:"other,omitempty" enum:"allow,limit,block" doc:"Other automated clients, such as scrapers and scripts"`
	// PerMinute is what a limited class may ask of the site.
	PerMinute int `json:"perMinute,omitempty" minimum:"0" maximum:"100000" doc:"How many requests a minute one address of a limited class may make; 60 when left out"`
	// UserAgents are bots Racksail's lists miss, which the site counts in
	// a class all the same.
	UserAgents BotUserAgents `json:"userAgents,omitzero" doc:"Bots counted in a class besides those Racksail knows, by a name their user agents hold"`
}

// BotUserAgents name bots by what their user agents hold: a name counts a
// client whose user agent contains it, whatever the case, in its class,
// before Racksail's own lists.
type BotUserAgents struct {
	Search []string `json:"search,omitempty" maxItems:"50" doc:"Names counted as search engines, matching a user agent that contains them, whatever the case"`
	AI     []string `json:"ai,omitempty" maxItems:"50" doc:"Names counted as AI crawlers, matching a user agent that contains them, whatever the case; robots.txt's block-ai mode asks them to stay out too"`
	Other  []string `json:"other,omitempty" maxItems:"50" doc:"Names counted as other bots, matching a user agent that contains them, whatever the case"`
}

// RobotsRule says what the site's robots.txt is.
type RobotsRule struct {
	// Mode is site for the site's own file, block-ai to keep AI crawlers
	// out and everyone else in, block-all to keep every crawler out, and
	// custom for Content.
	Mode    string `json:"mode,omitempty" enum:"site,block-ai,block-all,custom" doc:"site serves the site's own file, block-ai keeps AI crawlers out, block-all keeps every crawler out, custom serves the content below"`
	Content string `json:"content,omitempty" maxLength:"65536" doc:"The robots.txt served in custom mode"`
}

// CacheRule is the page cache's settings.
type CacheRule struct {
	Enabled       bool     `json:"enabled,omitempty" doc:"Answer anonymous visitors from the cache"`
	TTLSeconds    int      `json:"ttlSeconds,omitempty" minimum:"0" maximum:"604800" doc:"How long a page is kept, in seconds, unless the site says shorter; 10 minutes when left out"`
	BypassCookies []string `json:"bypassCookies,omitempty" maxItems:"30" doc:"Prefixes of cookie names that mark signed-in visitors, who always reach the site" example:"wordpress_logged_in_"`
	Exclude       []string `json:"exclude,omitempty" maxItems:"50" doc:"Paths never cached" example:"/cart"`
}

// Suspension is why a site is suspended.
type Suspension struct {
	Reason  string `json:"reason,omitempty" maxLength:"500" doc:"Why the site is suspended, for the people who run the server"`
	Message string `json:"message,omitempty" maxLength:"2000" doc:"What visitors are told"`
}

// StagingLink ties a staging site to the site it copies.
type StagingLink struct {
	Of store.ID `json:"of" doc:"The site this one is a staging copy of"`
}

// PreviewSettings are a site's preview deployments.
type PreviewSettings struct {
	Enabled  bool     `json:"enabled,omitempty" doc:"Deploy a preview of every branch pushed, at an address of its own"`
	Branches []string `json:"branches,omitempty" maxItems:"20" doc:"Branch patterns that get previews, such as feature/*; every branch but production's when left out"`
	// ExpireDays removes previews nobody pushed to for a while.
	ExpireDays int `json:"expireDays,omitempty" minimum:"0" maximum:"365" doc:"Remove previews that haven't had a push for this many days; 14 when left out"`
}

// ContainerSettings are a container site's image.
type ContainerSettings struct {
	Image string `json:"image,omitempty" maxLength:"300" doc:"The image, such as ghcr.io/example/app:1.2" example:"ghcr.io/example/app:1.2"`
	// Port is where the image's server listens inside the container.
	Port    int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The port the image's server listens on inside the container; 8080 when left out"`
	Command string `json:"command,omitempty" maxLength:"1000" doc:"A command run instead of the image's own, quoted as in a shell"`
}

// IncusSettings point a site at an Incus instance.
type IncusSettings struct {
	Instance string `json:"instance,omitempty" maxLength:"63" pattern:"^([a-zA-Z][a-zA-Z0-9-]{0,62})?$" doc:"The Incus system container or VM that serves the site" example:"shop"`
	Port     int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The port its web server listens on; 80 when left out"`
}

// SiteLimits cap a site's processes within the account's limits.
type SiteLimits struct {
	MemoryMB   int `json:"memoryMB,omitempty" minimum:"0" maximum:"1048576" doc:"The memory the site's processes may use together, in MiB"`
	CPUPercent int `json:"cpuPercent,omitempty" minimum:"0" maximum:"409600" doc:"The CPU time they may use, as a percentage of one CPU"`
	Tasks      int `json:"tasks,omitempty" minimum:"0" maximum:"100000" doc:"How many processes and threads they may run at once"`
}

// SiteStatus is what the reconciler last saw of a site.
type SiteStatus struct {
	store.Status
	// URL is the site's temporary address.
	URL string `json:"url,omitempty" doc:"The site's temporary address, which works before any domain points here"`
	// Hosts are the names the edge serves the site at.
	Hosts   []string       `json:"hosts,omitempty" doc:"The names the edge serves the site at"`
	Dir     string         `json:"dir,omitempty" doc:"Where the site's files are on the server"`
	Units   []string       `json:"units,omitempty" doc:"The systemd units that run the site"`
	Runtime *RuntimeStatus `json:"runtime,omitempty" doc:"The runtime the site runs on"`
	// Framework is the preset the site's settings come from, detected when
	// its spec says auto.
	Framework string           `json:"framework,omitempty" doc:"The framework preset the site's settings come from"`
	Detected  string           `json:"detected,omitempty" doc:"The framework its files look like"`
	Release   string           `json:"release,omitempty" doc:"The release that is live"`
	Releases  []Release        `json:"releases,omitempty" doc:"The releases kept on the server, newest first"`
	Domains   []DomainStatus   `json:"domains,omitempty" doc:"Whether each domain is verified and points here"`
	DiskBytes int64            `json:"diskBytes,omitempty" doc:"The space the site's files take, in bytes"`
	Uptime    []UptimeSample   `json:"uptime,omitempty" doc:"Whether the site ran, by hour, for the last days"`
	Legacy    bool             `json:"legacy,omitempty" doc:"Whether the site's runtime is past its end of life, so it runs in the strictest sandbox with the firewall blocking"`
	Cloned    bool             `json:"cloned,omitempty" doc:"Whether a staging site has been filled from its production site"`
	Database  *DatabaseSummary `json:"database,omitempty" doc:"The database the site uses"`
	// Suspended mirrors the spec once the site is offline.
	Suspended bool `json:"suspended,omitempty" doc:"Whether the site is offline because it is suspended"`
	// Filled says a site edited in place got its app's release, which
	// happens once.
	Filled bool `json:"filled,omitempty" doc:"Whether a site edited in place was filled from its app's release"`
	// Attempted is the checksum of the app's release a site last deployed
	// by itself, so a release that doesn't build isn't tried over and over.
	Attempted string `json:"attempted,omitempty" doc:"The checksum of the app's release the site last deployed by itself, or tried to"`
	// Unreachable says the unit that answers the site's visitors wasn't
	// running at the last check.
	Unreachable bool `json:"unreachable,omitempty" doc:"Whether what answers the site's visitors wasn't running at the last check"`
	// EntryPoints are what the live release's files offer to start, such
	// as a WSGI module, which the default commands use.
	EntryPoints map[string]string `json:"entryPoints,omitempty" doc:"What the live release's files offer to start, such as a WSGI module"`
	// MeasuredAt says when the disk use was last measured; measuring
	// walks every file, so it happens a few times a day.
	MeasuredAt *time.Time `json:"measuredAt,omitempty" doc:"When the site's disk use was last measured"`
	// IncusAddress is where an Incus site's instance answers.
	IncusAddress string `json:"incusAddress,omitempty" doc:"The address an Incus site's instance answers on"`
	// Certificates are the uploaded certificates the site's routes serve
	// names with, which a change to one of them reconciles the site for.
	Certificates []store.ID `json:"certificates,omitempty" doc:"The uploaded certificates the site serves some of its names with"`
	// ZonesCheckedAt is when the site last asked for its records in the
	// zones made since it asked before; the next reconcile asks from then.
	ZonesCheckedAt *time.Time `json:"zonesCheckedAt,omitempty" doc:"When the site last put its records in the zones made since it looked before"`
}

// RuntimeStatus is the runtime a site runs on.
type RuntimeStatus struct {
	Name    string `json:"name" doc:"The runtime, such as php or node"`
	Version string `json:"version" doc:"The release line"`
	Patch   string `json:"patch,omitempty" doc:"The patch release installed"`
	Path    string `json:"path,omitempty" doc:"Where it is installed"`
	EOL     string `json:"eol,omitempty" doc:"When its release line stops getting security fixes, as a date"`
	// Recipe is the builder's recipe the site runs on, Build the hash it
	// asks for and Active the one its link leads to, which differ while a
	// new build is made.
	Recipe store.ID `json:"recipe,omitempty" doc:"The builder recipe made for the site, which it runs on"`
	Build  string   `json:"build,omitempty" doc:"The recipe hash of the build the site asks for"`
	Active string   `json:"active,omitempty" doc:"The recipe hash of the build the site runs on now; empty until its first build is in place"`
}

// Release is a version of a site's files kept on the server.
type Release struct {
	ID        string    `json:"id" doc:"The release's ID" example:"r12"`
	Source    string    `json:"source,omitempty" doc:"Where it came from: git, upload, site or rebuild"`
	Ref       string    `json:"ref,omitempty" doc:"The branch or tag it was built from"`
	Commit    string    `json:"commit,omitempty" doc:"The commit it was built from"`
	Message   string    `json:"message,omitempty" doc:"The commit's message, or what was said when deploying"`
	Author    string    `json:"author,omitempty" doc:"Who made the commit"`
	CreatedAt time.Time `json:"createdAt,omitzero" doc:"When the release was made"`
	Ready     bool      `json:"ready,omitempty" doc:"Whether it was built completely"`
	Live      bool      `json:"live,omitempty" doc:"Whether it is the live release"`
}

// DomainStatus says whether a domain is verified and points here.
type DomainStatus struct {
	Name string `json:"name" doc:"The domain"`
	// Verified says the account showed it controls the domain: its zone
	// is served here, a TXT record or a file proves it, or it points here.
	Verified bool `json:"verified,omitempty" doc:"Whether the account has shown it controls the domain"`
	// Method is how: zone, dns, http or pointing.
	Method     string     `json:"method,omitempty" enum:",zone,dns,http,pointing" doc:"How it was verified: its zone is served here, a TXT record, a file, or the domain pointing here"`
	VerifiedAt *time.Time `json:"verifiedAt,omitempty" doc:"When it was verified"`
	// Token is what the TXT record or file must hold.
	Token     string     `json:"token,omitempty" doc:"What the verification TXT record or file holds"`
	Pointing  bool       `json:"pointing,omitempty" doc:"Whether the domain's addresses are this server's"`
	Addresses []string   `json:"addresses,omitempty" doc:"The addresses the domain resolves to"`
	CheckedAt *time.Time `json:"checkedAt,omitempty" doc:"When it was last checked"`
}

// UptimeSample is whether a site ran over one hour.
type UptimeSample struct {
	Hour  time.Time `json:"hour" doc:"The start of the hour"`
	Up    int       `json:"up" doc:"How many checks found the site running"`
	Total int       `json:"total" doc:"How many checks there were"`
}

// DatabaseSummary is the database a site uses.
type DatabaseSummary struct {
	Engine   string `json:"engine,omitempty" doc:"The database engine"`
	Version  string `json:"version,omitempty" doc:"The engine's version"`
	Database string `json:"database,omitempty" doc:"The database's name on the server"`
	Username string `json:"username,omitempty" doc:"The user the site connects as"`
}
