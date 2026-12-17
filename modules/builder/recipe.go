package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// RecipeExtension is an extension a recipe builds in.
type RecipeExtension struct {
	Name string `json:"name" pattern:"^[a-z][a-z0-9_]*$" maxLength:"32" doc:"The extension, such as intl or redis"`
	// Version is the PECL release of extensions from PECL; extensions that
	// come with PHP have none.
	Version string `json:"version,omitempty" maxLength:"32" doc:"The PECL release to build, such as 6.3.0; filled in with the release the builder picks for the runtime version when left out, and empty for extensions PHP comes with"`
}

// RecipeSpec is a runtime build: what to build, and how what uses it
// switches to a new build.
type RecipeSpec struct {
	Runtime string `json:"runtime" enum:"php,node,python,ruby" doc:"The runtime to build"`
	// Version is a release, such as 8.4.26, or a line, such as 8.4, which
	// follows the line's newest release: the recipe moves to each new
	// release Racksail's updates bring, as any change of a recipe does.
	Version    string            `json:"version" maxLength:"32" doc:"The upstream version, such as 8.4.26, or a line, such as 8.4, which follows the line's newest release: the build moves to each new release Racksail's updates bring, switching with the recipe's checks and rollback"`
	Extensions []RecipeExtension `json:"extensions,omitempty" maxItems:"64" doc:"PHP extensions to build in besides those every build has, with their PECL release"`
	Flags      []string          `json:"flags,omitempty" maxItems:"8" doc:"Build options, such as zts for a thread-safe PHP"`
	Ini        map[string]string `json:"ini,omitempty" doc:"php.ini defaults the build carries in its own php.ini, such as memory_limit, for its commands; a site's PHP-FPM reads the site's php.ini instead. PHP only"`
	// Restart and Checks are for what uses the build: its units restart on
	// the new build when the recipe changes, and the checks confirm they
	// work, or the build in use switches back. Only an admin, or the module
	// a recipe is made for through builder.runtimes, sets them on a recipe
	// that belongs to an account, and the agent restarts only the
	// account's own units for it.
	Restart []string                `json:"restart,omitempty" maxItems:"16" doc:"Racksail services restarted when the build in use changes, so what runs on it moves to the new build; for a recipe of an account, the account's own services, which only an admin or the module the recipe is made for sets"`
	Checks  []reconcile.HealthCheck `json:"checks,omitempty" maxItems:"8" doc:"Checks that confirm a switch to a new build worked, each waiting at most a minute; when one fails, the previous build is put back. On a recipe of an account, only an admin or the module the recipe is made for sets them"`
}

// BuildRef is a build a recipe's link points at, or did.
type BuildRef struct {
	Hash   string    `json:"hash" doc:"The recipe hash of the build"`
	Path   string    `json:"path" doc:"Where the build is installed"`
	Source string    `json:"source,omitempty" enum:"prebuilt,local,cache" doc:"Where the build came from: Racksail's registry, a build on this server, or the cache"`
	Size   int64     `json:"size,omitempty" doc:"The build's size on disk, in bytes"`
	Since  time.Time `json:"since,omitzero" doc:"When it was switched to"`
	// Recipe is what was built, so a rollback can ask for it again.
	Recipe RecipeContent `json:"recipe" doc:"What the build is of"`
}

// Build states.
const (
	BuildQueued    = "queued"
	BuildWaiting   = "waiting"
	BuildRunning   = "running"
	BuildSucceeded = "succeeded"
	BuildFailed    = "failed"
)

// BuildRun is the latest build of a recipe on this server. Recipes with
// one hash share its build: each names the job that builds it.
type BuildRun struct {
	Hash string   `json:"hash" doc:"The recipe hash being built"`
	Job  store.ID `json:"job,omitempty" doc:"The job that builds it, whose log is the build's log; a recipe whose hash another recipe's job builds names that job"`
	// Waiting is a build that waits for a build slot: builds compile one
	// at a time, or as many as the build cache's settings allow.
	State      string         `json:"state" enum:"queued,waiting,running,succeeded,failed" doc:"Where the build is: queued to start, waiting for the builds ahead of it to finish, running, or ended"`
	Source     string         `json:"source,omitempty" enum:"prebuilt,local,cache" doc:"Whether it was downloaded or compiled here"`
	Root       string         `json:"root,omitempty" doc:"The Debian release of the build root it was compiled in"`
	Generation int64          `json:"generation,omitempty" doc:"The generation of the recipe's settings it was built for"`
	Rebuild    bool           `json:"rebuild,omitempty" doc:"Whether it builds again a bundle that is installed, as the rebuild action does"`
	Asked      time.Time      `json:"asked,omitzero" doc:"When it was asked for"`
	Started    time.Time      `json:"started,omitzero" doc:"When the build started"`
	Finished   time.Time      `json:"finished,omitzero" doc:"When it ended"`
	Message    string         `json:"message,omitempty" doc:"Why it failed, in English"`
	Code       i18n.Code      `json:"code,omitempty" doc:"The error code that translates the message"`
	Params     map[string]any `json:"params,omitempty" doc:"The values the code's message names"`
}

// pending reports whether the build is still to happen or happening.
func (b *BuildRun) pending() bool {
	return b != nil && (b.State == BuildQueued || b.State == BuildWaiting || b.State == BuildRunning)
}

// SwitchFailure is a switch to a new build that didn't work, as when a
// service didn't start on it or one of its checks failed, which isn't
// tried again for the same settings.
type SwitchFailure struct {
	Hash       string         `json:"hash" doc:"The build that didn't work"`
	Generation int64          `json:"generation" doc:"The generation of the settings it was tried for"`
	Message    string         `json:"message" doc:"What went wrong and where the switch ended, in English"`
	Code       i18n.Code      `json:"code,omitempty" doc:"The error code that translates the message"`
	Params     map[string]any `json:"params,omitempty" doc:"The values the code's message names"`
	// SwitchedBack says the build in use before is back; otherwise there
	// was none, or going back failed too.
	SwitchedBack bool      `json:"switchedBack,omitempty" doc:"Whether the build in use before is back; otherwise there was none, or going back to it failed too"`
	Time         time.Time `json:"time" doc:"When the switch failed"`
}

// RecipeStatus is what the builder last saw of a recipe.
type RecipeStatus struct {
	store.Status
	Hash string `json:"hash,omitempty" doc:"The recipe hash: what is built, whoever asks for it"`
	// Version is the release the recipe builds now, which a line resolves
	// to.
	Version string `json:"version,omitempty" doc:"The exact version the recipe builds now; for a line, its newest release"`
	Arch    string `json:"arch,omitempty" doc:"The processor architecture builds are made for"`
	Path    string `json:"path,omitempty" doc:"Where the recipe's build is installed"`
	// Link points at the build in use; what runs on the recipe uses it.
	Link     string         `json:"link,omitempty" doc:"The path that leads to the build in use, which what runs on the recipe uses"`
	Active   *BuildRef      `json:"active,omitempty" doc:"The build in use"`
	Previous *BuildRef      `json:"previous,omitempty" doc:"The build in use before, kept to switch back to"`
	Build    *BuildRun      `json:"build,omitempty" doc:"The latest build"`
	Failed   *SwitchFailure `json:"switchFailed,omitempty" doc:"A switch to a new build that didn't work, because a service didn't start on it or a check failed, and whether the build before is back"`
	EOL      bool           `json:"endOfLife,omitempty" doc:"Whether upstream no longer fixes the runtime version"`
}

// RebuildInput asks for the recipe to be compiled here again.
type RebuildInput struct {
	Reason string `json:"reason,omitempty" maxLength:"200" doc:"Why, for the timeline"`
}

// Recipe is builder.recipe.
var Recipe = store.Define[RecipeSpec, RecipeStatus](store.KindInfo{
	Name: "builder.recipe", Prefix: "brcp", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Build recipe", Plural: "recipes",
	Description: "A runtime build: PHP with the extensions and versions it lists, or Node.js, Python or Ruby, with build options and php.ini defaults. " +
		"Its hash is its identity: the same recipe is built once and shared. The builder downloads a signed prebuilt bundle when Racksail's " +
		"registry has one and compiles it here at low priority otherwise, in a build root of the runtime version's years. What uses the recipe " +
		"runs from its link, which switches to a new build atomically when the recipe changes, and back when the new build's checks fail. " +
		"A recipe that names a line, such as 8.4, follows its newest release.",
	Actions: []store.Action{
		{
			Name: "rebuild", Title: "Rebuild", Summary: "Compile the recipe here again",
			Description: "Compiles the recipe on this server again, even when a build of it is in the cache or Racksail's registry, and switches to the new build. Use it when a build seems broken, or to try again a build that failed.",
			Risk:        store.RiskMedium, Input: RebuildInput{}, Output: RebuildOutput{}, Long: true,
		},
		{
			Name: "rollback", Title: "Roll back", ChangeTitle: "Roll back a build recipe", Summary: "Go back to the build in use before",
			Description: "Puts the recipe's previous settings back, so its link switches back to the build in use before the last change.",
			Risk:        store.RiskMedium, Reversible: true, Past: "rolled_back",
		},
	},
	Indexes: []store.Index{
		{Name: "runtime", Path: "runtime"},
		{Name: "version", Path: "version"},
	},
	Risks: store.Risks{Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "hammer", TitleField: "runtime", SubtitleField: "version",
		Columns: []store.Column{{Field: "spec.runtime"}, {Field: "spec.version"}, {Field: "status.hash"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "Build", Fields: []string{"runtime", "version", "extensions", "flags", "ini"}},
			{Name: "Switching", Fields: []string{"restart", "checks"}, Advanced: true},
		},
	},
	// Recipes are settings people write, which sites name the builds of,
	// so backups, restores and account archives carry them; their builds
	// are made again from them.
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(defaultRecipe).WithValidator(validateRecipe)

// Errors of recipes. What can't be built for a version has the code of
// its reason, so screens say why in the person's language.
var (
	ErrUnknownVersion   = i18n.Define("builder.unknown_version", 422, "The builder can't build {runtime} {version}. Choose one of the versions it lists.")
	ErrVersionForm      = i18n.Define("builder.version_form", 422, "Give a version such as {example}, or a line such as {line}, which follows its newest release.")
	ErrUnknownExtension = i18n.Define("builder.unknown_extension", 422, "The builder doesn't know the extension {extension}.")
	ErrNotInLine        = i18n.Define("builder.not_in_line", 422, "{extension} isn't available for {runtime} {line}.")
	ErrNeedsPackage     = i18n.Define("builder.needs_package", 422, "{extension} needs {package}, which Debian {debian} doesn't have.")
	ErrNeedsLibrary     = i18n.Define("builder.needs_library", 422, "{extension} needs {library} {min} or later, and Debian {debian} has {have}.")
	ErrNeedsExtension   = i18n.Define("builder.needs_extension", 422, "{extension} needs {required}; add it too.")
	ErrUnknownRelease   = i18n.Define("builder.unknown_release", 422, "The builder has no release {version} of {extension} for PHP {line}; it has {versions}.")
	ErrNoVersion        = i18n.Define("builder.no_version", 422, "{extension} comes with PHP and has no version of its own.")
	ErrPHPOnly          = i18n.Define("builder.php_only", 422, "Only PHP builds have extensions and php.ini defaults.")
	ErrUnknownFlag      = i18n.Define("builder.unknown_flag", 422, "{runtime} builds have no option {flag}; they have {flags}.")
	ErrDuplicate        = i18n.Define("builder.duplicate", 422, "{name} is listed twice.")
	ErrTooManyIni       = i18n.Define("builder.too_many_ini", 422, "A recipe sets at most {max} php.ini defaults.")
	ErrBadIniKey        = i18n.Define("builder.bad_ini_key", 422, "{key} isn't a php.ini setting.")
	ErrBadIniValue      = i18n.Define("builder.bad_ini_value", 422, "The value of {key} can't have quotes, backslashes or line breaks, and has at most 1024 characters.")
	ErrBadUnit          = i18n.Define("builder.bad_unit", 422, "{unit} isn't a service Racksail runs, whose names start with racksail- and end in .service.")
	ErrPlatformUnit     = i18n.Define("builder.platform_unit", 422, "{unit} is one of Racksail's own services, which no build restarts.")
	ErrBadCheck         = i18n.Define("builder.bad_check", 422, "Give the check a name, a target, and a type: http, tcp, tls, dns or unit.")
	ErrCheckTimeout     = i18n.Define("builder.check_timeout", 422, "The {check} check may wait at most {max} seconds.")
	ErrUnitCheck        = i18n.Define("builder.unit_check", 422, "A check of a unit on a recipe of an account checks one of the services it restarts, and {unit} isn't one.")
)

var (
	iniKeyPattern = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.]{0,127}$`)
	// Ini values are written into the file between double quotes.
	iniValueForbidden = lazyregexp.New(`["\\\x00-\x1f\x7f]`)
	exactVersion      = lazyregexp.New(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	// restartPattern is what the agent restarts for a recipe: Racksail's
	// services, which the slice check narrows to an account's own.
	restartPattern = lazyregexp.New(`^racksail-[A-Za-z0-9:_.@-]{1,200}\.service$`)
)

const (
	maxIniEntries = 64
	// maxCheckTimeout bounds each of a recipe's checks, and
	// maxChecksTime all of them, so a switch can't hold a build slot or a
	// reconcile for long.
	maxCheckTimeout = time.Minute
	maxChecksTime   = 3 * time.Minute
)

// defaultRecipe fills in the PECL release of every extension that names
// none, with the extensions they need.
func defaultRecipe(_ context.Context, obj *store.Object[RecipeSpec, RecipeStatus]) error {
	normalizeRecipe(&obj.Spec)
	return nil
}

// normalizeRecipe fills in what a recipe leaves to the builder: the
// default PECL release of each extension, for the release the version
// stands for, and the extensions others require. A line stays a line.
// Lists are sorted, so recipes that ask for the same in another order are
// the same recipe.
func normalizeRecipe(s *RecipeSpec) {
	s.Runtime = strings.ToLower(strings.TrimSpace(s.Runtime))
	s.Version = strings.TrimSpace(s.Version)
	rel, known := ResolveRelease(s.Runtime, s.Version)
	if s.Runtime == PHP {
		have := map[string]bool{}
		for _, e := range s.Extensions {
			have[e.Name] = true
		}
		for i := 0; i < len(s.Extensions); i++ {
			ext, ok := LookupExtension(s.Extensions[i].Name)
			if !ok {
				continue
			}
			for _, req := range ext.Requires {
				if !have[req] {
					have[req] = true
					s.Extensions = append(s.Extensions, RecipeExtension{Name: req})
				}
			}
			if !known || s.Extensions[i].Version != "" {
				continue
			}
			if b, a := ExtensionBuildFor(ext, rel); a.Available {
				if p, ok := b.PECLRelease(""); ok {
					s.Extensions[i].Version = p.Version
				}
			}
		}
	}
	slices.SortFunc(s.Extensions, func(a, b RecipeExtension) int { return strings.Compare(a.Name, b.Name) })
	slices.Sort(s.Flags)
}

// validateRecipe checks a recipe against what the builder can build, and
// what uses it against where it belongs.
func validateRecipe(_ context.Context, obj, _ *store.Object[RecipeSpec, RecipeStatus]) error {
	fields := recipeProblems(obj.Spec)
	fields = append(fields, usesProblems(obj.Spec, obj.Scope.Level)...)
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// availabilityField says at path why something can't be built, with the
// code of its reason.
func availabilityField(path string, a Availability) i18n.FieldError {
	def := ErrNotInLine
	switch a.Reason {
	case "needs_package":
		def = ErrNeedsPackage
	case "needs_library":
		def = ErrNeedsLibrary
	}
	params := make([]any, 0, 2*len(a.Params))
	for _, k := range sortedKeys(a.Params) {
		params = append(params, k, a.Params[k])
	}
	return i18n.Field(path, def, params...)
}

// recipeProblems lists what is wrong with what a recipe builds, by field.
func recipeProblems(s RecipeSpec) []i18n.FieldError {
	var fields []i18n.FieldError
	if !slices.Contains(runtimeNames, s.Runtime) {
		return []i18n.FieldError{i18n.Field("spec.runtime", i18n.ErrBadValue, "reason", "use php, node, python or ruby")}
	}
	if !exactVersion.MatchString(s.Version) && !IsLine(s.Runtime, s.Version) {
		example := LatestReleases(s.Runtime)
		latest := example[len(example)-1]
		return append(fields, i18n.Field("spec.version", ErrVersionForm, "example", latest.Version, "line", latest.Line()))
	}
	rel, ok := ResolveRelease(s.Runtime, s.Version)
	if !ok {
		return append(fields, i18n.Field("spec.version", ErrUnknownVersion, "runtime", runtimeTitles[s.Runtime], "version", s.Version))
	}
	if s.Runtime != PHP && (len(s.Extensions) > 0 || len(s.Ini) > 0) {
		where := "spec.extensions"
		if len(s.Extensions) == 0 {
			where = "spec.ini"
		}
		fields = append(fields, i18n.Field(where, ErrPHPOnly))
	}
	seen := map[string]bool{}
	for i, e := range s.Extensions {
		at := fmt.Sprintf("spec.extensions[%d]", i)
		if seen[e.Name] {
			fields = append(fields, i18n.Field(at+".name", ErrDuplicate, "name", e.Name))
			continue
		}
		seen[e.Name] = true
		if s.Runtime != PHP {
			continue
		}
		ext, ok := LookupExtension(e.Name)
		if !ok {
			fields = append(fields, i18n.Field(at+".name", ErrUnknownExtension, "extension", e.Name))
			continue
		}
		b, a := ExtensionBuildFor(ext, rel)
		if !a.Available {
			fields = append(fields, availabilityField(at+".name", a))
			continue
		}
		if len(b.PECL) == 0 {
			if e.Version != "" {
				fields = append(fields, i18n.Field(at+".version", ErrNoVersion, "extension", e.Name))
			}
			continue
		}
		if _, ok := b.PECLRelease(e.Version); !ok || e.Version == "" {
			var versions []string
			for _, p := range b.PECL {
				versions = append(versions, p.Version)
			}
			fields = append(fields, i18n.Field(at+".version", ErrUnknownRelease, "version", e.Version, "extension", e.Name,
				"line", rel.Line(), "versions", strings.Join(versions, ", ")))
		}
		for _, req := range ext.Requires {
			if !slices.ContainsFunc(s.Extensions, func(x RecipeExtension) bool { return x.Name == req }) {
				fields = append(fields, i18n.Field(at+".name", ErrNeedsExtension, "extension", e.Name, "required", req))
			}
		}
	}
	flagsSeen := map[string]bool{}
	for i, f := range s.Flags {
		at := fmt.Sprintf("spec.flags[%d]", i)
		if flagsSeen[f] {
			fields = append(fields, i18n.Field(at, ErrDuplicate, "name", f))
			continue
		}
		flagsSeen[f] = true
		flag, ok := lookupFlag(s.Runtime, f)
		if !ok {
			var names []string
			for _, x := range Flags(s.Runtime) {
				names = append(names, x.Name)
			}
			if len(names) == 0 {
				names = []string{"none"}
			}
			fields = append(fields, i18n.Field(at, ErrUnknownFlag, "runtime", runtimeTitles[s.Runtime], "flag", f, "flags", strings.Join(names, ", ")))
			continue
		}
		if a := FlagFor(flag, rel); !a.Available {
			fields = append(fields, availabilityField(at, a))
		}
	}
	if len(s.Ini) > maxIniEntries {
		fields = append(fields, i18n.Field("spec.ini", ErrTooManyIni, "max", maxIniEntries))
	}
	for _, k := range sortedKeys(s.Ini) {
		v := s.Ini[k]
		switch {
		case !iniKeyPattern.MatchString(k):
			fields = append(fields, i18n.Field("spec.ini."+k, ErrBadIniKey, "key", k))
		case len(v) > 1024 || iniValueForbidden.MatchString(v):
			fields = append(fields, i18n.Field("spec.ini."+k, ErrBadIniValue, "key", k))
		}
	}
	return fields
}

// usesProblems lists what is wrong with what uses a recipe: the units it
// restarts are Racksail's services but not the platform's own, its checks
// wait a bounded time, and on a recipe of an account a check of a unit
// checks one it restarts, whose slice the agent checks before it does.
func usesProblems(s RecipeSpec, level store.ScopeLevel) []i18n.FieldError {
	var fields []i18n.FieldError
	for i, u := range s.Restart {
		at := fmt.Sprintf("spec.restart[%d]", i)
		switch {
		case !restartPattern.MatchString(u) || !system.ValidUnitName(u):
			fields = append(fields, i18n.Field(at, ErrBadUnit, "unit", u))
		case system.IsPlatformUnit(u) || strings.HasPrefix(u, "racksail-build-"):
			fields = append(fields, i18n.Field(at, ErrPlatformUnit, "unit", u))
		}
	}
	for i, c := range s.Checks {
		at := fmt.Sprintf("spec.checks[%d]", i)
		switch {
		case !slices.Contains([]string{reconcile.CheckHTTP, reconcile.CheckTCP, reconcile.CheckTLS, reconcile.CheckDNS, reconcile.CheckUnit}, c.Type) || c.Target == "" || c.Name == "":
			fields = append(fields, i18n.Field(at, ErrBadCheck))
		case c.Timeout < 0 || c.Timeout > maxCheckTimeout:
			fields = append(fields, i18n.Field(at+".timeout", ErrCheckTimeout, "check", c.Name, "max", int(maxCheckTimeout.Seconds())))
		case c.Type == reconcile.CheckUnit && level != store.ScopeServer && !slices.Contains(s.Restart, c.Target):
			fields = append(fields, i18n.Field(at+".target", ErrUnitCheck, "unit", c.Target))
		}
	}
	return fields
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// bundleFormat is the version of how bundles are laid out, which the
// hash covers besides what builds them. Format 2 bundles are installed by
// their hash, state what they are inside, and run from any directory.
const bundleFormat = 2

// RecipeContent is what a recipe builds: what its hash covers.
type RecipeContent struct {
	Runtime    string            `json:"runtime" doc:"The runtime"`
	Version    string            `json:"version" doc:"The exact version"`
	Extensions []RecipeExtension `json:"extensions,omitempty" doc:"The extensions with their PECL releases"`
	Flags      []string          `json:"flags,omitempty" doc:"The build options"`
	Ini        map[string]string `json:"ini,omitempty" doc:"The php.ini defaults"`
}

// Content returns what a recipe builds, normalized as its hash covers it,
// with a line resolved to its newest release.
func (s RecipeSpec) Content() RecipeContent {
	n := s
	n.Extensions = slices.Clone(s.Extensions)
	n.Flags = slices.Clone(s.Flags)
	normalizeRecipe(&n)
	if rel, ok := ResolveRelease(n.Runtime, n.Version); ok {
		n.Version = rel.Version
	}
	return RecipeContent{Runtime: n.Runtime, Version: n.Version, Extensions: n.Extensions, Flags: n.Flags, Ini: n.Ini}
}

// Title names what the recipe builds, such as PHP 8.4.26.
func (c RecipeContent) Title() string { return recipeTitle(c) }

// Spec returns the content as a recipe's spec, for rollbacks.
func (c RecipeContent) Spec() RecipeSpec {
	return RecipeSpec{Runtime: c.Runtime, Version: c.Version, Extensions: slices.Clone(c.Extensions), Flags: slices.Clone(c.Flags), Ini: c.Ini}
}

// hashedRecipe is what the hash is computed over: the recipe's content,
// the format of bundles, the build root it is compiled in, and a digest
// of everything that builds it.
type hashedRecipe struct {
	Format int           `json:"format"`
	Recipe RecipeContent `json:"recipe"`
	Root   string        `json:"root"`
	Inputs string        `json:"inputs"`
}

// Hash returns the recipe hash: the SHA-256 of the recipe's normalized
// content with the bundle format, the build root and the digest of what
// builds it, in hex. Two recipes with the same hash build the same bundle,
// so it names the bundle in the cache and the registry, and a change to
// the tables or the build scripts that changes how a recipe builds gives
// it a new hash: servers then build it again, and the builds workflow
// publishes it again.
func (c RecipeContent) Hash() string {
	root, inputs := "", ""
	if rel, ok := LookupRelease(c.Runtime, c.Version); ok {
		if d, ok := Debian(rel.Debian); ok {
			root = d.Codename + "@" + d.Snapshot
		}
		inputs = buildInputs(c)
	}
	data, _ := json.Marshal(hashedRecipe{Format: bundleFormat, Recipe: c, Root: root, Inputs: inputs})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Hash returns the recipe's hash.
func (s RecipeSpec) Hash() string { return s.Content().Hash() }

var hashPattern = lazyregexp.New(`^[0-9a-f]{64}$`)

// ValidHash reports whether h looks like a recipe hash.
func ValidHash(h string) bool { return hashPattern.MatchString(h) }

// shortHash is the part of a hash that names directories.
func shortHash(h string) string {
	if len(h) < 12 {
		return h
	}
	return h[:12]
}

// Paths on the server.
const (
	// cacheDir holds build roots, sources, work directories and the
	// content-addressed blobs of bundles.
	cacheDir = "/var/cache/racksail/builder"
	rootsDir = cacheDir + "/roots"
	// sourcesDir keeps downloaded sources by their SHA-256, so a rebuild
	// downloads nothing.
	sourcesDir = cacheDir + "/sources"
	workDir    = cacheDir + "/work"
	// blobsDir is an OCI image layout's blob store: bundles packed as
	// tar.gz layers, by digest, and their manifests.
	blobsDir = cacheDir + "/oci/blobs/sha256"
	// refsDir maps recipe hashes to the manifest of their bundle.
	refsDir = cacheDir + "/oci/refs"
	// buildsDir holds the bundles, each in a directory named by its
	// recipe hash, which is where the web module runs a site's runtime
	// from when the site names a build.
	buildsDir = system.RuntimesDir + "/builds"
	// linksDir holds each recipe's link to the build in use.
	linksDir = system.RuntimesDir + "/current"
	// builderUser runs builds.
	builderUser = "racksail-builder"
	// buildSlice is where builds run, under Racksail's own slice.
	buildSlice = "racksail-builder.slice"
)

// BundlePath is where the bundle of a recipe hash is installed.
func BundlePath(hash string) string { return path.Join(buildsDir, hash) }

// LinkPath is the link of a recipe to the build in use.
func LinkPath(id store.ID) string { return path.Join(linksDir, string(id)) }

// buildUnit is the transient unit a recipe's build runs in.
func buildUnit(hash string) string { return "racksail-build-" + shortHash(hash) + ".service" }
