package addon_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
	"github.com/vilanobeachflorida/racksail/sdk/go/addontest"
)

// guard is an add-on with a hook of every kind, a kind, a route and a
// screen, as an add-on author would write one.
func guard(t *testing.T) (*addon.Addon, *[]string) {
	a := addon.New(addon.Manifest{
		ID: "site-guard", Name: "Site guard", Version: "1.2.0", License: "MIT",
		Source: "https://example.com/site-guard", Author: "Example Hosting",
		Description: "Watches sites for trouble.",
		Permissions: addon.Permissions{
			Read:  []addon.DataScope{{Kind: "web.site", Fields: []string{"domains", "cdn"}}},
			Write: []addon.DataScope{{Kind: "web.site", Fields: []string{"cdn"}}, {Kind: "core.webhook"}},
		},
	})
	var mu sync.Mutex
	var seen []string
	a.Validate(addon.Hook{Point: "web.site.*.validate", Security: true}, func(ctx context.Context, c *addon.ValidateCall) error {
		var spec struct {
			Domains []string `json:"domains"`
			Root    string   `json:"root"`
		}
		if err := c.After(&spec); err != nil {
			return err
		}
		if spec.Root != "" {
			return errors.New("the hook was sent a field it may not read")
		}
		for _, d := range spec.Domains {
			if strings.HasSuffix(d, ".invalid") {
				return addon.Deny("%s can't be served.", d)
			}
		}
		if len(spec.Domains) == 0 {
			return addon.Failed("the site has no domains")
		}
		return nil
	})
	a.Modify(addon.Hook{Point: "web.site.create.plan"}, func(ctx context.Context, c *addon.ModifyCall) error {
		return c.Each(func(ch *addon.ResourceChange) error {
			var spec map[string]any
			if err := json.Unmarshal(ch.After, &spec); err != nil {
				return err
			}
			spec["cdn"] = true
			return addon.SetAfter(ch, spec)
		})
	})
	a.Observe(addon.Hook{Point: "web.site.deploy.applied"}, func(ctx context.Context, c *addon.ObserveCall) error {
		mu.Lock()
		defer mu.Unlock()
		for _, ch := range c.About() {
			seen = append(seen, c.Point+" "+ch.ID)
		}
		return nil
	})
	a.Observe(addon.Hook{Point: "backups.run.after"}, func(ctx context.Context, c *addon.ObserveCall) error {
		var run struct {
			Run string `json:"run"`
		}
		if err := c.DecodeData(&run); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, c.Point+" "+run.Run)
		return nil
	})
	a.System("system.caddy.config", func(ctx context.Context, c *addon.SystemCall) error {
		c.Config["encode"] = []string{"zstd", "gzip"}
		return nil
	})
	a.Kind(addon.KindDecl{
		Name: "guard.rule", Prefix: "grule", Scope: "server", Title: "Guard rule", Plural: "rules",
		Description: "A pattern the guard watches for.",
		Schema:      map[string]any{"type": "object", "required": []string{"pattern"}, "properties": map[string]any{"pattern": map[string]any{"type": "string"}}},
		Actions:     []addon.ActionDecl{{Name: "purge", Summary: "Forget what the rule caught", Risk: "low"}},
	}, ruleKind{})
	a.Route(addon.RouteDecl{Method: "GET", Path: "/sites/{id}", Summary: "How a site is guarded"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := addon.RequestActor(r)
		if who == nil {
			http.Error(w, "nobody asked", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"site": r.PathValue("id"), "asker": who.Name, "permissions": strings.Join(who.Permissions, ",")})
	}))
	a.Screens(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := addon.FrameOf(r)
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<script nonce="`+f.Nonce+`">fetch("`+f.Base+`routes/sites")</script>`+r.URL.Path)
	}))
	return a, &seen
}

// ruleKind writes each rule's pattern to a file of its own.
type ruleKind struct{}

func (ruleKind) Plan(ctx context.Context, c *addon.KindCall) (addon.KindPlan, error) {
	file := c.Path(c.Resource.ID + ".pattern")
	if c.Resource.Deleted {
		return addon.KindPlan{Steps: []addon.Step{addon.RemovePath("Forget the pattern", file, false)}}, nil
	}
	if c.Action != nil {
		return addon.KindPlan{Steps: []addon.Step{addon.ReadFile("Read the pattern", file)}}, nil
	}
	var spec struct {
		Pattern string `json:"pattern"`
	}
	if err := c.DecodeSpec(&spec); err != nil {
		return addon.KindPlan{}, err
	}
	return addon.KindPlan{
		Steps:   []addon.Step{addon.WriteFile("Write the pattern", file, []byte(spec.Pattern), 0o644)},
		Effects: []addon.Effect{{Type: "network", Action: "update", Target: "the guard's rules"}},
	}, nil
}

func (ruleKind) Apply(ctx context.Context, c *addon.KindCall) (addon.KindApplied, error) {
	if c.Action != nil {
		var f addon.FileContent
		if err := c.Output(0, &f); err != nil {
			return addon.KindApplied{}, err
		}
		out, _ := json.Marshal(map[string]string{"purged": string(f.Content)})
		return addon.KindApplied{Output: out}, nil
	}
	return addon.KindApplied{Status: map[string]any{"watching": c.Resource.ID}}, nil
}

func site(op, domain string) addon.ResourceChange {
	after, _ := json.Marshal(map[string]any{"domains": []string{domain}, "root": "/srv/secret"})
	return addon.ResourceChange{Op: op, Kind: "web.site", ID: "site_01", After: after}
}

func TestManifestCarriesWhatIsRegistered(t *testing.T) {
	a, _ := guard(t)
	m := a.Manifest()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"observe", "validate", "modify", "system"}; !slices.Equal(m.Permissions.Hooks, want) {
		t.Errorf("hook levels = %v, want %v", m.Permissions.Hooks, want)
	}
	if len(m.Hooks) != 5 || m.Hooks[0].Point != "web.site.*.validate" || !m.Hooks[0].Security {
		t.Errorf("hooks = %+v", m.Hooks)
	}
	if len(m.Routes) != 1 || len(m.Kinds) != 1 || m.Format != 1 || !slices.Equal(m.APIVersions, addon.APIVersions[:1]) {
		t.Errorf("manifest = %+v", m)
	}
}

func TestHooksAnswerAsThePanelCallsThem(t *testing.T) {
	a, seen := guard(t)
	p := addontest.New(t, a)
	if h := p.Health(); h.Status != "ok" {
		t.Errorf("health = %+v", h)
	}

	d, err := p.Validate("web.site.create.validate", site(addon.OpCreate, "shop.invalid"))
	if err != nil || !d.Denied || d.Reason != "shop.invalid can't be served." {
		t.Errorf("validate = %+v, %v", d, err)
	}
	if d, err := p.Validate("web.site.update.validate", site(addon.OpUpdate, "shop.example.com")); err != nil || d.Denied {
		t.Errorf("validate = %+v, %v", d, err)
	}
	var f *addontest.Failure
	if _, err := p.Validate("web.site.update.validate", addon.ResourceChange{Op: addon.OpUpdate, Kind: "web.site", ID: "site_01"}); !errors.As(err, &f) || f.Status != http.StatusBadGateway {
		t.Errorf("a failing hook answered %v", err)
	}
	if _, err := p.Validate("mail.mailbox.create.validate", site(addon.OpCreate, "x.example.com")); err == nil {
		t.Error("a point the manifest doesn't declare was called")
	}

	cs, err := p.Modify("web.site.create.plan", site(addon.OpCreate, "shop.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	json.Unmarshal(cs.Changes[0].After, &spec)
	if spec["cdn"] != true {
		t.Errorf("the modify hook left %s", cs.Changes[0].After)
	}

	if err := p.Observe("web.site.deploy.applied", site(addon.OpAction, "shop.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := p.Notify("backups.run.after", map[string]string{"run": "brun_01"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"web.site.deploy.applied site_01", "backups.run.after brun_01"}; !slices.Equal(*seen, want) {
		t.Errorf("observed %v, want %v", *seen, want)
	}

	config, err := p.System("system.caddy.config", "caddy", map[string]any{"admin": "off"})
	if err != nil || config["admin"] != "off" || config["encode"] == nil {
		t.Errorf("system = %v, %v", config, err)
	}
}

// A modify hook that changes a field it may not write fails, as the panel
// would throw its work away.
func TestModifyHookHeldToItsGrants(t *testing.T) {
	a := addon.New(addon.Manifest{
		ID: "greedy", Name: "Greedy", Version: "1.0.0", License: "MIT", Source: "https://example.com/greedy",
		Author: "Example", Description: "Changes too much.",
		Permissions: addon.Permissions{Read: []addon.DataScope{{Kind: "web.site"}}, Write: []addon.DataScope{{Kind: "web.site", Fields: []string{"cdn"}}}},
	})
	a.Modify(addon.Hook{Point: "web.site.create.plan"}, func(ctx context.Context, c *addon.ModifyCall) error {
		return c.Each(func(ch *addon.ResourceChange) error {
			return addon.SetAfter(ch, map[string]any{"domains": []string{"other.example.com"}})
		})
	})
	p := addontest.New(t, a)
	if _, err := p.Modify("web.site.create.plan", site(addon.OpCreate, "shop.example.com")); err == nil || !strings.Contains(err.Error(), "domains") {
		t.Errorf("the hook changed domains and got %v", err)
	}
}

func TestKindsPlanAndApply(t *testing.T) {
	a, _ := guard(t)
	p := addontest.New(t, a)
	res := addon.KindResource{ID: "grule_01", Kind: "guard.rule", Spec: json.RawMessage(`{"pattern":"eval("}`)}
	plan, applied, err := p.Apply(res, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Effects) != 1 || applied.Status["watching"] != "grule_01" {
		t.Errorf("plan %+v, applied %+v", plan, applied)
	}
	if data, err := os.ReadFile(filepath.Join(p.KindDir, "grule_01.pattern")); err != nil || string(data) != "eval(" {
		t.Errorf("the plan wrote %q, %v", data, err)
	}
	_, applied, err = p.Apply(res, &addon.KindAction{Name: "purge"})
	if err != nil || string(applied.Output) != `{"purged":"eval("}` {
		t.Errorf("purge = %s, %v", applied.Output, err)
	}
	res.Deleted = true
	if _, _, err := p.Apply(res, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.KindDir, "grule_01.pattern")); !os.IsNotExist(err) {
		t.Errorf("deleting the rule left its file: %v", err)
	}
}

func TestStepsOutsideTheDirectoryAreRefused(t *testing.T) {
	dir := "/opt/racksail/modules/addons/guard/kinds"
	for _, s := range []addon.Step{
		addon.WriteFile("", "/etc/passwd", nil, 0o644),
		addon.WriteFile("", dir+"/../../etc", nil, 0o644),
		{Op: "EnsureUnit", Input: json.RawMessage(`{"path":"` + dir + `/x"}`)},
	} {
		if err := addon.CheckSteps(dir, []addon.Step{s}); err == nil {
			t.Errorf("%s %s was allowed", s.Op, s.Input)
		}
	}
	if err := addon.CheckSteps(dir, []addon.Step{addon.EnsureDir("", dir+"/a", 0o755, true)}); err != nil {
		t.Error(err)
	}
	for _, s := range []addon.Step{
		addon.EnsureDir("", dir+"/a/", 0o755, true),
		addon.WriteFile("", dir+"/a/../b", nil, 0o644),
		addon.WriteFile("", dir+"//b", nil, 0o644),
		{Op: "WriteFile", Input: json.RawMessage(`{"path":"` + dir + `/b","owner":{"user":"www-data"}}`)},
	} {
		if err := addon.CheckSteps(dir, []addon.Step{s}); err == nil {
			t.Errorf("%s %s was allowed", s.Op, s.Input)
		}
	}
	if err := addon.CheckSteps(dir, []addon.Step{{Op: "WriteFile", Input: json.RawMessage(`{"path":"` + dir + `/b","owner":{}}`)}}); err != nil {
		t.Errorf("a step that gives no owner was refused: %v", err)
	}
}

// Two hooks of one kind covering the same point can't be told apart, since
// the panel calls the add-on once for each without saying which.
func TestOverlappingHooks(t *testing.T) {
	a := bare("overlap")
	a.Validate(addon.Hook{Point: "web.site.*.validate"}, func(context.Context, *addon.ValidateCall) error { return nil })
	a.Validate(addon.Hook{Point: "web.*.deploy.validate"}, func(context.Context, *addon.ValidateCall) error { return nil })
	a.Observe(addon.Hook{Point: "web.site.deploy.validate"}, func(context.Context, *addon.ObserveCall) error { return nil })
	err := a.Manifest().Validate()
	if err == nil || !strings.Contains(err.Error(), "the validate hooks on web.site.*.validate and web.*.deploy.validate cover the same points") {
		t.Fatalf("the manifest passed with %v", err)
	}
	if strings.Count(err.Error(), "cover the same points") != 1 {
		t.Errorf("hooks of different kinds were taken to overlap: %v", err)
	}
	srv := httptest.NewServer(a.Handler())
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/hooks/web.site.deploy.validate", "application/json",
		strings.NewReader(`{"point":"web.site.deploy.validate","kind":"validate","data":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var p addon.Problem
	json.NewDecoder(resp.Body).Decode(&p)
	if resp.StatusCode != http.StatusInternalServerError || p.Code != "addon.overlapping_hooks" {
		t.Errorf("the call answered %d %+v", resp.StatusCode, p)
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"web.site.*.validate", "web.*.deploy.validate", true},
		{"web.site.cre*.plan", "web.site.*ate.plan", true},
		{"web.site.create*.plan", "web.site.update*.plan", false},
		{"web.site.*.plan", "web.site.create.validate", false},
		{"web.*", "web.site.create", false},
	} {
		if got := addon.Overlap(c.a, c.b); got != c.want {
			t.Errorf("Overlap(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestRoutesAndScreens(t *testing.T) {
	a, _ := guard(t)
	p := addontest.New(t, a)
	resp := p.Request("GET", "/sites/site_01", nil, nil)
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out["site"] != "site_01" || out["asker"] != addontest.Actor.Name {
		t.Errorf("route answered %v, %v", out, err)
	}
	// A token narrowed to some permissions comes with them, to be held to.
	token := &addon.Actor{Type: "token", ID: "tok_test", Name: "guard scans", User: "user_test", Source: "api", Permissions: []string{"dns.*", "core.addon.use"}}
	out = nil
	if err := json.NewDecoder(p.Request("GET", "/sites/site_01", nil, token).Body).Decode(&out); err != nil || out["asker"] != "guard scans" || out["permissions"] != "dns.*,core.addon.use" {
		t.Errorf("route answered a narrowed token %v, %v", out, err)
	}
	resp = p.Screen("/rules", nil)
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `nonce="nonce-test"`) || !strings.Contains(string(body), "/frames/frame_test/routes/sites") || !strings.HasSuffix(string(body), "/rules") {
		t.Errorf("screen answered %s", body)
	}
}

// dnsZones is a DNS provider holding records in memory.
type dnsZones struct {
	records map[string][]addon.DNSRecord
}

func (z *dnsZones) Zones(ctx context.Context) ([]string, error) {
	out := []string{}
	for name := range z.records {
		out = append(out, name)
	}
	slices.Sort(out)
	return out, nil
}

func (z *dnsZones) Records(ctx context.Context, zone string) ([]addon.DNSRecord, error) {
	return z.records[zone], nil
}

func (z *dnsZones) SetRecords(ctx context.Context, zone string, set addon.DNSRecordSet) error {
	recs := slices.DeleteFunc(z.records[zone], func(r addon.DNSRecord) bool { return r.Name == set.Name && r.Type == set.Type })
	for _, v := range set.Values {
		recs = append(recs, addon.DNSRecord{Name: set.Name, Type: set.Type, TTL: set.TTL, Value: v})
	}
	z.records[zone] = recs
	return nil
}

func TestProvidedDNS(t *testing.T) {
	a := addon.New(addon.Manifest{
		ID: "memory-dns", Name: "Memory DNS", Version: "1.0.0", License: "MIT", Source: "https://example.com/memory-dns",
		Author: "Example", Description: "Holds records in memory.",
	})
	zones := &dnsZones{records: map[string][]addon.DNSRecord{"example.com": nil}}
	a.ProvideDNS(func(ctx context.Context, settings json.RawMessage) (addon.DNSProvider, error) {
		var s struct {
			Secret string `json:"secret"`
		}
		if err := addon.DecodeSettings(settings, &s); err != nil {
			return nil, err
		}
		if s.Secret != "token" {
			return nil, addon.Invalid("the token is wrong")
		}
		return zones, nil
	})
	p := addontest.New(t, a)
	if got := p.Manifest().Provides; !slices.Equal(got, []string{"dns"}) {
		t.Errorf("provides = %v", got)
	}
	dns := p.DNS(map[string]string{"secret": "token"})
	if z, err := dns.Zones(); err != nil || !slices.Equal(z, []string{"example.com"}) {
		t.Errorf("zones = %v, %v", z, err)
	}
	if err := dns.SetRecords("example.com", addon.DNSRecordSet{Name: "www.example.com", Type: "A", TTL: 300, Values: []string{"203.0.113.10"}}); err != nil {
		t.Fatal(err)
	}
	if recs, err := dns.Records("example.com"); err != nil || len(recs) != 1 || recs[0].Value != "203.0.113.10" {
		t.Errorf("records = %v, %v", recs, err)
	}
	if _, err := p.DNS(map[string]string{"secret": "token", "misspelt": "x"}).Zones(); err == nil {
		t.Error("a misspelt setting was ignored")
	}
	if _, err := p.DNS(map[string]string{"secret": "wrong"}).Zones(); err == nil || !strings.Contains(err.Error(), "the token is wrong") {
		t.Errorf("wrong token answered %v", err)
	}
	zones.records["example.com"] = append(zones.records["example.com"], addon.DNSRecord{Name: "www.example.org", Type: "A", Value: "203.0.113.11"})
	if _, err := dns.Records("example.com"); err == nil {
		t.Error("a record outside the zone got through")
	}
}

func TestPanelClientHeldToPermissions(t *testing.T) {
	a := addon.New(addon.Manifest{
		ID: "webhook-tidy", Name: "Webhook tidy", Version: "1.0.0", License: "MIT", Source: "https://example.com/tidy",
		Author: "Example", Description: "Tidies webhooks.",
		Permissions: addon.Permissions{
			Read:    []addon.DataScope{{Kind: "web.site", Fields: []string{"domains"}}, {Kind: "core.webhook"}, {Kind: "core.notification_channel"}},
			Write:   []addon.DataScope{{Kind: "core.webhook", Fields: []string{"url"}, Delete: true}},
			Secrets: true,
		},
	})
	p := addontest.New(t, a)
	ctx := context.Background()
	siteID := p.Put("web.site", addon.Resource{Spec: json.RawMessage(`{"domains":["a.example.com"],"root":"/srv/a"}`), Labels: map[string]string{"env": "prod"}})
	hook := p.Put("core.webhook", addon.Resource{Spec: json.RawMessage(`{"url":"http://hooks.example.com","events":["*"]}`)})
	p.PutSecret(siteID+"/password", "s3cret")
	channel := p.Put("core.notification_channel", addon.Resource{Spec: json.RawMessage(`{"type":"slack"}`)})
	refs := p.PutSecrets(channel, map[string]string{"settings.webhookUrl": "https://hooks.slack.com/services/T0/B0/k3y"})

	sites, err := a.Panel.All(ctx, "web.site", addon.ListOptions{})
	if err != nil || len(sites) != 1 || string(sites[0].Spec) != `{"domains":["a.example.com"]}` || sites[0].Labels != nil {
		t.Fatalf("sites = %+v, %v", sites, err)
	}
	if c, _ := p.Resource(channel); !strings.Contains(string(c.Spec), `"webhookUrl":"`+channel+`/settings.webhook-url.chg_test`) {
		t.Errorf("the channel holds %s", c.Spec)
	}
	if v, err := a.Panel.Secret(ctx, refs["settings.webhookUrl"]); err != nil || v != "https://hooks.slack.com/services/T0/B0/k3y" {
		t.Errorf("secret = %q, %v", v, err)
	}
	// It sees only the domains of sites, so none of the secrets the rest
	// of a site holds.
	if _, err := a.Panel.Secret(ctx, siteID+"/password"); !addon.IsCode(err, "core.not_found") {
		t.Errorf("a secret of a field it may not see answered %v", err)
	}
	if _, err := a.Panel.List(ctx, "mail.mailbox", addon.ListOptions{}); !addon.IsCode(err, "core.forbidden") {
		t.Errorf("reading mailboxes answered %v", err)
	}
	// An update replaces the whole spec, so leaving a field out would take
	// it away, which the add-on may not do to fields it may not write.
	if _, err := a.Panel.Update(ctx, "core.webhook", hook, addon.Update{Spec: map[string]any{"url": "https://hooks.example.com"}}, addon.Change{}); !addon.IsCode(err, "addons.field_denied") {
		t.Errorf("leaving events out answered %v", err)
	}
	if _, err := a.Panel.Update(ctx, "core.webhook", hook, addon.Update{Spec: map[string]any{"url": "https://hooks.example.com", "events": []string{"*"}}}, addon.Change{IdempotencyKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := p.Resource(hook); !strings.Contains(string(r.Spec), "https://") {
		t.Errorf("the update left %s", r.Spec)
	}
	if _, err := a.Panel.Update(ctx, "core.webhook", hook, addon.Update{Spec: map[string]any{"url": "https://hooks.example.com", "events": []string{"web.*"}}}, addon.Change{}); !addon.IsCode(err, "addons.field_denied") {
		t.Errorf("changing events answered %v", err)
	}
	if cs, err := a.Panel.Delete(ctx, "core.webhook", hook, addon.Change{DryRun: true}); err != nil || !cs.DryRun {
		t.Errorf("dry run = %+v, %v", cs, err)
	}
	if _, ok := p.Resource(hook); !ok {
		t.Error("a dry run deleted the webhook")
	}
	if _, err := a.Panel.Action(ctx, "core.webhook", hook, "test", nil, addon.Change{}); !addon.IsCode(err, "core.forbidden") {
		t.Errorf("an action the add-on may not run answered %v", err)
	}
	if got := len(p.Submitted()); got != 2 {
		t.Errorf("the add-on asked for %d changes, want 2", got)
	}
}

func TestManifestProblems(t *testing.T) {
	m := addon.Manifest{
		Format: 1, ID: "x", Name: "X", Version: "1", License: "MIT", Source: "ftp://x", Author: "A", Description: "D",
		APIVersions: []string{"v0"},
		Hooks:       []addon.HookDecl{{Point: "web.site.create.validate", Kind: "validate", Deadline: "20s"}},
		Permissions: addon.Permissions{Read: []addon.DataScope{{Kind: "web.site", Delete: true}}},
		UI:          []addon.UIExtension{{Type: "column", Label: "Grade"}},
		Kinds:       []addon.KindDecl{{Name: "core.thing", Prefix: "thing", Scope: "server", Title: "T", Plural: "things", Description: "D", Schema: map[string]any{}}},
	}
	err := m.Validate()
	if err == nil {
		t.Fatal("the manifest passed")
	}
	for _, want := range []string{"id \"x\"", "version", "source", "apiVersions", "needs validate", "deadline", "can't delete", "column", "system under permissions.hooks", "keeps for itself"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the problems don't mention %q:\n%v", want, err)
		}
	}
}

func TestMatchPoint(t *testing.T) {
	for _, c := range []struct {
		declared, point string
		want            bool
	}{
		{"web.site.*.validate", "web.site.deploy.validate", true},
		{"*.*.create.plan", "mail.mailbox.create.plan", true},
		{"web.site.*.validate", "web.site.deploy.plan", false},
		{"core.boot", "core.boot", true},
		{"web.*.validate", "web.site.create.validate", false},
		{"web.site.re*.validate", "web.site.restart.validate", true},
		{"web.site.re*.validate", "web.site.create.validate", false},
	} {
		if got := addon.MatchPoint(c.declared, c.point); got != c.want {
			t.Errorf("MatchPoint(%q, %q) = %v", c.declared, c.point, got)
		}
	}
}

// A kind's secret fields are string properties of its schema, which the
// add-on reads with the secrets permission, as the panel checks them.
func TestManifestSecretFields(t *testing.T) {
	m := addon.Manifest{
		Format: 1, ID: "chat", Name: "Chat", Version: "1.0.0", License: "MIT", Source: "https://example.com/chat", Author: "A", Description: "D",
		APIVersions: []string{"v1"},
		Permissions: addon.Permissions{Hooks: []string{"system"}, Read: []addon.DataScope{{Kind: "chat.room"}}, Secrets: true},
		Kinds: []addon.KindDecl{{Name: "chat.room", Prefix: "room", Scope: "server", Title: "Room", Plural: "rooms", Description: "D",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"url":    map[string]any{"type": "string"},
				"events": map[string]any{"type": "array"},
				"bot":    map[string]any{"type": "object", "properties": map[string]any{"token": map[string]any{"type": "string"}}},
			}},
			Secrets: []string{"url", "bot.token"}}},
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		secrets []string
		perm    bool
		says    string
	}{
		"without the permission": {[]string{"url"}, false, "reads with secrets under permissions"},
		"not in the schema":      {[]string{"password"}, true, "isn't a property of the schema"},
		"of an array":            {[]string{"events"}, true, "must have type string"},
		"named twice":            {[]string{"url", "url"}, true, "twice"},
		"in capitals":            {[]string{"URL"}, true, "camelCase"},
	} {
		bad := m
		bad.Permissions.Secrets = tc.perm
		bad.Kinds = []addon.KindDecl{m.Kinds[0]}
		bad.Kinds[0].Secrets = tc.secrets
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("secret fields %s: %v", name, err)
		}
	}
}
