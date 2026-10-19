package hosting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// The drop-in that slows an account down holds the throttle the plan sets,
// and the defaults when it sets none, and passes the agent's check of
// drop-ins.
func TestThrottleGolden(t *testing.T) {
	content := renderThrottle(OverLimitPolicy{}.throttle())
	golden(t, "throttle.conf", content)
	if err := system.CheckDropIn(system.AccountSlice("acme"), content, system.UnitRules{}); err != nil {
		t.Errorf("the throttle drop-in doesn't pass the agent's check: %v", err)
	}
	custom := renderThrottle(OverLimitPolicy{Throttle: ThrottleSettings{CPU: 50, DiskSpeed: 20}}.throttle())
	if !bytes.Contains(custom, []byte("CPUQuota=50%\nIOWeight=20\n")) {
		t.Errorf("throttle = %s", custom)
	}
}

// The suspension page and the routes that show it, as the edge serves them.
func TestSuspensionGolden(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory(store.Kinds())
	sub := &store.Object[CustomerSpec, CustomerStatus]{
		Meta: store.Meta{ID: "cust_01k6aaaaaaaaaaaaaaaaaaaaaa", Kind: Customer.Name(), Scope: store.AccountScope("acct_01k6aaaaaaaaaaaaaaaaaaaaaa")},
		Spec: CustomerSpec{State: StateSuspended, Suspension: &Suspension{Reason: ReasonBilling, Message: "Your invoice is overdue."}},
	}
	c := &addressee{sub: sub, seller: store.ServerScope(), brand: "Example Hosting", support: "help@example.com"}
	pkg := New().sellerTheme(ctx, st, c.seller)
	page, err := suspensionPage(pkg, c, StateSuspended)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "suspended.html", []byte(page))
	if !strings.Contains(page, "Your invoice is overdue.") || !strings.Contains(page, "help@example.com") || len(page) > 64<<10 {
		t.Errorf("page = %s", page)
	}
	terminated, err := suspensionPage(pkg, c, StateTerminated)
	if err != nil || !strings.Contains(terminated, "no longer available") {
		t.Errorf("terminated = %s, %v", terminated, err)
	}

	hosts := map[string]edge.TLS{
		"acme.example": {Mode: edge.TLSAuto}, "www.acme.example": {Mode: edge.TLSAuto},
		"shop.acme.example": {Mode: edge.TLSCertificate, Certificate: "shop"},
	}
	routes := suspensionRoutes(sub.ID, hosts, "page")
	for _, r := range routes {
		if err := r.Validate(); err != nil {
			t.Error(err)
		}
	}
	raw, err := json.MarshalIndent(routes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "routes.json", append(raw, '\n'))
}

// A plan's own checks.
func TestPlanFields(t *testing.T) {
	good := PlanSpec{
		Name: "Pro", Code: "pro", Resources: PlanResources{Memory: gib, Processes: 32},
		Limits: map[string]int64{MeterDisk: gib, "web.sites": 0}, Features: []string{"always-on", "acme.extra"},
		OverLimit: OverLimitPolicy{Action: ActionSuspend, Meters: map[string]OverLimitAction{MeterBandwidth: ActionThrottle}},
	}
	if fields := planFields(good, "spec."); len(fields) != 0 {
		t.Errorf("a good plan: %v", fields)
	}
	for name, bad := range map[string]struct {
		mut  func(*PlanSpec)
		path string
	}{
		"code":            {func(p *PlanSpec) { p.Code = "Pro Plan" }, "spec.code"},
		"memory":          {func(p *PlanSpec) { p.Resources.Memory = 1 << 20 }, "spec.resources.memory"},
		"processes":       {func(p *PlanSpec) { p.Resources.Processes = 4 }, "spec.resources.processes"},
		"meter name":      {func(p *PlanSpec) { p.Limits = map[string]int64{"sites": 1} }, "spec.limits.sites"},
		"negative":        {func(p *PlanSpec) { p.Limits = map[string]int64{MeterDisk: -1} }, "spec.limits.hosting.disk"},
		"feature":         {func(p *PlanSpec) { p.Features = []string{"Always On"} }, "spec.features[0]"},
		"twice":           {func(p *PlanSpec) { p.Features = []string{"ssh", "ssh"} }, "spec.features[1]"},
		"isolation":       {func(p *PlanSpec) { p.Isolation = "jail" }, "spec.isolation"},
		"backups":         {func(p *PlanSpec) { p.Backups.Frequency = "hourly" }, "spec.backups.frequency"},
		"action":          {func(p *PlanSpec) { p.OverLimit.Action = "delete" }, "spec.overLimit.action"},
		"action of meter": {func(p *PlanSpec) { p.OverLimit.Meters = map[string]OverLimitAction{MeterDisk: "warn"} }, "spec.overLimit.meters.hosting.disk"},
	} {
		p := good
		p.Resources, p.Limits, p.OverLimit = good.Resources, map[string]int64{}, good.OverLimit
		bad.mut(&p)
		fields := planFields(p, "spec.")
		if !slices.ContainsFunc(fields, func(f i18n.FieldError) bool { return f.Path == bad.path }) {
			t.Errorf("%s: %v", name, fields)
		}
	}
}

// What an account on a plan gets, and what happens over its limits.
func TestPlanDefaults(t *testing.T) {
	l := PlanResources{CPU: 150, Memory: 2 * gib, Processes: 128, DiskSpeed: 50}.AccountLimits()
	if l.MemoryMax != 2*gib || l.MemoryHigh != 2*gib/10*9 || l.CPU != 150 || l.Tasks != 128 || l.IOWeight != 50 {
		t.Errorf("limits = %+v", l)
	}
	if (PlanResources{}).AccountLimits() != (account.AccountLimits{}) {
		t.Error("a plan without resources limits nothing")
	}
	p := OverLimitPolicy{Meters: map[string]OverLimitAction{MeterBandwidth: ActionSuspend}}
	if p.warnPercent() != 80 || p.actionFor(MeterDisk) != ActionNotify || p.actionFor(MeterBandwidth) != ActionSuspend {
		t.Errorf("policy = %d %s %s", p.warnPercent(), p.actionFor(MeterDisk), p.actionFor(MeterBandwidth))
	}
	sub := CustomerSpec{Overrides: map[string]int64{MeterSites: 10}}
	if got := sub.Limits(PlanSpec{Limits: map[string]int64{MeterSites: 2, MeterDisk: gib}}); got[MeterSites] != 10 || got[MeterDisk] != gib {
		t.Errorf("limits with overrides = %v", got)
	}
}

func TestLevels(t *testing.T) {
	for _, c := range []struct {
		value, limit int64
		level        Level
		percent      int
	}{
		{0, 10, LevelOK, 0},
		{7, 10, LevelOK, 70},
		{8, 10, LevelWarning, 80},
		{10, 10, LevelWarning, 100},
		{11, 10, LevelOver, 110},
		{0, 0, LevelOK, 0},
		{1, 0, LevelOver, 100},
	} {
		level, percent := levelOf(c.value, c.limit, 80)
		if level != c.level || percent != c.percent {
			t.Errorf("levelOf(%d, %d) = %s %d", c.value, c.limit, level, percent)
		}
	}
}

// A plan travels through archives and migrations as an item, and comes
// back as it was.
func TestPlanItems(t *testing.T) {
	p := PlanSpec{
		Name: "Business", Code: "business", Resources: PlanResources{CPU: 200, CPUWeight: 150, Memory: 2 * gib, Processes: 256, DiskSpeed: 200},
		Limits: map[string]int64{MeterDisk: 50 * gib, MeterSites: 10}, Shell: true, DedicatedIP: true, Isolation: IsolationContainer,
		Features: []string{"staging"},
	}
	it := planItem(p, "cust_01k6aaaaaaaaaaaaaaaaaaaaaa")
	if err := it.Validate(); err != nil {
		t.Fatal(err)
	}
	back := planFromItem(*it.Plan, "business")
	if back.Resources != p.Resources || !back.Shell || !back.DedicatedIP || back.Isolation != IsolationContainer ||
		back.Limits[MeterDisk] != 50*gib || !slices.Equal(back.Features, []string{"staging"}) {
		t.Errorf("plan back from its item = %+v", back)
	}
	// What another panel calls a package comes in with a code of its own.
	taken := map[string]bool{"gold": true}
	if got := codeFor("Gold!", taken); got != "gold-2" {
		t.Errorf("code = %q", got)
	}
	if got := codeFor("   ", nil); got != "plan" {
		t.Errorf("code = %q", got)
	}
}

func TestPlaceholders(t *testing.T) {
	vars := EmailVars[TemplateWelcome]
	for msg, want := range map[string]string{
		"Welcome to {brand}, {name}":   "",
		"{account, select, other {x}}": "",
		"Hello {nobody}":               "unknown variable nobody",
		"Hello {name":                  "a { is never closed",
		"Hello name}":                  "a } closes no brace",
		"{}":                           "braces hold a variable's name, such as {account}",
		"You have {plan, plural, one {# plan} other {#}}.": "",
	} {
		err := checkPlaceholders(msg, vars)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", msg, err)
		case want != "" && (err == nil || err.Error() != want):
			t.Errorf("%q: %v, want %q", msg, err, want)
		}
	}
}

func TestMeterSet(t *testing.T) {
	s := newMeterSet([]capabilities.UsageMeter{
		{Name: "mail.storage", Title: "Mail space", Unit: capabilities.UsageBytes},
		{Name: "acme.widgets", Title: "Widgets", Unit: capabilities.UsageCount, Kind: "acme.widget"},
		{Name: "broken", Title: "Broken", Unit: capabilities.UsageCount},
	})
	list := s.list()
	if list[0].Name != MeterDisk || s.title("mail.storage") != "Mail space" || s.title("nope.nope") != "nope.nope" {
		t.Errorf("meters = %+v", list)
	}
	if list[len(list)-1].Name != "acme.widgets" || slices.ContainsFunc(list, func(m capabilities.UsageMeter) bool { return m.Name == "broken" }) {
		t.Errorf("meters end with %+v", list[len(list)-1])
	}
	if got := s.kindMeters("acme.widget"); !slices.Equal(got, []string{"acme.widgets"}) {
		t.Errorf("kind meters = %v", got)
	}
	for _, m := range knownMeters {
		if err := m.Validate(); err != nil {
			t.Error(err)
		}
	}
}

func TestFormatting(t *testing.T) {
	for v, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1 KiB", 1536: "1.5 KiB", 5 * gib: "5 GiB"} {
		if got := formatBytes(v); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", v, got, want)
		}
	}
	if got := formatAmount(12, capabilities.UsagePerHour, "en"); got != "12/h" {
		t.Errorf("per hour = %q", got)
	}
}

// Whose plans an actor sells.
func TestResellerOf(t *testing.T) {
	r := store.NewID("rsl")
	for _, c := range []struct {
		grants []auth.Grant
		want   store.ID
	}{
		{[]auth.Grant{{Role: auth.RoleReseller, Scope: store.ResellerScope(r)}}, r},
		{[]auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}, ""},
		{[]auth.Grant{{Role: auth.RoleReseller, Scope: store.ResellerScope(r)}, {Role: auth.RoleReseller, Scope: store.ResellerScope(store.NewID("rsl"))}}, ""},
		{nil, ""},
	} {
		if got := resellerOf(&auth.Actor{Grants: c.grants}); got != c.want {
			t.Errorf("resellerOf(%+v) = %q", c.grants, got)
		}
	}
}

// What a change of a customer does to the account, for its emails and
// billing systems.
func TestTransitions(t *testing.T) {
	spec := func(s CustomerSpec) json.RawMessage { raw, _ := json.Marshal(s); return raw }
	plan, other := store.NewID("plan"), store.NewID("plan")
	active := CustomerSpec{Plan: plan}
	suspended := CustomerSpec{Plan: plan, State: StateSuspended, Suspension: &Suspension{Reason: ReasonBilling}}
	terminated := CustomerSpec{Plan: plan, State: StateTerminated, Termination: &Termination{RetentionDays: 3}}
	throttled := CustomerSpec{Plan: plan, Throttle: &Throttle{}}
	moved := CustomerSpec{Plan: other}
	for name, c := range map[string]struct {
		ch   changeset.ResourceChange
		want []string
	}{
		"created":     {changeset.ResourceChange{Op: changeset.OpCreate, After: spec(active)}, []string{"hosting.customer.created"}},
		"suspended":   {changeset.ResourceChange{Op: changeset.OpAction, Before: spec(active), After: spec(suspended)}, []string{"hosting.customer.suspended"}},
		"unsuspended": {changeset.ResourceChange{Op: changeset.OpAction, Before: spec(suspended), After: spec(active)}, []string{"hosting.customer.unsuspended"}},
		"terminated":  {changeset.ResourceChange{Op: changeset.OpAction, Before: spec(suspended), After: spec(terminated)}, []string{"hosting.customer.terminated"}},
		"reinstated":  {changeset.ResourceChange{Op: changeset.OpAction, Before: spec(terminated), After: spec(active)}, []string{"hosting.customer.reinstated"}},
		"throttled":   {changeset.ResourceChange{Op: changeset.OpAction, Before: spec(active), After: spec(throttled)}, []string{"hosting.customer.throttled"}},
		"unthrottled": {changeset.ResourceChange{Op: changeset.OpAction, Before: spec(throttled), After: spec(active)}, []string{"hosting.customer.unthrottled"}},
		"moved":       {changeset.ResourceChange{Op: changeset.OpUpdate, Before: spec(active), After: spec(moved)}, []string{"hosting.customer.plan_changed"}},
		"deleted":     {changeset.ResourceChange{Op: changeset.OpDelete, Before: spec(active)}, []string{"hosting.customer.deleted"}},
		"nothing":     {changeset.ResourceChange{Op: changeset.OpUpdate, Before: spec(active), After: spec(active)}, nil},
	} {
		var got []string
		for _, tr := range transitions(c.ch) {
			got = append(got, tr.event)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// AccountQuota gives a new account's empty home a subvolume of its own with
// the quota, leaves one with files to the usage checks, and changes
// nothing the second time.
func TestAccountQuota(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	c := agent.NewLocal(m.Backend(), nil)
	call := func(slug string, limit int64, check bool) AccountQuotaResult {
		t.Helper()
		res, err := AccountQuota.Call(ctx, c, AccountQuotaInput{Slug: slug, LimitBytes: limit}, agent.CallOptions{Check: check})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := call("acme", gib, false); res.Changed || res.Note != noteNoFiles {
		t.Errorf("an account without files = %+v", res)
	}
	for _, slug := range []string{"acme", "older"} {
		if err := m.Backend().Users.CreateGroup(ctx, system.Group{Name: slug, GID: 20000 + len(slug)}); err != nil {
			t.Fatal(err)
		}
		if err := m.Backend().Users.CreateUser(ctx, system.User{Name: slug, UID: 20000 + len(slug), GID: 20000 + len(slug), Home: system.AccountDir(slug)}); err != nil {
			t.Fatal(err)
		}
		if err := m.Backend().Files.Mkdir(ctx, system.AccountDir(slug), 0o750, system.Owner{User: slug, Group: slug}); err != nil {
			t.Fatal(err)
		}
	}
	if res := call("acme", gib, true); !res.Changed || !res.Enforced {
		t.Errorf("check = %+v", res)
	}
	if subs, _ := m.Backend().Btrfs.Subvolumes(ctx, system.AccountsDir); slices.ContainsFunc(subs, func(s system.Subvolume) bool { return s.Path == system.AccountDir("acme") }) {
		t.Error("check mode made a subvolume")
	}
	if res := call("acme", gib, false); !res.Changed || !res.Enforced {
		t.Errorf("quota = %+v", res)
	}
	info, err := m.Backend().Files.Stat(ctx, system.AccountDir("acme"))
	if err != nil || info.Owner != "acme" || info.Perm() != 0o750 {
		t.Errorf("the account's home after it became a subvolume = %+v, %v", info, err)
	}
	if q, err := m.Backend().Btrfs.Quota(ctx, system.AccountDir("acme")); err != nil || q.LimitBytes != gib {
		t.Errorf("quota = %+v, %v", q, err)
	}
	if res := call("acme", gib, false); res.Changed || !res.Enforced {
		t.Errorf("the same quota again = %+v", res)
	}
	if res := call("acme", 0, false); !res.Changed || res.Enforced {
		t.Errorf("removing the quota = %+v", res)
	}
	// An account with files of its own already.
	if err := m.Backend().Files.WriteFile(ctx, system.AccountDir("older")+"/index.html", []byte("<p>hi</p>"), 0o640, system.Owner{User: "older", Group: "older"}); err != nil {
		t.Fatal(err)
	}
	if res := call("older", gib, false); res.Changed || res.Enforced || res.Note != noteNotOwnSubvo {
		t.Errorf("an account with files = %+v", res)
	}
	if _, err := AccountQuota.Call(ctx, c, AccountQuotaInput{Slug: "../etc", LimitBytes: 1}, agent.CallOptions{}); !errors.Is(err, agent.ErrInvalidInput) {
		t.Errorf("a slug that isn't one: %v", err)
	}
}

// MeasureAccount reports what an account's files and slice use.
func TestMeasureAccount(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	c := agent.NewLocal(m.Backend(), nil)
	for _, dir := range []string{"", "/sites", "/sites/www"} {
		if err := m.Backend().Files.Mkdir(ctx, system.AccountDir("acme")+dir, 0o750, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for name, size := range map[string]int{"sites/www/index.html": 100, "sites/www/big.bin": 4000, "notes.txt": 20} {
		if err := m.Backend().Files.WriteFile(ctx, system.AccountDir("acme")+"/"+name, bytes.Repeat([]byte("x"), size), 0o640, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := MeasureAccount.Call(ctx, c, MeasureAccountInput{Slug: "acme"}, agent.CallOptions{})
	if err != nil || got.DiskBytes != 4120 || got.Subvolume || got.Partial || got.At.IsZero() || time.Since(got.At) > time.Minute {
		t.Errorf("measurement = %+v, %v", got, err)
	}
	if got, err := MeasureAccount.Call(ctx, c, MeasureAccountInput{Slug: "nobody"}, agent.CallOptions{}); err != nil || got.DiskBytes != 0 {
		t.Errorf("an account without files = %+v, %v", got, err)
	}
}

// Domains are counted as registered domains, leaving out addresses and the
// temporary names under the server's own name.
func TestRegisteredDomains(t *testing.T) {
	names := []string{
		"example.com", "www.example.com", "Shop.Example.com.", "*.example.com",
		"example.co.uk", "blog.example.co.uk", "other.example",
		"blog-acme.server.example.net", "server.example.net", "site-1-2-3-4.203-0-113-10.sslip.io", "app.localhost",
		"203.0.113.10", "2001:db8::1", edge.CatchAll, "localhost", "",
	}
	got := registeredDomains(names, "server.example.net.")
	if want := []string{"example.co.uk", "example.com", "other.example"}; !slices.Equal(got, want) {
		t.Errorf("domains = %v, want %v", got, want)
	}
	// A server without a name of its own has none to leave out.
	if got := registeredDomains([]string{"blog.server"}, "server"); !slices.Equal(got, []string{"blog.server"}) {
		t.Errorf("domains = %v", got)
	}
}
