package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// fakeModule takes the place of a module in the diagnostics' tests, with
// a few of its reading operations answering from fixtures.
type fakeModule struct {
	modules.Base
	register func(a huma.API)
}

func (f fakeModule) RegisterAPI(a huma.API, _ *modules.Services) { f.register(a) }

// fakeNames are what the panel calls the modules the fakes take the place
// of, which a diagnosis names when one is off.
var fakeNames = map[string]string{"web": "Web hosting", "mail": "Mail", "dns": "DNS", "migration": "Migration", "storage": "Storage",
	"monitoring": "Monitoring and analytics", "backups": "Backups", "home": "Home extras", "files": "Files and terminal"}

func newFakeModule(id string, register func(a huma.API)) fakeModule {
	manifest := fmt.Sprintf(`id: %s
name: %s
description: Takes the place of the %s module in the assistant's tests.
version: 0.0.0
license: AGPL-3.0-or-later
category: operations
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
`, id, fakeNames[id], id)
	return fakeModule{Base: modules.NewBase([]byte(manifest)), register: register}
}

type listParams struct {
	Q      string `query:"q"`
	Name   string `query:"name"`
	Domain string `query:"domain"`
	Limit  int    `query:"limit"`
}

type idParam struct {
	ID string `path:"id"`
}

type logsParams struct {
	ID     string `path:"id"`
	Source string `query:"source"`
	Lines  int    `query:"lines"`
}

type recordsParams struct {
	Zone  string `query:"zone"`
	Name  string `query:"name"`
	Limit int    `query:"limit"`
}

type anyBody struct{ Body any }

// read registers a reading operation of a kind.
func read[I any](a huma.API, id, path, kind string, answer func(in *I) (any, error)) {
	op := huma.Operation{OperationID: id, Method: http.MethodGet, Path: api.Prefix + path, Summary: id, Security: api.Protected}
	api.Describe(&op, api.Info{Kind: kind, Operation: "get", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *I) (*anyBody, error) {
		v, err := answer(in)
		if err != nil {
			return nil, err
		}
		return &anyBody{Body: v}, nil
	})
}

// fixtures are what the fake modules answer with.
type fixtures struct {
	mu          sync.Mutex
	sites       []map[string]any
	dns         map[string]any
	logs        map[string][]map[string]any
	usage       map[string]any
	domains     []map[string]any
	checks      map[string]any
	zones       []map[string]any
	records     []map[string]any
	delegation  map[string]any
	propagation map[string]any
	asked       []string
	certs       []map[string]any
	migrations  []map[string]any
	pools       []map[string]any
	disks       []map[string]any
	filesystems []map[string]any
}

func (f *fixtures) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, s)
}

// filter answers a list operation as the panel's do: name and domain
// match exactly in any case, q is contained in the name or a domain.
func filter(items []map[string]any, in *listParams) map[string]any {
	out := []map[string]any{}
	for _, it := range items {
		spec := it["spec"].(map[string]any)
		name, _ := spec["name"].(string)
		var domains []string
		for _, d := range asList(spec["domains"]) {
			domains = append(domains, d.(map[string]any)["name"].(string))
		}
		switch {
		case in.Name != "" && !strings.EqualFold(in.Name, name):
			continue
		case in.Domain != "" && !containsFold(domains, in.Domain):
			continue
		case in.Q != "" && !strings.Contains(strings.ToLower(name+" "+strings.Join(domains, " ")), strings.ToLower(in.Q)):
			continue
		}
		out = append(out, it)
	}
	if in.Limit > 0 && len(out) > in.Limit {
		out = out[:in.Limit]
	}
	return map[string]any{"items": out}
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

func byID(items []map[string]any, id string) (map[string]any, error) {
	for _, it := range items {
		if it["id"] == id {
			return it, nil
		}
	}
	return nil, huma.Error404NotFound("no such resource")
}

// object makes a resource as list operations answer with it.
func object(id string, spec, status map[string]any) map[string]any {
	raw, _ := json.Marshal(map[string]any{"id": id, "spec": spec, "status": status})
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

// newDiagEnv is a panel whose modules a diagnosis reads are on, with
// fakes in their place.
func newDiagEnv(t *testing.T) (*testEnv, *fixtures) {
	t.Helper()
	return newDiagEnvWith(t, true)
}

// newDiagEnvWith is newDiagEnv with those modules on or off: off, their
// operations are still in the API and answer as they do, as a real
// module's do while it is off.
func newDiagEnvWith(t *testing.T, on bool) (*testEnv, *fixtures) {
	t.Helper()
	now := time.Now().UTC()
	fx := &fixtures{
		sites: []map[string]any{
			object("site_alpha", map[string]any{"name": "alpha", "domains": []any{map[string]any{"name": "alpha.example.org"}}},
				map[string]any{"phase": "ready", "domains": []any{map[string]any{"name": "alpha.example.org", "verified": true, "pointing": true}}}),
			object("site_zulu", map[string]any{"name": "zulu", "domains": []any{map[string]any{"name": "shop.example.com"}}},
				map[string]any{"phase": "degraded", "message": "One of its units failed.", "domains": []any{map[string]any{"name": "shop.example.com", "verified": true, "pointing": false}}}),
		},
		dns: map[string]any{"addresses": []string{"203.0.113.10"}, "records": []any{
			map[string]any{"name": "shop.example.com", "type": "A", "value": "203.0.113.10", "found": false, "purpose": "address"},
			map[string]any{"name": "_racksail.shop.example.com", "type": "TXT", "value": "token", "found": true, "purpose": "verification"},
		}},
		logs: map[string][]map[string]any{
			"app": {{"level": "error", "message": "PHP Fatal error: Allowed memory size exhausted", "source": "app"}, {"level": "info", "message": "started", "source": "app"}},
			"access": {
				{"message": "GET /", "source": "access", "access": map[string]any{"status": 502, "durationMs": 30001, "path": "/"}},
				{"message": "GET /cart", "source": "access", "access": map[string]any{"status": 200, "durationMs": 2500, "path": "/cart"}},
				{"message": "GET /about", "source": "access", "access": map[string]any{"status": 200, "durationMs": 40, "path": "/about"}},
			},
		},
		usage:   map[string]any{"units": 2, "running": 1, "memoryBytes": 950, "memoryLimitBytes": 1000},
		domains: []map[string]any{object("maildom_1", map[string]any{"name": "example.com"}, map[string]any{"phase": "ready"})},
		checks: map[string]any{"domain": "example.com", "score": 60, "checkedAt": now, "checks": []any{
			map[string]any{"id": "spf", "title": "SPF", "state": "pass", "detail": "The SPF record lets this server send."},
			map[string]any{"id": "dkim", "title": "DKIM", "state": "fail", "detail": "No DKIM key is published."},
			map[string]any{"id": "blocklists", "title": "Blocklists", "state": "unknown", "detail": "The blocklists couldn't be asked."},
		}},
		zones: []map[string]any{object("dnszone_1", map[string]any{"name": "example.com"}, map[string]any{"phase": "ready"})},
		records: []map[string]any{
			object("rec_apex", map[string]any{"zone": "dnszone_1", "name": "@", "type": "A", "value": "203.0.113.10"}, map[string]any{"phase": "ready"}),
			object("rec_www", map[string]any{"zone": "dnszone_1", "name": "www", "type": "A", "value": "203.0.113.10"}, map[string]any{"phase": "ready"}),
			object("rec_www2", map[string]any{"zone": "dnszone_1", "name": "www", "type": "A", "value": "203.0.113.11"}, map[string]any{"phase": "ready"}),
			object("rec_www6", map[string]any{"zone": "dnszone_1", "name": "www", "type": "AAAA", "value": "2001:db8::10"}, map[string]any{"phase": "ready"}),
			object("rec_txt", map[string]any{"zone": "dnszone_1", "name": "www", "type": "TXT", "value": "hello"}, map[string]any{"phase": "ready"}),
			object("rec_mx", map[string]any{"zone": "dnszone_1", "name": "www", "type": "MX", "value": "10 mail.example.com"}, map[string]any{"phase": "ready"}),
		},
		delegation: map[string]any{"zone": "example.com", "parent": "com", "delegated": false, "match": false, "expected": []string{"ns1.example.com", "ns2.example.com"},
			"servers": []any{map[string]any{"name": "ns2.example.com", "answers": false, "error": "timed out"}}, "checkedAt": now},
		propagation: map[string]any{"name": "www.example.com", "type": "A", "expected": []string{"203.0.113.10"}, "checkedAt": now, "answers": []any{
			map[string]any{"server": "Cloudflare", "status": "match"}, map[string]any{"server": "Google", "status": "differs"},
		}},
		certs: []map[string]any{
			object("svccert_1", map[string]any{"name": "mail", "hosts": []string{"mail.example.com"}}, map[string]any{"phase": "ready", "notAfter": now.Add(5 * 24 * time.Hour).Format(time.RFC3339)}),
			object("svccert_2", map[string]any{"name": "panel", "hosts": []string{"panel.example.com"}}, map[string]any{"phase": "ready", "notAfter": now.Add(60 * 24 * time.Hour).Format(time.RFC3339)}),
		},
		migrations: []map[string]any{
			object("mig_1", map[string]any{"name": "Old server", "source": "cwp"}, map[string]any{"phase": "failed", "stage": "scanned", "failed": "The source refused the SSH key."}),
			object("mig_2", map[string]any{"name": "Shop", "source": "ssh"}, map[string]any{"phase": "ready", "stage": "synced"}),
		},
	}
	web := newFakeModule("web", func(a huma.API) {
		read(a, "listWebSites", "/web/sites", "web.site", func(in *listParams) (any, error) { return filter(fx.sites, in), nil })
		read(a, "getWebSite", "/web/sites/{id}", "web.site", func(in *idParam) (any, error) { return byID(fx.sites, in.ID) })
		read(a, "getWebSiteDns", "/web/sites/{id}/dns", "web.site", func(in *idParam) (any, error) { return fx.dns, nil })
		read(a, "getWebSiteLogs", "/web/sites/{id}/logs", "web.site", func(in *logsParams) (any, error) {
			return map[string]any{"lines": fx.logs[in.Source]}, nil
		})
		read(a, "getWebSiteUsage", "/web/sites/{id}/usage", "web.site", func(in *idParam) (any, error) { return fx.usage, nil })
		read(a, "listCoreServiceCertificates", "/core/service-certificates", "core.service_certificate", func(in *listParams) (any, error) {
			return map[string]any{"items": fx.certs}, nil
		})
	})
	mail := newFakeModule("mail", func(a huma.API) {
		read(a, "listMailDomains", "/mail/domains", "mail.domain", func(in *listParams) (any, error) {
			fx.note("mail name=" + in.Name)
			return filter(fx.domains, in), nil
		})
		read(a, "getMailDomain", "/mail/domains/{id}", "mail.domain", func(in *idParam) (any, error) { return byID(fx.domains, in.ID) })
		read(a, "checkMailDeliverability", "/mail/domains/{id}/deliverability", "mail.domain", func(in *idParam) (any, error) { return fx.checks, nil })
	})
	dns := newFakeModule("dns", func(a huma.API) {
		read(a, "listDnsZones", "/dns/zones", "dns.zone", func(in *listParams) (any, error) { return filter(fx.zones, in), nil })
		read(a, "getDnsZone", "/dns/zones/{id}", "dns.zone", func(in *idParam) (any, error) { return byID(fx.zones, in.ID) })
		read(a, "checkDnsDelegation", "/dns/zones/{id}/delegation", "dns.zone", func(in *idParam) (any, error) { return fx.delegation, nil })
		read(a, "listDnsRecords", "/dns/records", "dns.record", func(in *recordsParams) (any, error) {
			fx.note("records name=" + in.Name)
			out := []map[string]any{}
			for _, r := range fx.records {
				spec := r["spec"].(map[string]any)
				if (in.Zone == "" || spec["zone"] == in.Zone) && (in.Name == "" || spec["name"] == in.Name) {
					out = append(out, r)
				}
			}
			return map[string]any{"items": out}, nil
		})
		// As the DNS module's, it checks a record the zone has, by its ID
		// alone, and answers about the record's name and type.
		read(a, "checkDnsRecordPropagation", "/dns/records/{id}/propagation", "dns.record", func(in *idParam) (any, error) {
			rec, err := byID(fx.records, in.ID)
			if err != nil {
				return nil, err
			}
			spec := rec["spec"].(map[string]any)
			zone, err := byID(fx.zones, spec["zone"].(string))
			if err != nil {
				return nil, err
			}
			fqdn := zone["spec"].(map[string]any)["name"].(string)
			if spec["name"] != "@" {
				fqdn = spec["name"].(string) + "." + fqdn
			}
			fx.note("propagation " + fqdn + " " + spec["type"].(string))
			out := maps.Clone(fx.propagation)
			out["name"], out["type"] = fqdn, spec["type"]
			return out, nil
		})
	})
	migration := newFakeModule("migration", func(a huma.API) {
		read(a, "listMigrationMigrations", "/migration/migrations", "migration.migration", func(in *listParams) (any, error) {
			return map[string]any{"items": fx.migrations}, nil
		})
	})
	storage := newFakeModule("storage", func(a huma.API) {
		read(a, "listStoragePools", "/storage/pools", "storage.pool", func(in *listParams) (any, error) {
			return map[string]any{"items": fx.pools}, nil
		})
		read(a, "listStorageDisks", "/storage/disks", "storage.disk", func(in *listParams) (any, error) {
			return map[string]any{"items": fx.disks}, nil
		})
	})
	monitoring := newFakeModule("monitoring", func(a huma.API) {
		read(a, "getMonitoringOverview", "/monitoring/overview", "", func(in *struct{}) (any, error) {
			return map[string]any{"running": true, "system": map[string]any{"cpus": 4, "filesystems": fx.filesystems}}, nil
		})
	})
	fx.filesystems = []map[string]any{
		{"mount": "/", "percent": 41.6, "size": 1000, "used": 416},
		{"mount": "/var/lib/racksail", "percent": 88.2, "size": 1000, "used": 882},
		{"mount": "/srv/tank", "percent": 96, "size": 1000, "used": 960},
	}
	fx.pools = []map[string]any{
		object("pool_tank", map[string]any{"name": "tank"}, map[string]any{"phase": "ready", "health": "healthy", "usedBytes": 960, "sizeBytes": 1000, "mount": "/srv/tank"}),
		object("pool_fast", map[string]any{"name": "fast"}, map[string]any{"phase": "ready", "health": "degraded", "usedBytes": 500, "sizeBytes": 1000, "problems": []string{"One of its mirrors is missing a disk."}}),
		object("pool_cold", map[string]any{"name": "cold"}, map[string]any{"phase": "ready", "health": "healthy", "usedBytes": 100, "sizeBytes": 1000}),
	}
	fx.disks = []map[string]any{
		object("disk_sda", map[string]any{"device": "/dev/sda"}, map[string]any{"phase": "ready", "health": "failing", "sizeBytes": 1000, "problems": []string{"reallocated_sectors"}}),
	}
	te := newTestEnvWith(t, modulestest.Options{}, web, mail, dns, migration, storage, monitoring)
	if on {
		for _, id := range []string{"web", "mail", "dns", "migration", "storage", "monitoring"} {
			te.e.TurnOn(t, id)
		}
	}
	return te, fx
}

func runDiagnosis(t *testing.T, te *testEnv, check, target string) Report {
	t.Helper()
	path := "/api/v1/ai/diagnostics/" + check
	if target != "" {
		path += "?target=" + url.QueryEscape(target)
	}
	c, body := te.do("admin", http.MethodGet, path, nil)
	var rep Report
	if err := json.Unmarshal(body, &rep); c != http.StatusOK || err != nil {
		t.Fatalf("%s = %d %s", path, c, body)
	}
	return rep
}

func finding(rep Report, name string) (Finding, bool) {
	for _, f := range rep.Findings {
		if f.Name == name {
			return f, true
		}
	}
	return Finding{}, false
}

// A site is found by its name, by any of its domains or by its ID, never
// by being first, and what was found about it comes from its own checks.
func TestDiagnoseSiteDown(t *testing.T) {
	te, _ := newDiagEnv(t)
	for _, target := range []string{"zulu", "shop.example.com", "SHOP.example.com", "site_zulu"} {
		rep := runDiagnosis(t, te, CheckSiteDown, target)
		if rep.Title != "Site zulu" || rep.Status != "problem" {
			t.Fatalf("diagnosing %s = %s, %s: %+v", target, rep.Title, rep.Status, rep.Findings)
		}
	}
	rep := runDiagnosis(t, te, CheckSiteDown, "zulu")
	if f, _ := finding(rep, "The site's setup"); f.Status != FindingWarning || f.Detail != "One of its units failed." || f.Link != "/web/sites/site_zulu" {
		t.Errorf("setup = %+v", f)
	}
	if f, _ := finding(rep, "DNS shop.example.com A"); f.Status != FindingProblem || !strings.Contains(f.Detail, "203.0.113.10") {
		t.Errorf("DNS = %+v", f)
	}
	if f, _ := finding(rep, "Recent logs"); f.Status != FindingWarning || !strings.Contains(f.Detail, "1 error and 1 answer with a server error") || !strings.Contains(f.Detail, "Allowed memory") {
		t.Errorf("logs = %+v", f)
	}
	if f, _ := finding(rep, "Processes"); f.Status != FindingProblem || f.Detail != "1 of its 2 units run." {
		t.Errorf("processes = %+v", f)
	}
	if _, ok := finding(rep, "Slow answers"); ok {
		t.Error("a site that is down was checked for slow answers")
	}
	for _, f := range rep.Findings {
		if strings.Contains(f.Link, "site_alpha") {
			t.Errorf("diagnosing zulu reported on alpha: %+v", f)
		}
	}
}

// A site that isn't always on sleeps when idle, which is up as far as
// anyone visiting it can tell: its processes are a problem only when one
// that should run doesn't.
func TestDiagnoseSleepingSite(t *testing.T) {
	te, fx := newDiagEnv(t)
	for _, c := range []struct {
		usage  map[string]any
		status string
		detail string
	}{
		{map[string]any{"units": 1, "running": 0, "sleeping": 1}, FindingOK, "It sleeps until the next request wakes it, as a site that isn't always on does when idle."},
		{map[string]any{"units": 2, "running": 1, "sleeping": 1}, FindingOK, "1 of its 2 units run, and the others sleep until the next request wakes them."},
		{map[string]any{"units": 3, "running": 1, "sleeping": 1}, FindingProblem, "1 of its 3 units run, and 1 sleeps until the next request wakes it."},
		{map[string]any{"units": 2, "running": 0, "sleeping": 0}, FindingProblem, "None of its units run."},
	} {
		fx.usage = c.usage
		rep := runDiagnosis(t, te, CheckSiteDown, "zulu")
		if f, _ := finding(rep, "Processes"); f.Status != c.status || f.Detail != c.detail {
			t.Errorf("with %v, processes = %+v", c.usage, f)
		}
	}
}

// A target that matches nothing, or several, is said so, and no other
// resource is diagnosed in its place.
func TestDiagnoseLookup(t *testing.T) {
	te, _ := newDiagEnv(t)
	for target, want := range map[string]string{
		"no-such-site": "Nothing called no-such-site was found that you may see.",
		"":             "Say which one to diagnose: alpha, zulu.",
		"a":            "a matches several: alpha, zulu. Say which one.",
		"site_gone":    "Nothing with the ID site_gone was found that you may see.",
	} {
		rep := runDiagnosis(t, te, CheckSiteDown, target)
		if len(rep.Findings) != 1 || rep.Findings[0].Name != "Lookup" || rep.Findings[0].Detail != want || rep.Status != "problem" {
			t.Errorf("diagnosing %q = %+v", target, rep.Findings)
		}
	}
	// A unique part of a name is enough.
	if rep := runDiagnosis(t, te, CheckSiteDown, "zul"); rep.Title != "Site zulu" {
		t.Errorf("diagnosing zul = %s", rep.Title)
	}
}

// A slow site is also checked for slow answers and its memory.
func TestDiagnoseSiteSlow(t *testing.T) {
	te, fx := newDiagEnv(t)
	rep := runDiagnosis(t, te, CheckSiteSlow, "alpha.example.org")
	if rep.Title != "Site alpha" {
		t.Fatalf("title = %s", rep.Title)
	}
	if f, _ := finding(rep, "Slow answers"); f.Status != FindingWarning || f.Detail != "2 recent answers took 2 seconds or more." {
		t.Errorf("slow answers = %+v", f)
	}
	if f, _ := finding(rep, "Memory"); f.Status != FindingWarning || !strings.Contains(f.Detail, "95%") {
		t.Errorf("memory = %+v", f)
	}
	// Without a server error, the logs' finding names the errors alone.
	fx.logs["access"] = fx.logs["access"][1:]
	rep = runDiagnosis(t, te, CheckSiteSlow, "alpha.example.org")
	if f, _ := finding(rep, "Recent logs"); f.Status != FindingWarning || !strings.HasPrefix(f.Detail, "The newest lines report 1 error. The first: PHP Fatal error") {
		t.Errorf("logs without a server error = %+v", f)
	}
}

// Mail is diagnosed for the domain an address or host name is under,
// each deliverability check becoming a finding.
func TestDiagnoseMailDelivery(t *testing.T) {
	te, fx := newDiagEnv(t)
	rep := runDiagnosis(t, te, CheckMailDelivery, "mail.example.com")
	if rep.Title != "Mail for example.com" || rep.Status != "problem" {
		t.Fatalf("report = %+v", rep)
	}
	want := map[string]string{"SPF": FindingOK, "DKIM": FindingProblem, "Blocklists": FindingWarning}
	for name, status := range want {
		if f, ok := finding(rep, name); !ok || f.Status != status || f.Evidence != "checkMailDeliverability" || f.Link != "/mail/domains/maildom_1" {
			t.Errorf("%s = %+v", name, f)
		}
	}
	if !strings.Contains(strings.Join(fx.asked, " "), "mail name=mail.example.com") {
		t.Errorf("the exact name wasn't tried first: %v", fx.asked)
	}
	if rep := runDiagnosis(t, te, CheckMailDelivery, "example.net"); rep.Findings[0].Name != "Lookup" {
		t.Errorf("a domain that isn't here = %+v", rep.Findings)
	}
}

// DNS is diagnosed for the zone a name is in: whether the parent zone
// delegates it, its name servers answer, and the world sees the name's
// records, each type once and its addresses first. A name the zone has no
// records of is asked about nowhere: the target may be made up, and would
// carry what the assistant read to that name's own servers.
func TestDiagnoseDNS(t *testing.T) {
	te, fx := newDiagEnv(t)
	rep := runDiagnosis(t, te, CheckDNS, "www.example.com")
	if rep.Title != "DNS of example.com" || rep.Status != "problem" {
		t.Fatalf("report = %+v", rep)
	}
	if f, _ := finding(rep, "Delegation"); f.Status != FindingProblem || !strings.Contains(f.Detail, "ns1.example.com, ns2.example.com") {
		t.Errorf("delegation = %+v", f)
	}
	if f, _ := finding(rep, "Name server ns2.example.com"); f.Status != FindingProblem || !strings.Contains(f.Detail, "timed out") {
		t.Errorf("name server = %+v", f)
	}
	for _, typ := range []string{"A", "AAAA", "MX"} {
		if f, _ := finding(rep, "Propagation of www.example.com "+typ); f.Status != FindingWarning || !strings.Contains(f.Detail, "Google") || f.Evidence != "checkDnsRecordPropagation" {
			t.Errorf("propagation of %s = %+v", typ, f)
		}
		if n := slices.Index(fx.asked, "propagation www.example.com "+typ); n < 0 || slices.Contains(fx.asked[n+1:], fx.asked[n]) {
			t.Errorf("www's %s records weren't checked once: %v", typ, fx.asked)
		}
	}
	if slices.Contains(fx.asked, "propagation www.example.com TXT") {
		t.Errorf("more of www's types were checked than a diagnosis checks: %v", fx.asked)
	}

	fx.asked = nil
	made := runDiagnosis(t, te, CheckDNS, "mfrggzdfmztwq2lk.example.com")
	if f, _ := finding(made, "Propagation"); f.Status != FindingWarning || !strings.Contains(f.Detail, "no records of mfrggzdfmztwq2lk.example.com") {
		t.Errorf("a name the zone has no records of = %+v", made.Findings)
	}
	for _, q := range fx.asked {
		if strings.HasPrefix(q, "propagation") {
			t.Errorf("a name the zone has no records of was checked: %v", fx.asked)
		}
	}

	fx.delegation["delegated"], fx.delegation["match"], fx.delegation["servers"] = true, true, []any{}
	fx.propagation["answers"] = []any{map[string]any{"server": "Cloudflare", "status": "match"}}
	if rep := runDiagnosis(t, te, CheckDNS, "example.com"); rep.Status != "ok" {
		t.Errorf("a zone that works = %+v", rep)
	}
}

// Certificates: a site's domain that doesn't point here can't have one,
// and the server's own certificates are checked for their expiry, for
// one name or all of them.
func TestDiagnoseCertificates(t *testing.T) {
	te, _ := newDiagEnv(t)
	rep := runDiagnosis(t, te, CheckCertificates, "")
	if f, _ := finding(rep, "shop.example.com"); f.Status != FindingProblem || !strings.Contains(f.Detail, "doesn't point") {
		t.Errorf("shop = %+v", f)
	}
	if f, _ := finding(rep, "alpha.example.org"); f.Status != FindingOK {
		t.Errorf("alpha = %+v", f)
	}
	if f, _ := finding(rep, "mail (mail.example.com)"); f.Status != FindingWarning || !strings.Contains(f.Detail, "expires on") {
		t.Errorf("mail's certificate = %+v", f)
	}
	if f, _ := finding(rep, "panel (panel.example.com)"); f.Status != FindingOK {
		t.Errorf("the panel's certificate = %+v", f)
	}
	one := runDiagnosis(t, te, CheckCertificates, "shop.example.com")
	if one.Title != "Certificates of shop.example.com" || len(one.Findings) != 1 || one.Findings[0].Name != "shop.example.com" {
		t.Errorf("one site's certificates = %+v", one)
	}
	mail := runDiagnosis(t, te, CheckCertificates, "mail.example.com")
	if len(mail.Findings) != 1 || mail.Findings[0].Name != "mail (mail.example.com)" {
		t.Errorf("one service's certificates = %+v", mail.Findings)
	}
}

// A migration's failed job is a problem; one is diagnosed by its name.
func TestDiagnoseMigration(t *testing.T) {
	te, _ := newDiagEnv(t)
	rep := runDiagnosis(t, te, CheckMigration, "")
	if f, _ := finding(rep, "Old server"); f.Status != FindingProblem || !strings.Contains(f.Detail, "refused the SSH key") || f.Link != "/migration/mig_1" {
		t.Errorf("the failed migration = %+v", f)
	}
	if f, _ := finding(rep, "Shop"); f.Status != FindingOK || !strings.Contains(f.Detail, "synced stage") {
		t.Errorf("the synced migration = %+v", f)
	}
	one := runDiagnosis(t, te, CheckMigration, "shop")
	if len(one.Findings) != 1 || one.Findings[0].Name != "Shop" || one.Status != "ok" {
		t.Errorf("one migration = %+v", one)
	}
	if none := runDiagnosis(t, te, CheckMigration, "nope"); none.Findings[0].Name != "Lookup" {
		t.Errorf("a migration that isn't there = %+v", none)
	}
}

// Without the modules that keep what a diagnosis looks at, it says so
// rather than failing.
func TestDiagnoseWithoutModules(t *testing.T) {
	te := newTestEnv(t)
	for _, check := range []string{CheckSiteDown, CheckMailDelivery, CheckDNS, CheckMigration, CheckCertificates} {
		rep := runDiagnosis(t, te, check, "example.com")
		if rep.Status != "unknown" || len(rep.Findings) == 0 || rep.Findings[0].Status != FindingSkipped {
			t.Errorf("%s without its module = %+v", check, rep)
		}
	}
}

// A module that is off still has its operations in the API, which answer
// with nothing; its diagnoses say it is off rather than that nothing was
// found, and those that read several modules check what is on.
func TestDiagnoseModulesOff(t *testing.T) {
	te, _ := newDiagEnvWith(t, false)
	for check, module := range map[string]string{CheckSiteDown: "web", CheckSiteSlow: "web", CheckMailDelivery: "mail", CheckDNS: "dns", CheckMigration: "migration"} {
		rep := runDiagnosis(t, te, check, "example.com")
		if rep.Status != "unknown" || len(rep.Findings) != 1 {
			t.Errorf("%s with %s off = %+v", check, module, rep)
			continue
		}
		f := rep.Findings[0]
		if f.Status != FindingSkipped || len(f.Facts) != 1 || f.Facts[0].Code != "module_off" || f.Facts[0].Params["module"] != module ||
			!strings.HasSuffix(f.Detail, " isn't on, so what it keeps isn't checked.") || strings.Contains(f.Detail, " "+module+" ") {
			t.Errorf("%s with %s off = %+v", check, module, f)
		}
	}
	if rep := runDiagnosis(t, te, CheckSiteDown, ""); rep.Code != "sites" || rep.Findings[0].Detail != "Web hosting isn't on, so what it keeps isn't checked." {
		t.Errorf("a site without web hosting = %+v", rep)
	}
	// Certificates still checks the server's own, and says the sites'
	// weren't checked.
	rep := runDiagnosis(t, te, CheckCertificates, "")
	if f, ok := finding(rep, "Sites' certificates"); !ok || f.Status != FindingSkipped || f.Facts[0].Code != "module_off" {
		t.Errorf("sites' certificates with web hosting off = %+v", rep.Findings)
	}
	if _, ok := finding(rep, "shop.example.com"); ok {
		t.Errorf("a site's domain was checked with web hosting off: %+v", rep.Findings)
	}
	if f, ok := finding(rep, "mail (mail.example.com)"); !ok || f.Status != FindingWarning {
		t.Errorf("the server's own certificates with web hosting off = %+v", rep.Findings)
	}
	// One that names a site with web hosting off is about nothing more.
	if rep := runDiagnosis(t, te, CheckCertificates, "shop.example.com"); rep.Status != "unknown" || len(rep.Findings) != 1 {
		t.Errorf("a site's certificates with web hosting off = %+v", rep)
	}
	// Disk space says storage and monitoring are off and still reads the
	// panel's health checks.
	rep = runDiagnosis(t, te, CheckDisk, "")
	for _, name := range []string{"Pools and disks", "Filesystems"} {
		if f, ok := finding(rep, name); !ok || f.Status != FindingSkipped || f.Facts[0].Code != "module_off" {
			t.Errorf("%s with its module off = %+v", name, rep.Findings)
		}
	}
	if _, ok := finding(rep, "tank"); ok {
		t.Errorf("a pool was checked with storage off: %+v", rep.Findings)
	}
}

// Disks and pools are checked for how full they are and their health,
// the filesystems that aren't pools for how full they are, with the
// panel's own health checks.
func TestDiagnoseDisk(t *testing.T) {
	te, fx := newDiagEnv(t)
	// The panel's health checks, one of them failing, which makes the
	// health endpoint answer 503.
	te.h = api.New(api.Options{Auth: testAuth{te.actors}, Modules: te.e.Registry, Services: te.e.Services, Log: slog.New(slog.DiscardHandler),
		Health: []api.HealthCheck{
			{Name: "agent", Check: func(context.Context) error { return nil }},
			{Name: "backups", Check: func(context.Context) error {
				return &i18n.Error{Code: "backups.down", Status: http.StatusServiceUnavailable, Message: "The backup service doesn't answer."}
			}},
		}}).Handler()
	rep := runDiagnosis(t, te, CheckDisk, "")
	if rep.Title != "Disk space" || rep.Code != "disk" || rep.Status != "problem" {
		t.Fatalf("report = %+v", rep)
	}
	if f, _ := finding(rep, "tank"); f.Status != FindingProblem || f.Detail != "It is 96% full." || f.Link != "/storage/pools/pool_tank" {
		t.Errorf("a full pool = %+v", f)
	}
	if f, _ := finding(rep, "fast"); f.Status != FindingWarning || !strings.Contains(f.Detail, "Its health is degraded. One of its mirrors is missing a disk.") {
		t.Errorf("a degraded pool = %+v", f)
	}
	if f, _ := finding(rep, "cold"); f.Status != FindingOK || f.Detail != "It is 10% full." {
		t.Errorf("a pool that is fine = %+v", f)
	}
	if f, _ := finding(rep, "/dev/sda"); f.Status != FindingProblem || !strings.Contains(f.Detail, "Its health is failing. reallocated_sectors") || f.Link != "/storage/disks/disk_sda" {
		t.Errorf("a failing disk = %+v", f)
	}
	if f, _ := finding(rep, "/"); f.Status != FindingOK || f.Detail != "It is 42% full." || f.Evidence != "getMonitoringOverview" {
		t.Errorf("a filesystem with room = %+v", f)
	}
	if f, _ := finding(rep, "/var/lib/racksail"); f.Status != FindingWarning || f.Facts[0].Params["percent"] != "88" {
		t.Errorf("a filesystem filling up = %+v", f)
	}
	if _, ok := finding(rep, "/srv/tank"); ok {
		t.Error("a pool's filesystem was checked again")
	}
	if f, _ := finding(rep, "agent"); f.Status != FindingOK || f.Evidence != "getHealth" {
		t.Errorf("a health check that passes = %+v", f)
	}
	if f, _ := finding(rep, "backups"); f.Status != FindingProblem || f.Detail != "The backup service doesn't answer." {
		t.Errorf("a health check that fails = %+v", f)
	}
	// Without storage's pools and disks, the filesystems are what says how
	// full the server is.
	fx.pools, fx.disks = nil, nil
	rep = runDiagnosis(t, te, CheckDisk, "")
	if f, ok := finding(rep, "Pools and disks"); !ok || f.Status != FindingSkipped || f.Facts[0].Code != "storage_none" {
		t.Errorf("no pools or disks = %+v", rep.Findings)
	}
	if f, ok := finding(rep, "/srv/tank"); !ok || f.Status != FindingProblem {
		t.Errorf("a full filesystem that is no pool = %+v", rep.Findings)
	}
}

// A condition that doesn't hold is a problem, one not known yet a warning.
func TestDiagnoseConditions(t *testing.T) {
	te, fx := newDiagEnv(t)
	fx.sites[0]["status"].(map[string]any)["conditions"] = []any{
		map[string]any{"type": "Ready", "status": "true"},
		map[string]any{"type": "CertificateIssued", "status": "false", "message": "The CA refused the order."},
		map[string]any{"type": "DNSPropagated", "status": "unknown"},
	}
	rep := runDiagnosis(t, te, CheckSiteDown, "alpha")
	want := map[string]string{"Ready": FindingOK, "CertificateIssued": FindingProblem, "DNSPropagated": FindingWarning}
	for name, status := range want {
		if f, ok := finding(rep, name); !ok || f.Status != status || f.What != "condition" || f.Params["condition"] != name {
			t.Errorf("%s = %+v", name, f)
		}
	}
	if f, _ := finding(rep, "CertificateIssued"); f.Detail != "The CA refused the order." || f.Facts[0].Code != "message" {
		t.Errorf("a condition's message = %+v", f)
	}
}

// Every report says what it is about, its findings and their sentences
// in codes the panel's pages word, with the values they name.
func TestReportsAreCoded(t *testing.T) {
	te, _ := newDiagEnv(t)
	off, _ := newDiagEnvWith(t, false)
	runs := []struct {
		te            *testEnv
		check, target string
	}{
		{te, CheckSiteDown, "zulu"}, {te, CheckSiteSlow, "alpha"}, {te, CheckSiteDown, ""}, {te, CheckSiteDown, "a"}, {te, CheckSiteDown, "site_gone"},
		{te, CheckMailDelivery, "example.com"}, {te, CheckMailDelivery, "example.net"}, {te, CheckDNS, "www.example.com"},
		{te, CheckCertificates, ""}, {te, CheckCertificates, "shop.example.com"}, {te, CheckCertificates, "nothing.example"},
		{te, CheckDisk, ""}, {te, CheckMigration, ""}, {te, CheckMigration, "shop"}, {te, CheckMigration, "nope"},
		{off, CheckSiteDown, "zulu"}, {off, CheckCertificates, ""}, {off, CheckDisk, ""}, {off, CheckMigration, ""},
	}
	for _, r := range runs {
		rep := runDiagnosis(t, r.te, r.check, r.target)
		title, ok := reportTitles[rep.Code]
		if !ok || rep.Title != i18n.Format(title, anyOf(rep.Params)) {
			t.Errorf("%s %q is titled %q as %q %v", r.check, r.target, rep.Title, rep.Code, rep.Params)
		}
		if strings.Contains(title, "{name}") != (rep.Params["name"] != "") {
			t.Errorf("%s %q names %v for %q", r.check, r.target, rep.Params, title)
		}
		for _, f := range rep.Findings {
			name, ok := findingNames[f.What]
			if !ok || f.Name != i18n.Format(name, anyOf(f.Params)) {
				t.Errorf("%s %q: the finding %q is %q %v", r.check, r.target, f.Name, f.What, f.Params)
			}
			var english []string
			for _, fact := range f.Facts {
				words, ok := factWords[fact.Code]
				if !ok {
					t.Errorf("%s %q: %q says %q, which has no words", r.check, r.target, f.Name, fact.Code)
				}
				if fact.Code != "module_off" {
					english = append(english, i18n.Format(words, anyOf(fact.Params)))
				}
			}
			if len(f.Facts) == 0 || (english != nil && strings.Join(english, " ") != f.Detail && !strings.Contains(f.Detail, "{")) {
				if !slices.ContainsFunc(f.Facts, func(x Fact) bool { return strings.HasPrefix(x.Code, "certificate_") || x.Code == "module_off" }) {
					t.Errorf("%s %q: %q says %q, its facts %+v", r.check, r.target, f.Name, f.Detail, f.Facts)
				}
			}
		}
	}
}

// anyOf is params as i18n.Format takes them.
func anyOf(params map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range params {
		out[k] = v
	}
	return out
}

// The UI's catalog words every title, summary, finding and fact as the
// API does, and the panel's own messages in conversations, and nothing
// the API doesn't say.
func TestDiagnosisWordsHaveUIWords(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "ui", "src", "modules", "ai", "screens", "messages", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	for prefix, words := range map[string]map[string]string{
		"ai.report.title.": reportTitles, "ai.report.summary.": reportSummaries, "ai.report.what.": findingNames, "ai.report.fact.": factWords,
		"ai.message.": messageWords,
	} {
		for code, english := range words {
			if got, ok := catalog[prefix+code]; !ok {
				t.Errorf("the UI's catalog doesn't word %s%s", prefix, code)
			} else if got != english {
				t.Errorf("the UI words %s%s as %q, the API as %q", prefix, code, got, english)
			}
		}
		for id := range catalog {
			if code, ok := strings.CutPrefix(id, prefix); ok {
				if _, known := words[code]; !known {
					t.Errorf("the UI's catalog words %s, which the API never says", id)
				}
			}
		}
	}
}

// A report's summary counts what went wrong, naming only what there is.
func TestReportSummary(t *testing.T) {
	f := func(states ...string) []Finding {
		var out []Finding
		for _, s := range states {
			out = append(out, Finding{Name: s, Status: s})
		}
		return out
	}
	for _, c := range []struct {
		findings           []Finding
		status, summary    string
		problems, warnings int
	}{
		{f(FindingProblem, FindingWarning, FindingWarning, FindingOK), "problem", "1 problem and 2 warnings found.", 1, 2},
		{f(FindingProblem, FindingProblem, FindingOK), "problem", "2 problems found.", 2, 0},
		{f(FindingWarning, FindingOK, FindingSkipped), "warning", "1 warning found, nothing broken.", 0, 1},
		{f(FindingWarning, FindingWarning), "warning", "2 warnings found, nothing broken.", 0, 2},
		{f(FindingOK, FindingSkipped), "ok", "Everything checked works.", 0, 0},
		{f(FindingSkipped), "unknown", "Nothing could be checked.", 0, 0},
		{nil, "unknown", "Nothing could be checked.", 0, 0},
	} {
		rep := Report{Findings: c.findings}
		rep.summarize()
		if rep.Status != c.status || rep.Summary != c.summary || rep.Problems != c.problems || rep.Warnings != c.warnings {
			t.Errorf("%+v = %s, %q, %d, %d", c.findings, rep.Status, rep.Summary, rep.Problems, rep.Warnings)
		}
	}
}
