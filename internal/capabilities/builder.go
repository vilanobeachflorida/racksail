package capabilities

import (
	"context"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Runtimes is builder.runtimes: runtime builds made for other modules'
// resources, such as a site's PHP with the extensions and versions it asks
// for, or an old PHP that no repository packages anymore. A consumer asks
// for a recipe for an owner and gets the changes that make it, with the
// path its units run the build from, known before the build exists; the
// builder downloads a signed prebuilt bundle or compiles one, and moves
// that path to each new build in one step, back again when the owner's
// checks fail. The builder module provides it; web uses it.
var Runtimes = Define[RuntimeBuilds](Info{
	Name: "builder.runtimes", Title: "Runtime builds",
	Description: "Builds runtimes such as PHP with chosen extensions for a site, and switches the site to each new build with rollback.",
})

// RuntimeBuilds builds runtimes for the resources that run on them.
type RuntimeBuilds interface {
	// Offers lists what can be built: each runtime's versions and, for
	// PHP, the extensions every version has, with those it can't build
	// and why.
	Offers(ctx context.Context) ([]RuntimeOffer, error)
	// Hash fills in what a recipe leaves to the builder, such as the PECL
	// release of an extension, and returns the recipe with its hash. Two
	// recipes with the same hash are the same build, built once.
	Hash(recipe RuntimeRecipe) (RuntimeRecipe, string, error)
	// Ensure returns the changes that give an owner a build of a recipe
	// under a name, such as "php": a recipe the builder keeps, created or
	// updated, whose build the owner's units run from Path. Asking again
	// with another recipe changes it, which builds the new recipe and
	// switches Path to it once it is ready.
	Ensure(ctx context.Context, rd store.Reader, req RuntimeRequest) (RuntimePlan, error)
	// Bundle says what this server has of the build of a recipe hash.
	Bundle(ctx context.Context, rd store.Reader, hash string) (RuntimeBundle, error)
	// Release returns the deletes of the recipes made for an owner. Their
	// builds stay in the cache for its days, in case they are asked for
	// again.
	Release(ctx context.Context, rd store.Reader, owner Owner) ([]changeset.Change, error)
}

// RuntimeRecipe is what to build.
type RuntimeRecipe struct {
	Runtime string `json:"runtime" doc:"php, node, python or ruby"`
	// Version is exact, such as 8.4.26, or a line, such as 8.4, for its
	// newest release.
	Version    string             `json:"version" doc:"The exact version, or a line such as 8.4 for its newest release"`
	Extensions []RuntimeExtension `json:"extensions,omitempty" doc:"PHP extensions, with their PECL release when they have one"`
	Flags      []string           `json:"flags,omitempty" doc:"Build options, such as zts"`
	Ini        map[string]string  `json:"ini,omitempty" doc:"php.ini defaults the build carries"`
}

// RuntimeExtension is an extension a recipe builds in.
type RuntimeExtension struct {
	Name    string `json:"name" doc:"The extension, such as redis"`
	Version string `json:"version,omitempty" doc:"Its PECL release; the builder's choice when empty"`
}

var runtimeNamePattern = lazyregexp.New(`^[a-z][a-z0-9-]{0,31}$`)

// RuntimeRequest asks for a build for an owner.
type RuntimeRequest struct {
	Owner Owner `json:"owner" doc:"The resource that runs on the build"`
	// Name tells an owner's builds apart; an owner has one per name.
	Name   string        `json:"name" doc:"Which of the owner's builds it is, such as php"`
	Recipe RuntimeRecipe `json:"recipe" doc:"What to build"`
	// Restart are the owner's units that run on the build, restarted when
	// Path moves to a new one.
	Restart []string `json:"restart,omitempty" doc:"The owner's units, restarted on each new build"`
	// Checks confirm the owner works on a new build; when one fails, Path
	// goes back to the build before.
	Checks []reconcile.HealthCheck `json:"checks,omitempty" doc:"Checks that confirm a new build works; one that fails rolls the switch back"`
}

// Validate checks a request's owner and name.
func (r RuntimeRequest) Validate() error {
	if err := r.Owner.Validate(); err != nil {
		return err
	}
	if !runtimeNamePattern.MatchString(r.Name) {
		return fmt.Errorf("capabilities: %q isn't a name for an owner's build, such as php", r.Name)
	}
	return nil
}

// RuntimePlan is what Ensure answers with.
type RuntimePlan struct {
	Changes []changeset.Change `json:"changes" doc:"The changes that make the owner's recipe what was asked"`
	// Recipe is the recipe's ID, chosen up front for a new one.
	Recipe store.ID `json:"recipe" doc:"The recipe's ID"`
	Hash   string   `json:"hash" doc:"The recipe hash"`
	// Path is where the owner runs the build from: a link that moves to
	// each new build, the same for the owner's whole life.
	Path string `json:"path" doc:"Where the owner's units run the build from"`
	// BundlePath is where the build of this hash is installed.
	BundlePath string `json:"bundlePath" doc:"Where the build of the hash is installed"`
	// Ready says the build is installed already.
	Ready bool `json:"ready" doc:"Whether the build is installed already"`
	// Active is the hash of the build Path leads to now, which stays in use
	// until the new one is ready and switched to; empty until the owner's
	// first build is in place, before which nothing runs from Path.
	Active string `json:"active,omitempty" doc:"The recipe hash of the build Path leads to now; empty until the first build is in place"`
}

// RuntimeBundle is what a server has of the build of a recipe hash.
type RuntimeBundle struct {
	Hash    string `json:"hash" doc:"The recipe hash"`
	Runtime string `json:"runtime,omitempty" doc:"The runtime"`
	Version string `json:"version,omitempty" doc:"The runtime version"`
	Path    string `json:"path,omitempty" doc:"Where the build is installed"`
	// Ready says the build is installed; Building that a build of it runs.
	Ready    bool   `json:"ready" doc:"Whether the build is installed"`
	Building bool   `json:"building" doc:"Whether it is being built now"`
	Source   string `json:"source,omitempty" doc:"Where the build came from: prebuilt, local or cache"`
	Size     int64  `json:"size,omitempty" doc:"Its size on disk, in bytes"`
	// Recipes are the recipes that ask for it.
	Recipes []store.ID `json:"recipes,omitempty" doc:"The recipes that ask for it"`
}

// RuntimeOffer is a runtime and what can be built of it.
type RuntimeOffer struct {
	Runtime  string           `json:"runtime" doc:"php, node, python or ruby"`
	Title    string           `json:"title" doc:"What the runtime is called"`
	Versions []RuntimeVersion `json:"versions" doc:"The versions, oldest first"`
}

// RuntimeVersion is one version of a runtime and what it can be built
// with.
type RuntimeVersion struct {
	Version   string `json:"version" doc:"The exact version"`
	Line      string `json:"line" doc:"Its major and minor version"`
	EndOfLife bool   `json:"endOfLife,omitempty" doc:"Whether upstream no longer fixes it"`
	// Latest marks the newest release of its line, which a recipe that
	// names the line builds; older ones stay buildable for the recipes
	// pinned to them.
	Latest bool `json:"latest,omitempty" doc:"Whether it is the newest release of its line, which a recipe naming the line builds"`
	// Debian is the release of the build root it builds in.
	Debian string `json:"debian" doc:"The Debian release its build root has"`
	// Included are the extensions every build of it has.
	Included   []string        `json:"included,omitempty" doc:"Extensions every build has"`
	Extensions []RuntimeOption `json:"extensions,omitempty" doc:"Extensions a recipe can add, with those that can't be built and why"`
	Flags      []RuntimeOption `json:"flags,omitempty" doc:"Build options, with those that can't be used and why"`
	// DownloadBytes is what compiling it downloads, without extensions.
	DownloadBytes int64 `json:"downloadBytes,omitempty" doc:"What building it downloads, without extensions, in bytes"`
}

// RuntimeOption is an extension or build option of a version.
type RuntimeOption struct {
	Name      string `json:"name" doc:"The extension or option"`
	Summary   string `json:"summary,omitempty" doc:"What it is for"`
	Available bool   `json:"available" doc:"Whether it can be built for the version"`
	// Reason is a code the screens translate, with Params; Message is the
	// English text.
	Reason  string            `json:"reason,omitempty" doc:"Why it can't be built, as a code"`
	Params  map[string]string `json:"params,omitempty" doc:"What fills in the reason's message"`
	Message string            `json:"message,omitempty" doc:"Why it can't be built, in English"`
	// Versions are its PECL releases, the default first; none for
	// extensions the runtime comes with.
	Versions []string `json:"versions,omitempty" doc:"Its PECL releases, the default first"`
	// Requires are extensions it needs built along.
	Requires []string `json:"requires,omitempty" doc:"Extensions it needs built along"`
}
