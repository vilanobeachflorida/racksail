package web

import (
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Errors the module answers with.
var (
	ErrNameTaken       = i18n.Define("web.name_taken", http.StatusConflict, "The account already has a site called {value}.")
	ErrDomainTaken     = i18n.Define("web.domain_taken", http.StatusConflict, "{value} is already a domain of another site on this server.")
	ErrBundleMissing   = i18n.Define("web.bundle_missing", http.StatusConflict, "The builder hasn't finished the build {build} yet. Sites that use it start once it has.")
	ErrPortTaken       = i18n.Define("web.port_taken", http.StatusConflict, "Port {value} is already another site's.")
	ErrRuntimeTaken    = i18n.Define("web.runtime_taken", http.StatusConflict, "{value} is already installed.")
	ErrNotDeployable   = i18n.Define("web.not_deployable", http.StatusConflict, "{site} keeps its files in place, so there is nothing to deploy. Switch it to Git or uploads first.")
	ErrNoRelease       = i18n.Define("web.no_release", http.StatusNotFound, "{site} has no release {release} to go back to.")
	ErrNotStaging      = i18n.Define("web.not_staging", http.StatusConflict, "{site} isn't a staging site, so it has no production site to push to.")
	ErrNoDatabase      = i18n.Define("web.no_database", http.StatusConflict, "{site} has no database to copy.")
	ErrToolUnavailable = i18n.Define("web.tool_unavailable", http.StatusConflict, "{tool} isn't available for {site}'s stack.")
	ErrStagingExists   = i18n.Define("web.staging_exists", http.StatusConflict, "{site} already has a staging site, {staging}.")
	ErrBadWebhook      = i18n.Define("web.bad_webhook", http.StatusUnauthorized, "The webhook's signature doesn't match the site's secret.")
	ErrNoWebhook       = i18n.Define("web.no_webhook", http.StatusNotFound, "This site doesn't deploy from webhooks.")
	ErrBadPush         = i18n.Define("web.bad_push", http.StatusUnprocessableEntity, "The push can't be read. The Git host has to send it as JSON, or as a form whose payload field holds the JSON.")
	ErrUploadTooLarge  = i18n.Define("web.upload_too_large", http.StatusRequestEntityTooLarge, "The upload is larger than {limit}.")
	ErrUploadBad       = i18n.Define("web.upload_bad", http.StatusUnprocessableEntity, "The upload isn't a zip or tar archive Racksail can read: {reason}.")
	ErrSecretName      = i18n.Define("web.secret_name", http.StatusUnprocessableEntity, "{name} isn't a variable name: use letters, digits and underscores, starting with a letter or underscore.")
	ErrSecretMissing   = i18n.Define("web.secret_missing", http.StatusNotFound, "{site} has no encrypted variable called {name}.")
	ErrUserMissing     = i18n.Define("web.user_missing", http.StatusNotFound, "{path} has no user called {user}.")
	ErrNotGit          = i18n.Define("web.not_git", http.StatusConflict, "{site} doesn't deploy from Git.")
	ErrPreviewsOff     = i18n.Define("web.previews_off", http.StatusConflict, "{site} doesn't deploy previews of branches.")
	// ErrAwaitsData is what a site says, and hears, while a restore or an
	// import puts its files in place.
	ErrAwaitsData = i18n.Define("web.awaits_data", http.StatusConflict, "{name} goes on once its files are in place. If a restore of those failed, try it again or delete it on the Restores page of Backups; if an import from another server did, try that again or finish its migration.")
	// ErrDatabaseElsewhere and ErrStagingElsewhere refuse what reaches
	// another account: a database's password, or a site's files and data.
	ErrDatabaseElsewhere = i18n.Define("web.database_elsewhere", http.StatusForbidden, "The database {database} belongs to another account, so a site of this one can't use it.")
	ErrStagingElsewhere  = i18n.Define("web.staging_elsewhere", http.StatusForbidden, "The site {site} belongs to another account, so a site of this one can't be its staging copy.")
)

// databaseKind is the databases module's kind of database, which a site
// names by ID.
const databaseKind = "databases.database"

// Permissions of the module's own operations, beyond the generated ones.
const (
	permSiteRead   = "web.site.read"
	permSiteUpdate = "web.site.update"
	permSiteCreate = "web.site.create"
	permDeploy     = "web.site.deploy"
)

// Action names of sites.
const (
	actionDeploy        = "deploy"
	actionRollback      = "rollback"
	actionRestart       = "restart"
	actionSuspend       = "suspend"
	actionUnsuspend     = "unsuspend"
	actionPurgeCache    = "purge_cache"
	actionRun           = "run"
	actionRunSchedule   = "run_schedule"
	actionVerifyDomains = "verify_domains"
	actionPush          = "push"
	actionRefresh       = "refresh"
)

// DeployInput says what to deploy.
type DeployInput struct {
	// Ref is a branch, tag or commit of the site's repository; the
	// production branch when empty.
	Ref string `json:"ref,omitempty" maxLength:"200" doc:"The branch, tag or commit to deploy; the production branch when left out" example:"main"`
	// Upload names an archive uploaded for the site.
	Upload string `json:"upload,omitempty" maxLength:"80" doc:"An archive uploaded for the site to deploy, for sites deployed from uploads"`
	// From copies the live files of another site of the account, as
	// pushing a staging site does.
	From    store.ID `json:"from,omitempty" doc:"Another site of the account whose live files to deploy, as pushing staging does"`
	Message string   `json:"message,omitempty" maxLength:"500" doc:"A note about the deploy"`
	// Rebuild builds the live release's files again.
	Rebuild bool `json:"rebuild,omitempty" doc:"Build the live release's files again instead of fetching new ones"`
}

// DeployOutput is what a deploy made.
type DeployOutput struct {
	Release string `json:"release" doc:"The release the deploy made" example:"r12"`
}

// RollbackInput names a release to go back to.
type RollbackInput struct {
	Release string `json:"release,omitempty" pattern:"^(r[0-9]{1,9})?$" doc:"The release to make live again; the one before the live release when left out" example:"r11"`
}

// SuspendInput says why a site is suspended.
type SuspendInput struct {
	Reason  string `json:"reason,omitempty" maxLength:"500" doc:"Why, for the people who run the server"`
	Message string `json:"message,omitempty" maxLength:"2000" doc:"What visitors are told"`
}

// PurgeInput says what to drop from the page cache.
type PurgeInput struct {
	Paths []string `json:"paths,omitempty" maxItems:"100" doc:"Path prefixes to drop; every page when left out" example:"/blog"`
}

// PurgeOutput says what was dropped.
type PurgeOutput struct {
	Purged int `json:"purged" doc:"How many cached pages were dropped"`
}

// RunInput is a tool to run in a site's sandbox.
type RunInput struct {
	// Tool is wp, composer, npm, npx, php, node, python, uv, bundle or
	// rails, as the site's stack offers them.
	Tool string   `json:"tool" enum:"wp,composer,npm,npx,php,node,python,uv,bundle,rails,artisan,console,drush" doc:"The tool to run, as the site's stack offers it"`
	Args []string `json:"args,omitempty" maxItems:"64" doc:"Its arguments" example:"plugin list"`
}

// RunOutput is what a tool printed.
type RunOutput struct {
	ExitCode int    `json:"exitCode" doc:"How the tool exited; 0 when it succeeded"`
	Output   string `json:"output" doc:"What it printed, the last 64 KiB at most"`
}

// RunScheduleInput names a scheduled job to run now.
type RunScheduleInput struct {
	Name string `json:"name" pattern:"^[a-z][a-z0-9-]{0,31}$" doc:"The scheduled job to run now" example:"cleanup"`
}

// PushInput says what of a staging site goes to production.
type PushInput struct {
	Files    bool `json:"files,omitempty" doc:"Make the staging site's files production's"`
	Database bool `json:"database,omitempty" doc:"Copy the staging database over production's, rewriting the staging address"`
}

// VerifyOutput is what checking the domains found.
type VerifyOutput struct {
	Domains []DomainStatus `json:"domains" doc:"Each domain's verification"`
}

// Site is web.site.
var Site = store.Define[SiteSpec, SiteStatus](store.KindInfo{
	Name: "web.site", Prefix: "site", Scope: store.ScopeAccount,
	Title: "Site", Plural: "sites",
	Description: "A site or web application: its domains, the stack and runtime that serve it, where its files come from, " +
		"its processes, scheduled jobs and the edge's rules for it. Each site runs as its account's Linux user in a sandboxed " +
		"systemd service that sleeps when idle, and the edge serves it with HTTPS at its domains and a temporary address.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, PerScope: true, Fold: true, Conflict: ErrNameTaken},
		{Name: "domain", Path: "domains.name", Unique: true, Fold: true, Conflict: ErrDomainTaken},
		{Name: "port", Path: "port", Unique: true, Conflict: ErrPortTaken},
		{Name: "stack", Path: "stack"},
		{Name: "stagingOf", Path: "staging.of"},
		{Name: "database", Path: "database"},
	},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
	Actions: []store.Action{
		{Name: actionDeploy, Title: "Deploy", Summary: "Deploy a new release",
			Description: "Fetches the site's files from its repository, an upload or another site, builds them in a capped sandbox, " +
				"runs the hooks and switches to the new release at once, restarting the site without dropping requests. " +
				"Undoing it goes back to the release before.",
			Risk: store.RiskMedium, Input: DeployInput{}, Output: DeployOutput{}, Long: true, Reversible: true},
		{Name: actionRollback, Title: "Roll back", ChangeTitle: "Roll back a site", Summary: "Make an earlier release live again", Past: "rolled_back",
			Description: "Switches the site back to a release kept on the server and restarts it.",
			Risk:        store.RiskMedium, Input: RollbackInput{}, Long: true, Reversible: true},
		{Name: actionRestart, Title: "Restart", Summary: "Restart the site's processes",
			Description: "Restarts the site's web process and workers one copy at a time, so requests keep being answered.",
			Risk:        store.RiskMedium, Long: true},
		{Name: actionSuspend, Title: "Suspend", Summary: "Take the site offline",
			Description: "Stops the site's processes and scheduled jobs and shows visitors a page saying it is suspended.",
			Risk:        store.RiskMedium, Input: SuspendInput{}, Reversible: true},
		{Name: actionUnsuspend, Title: "Unsuspend", Summary: "Bring a suspended site back",
			Description: "Starts the site again and serves it as before.", Risk: store.RiskLow, Reversible: true},
		{Name: actionPurgeCache, Title: "Purge the cache", ChangeTitle: "Purge a site's cache", Summary: "Drop pages from the page cache", Past: "cache_purged",
			Description: "Drops the site's cached pages, all of them or those under some paths, so the next visitors get fresh ones.",
			Risk:        store.RiskLow, Input: PurgeInput{}, Output: PurgeOutput{}},
		{Name: actionRun, Title: "Run a tool", ChangeTitle: "Run a tool for a site", Summary: "Run WP-CLI, Composer, npm or another tool in the site's sandbox", Past: "ran",
			Description: "Runs a tool of the site's stack in its live release, as the account's user in the site's sandbox, and returns what it printed.",
			Risk:        store.RiskMedium, Input: RunInput{}, Output: RunOutput{}, Long: true},
		{Name: actionRunSchedule, Title: "Run a scheduled job now", ChangeTitle: "Run a site's scheduled job", Summary: "Run one of the site's scheduled jobs now", Past: "schedule_ran",
			Description: "Starts one of the site's scheduled jobs at once, as its timer would.", Risk: store.RiskMedium, Input: RunScheduleInput{}},
		{Name: actionVerifyDomains, Title: "Check domains", ChangeTitle: "Check a site's domains", Summary: "Check the site's domains now", Past: "domains_verified",
			Description: "Checks whether each domain points here and whether its verification record or file is in place.",
			Risk:        store.RiskLow, Output: VerifyOutput{}},
		{Name: actionPush, Title: "Push to production", ChangeTitle: "Push a staging site to production", Summary: "Copy a staging site's files or database to production", Past: "pushed",
			Description: "Takes a snapshot of production, then makes the staging site's files production's live release and copies its " +
				"database over production's, rewriting the staging address to production's; WordPress databases are rewritten with WP-CLI.",
			Risk: store.RiskHigh, Input: PushInput{}, Long: true, Destructive: true},
		{Name: actionRefresh, Title: "Refresh from production", ChangeTitle: "Refresh a staging site from production", Summary: "Copy production's files and database to a staging site again", Past: "refreshed",
			Description: "Replaces a staging site's files and database with production's as they are now, rewriting production's address to the staging site's.",
			Risk:        store.RiskHigh, Input: PushInput{}, Long: true, Destructive: true},
	},
	UI: store.UIHints{
		Icon: "globe", TitleField: "name", SubtitleField: "domains.name",
		Columns: []store.Column{{Field: "spec.domains.name"}, {Field: "spec.stack", Format: "badge"}, {Field: "status.release"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":                     {Order: 0, CreateOnly: true},
			"secrets":                  {Sensitive: true},
			"source.git.deployKey":     {Sensitive: true},
			"source.git.webhookSecret": {Sensitive: true},
			"rules.credentials":        {Sensitive: true},
			"staging":                  {CreateOnly: true, Advanced: true},
			"port":                     {Advanced: true},
			"release":                  {Advanced: true},
			"database":                 {Widget: "resource", Kind: "databases.database", Advanced: true},
			"php.ini":                  {Widget: "code", Advanced: true},
		},
	},
	Backup: store.Backup{},
}).WithDefaults(defaultSite).WithValidator(validateSite)

// RuntimeSpec is a runtime installed on the server.
type RuntimeSpec struct {
	// Name is the runtime or tool, such as php, node or wp-cli.
	Name    string `json:"name" enum:"php,node,python,ruby,bun,deno,apache,uv,composer,wp-cli,git,hugo,podman" doc:"The runtime or tool" example:"php"`
	Version string `json:"version" maxLength:"16" doc:"The release line, such as 8.4; debian for the tools Debian ships" example:"8.4"`
	// Patch pins a patch release; the newest Racksail knows when empty.
	Patch string `json:"patch,omitempty" maxLength:"32" pattern:"^([0-9]+\\.[0-9]+\\.[0-9]+)?$" doc:"The patch release; the newest Racksail knows when left out, so patch releases roll forward" example:"24.22.0"`
	// Build is a builder recipe hash whose bundle stands in for the stock
	// runtime.
	Build      string   `json:"build,omitempty" pattern:"^([0-9a-f]{16,64})?$" doc:"The recipe hash of a builder bundle that stands in for the stock runtime"`
	Extensions []string `json:"extensions,omitempty" maxItems:"60" doc:"PHP extensions installed beyond the usual ones" example:"redis"`
	// Ref identifies the runtime: name/version, or name/build-<hash>.
	Ref string `json:"ref,omitempty" doc:"What identifies the runtime: its name and line, or its build"`
}

// RuntimeStatusFull is what the reconciler last saw of a runtime.
type RuntimeStatusFull struct {
	store.Status
	Patch       string     `json:"patch,omitempty" doc:"The patch release installed"`
	Path        string     `json:"path,omitempty" doc:"Where it is installed"`
	Packages    []string   `json:"packages,omitempty" doc:"The Debian packages it is made of"`
	Installed   bool       `json:"installed,omitempty" doc:"Whether it is installed"`
	InstalledAt *time.Time `json:"installedAt,omitempty" doc:"When it was installed"`
	EOL         string     `json:"eol,omitempty" doc:"When its line stops getting security fixes"`
	Legacy      bool       `json:"legacy,omitempty" doc:"Whether its line is past its end of life"`
	// Latest is the newest patch release the vendor offers that sites may
	// move to, for runtimes that follow their vendor's releases.
	Latest     string     `json:"latest,omitempty" doc:"The newest patch release its vendor offers that sites move to, for runtimes that follow their vendor's releases"`
	CheckedAt  *time.Time `json:"checkedAt,omitempty" doc:"When the vendor's releases were last checked"`
	CheckError string     `json:"checkError,omitempty" doc:"Why the vendor's releases couldn't be checked last time"`
}

// Runtime is web.runtime.
var Runtime = store.Define[RuntimeSpec, RuntimeStatusFull](store.KindInfo{
	Name: "web.runtime", Prefix: "rt", Scope: store.ScopeServer,
	Title: "Runtime", Plural: "runtimes",
	Description: "A runtime or tool installed for sites: PHP from packages.sury.org, Node.js, Python through uv, Ruby, Bun, Deno, " +
		"Apache for .htaccess sites, and the tools deploys use. Each is installed the first time a site needs it, into an " +
		"immutable versioned directory or from a pinned repository, verified against its vendor's signature or a pinned " +
		"checksum, and removed when no site uses it any more, unless a runtime item from the catalog installed it, which " +
		"keeps it while the item is installed. Patch releases roll forward automatically; the line stays as chosen.",
	Indexes: []store.Index{{Name: "ref", Path: "ref", Unique: true, Conflict: ErrRuntimeTaken, Adopt: true}, {Name: "runtime", Path: "name"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "package", TitleField: "ref",
		Columns: []store.Column{{Field: "spec.name", Format: "badge"}, {Field: "spec.version"}, {Field: "status.patch"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"ref": {Advanced: true}, "build": {Advanced: true}},
	},
	Backup: store.Backup{Exclude: true, Reason: "A runtime is software downloaded from its vendor again whenever it is needed; it holds no data."},
}).WithDefaults(defaultRuntime).WithValidator(validateRuntime)

// PreviewSpec is a preview deployment of a branch.
type PreviewSpec struct {
	Site   store.ID `json:"site" doc:"The site the preview belongs to"`
	Branch string   `json:"branch" minLength:"1" maxLength:"200" doc:"The branch it deploys" example:"feature/checkout"`
	// Commit is the last commit pushed, which redeploys the preview when
	// it changes.
	Commit string `json:"commit,omitempty" maxLength:"64" pattern:"^([0-9a-f]{7,64})?$" doc:"The commit the preview runs"`
	// Port is where the preview's app listens, set when it is created.
	Port int `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The port its app listens on, chosen when it is created"`
}

// PreviewStatus is what the reconciler last saw of a preview.
type PreviewStatus struct {
	store.Status
	URL      string     `json:"url,omitempty" doc:"Where the preview is"`
	Commit   string     `json:"commit,omitempty" doc:"The commit deployed"`
	Deployed *time.Time `json:"deployed,omitempty" doc:"When it was last deployed"`
	Units    []string   `json:"units,omitempty" doc:"The systemd units that run it"`
	Dir      string     `json:"dir,omitempty" doc:"Where its files are"`
	Release  string     `json:"release,omitempty" doc:"The release it runs"`
	Releases []Release  `json:"releases,omitempty" doc:"Its releases, newest first"`
}

// Preview is web.preview.
var Preview = store.Define[PreviewSpec, PreviewStatus](store.KindInfo{
	Name: "web.preview", Prefix: "prev", Scope: store.ScopeAccount,
	Title: "Preview", Plural: "previews",
	Description: "A preview deployment of one branch of a site deployed from Git, at an address of its own. Pushes to the branch " +
		"redeploy it; it is removed when the branch is deleted or hasn't had a push for a while.",
	Indexes: []store.Index{{Name: "site", Path: "site"}, {Name: "branch", Path: "branch"}, {Name: "port", Path: "port", Unique: true}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	Actions: []store.Action{{Name: actionDeploy, Title: "Redeploy", Summary: "Deploy the branch's latest commit",
		Description: "Fetches the branch again, builds it and switches the preview to it.", Risk: store.RiskLow, Long: true}},
	UI: store.UIHints{
		Icon: "git-branch", TitleField: "branch",
		Columns: []store.Column{{Field: "spec.site", Format: "link"}, {Field: "status.url", Format: "link"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"site": {Widget: "resource", Kind: "web.site", CreateOnly: true}, "branch": {CreateOnly: true}, "port": {Advanced: true}},
	},
	Backup: store.Backup{Exclude: true, Reason: "A preview is built again from its branch whenever it is deployed; its site's backup holds the data."},
}).WithDefaults(defaultPreview).WithValidator(validatePreview)
