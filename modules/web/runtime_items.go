package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A runtime can also be installed from the catalog, as a runtime item,
// ahead of the sites that will run on it. Such a runtime belongs to the
// item's installation as well as to the sites: the module doesn't remove
// it when no site runs on it, since the item installed it to stay, and the
// item can't be uninstalled while sites run on it.

// ErrRuntimeInUse is what removing a runtime that sites still run on hears.
var ErrRuntimeInUse = i18n.Define("web.runtime_in_use", http.StatusConflict, "Sites still run on {runtime}, so it stays until they move to another.")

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
// sites that run on it: uninstalling the item waits until they have moved
// to another, and upgrading it keeps the PHP extensions they asked for.
// The module's own runtimes need no such hook, since it only removes those
// no site needs.
func (m *Module) runtimeHooks() []hooks.Registration {
	return []hooks.Registration{{
		Point: hooks.KindPoint(Runtime.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
		Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Web hosting", OnValidate: m.keepItemRuntime,
	}, {
		Point: hooks.KindPoint(Runtime.Name(), "update", changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
		Failure: hooks.Allow, Deadline: 5 * time.Second, Label: "Web hosting", OnModify: m.keepSiteExtensions,
	}}
}

// keepSiteExtensions keeps the PHP extensions sites asked for on a PHP line
// whose spec a change rewrites without them, such as upgrading the item
// that installed it, so the sites keep what they run with.
func (m *Module) keepSiteExtensions(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || c.ChangeSet == nil {
		return nil
	}
	var want map[string]RuntimeSpec
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if ch.Kind != Runtime.Name() || ch.Op != changeset.OpUpdate || len(ch.After) == 0 {
			continue
		}
		var spec RuntimeSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		if spec.Name != RuntimePHP {
			continue
		}
		if want == nil {
			sites, err := sitesIn(ctx, rd)
			if err != nil {
				return err
			}
			want = needed(sites)
		}
		ref := spec.Ref
		if ref == "" {
			ref = runtimeRef(spec.Name, spec.Version, spec.Build)
		}
		w, used := want[ref]
		if !used {
			continue
		}
		exts := mergeStrings(spec.Extensions, w.Extensions)
		if len(exts) == len(spec.Extensions) {
			continue
		}
		slices.Sort(exts)
		spec.Extensions = exts
		after, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		c.ChangeSet.Changes[i].After = after
	}
	return nil
}

// keepItemRuntime refuses to remove a runtime a catalog item installed
// while sites still run on it.
func (m *Module) keepItemRuntime(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Runtime.Name() || ch.Op != changeset.OpDelete || len(ch.Before) == 0 || ch.Labels[installationLabel] == "" {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var spec RuntimeSpec
	if err := json.Unmarshal(ch.Before, &spec); err != nil {
		return err
	}
	ref := spec.Ref
	if ref == "" {
		ref = runtimeRef(spec.Name, spec.Version, spec.Build)
	}
	sites, err := sitesIn(ctx, rd)
	if err != nil {
		return err
	}
	if _, used := needed(sites)[ref]; !used {
		return nil
	}
	return ErrRuntimeInUse.New("runtime", runtimeName(spec))
}

// runtimeName names a runtime as people know it: PHP 8.4, a build of
// PHP, or a tool Debian ships by its name alone.
func runtimeName(spec RuntimeSpec) string {
	info, ok := runtimeInfo(spec.Name)
	title := spec.Name
	if ok {
		title = info.Title
	}
	switch {
	case spec.Build != "":
		return "the " + title + " build " + spec.Build[:min(12, len(spec.Build))]
	case spec.Version == "" || spec.Version == "debian":
		return title
	}
	return title + " " + spec.Version
}
