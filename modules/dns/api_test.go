package dns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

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
	"github.com/vilanobeachflorida/racksail/internal/system"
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
	// A public suffix is refused before anything is read.
	resp := a.Post("/api/v1/dns/import/preview", map[string]any{"scope": scope, "name": "co.uk", "source": "file", "file": bindZone})
	if resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body.String(), "dns.public_suffix") {
		t.Errorf("previewing an import into co.uk: %d %s", resp.Code, resp.Body)
	}
	resp = a.Post("/api/v1/dns/import/preview", map[string]any{"scope": scope, "name": "example.com", "source": "file", "file": bindZone})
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

// A zone's history pages through every change set the panel keeps, those
// of other zones in between included, without leaving any of its own out.
func TestZoneHistoryPages(t *testing.T) {
	e, m, a := apiEnv(t, newFakeNet())
	scope := e.Account(t)
	zc, other := zoneChange(t, scope, ZoneSpec{Name: "example.com"}), zoneChange(t, scope, ZoneSpec{Name: "example.org"})
	created := e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	e.MustApply(t, changeset.Request{Title: "Create example.org", Changes: []changeset.Change{other}})
	want := []store.ID{created.ID}
	for i := range 4 {
		for j, z := range []changeset.Change{zc, other, other} {
			cs := e.MustApply(t, changeset.Request{Title: "Add a record", Changes: []changeset.Change{
				recordChange(t, scope, RecordSpec{Zone: z.ID, Name: fmt.Sprintf("host%d", i), Type: TypeA, Value: fmt.Sprintf("203.0.113.%d", 40+j)}),
			}})
			if z.ID == zc.ID {
				want = append(want, cs.ID)
			}
		}
	}
	slices.Reverse(want)
	// Each page looks through three change sets, so some come back short.
	m.historyScan = 3
	var got []store.ID
	cursor, pages := "", 0
	for {
		resp := a.Get("/api/v1/dns/zones/" + string(zc.ID) + "/changes?limit=2&cursor=" + url.QueryEscape(cursor))
		var page struct {
			Changes []ZoneChange `json:"changes"`
			Next    string       `json:"next"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil || resp.Code != http.StatusOK {
			t.Fatalf("a page of the history: %d %s", resp.Code, resp.Body)
		}
		if len(page.Changes) > 2 {
			t.Errorf("a page of %d change sets", len(page.Changes))
		}
		for _, c := range page.Changes {
			got = append(got, c.ID)
		}
		pages++
		if page.Next == "" || pages > 20 {
			break
		}
		cursor = page.Next
	}
	if !slices.Equal(got, want) {
		t.Errorf("the history lists %v, want %v", got, want)
	}
	if pages < len(want)/2+1 {
		t.Errorf("the history came in %d pages", pages)
	}
	resp := a.Get("/api/v1/dns/zones/" + string(zc.ID) + "/changes?cursor=nonsense")
	if resp.Code != http.StatusBadRequest {
		t.Errorf("a cursor of nothing: %d %s", resp.Code, resp.Body)
	}
}

// A zone's history says which of its change sets can be undone, and with
// which permissions, as the pipeline undoes them: an action such as a key
// rollover changed no settings, so it can't be.
func TestZoneHistorySaysWhatCanBeUndone(t *testing.T) {
	e, _, a := apiEnv(t, newFakeNet())
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	created := e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	// Untitled, as the panel's action buttons send it.
	rolled := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Zone.Name(), ID: zc.ID, Action: "roll_ksk"}}})
	added := e.MustApply(t, changeset.Request{Title: "Add a record", Changes: []changeset.Change{
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "mail", Type: TypeA, Value: "203.0.113.25"}),
	}})
	if rolled.Title != "Roll a zone's key-signing key" {
		t.Errorf("the rollover is titled %q", rolled.Title)
	}
	resp := a.Get("/api/v1/dns/zones/" + string(zc.ID) + "/changes")
	var page struct {
		Changes []ZoneChange `json:"changes"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil || len(page.Changes) != 3 {
		t.Fatalf("the zone's changes: %d %s", resp.Code, resp.Body)
	}
	want := map[store.ID][]string{
		added.ID:   {"dns.record.delete"},
		rolled.ID:  nil,
		created.ID: {"dns.zone.delete", "dns.record.delete"},
	}
	for _, c := range page.Changes {
		if !slices.Equal(c.Undo, want[c.ID]) {
			t.Errorf("undoing %q takes %v, want %v", c.Title, c.Undo, want[c.ID])
		}
		if (c.Changes == 0) != (c.ID == rolled.ID) {
			t.Errorf("%q changed %d of the zone's records and settings", c.Title, c.Changes)
		}
		_, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: e.Admin, ChangeSet: c.ID, DryRun: true})
		if undoable := err == nil; undoable != (len(c.Undo) > 0) {
			t.Errorf("%q can be undone: %v (%v), the history says %v", c.Title, undoable, err, c.Undo)
		}
	}
}

// The title of a change that runs one of a zone's actions says what it did
// to a zone, as the history, the timeline and the audit log show it.
func TestZoneActionsHaveChangeTitles(t *testing.T) {
	for _, a := range Zone.Info().Actions {
		if a.ChangeTitle == "" || !strings.Contains(a.ChangeTitle, "zone") {
			t.Errorf("the change that runs %s is titled %q", a.Name, a.ChangeTitle)
		}
	}
	for _, a := range Connection.Info().Actions {
		if a.ChangeTitle == "" {
			t.Errorf("the change that runs %s is untitled", a.Name)
		}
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

// A record's propagation asks the public resolvers about the record's own
// name and type and nothing else, so whoever only picks the record can't
// make up a name for them to be asked about. It leaves out the zone's own
// name servers, which whoever edits the zone names, such as an outside
// secondary of its owner's: asked directly, they would learn which record
// the call was for. The check of a name, which people run, still asks
// them. An ALIAS is asked about as an A record, which its IPv4 addresses
// answer, and another account's record isn't anyone else's to check.
func TestRecordPropagationAsksAboutTheRecordAlone(t *testing.T) {
	n := theInternet(t)
	n.setAddrs("lb.example.org", "198.51.100.7", "2001:db8:5::7")
	n.add(t, "attacker.test", map[string]string{"ns.attacker.test": "198.51.100.66"})
	e, _, a := apiEnv(t, n)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com", Transfers: ZoneTransfers{Nameservers: []string{"ns.attacker.test"}}})
	nc := zoneChange(t, scope, ZoneSpec{Name: "example.net", Empty: true})
	alias := recordChange(t, scope, RecordSpec{Zone: nc.ID, Name: Apex, Type: TypeALIAS, Value: "lb.example.org"})
	alias.ID = store.NewID("rec")
	e.MustApply(t, changeset.Request{Title: "Create the zones", Changes: []changeset.Change{zc, nc, alias}})
	recs, err := zoneRecords(ctx, e.Store, zc.ID)
	if err != nil {
		t.Fatal(err)
	}
	var www store.ID
	for _, r := range recs {
		if r.Spec.Name == "www" && r.Spec.Type == TypeCNAME {
			www = r.ID
		}
	}
	if www == "" {
		t.Fatal("the zone has no www CNAME")
	}

	n.mu.Lock()
	n.asked = nil
	n.mu.Unlock()
	resp := a.Get("/api/v1/dns/records/" + string(www) + "/propagation")
	var prop PropagationReport
	if err := json.Unmarshal(resp.Body.Bytes(), &prop); err != nil || resp.Code != http.StatusOK {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	if prop.Name != "www.example.com" || prop.Type != TypeCNAME || strings.Join(prop.Expected, " ") != "example.com" || len(prop.Answers) != len(PublicResolvers) {
		t.Fatalf("the record's propagation: %s", resp.Body)
	}
	for _, ans := range prop.Answers {
		if ans.Status != "match" || ans.Authoritative || !isPublic(ans.Address) {
			t.Errorf("%s (%s) answered %s: %+v", ans.Server, ans.Address, ans.Status, ans)
		}
	}
	n.mu.Lock()
	asked := n.asked
	n.asked = nil
	n.mu.Unlock()
	for _, q := range asked {
		if f := strings.Fields(q); f[1] != "www.example.com" || !isPublic(f[0]) {
			t.Errorf("checking www's propagation asked %s", q)
		}
	}
	// The zone's own name servers are the check of a name's to ask.
	resp = a.Get("/api/v1/dns/zones/" + string(zc.ID) + "/propagation?name=www&type=CNAME")
	if err := json.Unmarshal(resp.Body.Bytes(), &prop); err != nil || resp.Code != http.StatusOK {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	if !slices.ContainsFunc(prop.Answers, func(ans PropagationAnswer) bool {
		return ans.Server == "ns.attacker.test" && ans.Address == "198.51.100.66" && ans.Authoritative
	}) {
		t.Errorf("a name's propagation didn't ask the zone's outside secondary: %s", resp.Body)
	}

	waitFor(t, func() bool {
		r, err := Record.Get(ctx, e.Store, alias.ID)
		return err == nil && len(r.Status.Addresses) == 2
	})
	resp = a.Get("/api/v1/dns/records/" + string(alias.ID) + "/propagation")
	if err := json.Unmarshal(resp.Body.Bytes(), &prop); err != nil || resp.Code != http.StatusOK {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	if prop.Name != "example.net" || prop.Type != TypeALIAS || strings.Join(prop.Expected, " ") != "198.51.100.7" {
		t.Errorf("the ALIAS's propagation expects %v for %s %s", prop.Expected, prop.Name, prop.Type)
	}

	for actor, want := range map[*auth.Actor]int{owner(scope): http.StatusOK, owner(e.Account(t)): http.StatusNotFound} {
		_, as := humatest.New(t)
		as.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
			next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), actor)))
		})
		m := New()
		m.UseResolver(n)
		m.RegisterAPI(as, e.Services)
		if resp := as.Get("/api/v1/dns/records/" + string(www) + "/propagation"); resp.Code != want {
			t.Errorf("the owner of %s checking the record: %d %s", actor.Grants[0].Scope, resp.Code, resp.Body)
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
	importEvents(t, e, 1)
	again := a.Post("/api/v1/dns/zones/import", "Idempotency-Key: import-example-net", body)
	var replay changeset.ChangeSet
	if err := json.Unmarshal(again.Body.Bytes(), &replay); err != nil || again.Code != http.StatusAccepted || replay.ID != cs.ID {
		t.Fatalf("the retry: %d %s", again.Code, again.Body)
	}
	importEvents(t, e, 1)
}

// importEvents waits until imports were announced n times, and returns the
// announcements once a moment has passed without another: observe hooks run
// on their own, so one that announced an import twice would have by then.
func importEvents(t *testing.T, e *modulestest.Env, n int) map[store.ID]events.Event {
	t.Helper()
	query := func() []events.Event {
		evs, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{EventImported.Name}, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}
	waitFor(t, func() bool { return len(query()) >= n })
	time.Sleep(200 * time.Millisecond)
	evs := query()
	if len(evs) != n {
		t.Fatalf("imports were announced %d times, not %d: %+v", len(evs), n, evs)
	}
	out := map[store.ID]events.Event{}
	for _, ev := range evs {
		out[ev.ChangeSet] = ev
	}
	return out
}

// The panel's screens preview an import and then apply the preview by its
// ID, which doesn't go through the import's operation again: the import is
// announced once its change set is applied, by whoever applied it, and
// undoing it or changing records otherwise announces nothing.
func TestImportAnnouncedOnceApplied(t *testing.T) {
	e, _, a := apiEnv(t, newFakeNet())
	ctx := context.Background()
	scope := e.Account(t)
	preview := func(path string, body map[string]any) *changeset.ChangeSet {
		t.Helper()
		resp := a.Post(path+"?dryRun=true", body)
		var cs changeset.ChangeSet
		if err := json.Unmarshal(resp.Body.Bytes(), &cs); err != nil || resp.Code != http.StatusOK || !cs.DryRun {
			t.Fatalf("preview of %s: %d %s", path, resp.Code, resp.Body)
		}
		return &cs
	}
	apply := func(id store.ID) *changeset.ChangeSet {
		t.Helper()
		cs, err := e.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: e.Admin, ChangeSet: id})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(cs)
		if err != nil {
			t.Fatal(err)
		}
		return applied(t, e, raw)
	}
	data := func(ev events.Event) ImportEvent {
		t.Helper()
		var d ImportEvent
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}

	first := preview("/api/v1/dns/zones/import", map[string]any{
		"scope": scope, "name": "example.net", "source": "transfer",
		"records": []ImportedRecord{{Name: "@", Type: TypeA, Value: "203.0.113.10"}, {Name: "www", Type: TypeCNAME, Value: "example.net"}},
	})
	// The zone's plan lists publishing its file, and its records don't
	// list it again.
	writes := 0
	for _, eff := range first.Effects {
		if eff.Type == system.EffectFile && eff.Target == zoneFilePath("example.net") {
			writes++
		}
	}
	if writes != 1 {
		t.Errorf("the preview writes the zone's file %d times: %+v", writes, first.Effects)
	}
	importEvents(t, e, 0)
	cs := apply(first.ID)
	if cs.Title != "Import example.net from a zone transfer" {
		t.Errorf("the import's title: %q", cs.Title)
	}
	z := zoneNamed(t, e, "example.net")
	ev, ok := importEvents(t, e, 1)[cs.ID]
	if !ok || ev.Subject != z.ID || ev.Kind != Zone.Name() || ev.Scope != scope || ev.Actor == nil || ev.Actor.ID != e.Admin.ID ||
		ev.Job != cs.Job || ev.Message != "2 records were imported into example.net." {
		t.Errorf("the announcement: %+v", ev)
	}
	if d := data(ev); d != (ImportEvent{Zone: "example.net", Source: SourceTransfer, Records: 2, Change: cs.ID}) {
		t.Errorf("what it says: %+v", d)
	}

	// Records imported into the zone it made, replacing those people
	// added since, remove those first.
	e.MustApply(t, changeset.Request{Title: "Add old", Changes: []changeset.Change{
		recordChange(t, scope, RecordSpec{Zone: z.ID, Name: "old", Type: TypeA, Value: "203.0.113.99"}),
	}})
	more := apply(preview("/api/v1/dns/zones/"+string(z.ID)+"/records/import", map[string]any{
		"source": "file", "replace": true,
		"records": []ImportedRecord{{Name: "@", Type: TypeA, Value: "203.0.113.10"}, {Name: "mail", Type: TypeA, Value: "203.0.113.25"}},
	}).ID)
	if more.Changes[0].Op != changeset.OpDelete || more.Title != "Import records into example.net from a zone file" {
		t.Fatalf("the import into the zone: %q starts with %s", more.Title, more.Changes[0].Op)
	}
	evs := importEvents(t, e, 2)
	if d := data(evs[more.ID]); d != (ImportEvent{Zone: "example.net", Source: SourceFile, Records: 1, Change: more.ID}) ||
		evs[more.ID].Message != "1 record was imported into example.net." {
		t.Errorf("the import into the zone says %+v: %q", d, evs[more.ID].Message)
	}

	undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: more.ID})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(undo)
	if err != nil {
		t.Fatal(err)
	}
	applied(t, e, raw)
	e.MustApply(t, changeset.Request{Title: "Add ftp", Changes: []changeset.Change{
		recordChange(t, scope, RecordSpec{Zone: z.ID, Name: "ftp", Type: TypeA, Value: "203.0.113.21"}),
	}})
	importEvents(t, e, 2)
}
