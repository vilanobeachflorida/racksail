package all

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/containers"
	"github.com/vilanobeachflorida/racksail/modules/files"
	"github.com/vilanobeachflorida/racksail/modules/hosting"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The plan the hosting module keeps an account on holds the account, in
// the modules that offer what the plan decides, to what it includes: its
// features and isolation in web hosting, shell access and SSH keys in
// files and terminal, and container images in containers. A change set
// that moves the account to another plan is held to the plan it moves it
// to, and a change that turns on nothing the plan decides isn't held.
func TestPlansHoldAccountsToWhatTheyInclude(t *testing.T) {
	ctx := context.Background()
	shared := capabilities.NetworkAddress{ID: "addr_shared", IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared}
	e := modulestest.New(t, modulestest.Options{Kinds: []store.Kind{identity.UserKind}},
		modulestest.StandIn("network", capabilities.Addresses.Provide(capabilitiestest.NewAddresses(shared)),
			capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Bridges.Provide(capabilitiestest.NewBridges())),
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS())),
		modulestest.StandIn("databases"), modulestest.StandIn("mail"), modulestest.StandIn("ai"),
		modulestest.StandIn("backups"), modulestest.StandIn("storage"), modulestest.StandIn("shares"),
		web.New(), hosting.New(), files.New(), containers.New())
	e.Services.Edge = edge.NewTable()
	for _, id := range []string{"web", "hosting", "files", "containers"} {
		e.TurnOn(t, id)
	}
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The account has its user and home on the server, as its reconciler
	// makes them.
	steps, err := account.Steps(acct.Spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	acct.Status.UID = system.AccountUIDMin + 1
	r, err := account.Kind.Encode(acct)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.UpdateStatus(ctx, r.ID, r.Status) }); err != nil {
		t.Fatal(err)
	}

	basic, pro := store.NewID(hosting.Plan.Info().Prefix), store.NewID(hosting.Plan.Info().Prefix)
	cust := store.NewID(hosting.Customer.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Sell plans", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: hosting.Plan.Name(), ID: basic, Scope: store.ServerScope(), Spec: modulestest.JSON(t, hosting.PlanSpec{Name: "Basic", Code: "basic"})},
		{Op: changeset.OpCreate, Kind: hosting.Plan.Name(), ID: pro, Scope: store.ServerScope(), Spec: modulestest.JSON(t, hosting.PlanSpec{
			Name: "Pro", Code: "pro", Shell: true, Isolation: hosting.IsolationContainer, Features: []string{capabilities.FeatureSSHKeys, capabilities.FeatureContainers},
		})},
	}})
	e.MustApply(t, changeset.Request{Title: "Put the account on Basic", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: hosting.Customer.Name(), ID: cust, Scope: scope, Spec: modulestest.JSON(t, hosting.CustomerSpec{Plan: basic})},
	}})

	// refused previews changes and lists what the plan refuses, by the
	// field that asks for it and what the plan leaves out, or keeps apart.
	refused := func(changes ...changeset.Change) ([]string, error) {
		t.Helper()
		_, err := e.Submit(t, changeset.Request{Title: "Try", DryRun: true, Changes: changes})
		if err == nil {
			return nil, nil
		}
		var out []string
		for _, f := range i18n.From(err).Fields {
			switch f.Code {
			case capabilities.ErrNotInPlan.Code:
				out = append(out, fmt.Sprintf("%s=%v", f.Path, f.Params["feature"]))
			case web.ErrPlanIsolation.Code:
				out = append(out, fmt.Sprintf("%s=%v", f.Path, f.Params["isolation"]))
			}
		}
		return out, err
	}
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 ada@laptop"
	shell := changeset.Change{Op: changeset.OpCreate, Kind: "files.shell", Scope: scope, Spec: modulestest.JSON(t, files.ShellSpec{SSH: true, Keys: []files.SSHKey{{Name: "deploy", PublicKey: key}}})}
	keys := changeset.Change{Op: changeset.OpCreate, Kind: "files.sftp_user", Scope: scope, Spec: modulestest.JSON(t, files.SFTPUserSpec{
		Name: "designer", SSHKeys: []files.SSHKey{{Name: "laptop", PublicKey: key}},
	})}
	app := changeset.Change{Op: changeset.OpCreate, Kind: containers.AppKind.Name(), Scope: scope, Spec: modulestest.JSON(t, containers.AppSpec{Name: "notes", Image: "ghcr.io/example/notes:2"})}
	site := func(s web.SiteSpec) changeset.Change {
		return changeset.Change{Op: changeset.OpCreate, Kind: web.Site.Name(), Scope: scope, Spec: modulestest.JSON(t, s)}
	}
	php := web.SiteSpec{Name: "shop", Stack: web.StackPHP, Runtime: web.RuntimeRef{Version: "8.4"}}
	alwaysOn := php
	alwaysOn.Name, alwaysOn.AlwaysOn = "busy", true
	image := web.SiteSpec{Name: "app", Stack: web.StackContainer, Container: web.ContainerSettings{Image: "ghcr.io/example/app:1.2"}}
	for _, c := range []struct {
		what   string
		change changeset.Change
		want   []string
	}{
		{"shell access over SSH", shell, []string{"spec=shell", "spec.ssh=ssh_keys"}},
		{"an SFTP user with SSH keys", keys, []string{"spec.sshKeys=ssh_keys"}},
		{"a container app", app, []string{"spec.image=containers"}},
		{"an always-on site", site(alwaysOn), []string{"spec.alwaysOn=always_on"}},
		{"a site of a container image", site(image), []string{"spec.stack=containers"}},
	} {
		if got, err := refused(c.change); !slices.Equal(got, c.want) {
			t.Errorf("%s on Basic: refused %v, want %v (%v)", c.what, got, c.want, err)
		}
	}
	// What the plan doesn't decide goes through: an SFTP user signing in
	// with a password alone, and a PHP site in the account's sandbox.
	plain := changeset.Change{Op: changeset.OpCreate, Kind: "files.sftp_user", Scope: scope, Spec: modulestest.JSON(t, files.SFTPUserSpec{Name: "uploads", Directory: "uploads"})}
	for what, ch := range map[string]changeset.Change{"an SFTP user without keys": plain, "a PHP site": site(php)} {
		if got, err := refused(ch); len(got) != 0 || err != nil {
			t.Errorf("%s on Basic: refused %v, %v", what, got, err)
		}
	}

	// Moved to Pro in the same change set, the account may have them.
	sub, err := hosting.Customer.Get(ctx, e.Store, cust)
	if err != nil {
		t.Fatal(err)
	}
	moved := sub.Spec
	moved.Plan = pro
	move := changeset.Change{Op: changeset.OpUpdate, Kind: hosting.Customer.Name(), ID: cust, Revision: sub.Revision, Spec: modulestest.JSON(t, moved)}
	for what, ch := range map[string]changeset.Change{"shell access": shell, "an SFTP user with keys": keys, "a container app": app, "a site of a container image": site(image)} {
		if got, err := refused(move, ch); len(got) != 0 || err != nil {
			t.Errorf("%s with the move to Pro: refused %v, %v", what, got, err)
		}
	}
	// Pro keeps what the account runs in containers, so its sites run
	// nothing on the server itself.
	if got, err := refused(move, site(php)); !slices.Equal(got, []string{"changes[1].spec.stack=container"}) {
		t.Errorf("a PHP site with the move to Pro: refused %v (%v)", got, err)
	}
	e.MustApply(t, changeset.Request{Title: "Move to Pro and open a shell", Changes: []changeset.Change{move, shell}})
	if list, err := e.Store.List(ctx, store.Query{Kind: "files.shell", Scope: &scope}); err != nil || len(list.Items) != 1 {
		t.Errorf("the account's shell access: %+v, %v", list, err)
	}
}
