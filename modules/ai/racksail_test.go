package ai

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// On a server the installer, install.sh or a cloud image set up, the
// racksail executable is in /usr/local/bin, not where its package puts it,
// and the local model service's wake proxy runs it from there, or the
// service would never start.
func TestLocalModelsRunRacksailWhereItIs(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{}, append(standIns(capabilitiestest.NewPlans()), New())...)
	if err := e.Machine.MoveRacksail(system.InstalledRacksail); err != nil {
		t.Fatal(err)
	}
	e.TurnOn(t, "ai")
	model := store.NewID(Model.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Use a local model", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Model.Name(), ID: model, Scope: store.ServerScope(), Spec: mustRaw(testModel(e))},
		{Op: changeset.OpCreate, Kind: Local.Name(), Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{Model: model, MemoryMaxMB: 2048})},
	}})
	e.Settle(t)
	unit, err := e.Machine.Backend().Files.ReadFile(ctx, system.UnitDir+"/"+llamaUnits[1], 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/racksail wake-proxy ") {
		t.Errorf("%s:\n%s", llamaUnits[1], unit)
	}
}
