package shares

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// While the hosting module holds an account back, nobody reaches the
// account's shares and its share users can't sign in; all comes back once
// it lets the account go. The module follows the hosting module's events,
// and looks again for any it missed.
func TestSuspendedAccount(t *testing.T) {
	susp := capabilitiestest.NewSuspensions()
	te := newEnvWith(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		"hosting": {capabilities.Suspensions.Provide(susp)},
	}}, nil)
	ctx := context.Background()
	acct := te.Account(t)
	jo, shop, docs := store.NewID("shuser"), store.NewID("share"), store.NewID("share")
	te.apply(t, "Shop",
		create(t, User.Name(), jo, acct, UserSpec{Name: "jo"}, map[string]string{"password": "jo's password"}),
		create(t, Share.Name(), shop, acct, ShareSpec{Name: "Shop", Protocols: Protocols{SMB: true, WebDAV: true}, Guest: GuestRead,
			Access: []Grant{{User: jo, Access: AccessWrite}}}, nil),
		create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}, Guest: GuestRead}, nil))
	te.makeVolumes(t, shop, docs)
	served := func(name string) bool {
		conf := te.read(t, sambaConfFile)
		i := strings.Index(conf, "["+name+"]")
		if i < 0 {
			return false
		}
		section := conf[i+1:]
		if j := strings.Index(section, "\n["); j >= 0 {
			section = section[:j]
		}
		return !strings.Contains(section, "available = no")
	}
	sambaOff := func(user string) bool {
		accts, err := simReadPassdb(ctx, te.Machine)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(accts, func(a simAccount) bool { return a.user == unixUser(user) })
		return i < 0 || accts[i].disabled
	}
	if !served("Shop") || !signsIn(t, te, "jo", "jo's password") || sambaOff("jo") || !strings.Contains(te.read(t, webdavConf), `Alias "/Shop"`) {
		t.Fatal("before the suspension, the account's share isn't served")
	}

	// The queue that has resources reconciled again runs, as in the panel.
	run, stop := context.WithCancel(ctx)
	defer stop()
	go te.Runner.Run(run, time.Hour)

	susp.Suspend(acct.ID, capabilities.AccountSuspension{State: "suspended", Reason: "billing"})
	if err := te.Events.Publish(ctx, events.Event{Type: "hosting.customer.suspended", Severity: events.SeverityWarning, Scope: acct,
		Kind: "hosting.customer", Message: "The account was suspended."}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the account's share and user to follow the suspension", func() bool {
		return te.share(t, shop).Status.Suspended && te.user(t, jo).Status.Suspended
	})
	eventually(t, "smb.conf to follow the suspension", func() bool { return !served("Shop") })
	// A share's plan made before the suspension may give jo a sign-in
	// again, which jo's next reconcile takes away.
	eventually(t, "the suspended account's share user to be turned away", func() bool {
		return !signsIn(t, te, "jo", "jo's password") && sambaOff("jo")
	})
	// The WebDAV server's configuration is written after Samba's.
	eventually(t, "the WebDAV server to stop serving the suspended account's share", func() bool {
		return !strings.Contains(te.read(t, webdavConf), `Alias "/Shop"`)
	})
	if !served("Docs") || te.share(t, docs).Status.Suspended {
		t.Error("the server's own share follows the account's suspension")
	}

	// The account is let go without an event the module sees, as while the
	// panel restarted; its next look finds it.
	susp.Lift(acct.ID)
	if err := te.m.checkHeld(ctx, te.Services); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the account's share and user to be let go", func() bool {
		return !te.share(t, shop).Status.Suspended && !te.user(t, jo).Status.Suspended
	})
	eventually(t, "smb.conf to serve the share again", func() bool { return served("Shop") })
	// jo's sign-in comes back with jo's own reconcile, which may come after
	// the share's.
	eventually(t, "the share user to sign in again once the account is let go", func() bool {
		return signsIn(t, te, "jo", "jo's password") && !sambaOff("jo")
	})
}

// A share's plan makes the sign-ins of share users who have none, as the
// plan saw them. One made before an account was held back can run after
// the user's own reconcile turned them away; the user is reconciled again,
// and turned away again.
func TestASharesEarlierPlanLetsNoHeldUserIn(t *testing.T) {
	susp := capabilitiestest.NewSuspensions()
	te := newEnvWith(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		"hosting": {capabilities.Suspensions.Provide(susp)},
	}}, nil)
	ctx := context.Background()
	acct := te.Account(t)
	jo, shop := store.NewID("shuser"), store.NewID("share")
	te.apply(t, "Shop",
		create(t, User.Name(), jo, acct, UserSpec{Name: "jo"}, map[string]string{"password": "jo's password"}),
		create(t, Share.Name(), shop, acct, ShareSpec{Name: "Shop", Protocols: Protocols{SMB: true, WebDAV: true},
			Access: []Grant{{User: jo, Access: AccessWrite}}}, nil))
	te.makeVolumes(t, shop)
	te.runQueue(t)

	susp.Suspend(acct.ID, capabilities.AccountSuspension{State: "suspended", Reason: "billing"})
	if err := te.Events.Publish(ctx, events.Event{Type: "hosting.customer.suspended", Severity: events.SeverityWarning, Scope: acct,
		Kind: "hosting.customer", Message: "The account was suspended."}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "jo to be turned away", func() bool {
		return te.share(t, shop).Status.Suspended && te.user(t, jo).Status.Suspended && !signsIn(t, te, "jo", "jo's password")
	})

	// The steps of a plan the share made before the suspension run now.
	earlier := reconcile.Plan{Steps: []agent.Step{
		EnsureWebDAVUsers.Step(WebDAVUsersInput{Users: []WebDAVUserInput{{User: "jo", Password: "jo's password"}}}),
	}}
	if _, err := (&shareReconciler{m: te.m}).Apply(ctx, te.share(t, shop), earlier, stepRunner{te.Agent}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "jo to be turned away again", func() bool { return !signsIn(t, te, "jo", "jo's password") })
}

// stepRunner runs a reconcile's steps on the test's server.
type stepRunner struct{ c agent.Client }

func (r stepRunner) Run(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
	return agent.Execute(ctx, r.c, steps, agent.CallOptions{}, nil)
}

// A share user's status says what their reconcile did, not what the
// hosting module says by the time it is done. A plan made just before the
// account is held back leaves the user able to sign in, so the status
// doesn't say they are held back until the next reconcile turns them away;
// one made just before the account is let go leaves them held back until
// the next lets them in. Either way the module's look every minute finds
// the status to differ from the hosting module and asks for that one.
func TestAUsersStatusSaysWhatTheirPlanDid(t *testing.T) {
	susp := capabilitiestest.NewSuspensions()
	te := newEnvWith(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		"hosting": {capabilities.Suspensions.Provide(susp)},
	}}, nil)
	ctx := context.Background()
	acct := te.Account(t)
	jo, shop := store.NewID("shuser"), store.NewID("share")
	te.apply(t, "Shop",
		create(t, User.Name(), jo, acct, UserSpec{Name: "jo"}, map[string]string{"password": "jo's password"}),
		create(t, Share.Name(), shop, acct, ShareSpec{Name: "Shop", Protocols: Protocols{SMB: true, WebDAV: true},
			Access: []Grant{{User: jo, Access: AccessWrite}}}, nil))
	te.makeVolumes(t, shop)
	rec := &userReconciler{m: te.m}
	plan := func() (*store.Object[UserSpec, UserStatus], reconcile.Plan) {
		t.Helper()
		obj := te.user(t, jo)
		res, err := te.Store.Get(ctx, jo)
		if err != nil {
			t.Fatal(err)
		}
		p, err := rec.Plan(ctx, obj, reconcile.Request{Resource: res, Read: te.Store, Secrets: te.Services.Secrets})
		if err != nil {
			t.Fatal(err)
		}
		return obj, p
	}
	apply := func(obj *store.Object[UserSpec, UserStatus], p reconcile.Plan) bool {
		t.Helper()
		st, err := rec.Apply(ctx, obj, p, stepRunner{te.Agent})
		if err != nil {
			t.Fatal(err)
		}
		return st.Suspended
	}
	if !signsIn(t, te, "jo", "jo's password") {
		t.Fatal("jo can't sign in to begin with")
	}

	obj, p := plan()
	susp.Suspend(acct.ID, capabilities.AccountSuspension{State: "suspended", Reason: "billing"})
	if suspended, in := apply(obj, p), signsIn(t, te, "jo", "jo's password"); suspended || !in {
		t.Errorf("planned before the suspension: suspended %v, signs in %v", suspended, in)
	}
	obj, p = plan()
	if suspended, in := apply(obj, p), signsIn(t, te, "jo", "jo's password"); !suspended || in {
		t.Errorf("planned during the suspension: suspended %v, signs in %v", suspended, in)
	}
	obj, p = plan()
	susp.Lift(acct.ID)
	if suspended, in := apply(obj, p), signsIn(t, te, "jo", "jo's password"); !suspended || in {
		t.Errorf("planned before the account was let go: suspended %v, signs in %v", suspended, in)
	}
	obj, p = plan()
	if suspended, in := apply(obj, p), signsIn(t, te, "jo", "jo's password"); suspended || !in {
		t.Errorf("planned once the account was let go: suspended %v, signs in %v", suspended, in)
	}
}

// Samba ends the connections to the shares a new configuration no longer
// serves, as one of an account that was suspended, or deleted.
func TestApplySambaEndsConnections(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	shop := sambaShare{Name: "Shop", Path: tankShares + "share_shop/data", Write: []string{unixUser("jo")}}
	docs := sambaShare{Name: "Docs", Path: tankShares + "share_docs/data", Write: []string{unixUser("ann")}}
	if _, err := ApplySamba.Call(ctx, c, SambaConfigInput{Config: renderSamba(sambaConfig{Shares: []sambaShare{shop, docs}})}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	disconnects := func(res agent.Result) []string {
		var out []string
		for _, e := range res.Effects {
			if e.Type == system.EffectService && e.Action == "disconnect" {
				out = append(out, e.Detail)
			}
		}
		return out
	}
	held := shop
	held.Held = true
	before := countCalls(m, smbcontrolPath)
	res, err := ApplySamba.Call(ctx, c, SambaConfigInput{Config: renderSamba(sambaConfig{Shares: []sambaShare{held, docs}})}, agent.CallOptions{})
	if err != nil || !slices.Equal(disconnects(res), []string{"the connections to Shop"}) {
		t.Fatalf("holding Shop back = %+v, %v", res, err)
	}
	if n := countCalls(m, smbcontrolPath) - before; n != 2 {
		t.Errorf("smbcontrol ran %d times, want a reload and Shop's connections ended", n)
	}
	// Removing Docs ends its connections; a share that was unavailable
	// already has none.
	res, err = ApplySamba.Call(ctx, c, SambaConfigInput{Config: renderSamba(sambaConfig{Shares: []sambaShare{held}})}, agent.CallOptions{})
	if err != nil || !slices.Equal(disconnects(res), []string{"the connections to Docs"}) {
		t.Errorf("removing Docs = %+v, %v", res, err)
	}
	if got := sambaClosed(renderSamba(sambaConfig{Shares: []sambaShare{held}}), renderSamba(sambaConfig{Shares: []sambaShare{shop}})); len(got) != 0 {
		t.Errorf("serving Shop again ends the connections to %v", got)
	}
}
