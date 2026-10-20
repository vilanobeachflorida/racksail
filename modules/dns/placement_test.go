package dns

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// owner is the owner of an account, who may do anything in it and nothing
// elsewhere.
func owner(scope store.Scope) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
}

func refused(t *testing.T, err error, what, says string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s was let through", what)
		return
	}
	text := err.Error()
	for _, f := range i18n.From(err).Fields {
		text += "; " + f.Message
	}
	if !strings.Contains(text, says) {
		t.Errorf("%s was refused for another reason: %s", what, text)
	}
}

func TestZonesStayOutOfOtherOwnersNames(t *testing.T) {
	e, _ := newEnv(t, nil)
	a, b := e.Account(t), e.Account(t)
	zc := zoneChange(t, a, ZoneSpec{Name: "example.com"})
	www := recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeCNAME, Value: "example.com"})
	mail := zoneChange(t, a, ZoneSpec{Name: "mail.example.org"})
	e.MustApply(t, changeset.Request{Title: "Create A's zones", Actor: owner(a), Changes: []changeset.Change{zc, www, mail}})

	for _, name := range []string{"www.example.com", "shop.example.com", "example.org"} {
		_, err := e.Submit(t, changeset.Request{Title: "Create " + name, Actor: owner(b), DryRun: true,
			Changes: []changeset.Change{zoneChange(t, b, ZoneSpec{Name: name})}})
		refused(t, err, name+" from another account", "belongs to someone else")
	}
	_, err := e.Submit(t, changeset.Request{Title: "Create the reverse zone", Actor: owner(b), DryRun: true,
		Changes: []changeset.Change{zoneChange(t, b, ZoneSpec{Name: "113.0.203.in-addr.arpa", Empty: true})}})
	refused(t, err, "a reverse zone from an account's owner", "only the server's administrators")

	// The owner may nest their own zones, but not under a CNAME of theirs.
	_, err = e.Submit(t, changeset.Request{Title: "Create www", Actor: owner(a), DryRun: true,
		Changes: []changeset.Change{zoneChange(t, a, ZoneSpec{Name: "www.example.com"})}})
	refused(t, err, "a zone at a CNAME of the zone above", "has a CNAME record at")
	e.MustApply(t, changeset.Request{Title: "Create shop", Actor: owner(a), Changes: []changeset.Change{zoneChange(t, a, ZoneSpec{Name: "shop.example.com"})}})
	// The zone above is published again in the background.
	waitFor(t, func() bool {
		return strings.Contains(readFile(t, e, zoneFilePath("example.com")), "shop\t3600\tIN\tNS\t")
	})
	_, err = e.Submit(t, changeset.Request{Title: "Point shop elsewhere", Actor: owner(a), DryRun: true,
		Changes: []changeset.Change{recordChange(t, a, RecordSpec{Zone: zc.ID, Name: "shop", Type: TypeCNAME, Value: "example.net"})}})
	refused(t, err, "a CNAME where a zone of its own is delegated", "has a CNAME record at")

	// An administrator may nest zones of different accounts, and make
	// reverse zones for them.
	e.MustApply(t, changeset.Request{Title: "Create B's zone in A's", Changes: []changeset.Change{
		zoneChange(t, b, ZoneSpec{Name: "b.example.com"}),
		zoneChange(t, b, ZoneSpec{Name: "113.0.203.in-addr.arpa", Empty: true}),
	}})
}

func TestTheResolverAsksOnlyForTheServersZones(t *testing.T) {
	e, _ := newEnv(t, nil)
	a := e.Account(t)
	e.MustApply(t, changeset.Request{Title: "Create the zones", Changes: []changeset.Change{
		zoneChange(t, a, ZoneSpec{Name: "gmail.com"}),
		zoneChange(t, store.ServerScope(), ZoneSpec{Name: "example.net"}),
	}})
	conf := readFile(t, e, UnboundConfigFile)
	if strings.Contains(conf, "gmail.com") {
		t.Errorf("the resolver trusts an account's zone:\n%s", conf)
	}
	if !strings.Contains(conf, "domain-insecure: \"example.net\"") || !strings.Contains(conf, "name: \"example.net\"") {
		t.Errorf("the resolver doesn't ask Knot DNS for the server's zone:\n%s", conf)
	}
}

func TestRecordsGoOnlyInTheOwnersZones(t *testing.T) {
	e, m := newEnv(t, nil)
	a, b := e.Account(t), e.Account(t)
	e.MustApply(t, changeset.Request{Title: "Create the zone", Actor: owner(b), Changes: []changeset.Change{zoneChange(t, b, ZoneSpec{Name: "shop.test"})}})
	recs := &records{m: m}
	ctx := context.Background()
	site := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: a}
	plan, err := recs.Ensure(ctx, e.Store, capabilities.DNSRecordsRequest{Owner: site, Records: []capabilities.DNSRecord{{Name: "shop.test", Type: TypeA, Value: "198.51.100.7"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 0 || len(plan.Conflicts) != 1 || !strings.Contains(plan.Conflicts[0].Reason, "belongs to someone else") {
		t.Errorf("another account's zone took the site's records: %+v", plan)
	}
	site.Scope = b
	plan, err = recs.Ensure(ctx, e.Store, capabilities.DNSRecordsRequest{Owner: site, Records: []capabilities.DNSRecord{{Name: "shop.test", Type: TypeA, Value: "198.51.100.7"}}})
	if err != nil || len(plan.Changes) != 1 || len(plan.Conflicts) != 0 {
		t.Errorf("the owner's own zone didn't take the site's records: %+v %v", plan, err)
	}
}

func TestServerConnectionsAreForWhoMaySeeThem(t *testing.T) {
	e, _ := newEnv(t, nil)
	provide(t, e, newFakeProvider("example.org"))
	a := e.Account(t)
	conn := changeset.Change{Op: changeset.OpCreate, Kind: Connection.Name(), ID: store.NewID("dnsconn"), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ConnectionSpec{Title: "The server's DNS", Provider: "fakedns", Settings: map[string]any{"account": "acme"}})}
	conn.Secrets = map[string]string{"secret": "api-token"}
	e.MustApply(t, changeset.Request{Title: "Connect", Changes: []changeset.Change{conn}})

	external := ZoneSpec{Name: "example.org", Mode: ModeExternal, Connection: conn.ID}
	_, err := e.Submit(t, changeset.Request{Title: "Use the server's connection", Actor: owner(a), DryRun: true,
		Changes: []changeset.Change{zoneChange(t, a, external)}})
	refused(t, err, "an owner's zone through the server's connection", "belongs to someone else")
	e.MustApply(t, changeset.Request{Title: "Give the account the zone", Changes: []changeset.Change{zoneChange(t, a, external)}})
}
