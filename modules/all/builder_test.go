package all

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The web module simulates systemd-run for the units it starts. With it
// linked in, as it is in the product, builds still run as their script
// would and leave a bundle sites can run.
func TestBuildsRunWithTheWebModule(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), web.New(), builder.New())
	e.TurnOn(t, "web")
	e.TurnOn(t, "builder")
	id := store.NewID(builder.Recipe.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Build", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: builder.Recipe.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, builder.RecipeSpec{Runtime: builder.PHP, Version: "8.4.26", Extensions: []builder.RecipeExtension{{Name: "intl"}, {Name: "redis", Version: "6.3.0"}}}),
	}}})
	e.Settle(t)
	obj, err := builder.Recipe.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil {
		t.Fatalf("status: %+v", obj.Status)
	}
	if info, err := e.Machine.Backend().Files.Stat(ctx, builder.LinkPath(id)); err != nil || info.Target != builder.BundlePath(obj.Spec.Hash()) {
		t.Errorf("link -> %+v %v", info, err)
	}
	list, _, err := e.Queue.List(ctx, jobs.Filter{Type: builder.BuildJob, Resource: id, Limit: 10})
	if err != nil || len(list) == 0 {
		t.Fatalf("no build job: %v", err)
	}
	lines, err := e.Queue.Logs(ctx, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for _, l := range lines {
		log.WriteString(l.Message + "\n")
	}
	for _, want := range []string{"==> Configuring PHP 8.4.26", "==> Done"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the build's log lacks %q:\n%s", want, log.String())
		}
	}
}
