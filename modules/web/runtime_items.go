package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A runtime can also be installed from the catalog, as a runtime item,
// ahead of the sites that will run on it. Such a runtime belongs to the
// item's installation as well as to the sites: the module doesn't remove
// it when no site runs on it, since the item installed it to stay, and the
// item can't be uninstalled while sites run on it.

// Errors of uninstalling a runtime item from under the sites that run on
// its runtime. A build is named by its runtime and its recipe's hash apart,
// so each language words them as it does.
var (
	ErrRuntimeInUse = i18n.Define("web.runtime_in_use", http.StatusConflict, "Sites still run on {runtime}. Move them to another version before uninstalling it.")
	ErrBuildInUse   = i18n.Define("web.build_in_use", http.StatusConflict, "Sites still run on the {runtime} build {build}. Move them to another build before uninstalling it.")
)

// installationLabel is the label the recipe engine puts on what an
// installation creates, naming the installation.
const installationLabel = "racksail.com/installation"

// heldByInstallation reports whether the installation of a catalog item
// that's still installed holds the runtime.
func heldByInstallation(ctx context.Context, rd store.Reader, rt *store.Object[RuntimeSpec, RuntimeStatusFull]) (bool, error) {
	id := rt.Labels[installationLabel]
	if id == "" {
		return false, nil
	}
	inst, err := rd.Get(ctx, store.ID(id))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return !inst.Deleted(), nil
}

// runtimeHooks keep a catalog item from taking its runtime away from the
// sites that run on it. The check is on the item's uninstall, the
// installation's delete, rather than on the runtime's: removing the module
// with its data deletes the sites and their runtimes in one change set,
// whatever order it lists them in, and leaves installations alone. The
// module's own runtimes need no such hook, since it only removes those no
// site needs.
func (m *Module) runtimeHooks(svc *servicesT) []hooks.Registration {
	kind := recipes.ServerInstallationKind.Info().Name
	if svc.Kinds == nil {
		return nil
	}
	if _, ok := svc.Kinds.Get(kind); !ok {
		return nil
	}
	return []hooks.Registration{{
		Point: hooks.KindPoint(kind, "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
		Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Web hosting", OnValidate: m.keepItemRuntimes,
	}}
}

// keepItemRuntimes refuses to uninstall an item whose runtime sites still
// run on, as the change set leaves them. The runtime may be deleted ahead
// of the installation in the same change set, as uninstalling lists it, or
// gone already, as when the module was removed with its data.
func (m *Module) keepItemRuntimes(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op != changeset.OpDelete || len(ch.Before) == 0 {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var inst recipes.InstallationSpec
	if err := json.Unmarshal(ch.Before, &inst); err != nil {
		return err
	}
	var want map[string]RuntimeSpec
	for _, res := range inst.Resources {
		if res.Kind != Runtime.Name() {
			continue
		}
		r, err := rd.Get(ctx, res.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		rt, err := Runtime.Decode(r)
		if err != nil {
			return err
		}
		if want == nil {
			sites, err := sitesIn(ctx, rd)
			if err != nil {
				return err
			}
			want = needed(sites)
		}
		ref := rt.Spec.Ref
		if ref == "" {
			ref = runtimeRef(rt.Spec.Name, rt.Spec.Version, rt.Spec.Build)
		}
		if _, used := want[ref]; used {
			return runtimeInUse(rt.Spec)
		}
	}
	return nil
}

// runtimeInUse is the refusal for a runtime sites run on, which names it
// as people know it: PHP 8.4, a build of PHP, or a tool Debian ships by
// its name alone.
func runtimeInUse(spec RuntimeSpec) error {
	title := spec.Name
	if info, ok := runtimeInfo(spec.Name); ok {
		title = info.Title
	}
	switch {
	case spec.Build != "":
		return ErrBuildInUse.New("runtime", title, "build", spec.Build[:min(12, len(spec.Build))])
	case spec.Version == "" || spec.Version == "debian":
		return ErrRuntimeInUse.New("runtime", title)
	}
	return ErrRuntimeInUse.New("runtime", title+" "+spec.Version)
}
