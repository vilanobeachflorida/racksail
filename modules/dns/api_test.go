package dns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"
	mdns "github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// apiEnv is a panel with the DNS module on and its operations served to an
// admin, asking the fake internet net.
func apiEnv(t *testing.T, net *fakeNet) (*modulestest.Env, *Module, humatest.TestAPI) {
	t.Helper()
	e, m := newEnv(t, net)
	_, a := humatest.New(t)
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), e.Admin)))
	})
	m.RegisterAPI(a, e.Services)
	return e, m, a
}

// applied waits for the change set an operation answered with.
func applied(t *testing.T, e *modulestest.Env, body []byte) *changeset.ChangeSet {
	t.Helper()
	var cs changeset.ChangeSet
	if err := json.Unmarshal(body, &cs); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(context.Background(), cs.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	final, err := e.Pipeline.Get(context.Background(), cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.State != changeset.StateApplied {
		t.Fatalf("%s ended %s: %s", final.Title, final.State, final.Error)
	}
	return final
}

func zoneNamed(t *testing.T, e *modulestest.Env, name string) *store.Object[ZoneSpec, ZoneStatus] {
	t.Helper()
	z, err := zoneByName(context.Background(), e.Store, name)
	if err != nil || z == nil {
		t.Fatalf("there is no zone %s: %v", name, err)
	}
	return z
}

func TestImportFromAZoneFile(t *testing.T) {
	e, _, a := apiEnv(t, newFakeNet())
	scope := e.Account(t)
	resp := a.Post("/api/v1/dns/import/preview", map[string]any{"scope": scope, "name": "example.com", "source": "file", "file": bindZone})
	if resp.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", resp.Code, resp.Body)
	}
	var preview ImportPreview
	if err := json.Unmarshal(resp.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if len(preview.Zone.Records) != 11 || len(preview.Zone.Skipped) == 0 || preview.Existing != "" {
		t.Fatalf("preview: %d records, %d skipped, existing %q", len(preview.Zone.Records), len(preview.Zone.Skipped), preview.Existing)
	}
	resp = a.Post("/api/v1/dns/zones/import", map[string]any{
		"scope": scope, "name": "example.com", "ttl": preview.Zone.TTL, "source": "file", "records": preview.Zone.Records,
	})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("import: %d %s", resp.Code, resp.Body)
	}
	applied(t, e, resp.Body.Bytes())
	z := zoneNamed(t, e, "example.com")
	if z.Status.Records != 11 {
		t.Errorf("the zone has %d records", z.Status.Records)
	}
	file := readFile(t, e, zoneFilePath("example.com"))
	for _, want := range []string{"$TTL 14400", "_sip._tcp\t14400\tIN\tSRV\t10 5 5060 sip.example.com.", "www\t300\tIN\tCNAME\texample.com."} {
		if !strings.Contains(file, want) {
			t.Errorf("the imported zone lacks %q:\n%s", want, file)
		}
	}

	// Importing again adds nothing; with replace, records people added that
	// the import lacks go.
	resp = a.Post("/api/v1/dns/zones/"+string(z.ID)+"/records/import", map[string]any{"records": preview.Zone.Records})
	if resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body.String(), "dns.nothing_to_import") {
		t.Errorf("importing the same records again: %d %s", resp.Code, resp.Body)
	}
	resp = a.Post("/api/v1/dns/zones/"+string(z.ID)+"/records/import", map[string]any{
		"records": []ImportedRecord{{Name: "@", Type: TypeA, Value: "203.0.113.10"}, {Name: "new", Type: TypeA, Value: "203.0.113.99"}}, "replace": true,
	})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("replacing the records: %d %s", resp.Code, resp.Body)
	}
	applied(t, e, resp.Body.Bytes())
	if z := zoneNamed(t, e, "example.com"); z.Status.Records != 2 {
		t.Errorf("after replacing, the zone has %d records", z.Status.Records)
	}

	// The zone file, as another server would import it.
	resp = a.Get("/api/v1/dns/zones/" + string(z.ID) + "/file")
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), "new\t14400\tIN\tA\t203.0.113.99") ||
		!strings.Contains(resp.Header().Get("Content-Disposition"), "example.com.zone") {
		t.Errorf("the zone file: %d %s %v", resp.Code, resp.Body, resp.Header())
	}

	// Its history lists the import and the replacement.
	resp = a.Get("/api/v1/dns/zones/" + string(z.ID) + "/changes")
	var changes struct {
		Changes []ZoneChange `json:"changes"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &changes); err != nil || len(changes.Changes) != 2 || changes.Changes[1].Changes != 12 || changes.Changes[0].Changes != 11 {
		t.Errorf("the zone's changes: %s %v", resp.Body, err)
	}
}

func TestLintOperation(t *testing.T) {
	e, _, a := apiEnv(t, newFakeNet())
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	resp := a.Post("/api/v1/dns/zones/"+string(zc.ID)+"/lint", map[string]any{"records": []map[string]any{
		{"key": "a", "name": "@", "type": "CNAME", "value": "example.net"},
		{"key": "b", "name": "www", "type": "CNAME", "value": "nowhere.example.com"},
	}})
	var out struct {
		Findings []Finding `json:"findings"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Findings) != 2 || out.Findings[0].Code != "cname_apex" || out.Findings[1].Code != "dangling" {
		t.Errorf("findings: %+v", out.Findings)
	}
	// The zone's own records are clean.
	resp = a.Post("/api/v1/dns/zones/"+string(zc.ID)+"/lint", map[string]any{})
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil || len(out.Findings) != 0 {
		t.Errorf("the zone's own findings: %s", resp.Body)
	}
}

// theInternet is a fake internet with com and example.com, whose name
// servers are this server's, and example.org, hosted elsewhere.
func theInternet(t *testing.T) *fakeNet {
	n := newFakeNet()
	n.add(t, "com", map[string]string{"a.gtld.example.net": "192.5.6.30"})
	n.add(t, "org", map[string]string{"a0.org.example.net": "199.19.56.1"})
	n.add(t, "example.com", map[string]string{"ns1.racksail.test": "203.0.113.10", "ns2.racksail.test": "203.0.113.10"},
		"www.example.com. 3600 IN CNAME example.com.", "example.com. 3600 IN A 203.0.113.10")
	org := n.add(t, "example.org", map[string]string{"ns1.oldhost.example.net": "192.0.2.53"},
		"example.org. 3600 IN A 192.0.2.80", "www.example.org. 3600 IN CNAME example.org.",
		"example.org. 3600 IN MX 10 mail.example.org.", "mail.example.org. 3600 IN A 192.0.2.25",
		`example.org. 3600 IN TXT "v=spf1 mx -all"`, `_dmarc.example.org. 3600 IN TXT "v=DMARC1; p=none"`,
		`google._domainkey.example.org. 3600 IN TXT "v=DKIM1; k=rsa; p=MIIB"`, "_imaps._tcp.example.org. 3600 IN SRV 0 1 993 mail.example.org.",
		"hidden.example.org. 3600 IN A 192.0.2.99")
	org.transfers = []string{"192.0.2.53"}
	return n
}

func TestImportByTransferAndScan(t *testing.T) {
	n := theInternet(t)
	n.zones["example.org"].transfers = []string{"192.0.2.53"}
	e, _, a := apiEnv(t, n)
	scope := e.Account(t)

	resp := a.Post("/api/v1/dns/import/preview", map[string]any{"scope": scope, "name": "example.org", "source": "transfer", "server": "192.0.2.53"})
	var preview ImportPreview
	if err := json.Unmarshal(resp.Body.Bytes(), &preview); err != nil || resp.Code != http.StatusOK {
		t.Fatalf("transfer: %d %s", resp.Code, resp.Body)
	}
	// A transfer has every name, the hidden one too.
	if len(preview.Zone.Records) != 9 || preview.Zone.Nameservers[0] != "ns1.oldhost.example.net" {
		t.Errorf("transfer read %+v", preview.Zone)
	}
	resp = a.Post("/api/v1/dns/import/preview", map[string]any{"scope": scope, "name": "example.org", "source": "transfer", "server": "127.0.0.1"})
	if resp.Code != http.StatusBadGateway || !strings.Contains(resp.Body.String(), "dns.transfer_failed") {
		t.Errorf("a transfer from this server: %d %s", resp.Code, resp.Body)
	}

	// An account's owner copies zones only from servers on the internet.
	_, owned := humatest.New(t)
	owned.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), owner(scope))))
	})
	m := New()
	m.UseResolver(n)
	m.RegisterAPI(owned, e.Services)
	for _, server := range []string{"192.0.2.53", "10.0.0.53"} {
		resp = owned.Post("/api/v1/dns/import/preview", map[string]any{"scope": scope, "name": "example.org", "source": "transfer", "server": server})
		if resp.Code != http.StatusBadGateway || !strings.Contains(resp.Body.String(), "isn't an address on the internet") {
			t.Errorf("an owner's transfer from %s: %d %s", server, resp.Code, resp.Body)
		}
	}

	resp = a.Post("/api/v1/dns/import/preview", map[string]any{"scope": scope, "name": "example.org", "source": "scan"})
	if err := json.Unmarshal(resp.Body.Bytes(), &preview); err != nil || resp.Code != http.StatusOK {
		t.Fatalf("scan: %d %s", resp.Code, resp.Body)
	}
	var got []string
	for _, r := range preview.Zone.Records {
		got = append(got, r.Name+" "+string(r.Type))
	}
	want := "@ A,@ MX,@ TXT,_dmarc TXT,google._domainkey TXT,_imaps._tcp SRV,mail A,www CNAME"
	if strings.Join(got, ",") != want {
		t.Errorf("the scan found %s, want %s", strings.Join(got, ","), want)
	}
}

func TestDelegationAndPropagation(t *testing.T) {
	n := theInternet(t)
	e, _, a := apiEnv(t, n)
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	z := getZone(t, e, zc.ID)
	ds := z.Status.DNSSEC.DS[0]
	n.zones["com"].rrs = append(n.zones["com"].rrs, mustRR(t, "example.com. 3600 IN DS "+ds))

	resp := a.Get("/api/v1/dns/zones/" + string(zc.ID) + "/delegation")
	var rep DelegationReport
	if err := json.Unmarshal(resp.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Delegated || !rep.Match || !rep.DS.Match || rep.Parent != "com" || len(rep.Servers) == 0 || !rep.Servers[0].Answers {
		t.Errorf("the delegation: %s", resp.Body)
	}
	if len(rep.Glue) != 0 || strings.Join(rep.Nameservers, " ") != "ns1.racksail.test ns2.racksail.test" {
		t.Errorf("the glue: %+v", rep.Glue)
	}

	resp = a.Get("/api/v1/dns/zones/" + string(zc.ID) + "/propagation?" + url.Values{"name": {"www"}, "type": {"CNAME"}}.Encode())
	var prop PropagationReport
	if err := json.Unmarshal(resp.Body.Bytes(), &prop); err != nil {
		t.Fatal(err)
	}
	if len(prop.Answers) != 2+len(PublicResolvers) {
		t.Fatalf("propagation asked %d servers: %s", len(prop.Answers), resp.Body)
	}
	for _, ans := range prop.Answers {
		if ans.Status != "match" {
			t.Errorf("%s (%s) answered %s: %+v", ans.Server, ans.Address, ans.Status, ans)
		}
	}
}

func TestReverseZoneOperation(t *testing.T) {
	addrs := capabilitiestest.NewAddresses(
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: mustAddr("203.0.113.10"), Prefix: 24, Role: capabilities.AddressShared, ReverseName: "server.example.net"},
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: mustAddr("203.0.113.11"), Prefix: 24, Role: capabilities.AddressMail},
	)
	m := New()
	e := modulestest.New(t, modulestest.Options{Machine: sim.New(sim.Options{Hostname: "server.example.net"})},
		modulestest.StandIn("network", capabilities.Addresses.Provide(addrs), capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), m)
	e.TurnOn(t, "dns")
	_, a := humatest.New(t)
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), e.Admin)))
	})
	m.RegisterAPI(a, e.Services)
	resp := a.Post("/api/v1/dns/zones/reverse", map[string]any{"scope": store.ServerScope(), "block": "203.0.113.0/24", "addresses": true})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	applied(t, e, resp.Body.Bytes())
	file := readFile(t, e, zoneFilePath("113.0.203.in-addr.arpa"))
	for _, want := range []string{"10\t3600\tIN\tPTR\tserver.example.net.", "11\t3600\tIN\tPTR\tserver.example.net.racksail.test.", "NS\tns1.example.net.racksail.test."} {
		if !strings.Contains(file, want) {
			t.Errorf("the reverse zone lacks %q:\n%s", want, file)
		}
	}
	for _, bad := range []map[string]any{
		{"block": "203.0.113.9/29"},
		{"block": "203.0.113.8/29", "name": "8-29.114.0.203.in-addr.arpa"},
		{"block": "203.0.113.0/23"},
	} {
		bad["scope"] = store.ServerScope()
		resp = a.Post("/api/v1/dns/zones/reverse", bad)
		if resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body.String(), "dns.bad_block") {
			t.Errorf("%v: %d %s", bad, resp.Code, resp.Body)
		}
	}
}

// A block smaller than a /24 gets a classless zone, as RFC 2317 describes:
// its PTR records are named by their last octet, records other modules ask
// for at an address's reverse name land there, and a /24 zone served here
// points its addresses at it.
func TestClasslessReverseZones(t *testing.T) {
	addrs := capabilitiestest.NewAddresses(
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: mustAddr("203.0.113.10"), Prefix: 29, Role: capabilities.AddressShared, ReverseName: "server.example.net"},
	)
	m := New()
	e := modulestest.New(t, modulestest.Options{Machine: sim.New(sim.Options{Hostname: "server.example.net"})},
		modulestest.StandIn("network", capabilities.Addresses.Provide(addrs), capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), m)
	e.TurnOn(t, "dns")
	runQueue(t, e)
	_, a := humatest.New(t)
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), e.Admin)))
	})
	m.RegisterAPI(a, e.Services)
	ctx := context.Background()

	resp := a.Post("/api/v1/dns/zones/reverse", map[string]any{"scope": store.ServerScope(), "block": "203.0.113.8/29", "addresses": true})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	applied(t, e, resp.Body.Bytes())
	classless := zoneNamed(t, e, "8-29.113.0.203.in-addr.arpa")
	if classless.Spec.Block != "203.0.113.8/29" {
		t.Errorf("the zone's block: %q", classless.Spec.Block)
	}
	if file := readFile(t, e, zoneFilePath(classless.Spec.Name)); !strings.Contains(file, "10\t3600\tIN\tPTR\tserver.example.net.") {
		t.Errorf("the server's PTR record isn't in the classless zone:\n%s", file)
	}

	// Other modules ask for PTR records by the address's reverse name.
	dns, err := capabilities.DNS.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	owner := capabilities.Owner{ID: store.NewID("ip"), Kind: "network.address", Scope: store.ServerScope()}
	plan, err := dns.Ensure(ctx, e.Store, capabilities.DNSRecordsRequest{Owner: owner, Records: []capabilities.DNSRecord{
		{Name: "12.113.0.203.in-addr.arpa", Type: capabilities.DNSPTR, Value: "mail.example.net"},
	}})
	if err != nil || len(plan.Manual) != 0 || len(plan.Changes) != 1 || len(plan.Zones) != 1 || plan.Zones[0].ID != classless.ID {
		t.Fatalf("the plan of a PTR record in the block: %+v %v", plan, err)
	}
	var spec RecordSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &spec); err != nil || spec.Name != "12" || spec.Zone != classless.ID {
		t.Errorf("the PTR record goes to %+v", spec)
	}
	if z, ok, err := dns.Zone(ctx, e.Store, "13.113.0.203.in-addr.arpa"); err != nil || !ok || z.ID != classless.ID {
		t.Errorf("the zone of an address in the block: %+v %v %v", z, ok, err)
	}

	// With the /24's zone here too, it delegates the block and points each
	// of its addresses at the classless zone.
	resp = a.Post("/api/v1/dns/zones/reverse", map[string]any{"scope": store.ServerScope(), "block": "203.0.113.0/24"})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	applied(t, e, resp.Body.Bytes())
	file := readFile(t, e, zoneFilePath("113.0.203.in-addr.arpa"))
	for _, want := range []string{
		"8-29\t3600\tIN\tNS\t", "8\t3600\tIN\tCNAME\t8.8-29.113.0.203.in-addr.arpa.",
		"15\t3600\tIN\tCNAME\t15.8-29.113.0.203.in-addr.arpa.",
	} {
		if !strings.Contains(file, want) {
			t.Errorf("the /24's zone lacks %q:\n%s", want, file)
		}
	}
	if strings.Contains(file, "16\t3600\tIN\tCNAME") {
		t.Errorf("the /24's zone points an address outside the block:\n%s", file)
	}

	// Deleting the classless zone takes its delegation out of the /24's.
	e.MustApply(t, changeset.Request{Title: "Delete the classless zone", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Zone.Name(), ID: classless.ID}}})
	waitFor(t, func() bool {
		return !strings.Contains(readFile(t, e, zoneFilePath("113.0.203.in-addr.arpa")), "8-29")
	})
}

func mustRR(t *testing.T, s string) mdns.RR {
	t.Helper()
	rr, err := mdns.NewRR(s)
	if err != nil {
		t.Fatal(err)
	}
	return rr
}

// A retry of an import with the first request's key answers with the same
// change set and doesn't announce the import again.
func TestImportRetriesAnswerAsTheFirst(t *testing.T) {
	e, _, a := apiEnv(t, newFakeNet())
	scope := e.Account(t)
	body := map[string]any{
		"scope": scope, "name": "example.net", "source": "file",
		"records": []ImportedRecord{{Name: "@", Type: TypeA, Value: "203.0.113.10"}},
	}
	first := a.Post("/api/v1/dns/zones/import", "Idempotency-Key: import-example-net", body)
	if first.Code != http.StatusAccepted {
		t.Fatalf("import: %d %s", first.Code, first.Body)
	}
	cs := applied(t, e, first.Body.Bytes())
	again := a.Post("/api/v1/dns/zones/import", "Idempotency-Key: import-example-net", body)
	var replay changeset.ChangeSet
	if err := json.Unmarshal(again.Body.Bytes(), &replay); err != nil || again.Code != http.StatusAccepted || replay.ID != cs.ID {
		t.Fatalf("the retry: %d %s", again.Code, again.Body)
	}
	evs, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{EventImported.Name}, Limit: 10})
	if err != nil || len(evs) != 1 {
		t.Errorf("the import was announced %d times: %v", len(evs), err)
	}
}
