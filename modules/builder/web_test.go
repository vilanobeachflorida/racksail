package builder

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The web module simulates systemd-run for the units it starts. With it
// linked in, as it is in the product, builds still run as their script
// would and leave a bundle sites can run.
func TestBuildsRunWithTheWebModule(t *testing.T) {
	m := newModule()
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), web.New(), m)
	e.TurnOn(t, "web")
	e.TurnOn(t, "builder")
	id := createRecipe(t, e, RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis", Version: "6.3.0"}}})
	obj := getRecipe(t, e, id)
	if obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil {
		t.Fatalf("status: %+v", obj.Status)
	}
	if got := linkTarget(t, e, id); got != BundlePath(obj.Spec.Hash()) {
		t.Errorf("link -> %q", got)
	}
	log := buildLog(t, e, id)
	for _, want := range []string{"==> Configuring PHP 8.4.26", "==> Done"} {
		if !strings.Contains(log, want) {
			t.Errorf("the build's log lacks %q:\n%s", want, log)
		}
	}
}
