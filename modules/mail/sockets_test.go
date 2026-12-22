package mail

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// cyrusSockets are the units of the sockets Cyrus connects to.
var cyrusSockets = []string{render.AuthSocketUnit(mailauth.SocketCyrusSASL), render.AuthSocketUnit(mailauth.SocketCyrusLocalSASL)}

// serviceRestarts counts the restarts of the mail service.
func serviceRestarts(m *sim.Machine) int {
	n := 0
	for _, c := range m.Calls() {
		if c.Op == "restart" && c.Target == render.AuthService {
			n++
		}
	}
	return n
}

// A server whose first domain has no mailbox yet has no Cyrus, and so no
// user for its sockets. They come with the first mailbox, while the mail
// service already runs, and with mail turned off and on again.
func TestFirstMailboxAfterItsDomain(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{}, append(standIns(capabilitiestest.NewDNS("example.com")), New())...)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	scope := e.Account(t)
	e.MustApply(t, changeset.Request{Title: "A domain", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindDomain, Scope: scope, Spec: modulestest.JSON(t, DomainSpec{Name: "example.com"})},
	}})
	for _, unit := range render.AuthUnitNames(false) {
		e.RequireUnit(t, unit, "active")
	}
	units := e.Machine.Backend().Units
	for _, unit := range cyrusSockets {
		if st, err := units.Status(context.Background(), unit); err != nil || st.LoadState != "not-found" {
			t.Errorf("without Cyrus, %s is %s: %v", unit, st.LoadState, err)
		}
	}
	if n := serviceRestarts(e.Machine); n != 0 {
		t.Errorf("the mail service restarted %d times for a domain", n)
	}

	e.MustApply(t, changeset.Request{Title: "A mailbox", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: kindMailbox, ID: store.NewID(Mailbox.Info().Prefix), Scope: scope, Spec: modulestest.JSON(t, MailboxSpec{Address: "jo@example.com", Name: "Jo"}),
			Secrets: map[string]string{"password": "correct horse battery staple"}},
	}})
	for _, unit := range render.AuthUnitNames(true) {
		e.RequireUnit(t, unit, "active")
	}
	if n := serviceRestarts(e.Machine); n != 1 {
		t.Errorf("the mail service restarted %d times for Cyrus's sockets", n)
	}

	e.TurnOff(t, "mail")
	for _, unit := range render.AuthUnitNames(true) {
		e.RequireUnit(t, unit, "inactive")
	}
	e.TurnOn(t, "mail")
	for _, unit := range render.AuthUnitNames(true) {
		e.RequireUnit(t, unit, "active")
	}
}

// serviceSim is a simulated server with the mail service's units as this
// version installs them, and Postfix's user.
func serviceSim(t *testing.T) (context.Context, *sim.Machine, *agent.Local) {
	t.Helper()
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "mail"})
	c := agent.NewLocal(m.Backend(), nil)
	if _, err := agent.InstallPackages.Call(ctx, c, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "postfix"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.EnsureUser.Call(ctx, c, agent.EnsureUserInput{Name: mailauth.ServiceUser, System: true, Home: "/nonexistent", Locked: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureUnits.Call(ctx, c, EnsureUnitsInput{Set: UnitsAuth}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	return ctx, m, c
}

// The mail service starts with every socket installed, is left alone while
// they are open, and restarts for one installed while it runs, as after an
// update. A socket that can't open is said rather than left closed.
func TestStartService(t *testing.T) {
	ctx, m, c := serviceSim(t)
	units := m.Backend().Units
	start := func() (agent.Result, error) { return StartService.Call(ctx, c, NoInput{}, agent.CallOptions{}) }
	open := func() {
		t.Helper()
		for _, unit := range render.AuthUnitNames(false) {
			if st, err := units.Status(ctx, unit); err != nil || !st.Active() {
				t.Errorf("%s is %s: %v", unit, st.ActiveState, err)
			}
		}
	}
	if res, err := start(); err != nil || !res.Changed {
		t.Fatalf("starting the mail service: %+v, %v", res, err)
	}
	open()
	if res, err := start(); err != nil || res.Changed || serviceRestarts(m) != 0 {
		t.Errorf("starting it again: %+v, %v, after %d restarts", res, err, serviceRestarts(m))
	}

	late := render.AuthSocketUnit(mailauth.SocketSendmail)
	if err := units.Stop(ctx, late); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, late); err == nil {
		t.Fatal("a socket opened while its service ran, which systemd refuses")
	}
	if res, err := StartService.Call(ctx, c, NoInput{}, agent.CallOptions{Check: true}); err != nil || !res.Changed || serviceRestarts(m) != 0 {
		t.Errorf("checking first: %+v, %v, after %d restarts", res, err, serviceRestarts(m))
	}
	if res, err := start(); err != nil || !res.Changed || serviceRestarts(m) != 1 {
		t.Errorf("with a socket closed: %+v, %v, after %d restarts", res, err, serviceRestarts(m))
	}
	open()

	// A unit of a socket whose user is gone can't open.
	broken := render.AuthSocketUnit(mailauth.SocketReports)
	content, err := units.ReadUnit(ctx, broken)
	if err != nil {
		t.Fatal(err)
	}
	if err := units.Stop(ctx, broken); err != nil {
		t.Fatal(err)
	}
	if err := units.WriteUnit(ctx, broken, []byte(strings.Replace(string(content), "SocketUser=postfix", "SocketUser=nobody-here", 1))); err != nil {
		t.Fatal(err)
	}
	if _, err := start(); err == nil || !strings.Contains(err.Error(), broken) {
		t.Errorf("with a socket that can't open: %v", err)
	}
}

// A server where setting mail up failed on Cyrus's sockets, before Cyrus
// was there, has their units still. They go, so they don't fail again at
// every boot, and come back once Cyrus is installed.
func TestCyrusSocketsLeftBehind(t *testing.T) {
	ctx, m, c := serviceSim(t)
	units := m.Backend().Units
	old, err := render.AuthUnits("/usr/bin/racksail", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range render.AuthUnitNames(true) {
		if err := units.WriteUnit(ctx, name, old[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := units.Enable(ctx, cyrusSockets...); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, cyrusSockets[0]); err == nil {
		t.Fatal("a socket opened for a user who doesn't exist")
	}
	installed := func() []string {
		t.Helper()
		if _, err := EnsureUnits.Call(ctx, c, EnsureUnitsInput{Set: UnitsAuth}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, name := range render.AuthUnitNames(true) {
			if st, err := units.Status(ctx, name); err != nil {
				t.Fatal(err)
			} else if st.LoadState != "not-found" {
				out = append(out, name)
			}
		}
		return out
	}
	if got := installed(); !slices.Equal(got, render.AuthUnitNames(false)) {
		t.Errorf("without Cyrus the units are %v", got)
	}
	if _, err := agent.InstallPackages.Call(ctx, c, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "cyrus-imapd"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := installed(); !slices.Equal(got, render.AuthUnitNames(true)) {
		t.Errorf("with Cyrus the units are %v", got)
	}
}
