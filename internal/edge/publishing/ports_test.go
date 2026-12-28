package publishing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestFullHostname(t *testing.T) {
	for name, want := range map[string]bool{
		"": false, "nas": false, "192.0.2.10": false, "2001:db8::10": false, "::1": false,
		"localhost": true, "nas.example.org": true, "server.lan": true,
	} {
		if FullHostname(name) != want {
			t.Errorf("names under %q lead to the server: %v", name, !want)
		}
	}
}

// leave has nothing but the given ports of the range free, as if other
// modules' resources had the rest.
func (te *testEnv) leave(free ...int) {
	te.service.opts.UsedPorts = func(context.Context, store.Reader) ([]int, error) {
		var out []int
		for port := firstPort; port <= lastPort; port++ {
			if !slices.Contains(free, port) {
				out = append(out, port)
			}
		}
		return out, nil
	}
}

// A server with a short name or none has no names to give, so what is
// published without a host gets a port of the server there: the edge serves
// it at that port, the firewall opens it alone, and it keeps it until it
// gets a name of its own or goes.
func TestPublishingAtAPort(t *testing.T) {
	ctx := context.Background()
	for _, hostname := range []string{"", "nas", "192.0.2.10"} {
		fw, dns := capabilitiestest.NewFirewall(), capabilitiestest.NewDNS("example.org")
		te := newEnv(t, hostname, map[string][]capabilities.Provision{
			"network": {capabilities.Firewall.Provide(fw), capabilities.Addresses.Provide(capabilitiestest.NewAddresses())}, "dns": {capabilities.DNS.Provide(dns)},
		})
		scope := te.Account(t)
		dns.AddZone("example.net", scope)
		asked := appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePanel)}}
		app := te.newApp(t, scope, asked)
		pub := te.publications(t, app)["web"]
		if pub == nil || pub.Spec.Port < firstPort || pub.Spec.Port > lastPort || pub.Spec.Host != "" || pub.Spec.Temporary {
			t.Fatalf("on a server called %q the publication = %+v", hostname, pub)
		}
		if pub.Status.Phase != store.PhaseReady || pub.Status.URL != "" {
			t.Errorf("status = %+v", pub.Status)
		}
		port := strconv.Itoa(pub.Spec.Port)
		r := te.routes(t)[string(pub.ID)+"/web"]
		if r.Port != pub.Spec.Port || len(r.Hosts) != 0 || r.Auth == nil || r.Auth.Check != CheckPrefix+string(pub.ID)+"?port="+port || r.Auth.Cookie != CookieName+"_"+port {
			t.Errorf("the route = %+v, with %+v in front", r, r.Auth)
		}
		opened, _ := fw.Openings(ctx, te.Store, pub.ID)
		if len(opened) != 1 || opened[0].Protocol != "tcp" || int(opened[0].Port) != pub.Spec.Port || fw.Opened("tcp", 443) {
			t.Errorf("the firewall opens %+v", opened)
		}
		if kept, err := te.service.KeptPorts(ctx, te.Store); err != nil || !reflect.DeepEqual(kept, map[string]string{"tcp/" + port: capabilities.Edge.Info().Title}) {
			t.Errorf("the ports kept = %v, %v", kept, err)
		}
		if reqs := dns.Requests(); len(reqs) != 0 {
			t.Errorf("records asked for = %+v", reqs)
		}

		// Another app has another port.
		second := te.publications(t, te.newApp(t, scope, asked))["web"]
		if second.Spec.Port == 0 || second.Spec.Port == pub.Spec.Port {
			t.Errorf("another app has port %d, the first %d", second.Spec.Port, pub.Spec.Port)
		}

		// It stays where it is when the app changes, and when what
		// Publications answers, or a plan answered before, is asked for
		// again. A port nobody gave it counts for nothing.
		edges, _ := capabilities.Edge.Get(te.Capabilities)
		list, err := edges.Publications(ctx, te.Store, app)
		if err != nil || len(list) != 1 || list[0].Port != pub.Spec.Port || list[0].Host != "" {
			t.Fatalf("Publications = %+v, %v", list, err)
		}
		owner := capabilities.Owner{ID: app, Kind: appKind.Name(), Scope: scope}
		list[0].Port = second.Spec.Port
		plan, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: owner, Publications: list})
		if err != nil || len(plan.Changes) != 0 || plan.Publications[0].Port != pub.Spec.Port || len(plan.URLs) != 0 {
			t.Errorf("publishing it again = %+v, %v", plan, err)
		}
		public := appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}}
		if cs, err := te.changeApp(t, app, public); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("the update = %+v, %v", cs, err)
		}
		te.Settle(t)
		if got := te.publications(t, app)["web"]; got.ID != pub.ID || got.Spec.Port != pub.Spec.Port || got.Spec.Access != capabilities.EdgePublic {
			t.Errorf("after the update = %+v", got.Spec)
		}

		// A name of its own takes the port's place, and gets its records;
		// without it again, it is back at a port, and the records go.
		named := web("web", capabilities.EdgePublic)
		named.Host = "media.example.net"
		if cs, err := te.changeApp(t, app, appSpec{Publications: []capabilities.EdgePublication{named}}); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("the name = %+v, %v", cs, err)
		}
		te.Settle(t)
		got := te.publications(t, app)["web"]
		r = te.routes(t)[string(pub.ID)+"/web"]
		if got.ID != pub.ID || got.Spec.Port != 0 || got.Spec.Host != "media.example.net" || got.Status.URL != "https://media.example.net/" || r.Port != 0 || !slices.Equal(r.Hosts, []string{"media.example.net"}) {
			t.Errorf("with a name = %+v at %q, route %+v", got.Spec, got.Status.URL, r)
		}
		if fw.Opened("tcp", uint16(pub.Spec.Port)) || !fw.Opened("tcp", 443) {
			t.Error("the firewall didn't follow the publication to its name")
		}
		if len(dns.Owned(pub.ID)) == 0 {
			t.Error("the name got no records")
		}
		if cs, err := te.changeApp(t, app, public); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("without the name = %+v, %v", cs, err)
		}
		te.Settle(t)
		if got := te.publications(t, app)["web"]; got.Spec.Port != pub.Spec.Port || got.Spec.Host != "" || got.Status.URL != "" {
			t.Errorf("without the name = %+v at %q", got.Spec, got.Status.URL)
		}
		if kept := dns.Owned(pub.ID); len(kept) != 0 {
			t.Errorf("records left without the name = %+v", kept)
		}

		// It goes with the app.
		te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: app}}})
		if _, ok := te.routes(t)[string(pub.ID)+"/web"]; ok || fw.Opened("tcp", uint16(pub.Spec.Port)) {
			t.Error("the port stayed once the app went")
		}
	}
}

// A preview shows the port the app gets once it is applied.
func TestPreviewsShowThePort(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t, "nas", nil)
	asked := appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}}
	preview, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: appKind.Name(), Scope: te.Account(t), Spec: modulestest.JSON(t, asked)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	shown := 0
	for _, c := range preview.Changes {
		if c.Kind == PublicationKind.Name() {
			var spec PublicationSpec
			if err := json.Unmarshal(c.After, &spec); err != nil {
				t.Fatal(err)
			}
			shown = spec.Port
		}
	}
	cs, err := te.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: te.Admin, ChangeSet: preview.ID})
	if err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	if got := te.publications(t, cs.Changes[0].ID)["web"]; got == nil || shown == 0 || got.Spec.Port != shown {
		t.Errorf("the preview showed port %d, and the app has %+v", shown, got)
	}
}

// Parts of an app at different paths are one site, so they share a port;
// interfaces that each want the whole of one get one each. An account's
// app never gets a port another account's has.
func TestPublicationsOfOneAppAtPorts(t *testing.T) {
	te := newEnv(t, "nas", nil)
	scope := te.Account(t)
	at := func(name, path string) capabilities.EdgePublication {
		p := web(name, capabilities.EdgePublic)
		p.Path = path
		return p
	}
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{at("web", ""), at("api", "/api/"), at("admin", "")}})
	have := te.publications(t, app)
	port, other := have["web"].Spec.Port, have["admin"].Spec.Port
	if port == 0 || have["api"].Spec.Port != port || other == 0 || other == port {
		t.Fatalf("web, api and admin are at %d, %d and %d", port, have["api"].Spec.Port, other)
	}
	// Each keeps its own in another order, and one more joins a port with
	// room for its path.
	if cs, err := te.changeApp(t, app, appSpec{Publications: []capabilities.EdgePublication{at("docs", "/docs"), at("admin", ""), at("api", "/api"), at("web", "")}}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the update = %+v, %v", cs, err)
	}
	te.Settle(t)
	have = te.publications(t, app)
	if have["web"].Spec.Port != port || have["api"].Spec.Port != port || have["admin"].Spec.Port != other || have["docs"].Spec.Port != port && have["docs"].Spec.Port != other {
		t.Errorf("after the update: web %d, api %d, admin %d, docs %d", have["web"].Spec.Port, have["api"].Spec.Port, have["admin"].Spec.Port, have["docs"].Spec.Port)
	}
	// Two that ended up at one path of a port can't both stay there.
	if cs, err := te.changeApp(t, app, appSpec{Publications: []capabilities.EdgePublication{at("web", ""), at("api", "")}}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the second update = %+v, %v", cs, err)
	}
	te.Settle(t)
	have = te.publications(t, app)
	if have["web"].Spec.Port != port || have["api"].Spec.Port == port || have["api"].Spec.Port == 0 {
		t.Errorf("after the second update: web %d, api %d", have["web"].Spec.Port, have["api"].Spec.Port)
	}
}

// A port is only given to one thing: not one that another app is served at
// or that another app of the same change gets, nor one the firewall opens
// for something or sends on, one a module's resource takes, or one that
// something listens on.
func TestPortsAreGivenOnce(t *testing.T) {
	ctx := context.Background()
	fw := capabilitiestest.NewFirewall()
	te := newEnv(t, "nas", map[string][]capabilities.Provision{"network": {capabilities.Firewall.Provide(fw), capabilities.Addresses.Provide(capabilitiestest.NewAddresses())}})
	scope := te.Account(t)
	asked := appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}}
	create := changeset.Change{Op: changeset.OpCreate, Kind: appKind.Name(), Scope: scope, Spec: modulestest.JSON(t, asked)}

	// Two apps of one change, with two ports left.
	te.leave(62400, 62401)
	cs := te.MustApply(t, changeset.Request{Changes: []changeset.Change{create, create}})
	first, second := te.publications(t, cs.Changes[0].ID)["web"], te.publications(t, cs.Changes[1].ID)["web"]
	if ports := []int{first.Spec.Port, second.Spec.Port}; !slices.Contains(ports, 62400) || !slices.Contains(ports, 62401) {
		t.Errorf("the apps of one change are at %v", ports)
	}
	// None is left for a third.
	if err := te.refused(appIn(scope), asked); !ErrNoPort.Is(err) {
		t.Errorf("without a free port = %v", err)
	}

	server := capabilities.Owner{ID: store.NewID("tapp"), Kind: appKind.Name(), Scope: store.ServerScope()}
	vm := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.vm", Scope: store.ServerScope()}
	pick := func() int {
		t.Helper()
		edges, _ := capabilities.Edge.Get(te.Capabilities)
		before, _ := fw.AllOpenings(ctx, te.Store)
		plan, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: server, Publications: asked.Publications})
		if err != nil {
			t.Fatal(err)
		}
		// The fake firewall opens a port once it is planned, and nothing
		// here goes on to make the publication.
		after, _ := fw.AllOpenings(ctx, te.Store)
		for id := range after {
			if _, had := before[id]; !had {
				fw.Close(ctx, te.Store, id)
			}
		}
		return plan.Publications[0].Port
	}
	open := func(o capabilities.FirewallOpening) {
		t.Helper()
		o.Name = "test"
		if _, err := fw.Open(ctx, te.Store, capabilities.OpeningsRequest{Owner: vm, Openings: []capabilities.FirewallOpening{o}}); err != nil {
			t.Fatal(err)
		}
	}
	te.leave(62500, 62501, 62502)
	open(capabilities.FirewallOpening{Protocol: "tcp", Port: 61000, ToPort: 62501})
	if port := pick(); port != 62502 {
		t.Errorf("with a range of ports open for a VM, an app gets %d", port)
	}
	// UDP is another matter, and so is what is sent on from an address that
	// is a VM's own.
	te.leave(62500)
	open(capabilities.FirewallOpening{Protocol: "udp", Port: 62500})
	if port := pick(); port != 62500 {
		t.Errorf("with the port open over UDP, an app gets %d", port)
	}
	all := capabilities.FirewallOpening{Protocol: "tcp", Port: 1, ToPort: 65535, Forward: &capabilities.PortForward{Address: netip.MustParseAddr("10.64.0.2")}}
	all.To = []netip.Addr{netip.MustParseAddr("203.0.113.20")}
	open(all)
	if port := pick(); port != 62500 {
		t.Errorf("with every port of a VM's own address sent on, an app gets %d", port)
	}
	all.To = []netip.Addr{netip.MustParseAddr("203.0.113.10")}
	open(all)
	if err := te.refused(server, asked); !ErrNoPort.Is(err) {
		t.Errorf("with every port of the shared address sent on = %v", err)
	}
	open(capabilities.FirewallOpening{Protocol: "tcp", Port: 25565})

	te.leave(62600, 62601)
	te.service.opts.PortFree = func(port int) bool { return port != 62600 }
	if port := pick(); port != 62601 {
		t.Errorf("with something listening on the other one, an app gets %d", port)
	}
	// A publication that is there has its port, listened on by the edge.
	te.service.opts.PortFree = func(int) bool { return false }
	if cs, err := te.changeApp(t, cs.Changes[0].ID, asked); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("changing an app at a port = %+v, %v", cs, err)
	}
	if got := te.publications(t, cs.Changes[0].ID)["web"].Spec.Port; got != first.Spec.Port {
		t.Errorf("the app moved from port %d to %d", first.Spec.Port, got)
	}
}

// An app an undo brings back has its port again, or another once something
// else got it.
func TestUndoingTheRemovalOfAnAppAtAPort(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t, "nas", nil)
	scope := te.Account(t)
	asked := appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}}
	remove := func(app store.ID) *changeset.ChangeSet {
		return te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: app}}})
	}
	undo := func(cs *changeset.ChangeSet) {
		t.Helper()
		undone, err := te.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: te.Admin, ChangeSet: cs.ID})
		if err != nil {
			t.Fatal(err)
		}
		te.Settle(t)
		if final, err := te.Pipeline.Get(ctx, undone.ID); err != nil || final.State != changeset.StateApplied {
			t.Fatalf("the undo = %+v, %v", final, err)
		}
	}
	te.leave(62700)
	app := te.newApp(t, scope, asked)
	undo(remove(app))
	if got := te.publications(t, app)["web"]; got == nil || got.Spec.Port != 62700 {
		t.Fatalf("brought back = %+v", got)
	}
	removed := remove(app)
	other := te.newApp(t, scope, asked)
	te.leave(62700, 62701)
	undo(removed)
	back, now := te.publications(t, app)["web"], te.publications(t, other)["web"]
	if back == nil || back.Spec.Port != 62701 || now.Spec.Port != 62700 {
		t.Errorf("brought back at %+v, while the other has %d", back, now.Spec.Port)
	}
}

// An app at a port stays there when the server gets a full hostname, whose
// names new ones get, and one with a temporary name keeps it when the
// server has no hostname any more.
func TestPublicationsStayWhereTheyAre(t *testing.T) {
	te := newEnv(t, "nas", nil)
	scope := te.Account(t)
	asked := appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}}
	touch := func(app store.ID, access capabilities.EdgeAccess) PublicationSpec {
		t.Helper()
		if cs, err := te.changeApp(t, app, appSpec{Publications: []capabilities.EdgePublication{web("web", access)}}); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("the update = %+v, %v", cs, err)
		}
		te.Settle(t)
		return te.publications(t, app)["web"].Spec
	}
	first := te.newApp(t, scope, asked)
	port := te.publications(t, first)["web"].Spec.Port
	te.service.under = "server.example.test"
	if got := touch(first, capabilities.EdgePanel); got.Port != port || got.Host != "" {
		t.Errorf("with a hostname the app is at %q, port %d", got.Host, got.Port)
	}
	second := te.newApp(t, scope, asked)
	host := te.publications(t, second)["web"].Spec.Host
	if !strings.HasSuffix(host, ".server.example.test") {
		t.Fatalf("a new app is at %q", host)
	}
	te.service.under = ""
	if got := touch(second, capabilities.EdgePanel); got.Host != host || got.Port != 0 {
		t.Errorf("without the hostname the app is at %q, port %d", got.Host, got.Port)
	}
}

// What the kind itself takes: a host or a port, never both, and only a port
// people may listen on.
func TestPublicationPlaces(t *testing.T) {
	good := PublicationSpec{
		Owner: store.NewID("tapp"), Name: "web", Access: capabilities.EdgePublic, Permission: "apps.app.read",
		Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8096"},
	}
	for name, c := range map[string]struct {
		change func(*PublicationSpec)
		ok     bool
	}{
		"a host":                  {func(p *PublicationSpec) { p.Host = "media.example.org" }, true},
		"a port":                  {func(p *PublicationSpec) { p.Port = 62000 }, true},
		"neither":                 {func(p *PublicationSpec) {}, false},
		"both":                    {func(p *PublicationSpec) { p.Host, p.Port = "media.example.org", 62000 }, false},
		"a port of the system's":  {func(p *PublicationSpec) { p.Port = 443 }, false},
		"no such port":            {func(p *PublicationSpec) { p.Port = 70000 }, false},
		"a temporary port":        {func(p *PublicationSpec) { p.Port, p.Temporary = 62000, true }, false},
		"a negative port":         {func(p *PublicationSpec) { p.Port = -1 }, false},
		"a host without a domain": {func(p *PublicationSpec) { p.Host = "nas" }, false},
	} {
		p := good
		c.change(&p)
		if bad := checkPublication("", p, "/run/racksail"); (len(bad) == 0) != c.ok {
			t.Errorf("%s: %v", name, bad)
		}
	}
}

// atPort is a sign-in environment on a server without a hostname, whose
// panel answers on port 8443 of whatever the server is called.
func atPort(t *testing.T) *signInEnv {
	e := newSignInEnvFor(t, "", web("web", capabilities.EdgePanel))
	e.service.panelAt = func(host string) string {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		return "https://" + host + ":8443"
	}
	return e
}

// Signing in to an app at a port of the server goes through the panel at
// the host the browser is at, and back to that host and port. Browsers send
// the cookies of a host to all of its ports, so each app's sign-in has a
// name of its own and opens that app alone.
func TestSigningInAtAPort(t *testing.T) {
	for _, host := range []string{"nas", "nas.lan", "192.0.2.10", "[2001:db8::10]"} {
		e := atPort(t)
		scope := e.pub.Scope
		other := e.publications(t, e.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePanel)}}))["web"]
		b := &browser{}
		signIn := func(pub *publication) {
			t.Helper()
			port := strconv.Itoa(pub.Spec.Port)
			at := host + ":" + port
			resp := e.edgeAsksAt(b, pub, at, http.MethodGet, "/library?sort=new")
			start, err := url.Parse(resp.Header.Get("Location"))
			if err != nil || resp.StatusCode != http.StatusFound || start.Host != host+":8443" || start.Path != StartPath || start.Query().Get("to") != "https://"+at+"/library?sort=new" {
				t.Fatalf("at %s, not signed in = %d %s", at, resp.StatusCode, resp.Header.Get("Location"))
			}
			back := e.visitPanelAt(start.Host, start.RequestURI(), "alice", nil).Header.Get("Location")
			if !strings.HasPrefix(back, "https://"+at+SignInPath+"?code=") {
				t.Fatalf("signed in at %s, back to %s", at, back)
			}
			resp = e.comeBackTo(b, pub, back)
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/library?sort=new" {
				t.Fatalf("coming back to %s = %d %s", at, resp.StatusCode, resp.Header.Get("Location"))
			}
			if c := resp.Cookies(); len(c) != 1 || c[0].Name != CookieName+"_"+port || !strings.HasPrefix(c[0].Value, tokenPrefix) || !c[0].HttpOnly || !c[0].Secure || c[0].Domain != "" {
				t.Fatalf("the cookie at %s = %+v", at, c)
			}
		}
		reach := func(pub *publication) int {
			t.Helper()
			return e.edgeAsksAt(b, pub, host+":"+strconv.Itoa(pub.Spec.Port), http.MethodGet, "/").StatusCode
		}
		signIn(e.pub)
		if got := reach(e.pub); got != http.StatusOK {
			t.Errorf("signed in to an app at %s = %d", host, got)
		}
		// The browser sends the first app's sign-in to the other, which it
		// doesn't open, under the other's name neither.
		if got := reach(other); got != http.StatusFound {
			t.Errorf("another app at %s = %d", host, got)
		}
		jar := b.cookies[edge.NormalizeHost(host)]
		jar[cookieName(other.Spec.Port)] = jar[cookieName(e.pub.Spec.Port)]
		if got := reach(other); got != http.StatusFound {
			t.Errorf("another app with the first one's sign-in at %s = %d", host, got)
		}
		// Signing in there leaves the first one's alone.
		signIn(other)
		if first, second := reach(e.pub), reach(other); first != http.StatusOK || second != http.StatusOK {
			t.Errorf("signed in to both at %s = %d and %d", host, first, second)
		}
	}
}

// A sign-in at a port leads back only to the port, at the host the browser
// reached the panel at. Anything else could be someone else's, who would
// get the code.
func TestSignInsAtAPortLeadBackToIt(t *testing.T) {
	e := atPort(t)
	b := &browser{}
	port := strconv.Itoa(e.pub.Spec.Port)
	start, _ := url.Parse(e.edgeAsksAt(b, e.pub, "nas:"+port, http.MethodGet, "/").Header.Get("Location"))
	for _, to := range []string{
		"https://evil.example.org:" + port + "/", "https://nas:62999/", "https://nas:8443/", "https://nas/", "http://nas:" + port + "/",
		"https://nas:" + port + "//evil.example.org/", "https://nas.evil.example.org:" + port + "/", "https://user@nas:" + port + "/",
	} {
		q := start.Query()
		q.Set("to", to)
		if resp := e.visitPanelAt("nas:8443", StartPath+"?"+q.Encode(), "alice", nil); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("to %s = %d %s", to, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	// The same address of the app, asked for at another host of the panel.
	if resp := e.visitPanelAt("192.0.2.10:8443", start.RequestURI(), "alice", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("from the panel at another address = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// A code works where it was made for alone.
	back := e.visitPanelAt("nas:8443", start.RequestURI(), "alice", nil).Header.Get("Location")
	if resp := e.comeBackTo(b, e.pub, strings.Replace(back, ":"+port, ":62999", 1)); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a code at another port = %d", resp.StatusCode)
	}
	// Who may not use the app is told where they were refused.
	resp := e.visitPanelAt("nas:8443", start.RequestURI(), "bob", nil)
	if page := readBody(t, resp); resp.StatusCode != http.StatusForbidden || !strings.Contains(page, "nas:"+port) {
		t.Errorf("bob = %d %s", resp.StatusCode, page)
	}
}

// Where the panel answers at one address alone, a browser at another name
// or address of the server goes to the app at the panel's first, as the
// way back from signing in is to the host the panel is at.
func TestSigningInAtAPortWithThePanelElsewhere(t *testing.T) {
	e := atPort(t)
	e.service.panelAt = func(string) string { return "https://192.0.2.10:8443" }
	b := &browser{}
	port := strconv.Itoa(e.pub.Spec.Port)
	resp := e.edgeAsksAt(b, e.pub, "nas:"+port, http.MethodGet, "/library")
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || loc != "https://192.0.2.10:"+port+"/library" || len(resp.Cookies()) != 0 {
		t.Fatalf("at another name = %d %s %v", resp.StatusCode, loc, resp.Cookies())
	}
	resp = e.edgeAsksAt(b, e.pub, "192.0.2.10:"+port, http.MethodGet, "/library")
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "https://192.0.2.10:8443"+StartPath) {
		t.Errorf("at the panel's address = %d %s", resp.StatusCode, loc)
	}
	// Nothing says where the panel is.
	e.service.panelAt = nil
	if resp := e.edgeAsksAt(b, e.pub, "nas:"+port, http.MethodGet, "/"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("without a panel to sign in to = %d", resp.StatusCode)
	}
}
