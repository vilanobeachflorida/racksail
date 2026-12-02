package web

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// On a server the installer, install.sh or a cloud image set up, the
// racksail executable is in /usr/local/bin, not where its package puts it,
// and the wake proxies in front of PHP, of an app's web process and of an
// account's Apache run it from there, or every dynamic site would fail.
func TestWakeProxiesRunRacksailWhereItIs(t *testing.T) {
	e := newTestEnv(t)
	if err := e.Machine.MoveRacksail(system.InstalledRacksail); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []SiteSpec{
		{Name: "shop", Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}},
		{Name: "legacy", Stack: StackApache, Runtime: RuntimeRef{Version: "8.4"}},
		{Name: "app", Stack: StackNode, Processes: []Process{{Name: "web", Command: "node server.js"}}},
	} {
		s := e.create(t, spec, nil)
		if s.Status.Phase != store.PhaseReady {
			t.Fatalf("%s is %s: %s", spec.Name, s.Status.Phase, s.Status.Message)
		}
	}
	for _, base := range []string{unitBase(e.slug, "shop"), apacheBase(e.slug), unitBase(e.slug, "app")} {
		unit := e.file(t, system.UnitDir+"/"+base+"-proxy.service")
		if !strings.Contains(unit, "ExecStart=/usr/local/bin/racksail wake-proxy ") {
			t.Errorf("%s-proxy.service:\n%s", base, unit)
		}
	}
}
