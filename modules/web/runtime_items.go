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
// it when no site runs on it, since the item installed it to stay.
// Uninstalling the item removes it when no site runs on it, and otherwise
// leaves it to the sites, as if one of them had installed it, so it goes
// when the last of them moves on.

// Errors of uninstalling a runtime item whose runtime a site came to run
// on after the uninstall was prepared, which would remove it from under
// the site. A build is named by its runtime and its recipe's hash apart,
// so each language words them as it does.
var (
	ErrRuntimeInUse = i18n.Define("web.runtime_in_use", http.StatusConflict, "Sites run on {runtime} now. Uninstall the item again to leave it to them.")
	ErrBuildInUse   = i18n.Define("web.build_in_use", http.StatusConflict, "Sites run on the {runtime} build {build} now. Uninstall the item again to leave it to them.")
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

// specRef is the ref a runtime is found by.
func specRef(spec RuntimeSpec) string {
	if spec.Ref != "" {
		return spec.Ref
	}
	return runtimeRef(spec.Name, spec.Version, spec.Build)
}

// InUse says whether sites run on a runtime, which uninstalling the item
// that installed it, or an upgrade of the item that drops it, then leaves
// to them (modules.UseProvider). The runtime loses the item's label, so
// the module removes it with the last site that needs it, as it does the
// runtimes sites installed.
func (m *Module) InUse(ctx context.Context, r *store.Resource) (bool, error) {
	if r.Kind != Runtime.Name() {
		return false, nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		svc := m.svc()
		if svc == nil || svc.Store == nil {
			return false, errors.New("web: there is no store to find the sites that run on a runtime in")
		}
		rd = svc.Store
	}
	rt, err := Runtime.Decode(r)
	if err != nil {
		return false, err
	}
	sites, err := sitesIn(ctx, rd)
	if err != nil {
		return false, err
	}
	_, used := needed(sites)[specRef(rt.Spec)]
	return used, nil
}

// runtimeHooks keep a catalog item from taking its runtime away from a
// site that came to run on it between the uninstall being prepared, which
// leaves the runtimes sites run on, and being carried out. The check is
// on the installation's delete, which comes after the runtime's in an
// uninstall, rather than on the runtime's: removing the module with its
// data deletes the sites and their runtimes in one change set, whatever
// order it lists them in, and leaves installations alone. The module's
// own runtimes need no such hook, since it only removes those no site
// needs.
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

// keepItemRuntimes refuses to uninstall an item when the change set
// removes its runtime while sites run on it, as the change set leaves
// them. A runtime the uninstall leaves to its sites isn't removed, and one
// gone already, as when the module was removed with its data, has no
// sites left.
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
		if !r.Deleted() {
			continue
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
		if _, used := want[specRef(rt.Spec)]; used {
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
