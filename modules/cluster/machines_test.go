package cluster

import (
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// machineKindForTests stands in for the virtual machines module's
// machines, which may have ISO images in their CD drives and network
// cards.
var machineKindForTests = store.Define[machineSpec, store.Status](store.KindInfo{
	Name: machineKind, Prefix: "vm", Scope: store.ScopeServer,
	Title: "Virtual machine", Plural: "machines", Description: "A virtual machine, for the cluster's tests.",
})

type machineSpec struct {
	Name     string            `json:"name"`
	Media    []json.RawMessage `json:"media,omitempty"`
	Networks []json.RawMessage `json:"networks,omitempty"`
}

type machinesModule struct{ modules.Base }

func (machinesModule) Kinds() []store.Kind { return []store.Kind{machineKindForTests} }

func newMachinesModule() machinesModule {
	return machinesModule{modules.NewBase([]byte(`id: vms
name: Virtual machines
description: Virtual machines, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: apps
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
`))}
}

// The ISO library and the bridges of machines' network cards are on the
// panel's own server alone: placement keeps a machine with ISO images or
// network cards there though another server runs virtual machines, and
// one can't be put on another server, or be given them there.
func TestMachinesWithMediaOrCardsStayOnThePanel(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, newMachinesModule())
	e.TurnOn(t, "vms")
	// web2 runs virtual machines too, and comes first for them: it has as
	// much room as the panel's own server, which has an account more.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, web2)
		if err != nil {
			return err
		}
		var spec ServerSpec
		if err := json.Unmarshal(r.Spec, &spec); err != nil {
			return err
		}
		spec.Roles = append(spec.Roles, RoleVMs)
		if r.Spec, err = json.Marshal(spec); err != nil {
			return err
		}
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	acct := store.NewID(account.Kind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Open an account on the panel's own server", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: acct, Scope: store.AccountScope(acct), Labels: map[string]string{capabilities.PlaceOnPanelLabel: "true"},
		Spec: modulestest.JSON(t, account.AccountSpec{Slug: "local", Name: "Local"}),
	}}})

	const (
		plain = `{"name":"plain"}`
		iso   = `{"name":"installer","media":[{"iso":"iso_01"}]}`
		cards = `{"name":"router","networks":[{"name":"eth0","mode":"nat"}]}`
	)
	for spec, want := range map[string]store.ID{plain: web2, iso: "", cards: ""} {
		r := &store.Resource{Meta: store.Meta{Kind: machineKind, Scope: store.ServerScope()}, Spec: json.RawMessage(spec)}
		if got, err := m.place(ctx, e.Store, r); err != nil || got != want {
			t.Errorf("placement put %s on %q, %v; want %q", spec, got, err, want)
		}
	}

	add := func(spec string) error {
		_, err := e.Submit(t, changeset.Request{Title: "Add a machine on web2", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: machineKind, Scope: store.ServerScope(), Server: web2, Spec: json.RawMessage(spec),
		}}})
		return err
	}
	if err := add(plain); err != nil {
		t.Errorf("adding a machine on web2: %v", err)
	}
	for _, spec := range []string{iso, cards} {
		if err := add(spec); !ErrMachineElsewhere.Is(err) {
			t.Errorf("adding %s on web2: %v", spec, err)
		}
	}

	// A machine on web2 isn't given network cards there.
	id := store.NewID(machineKindForTests.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: machineKind, Scope: store.ServerScope(), Server: web2}, Spec: json.RawMessage(plain)})
	}); err != nil {
		t.Fatal(err)
	}
	r, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Submit(t, changeset.Request{Title: "Give plain a network card", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: machineKind, ID: id, Revision: r.Revision, Spec: json.RawMessage(`{"name":"plain","networks":[{"name":"eth0","mode":"nat"}]}`),
	}}})
	if !ErrMachineElsewhere.Is(err) {
		t.Errorf("giving a machine on web2 a network card: %v", err)
	}
}
