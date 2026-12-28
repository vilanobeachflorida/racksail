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
	content := renderThrottle(PlanSpec{}.slowedDown())
	golden(t, "throttle.conf", content)
	if err := system.CheckDropIn(system.AccountSlice("acme"), content, system.UnitRules{}); err != nil {
		t.Errorf("the throttle drop-in doesn't pass the agent's check: %v", err)
	}
	custom := renderThrottle(PlanSpec{OverLimit: OverLimitPolicy{Throttle: ThrottleSettings{CPU: 50, DiskSpeed: 20}}}.slowedDown())
	if !bytes.Contains(custom, []byte("CPUQuota=50%\nIOWeight=20\n")) {
		t.Errorf("throttle = %s", custom)
	}
	// Slowing down never gives an account more than its plan does: the
	// drop-in takes the place of the slice's own limits.
	for _, c := range []struct {
		resources PlanResources
		cpu, disk int
	}{
		{PlanResources{CPU: 10, DiskSpeed: 5}, 10, 5},
		{PlanResources{CPU: 400, DiskSpeed: 500}, defaultThrottleCPU, defaultThrottleIO},
		{PlanResources{}, defaultThrottleCPU, defaultThrottleIO},
	} {
		got := PlanSpec{Resources: c.resources}.slowedDown()
		if got.CPU != c.cpu || got.DiskSpeed != c.disk {
			t.Errorf("slowed down on %+v = %+v, want CPU %d and disk share %d", c.resources, got, c.cpu, c.disk)
		}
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
	page, err := suspensionPage(pkg, c, StateSuspended, "www.acme.example")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "suspended.html", []byte(page))
	if !strings.Contains(page, "Your invoice is overdue.") || !strings.Contains(page, "help@example.com") ||
		!strings.Contains(page, "www.acme.example · Example Hosting") || len(page) > 64<<10 {
		t.Errorf("page = %s", page)
	}
	terminated, err := suspensionPage(pkg, c, StateTerminated, "acme.example")
	if err != nil || !strings.Contains(terminated, "no longer available") {
		t.Errorf("terminated = %s, %v", terminated, err)
	}

	// Each name shows the page that names it, with its own certificate.
	hosts := map[string]edge.TLS{
		"acme.example": {Mode: edge.TLSAuto}, "www.acme.example": {Mode: edge.TLSAuto},
		"shop.acme.example": {Mode: edge.TLSCertificate, Certificate: "shop"},
	}
	routes, err := suspensionRoutes(sub.ID, hosts, []int{62000}, "nas", func(site string) (string, error) { return "page of " + site, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if err := r.Validate(); err != nil {
			t.Error(err)
		}
		// An app without a name has its page at its port of the server.
		if r.Port != 0 {
			if r.Port != 62000 || len(r.Hosts) != 0 || r.Handler.Body != "page of nas:62000" {
				t.Errorf("the route at a port = %+v", r)
			}
			continue
		}
		if len(r.Hosts) != 1 || r.Handler.Body != "page of "+r.Hosts[0] || r.TLS != hosts[r.Hosts[0]] {
			t.Errorf("route %s = %+v", r.ID, r)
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
		"backups":         {func(p *PlanSpec) { p.Backups.Frequency = "monthly" }, "spec.backups.frequency"},
		"action":          {func(p *PlanSpec) { p.OverLimit.Action = "delete" }, "spec.overLimit.action"},
		"action of meter": {func(p *PlanSpec) { p.OverLimit.Meters = map[string]OverLimitAction{MeterDisk: "warn"} }, "spec.overLimit.meters.hosting.disk"},
		"throttle cpu": {func(p *PlanSpec) {
			p.Resources.CPU, p.OverLimit.Throttle.CPU = 10, 25
		}, "spec.overLimit.throttle.cpu"},
		"throttle disk": {func(p *PlanSpec) {
			p.Resources.DiskSpeed, p.OverLimit.Throttle.DiskSpeed = 5, 10
		}, "spec.overLimit.throttle.diskSpeed"},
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
	for v, want := range map[int64]string{0: "0 B", 1023: "1,023 B", 1024: "1 KiB", 1536: "1.5 KiB", 5 * gib: "5 GiB", 5*gib + gib/4: "5.3 GiB"} {
		if got := formatBytes(v); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", v, got, want)
		}
	}
	// Amounts are written as the language of the email around them writes
	// numbers.
	for _, c := range []struct {
		v    int64
		unit capabilities.UsageUnit
		in   i18n.Locale
		want string
	}{
		{12, capabilities.UsagePerHour, i18n.English, "12/h"},
		{1536, capabilities.UsageBytes, "de", "1,5 KiB"},
		{12345, capabilities.UsageCount, "de", "12.345"},
		{12345, capabilities.UsageCount, i18n.English, "12,345"},
		{3 * gib / 2, capabilities.UsageBytesPerMonth, "fr", "1,5 GiB"},
		{2500, capabilities.UsagePerHour, "fr", "2\u202f500/h"},
	} {
		if got := formatAmountIn(c.v, c.unit, c.in); got != c.want {
			t.Errorf("formatAmountIn(%d, %s, %s) = %q, want %q", c.v, c.unit, c.in, got, c.want)
		}
	}
	// A language whose emails are in English, as no translation has them,
	// gets English numbers with the English words.
	if got := formatAmount(1536, capabilities.UsageBytes, "de"); got != "1.5 KiB" {
		t.Errorf("an amount in an English email to a German customer = %q", got)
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

// What allocations and plans refuse is in the messages' own words rather
// than English put into them, so every language words it its own way.
func TestRefusalsWordThemselves(t *testing.T) {
	r := &store.Object[ResellerSpec, ResellerStatus]{Spec: ResellerSpec{Name: "Brightweb",
		Allocation: Allocation{Resources: PlanResources{CPU: 200, Memory: 2 * gib, Processes: 100}}}}
	for _, tt := range []struct {
		limits account.AccountLimits
		want   string
	}{
		{account.AccountLimits{}, "Brightweb may sell up to 200% of a CPU, and this asks for no limit."},
		{account.AccountLimits{CPU: 300}, "Brightweb may sell up to 200% of a CPU, and this asks for 300% of a CPU."},
		{account.AccountLimits{CPU: 100, MemoryMax: 4 * gib}, "Brightweb may sell up to 2 GiB of memory, and this asks for 4 GiB."},
		{account.AccountLimits{CPU: 100, MemoryMax: 2*gib + gib/2}, "Brightweb may sell up to 2 GiB of memory, and this asks for 2.5 GiB."},
		{account.AccountLimits{CPU: 100, MemoryMax: gib, Tasks: 500}, "Brightweb may sell up to 100 processes, and this asks for 500 processes."},
	} {
		err := checkLimitsAllocation(r, tt.limits)
		if e := i18n.From(err); err == nil || e.Message != tt.want || e.Params["what"] == nil {
			t.Errorf("limits %+v: %v", tt.limits, err)
		}
	}
	if err := checkLimitsAllocation(r, account.AccountLimits{CPU: 100, MemoryMax: gib, Tasks: 50}); err != nil {
		t.Errorf("limits within the allocation: %v", err)
	}
	// A size is a number and its unit's symbol, which every language
	// writes as its own, rather than English text.
	if e := i18n.From(checkLimitsAllocation(r, account.AccountLimits{CPU: 100, MemoryMax: 2*gib + gib/2})); e.Params["limit"] != 2.0 ||
		e.Params["limitSymbol"] != "GiB" || e.Params["asked"] != 2.5 || e.Params["askedSymbol"] != "GiB" {
		t.Errorf("params of memory past the allocation = %v", e.Params)
	}
	if e := i18n.From(checkLimitsAllocation(r, account.AccountLimits{CPU: 100})); e.Params["asked"] != "none" {
		t.Errorf("params of memory without a limit = %v", e.Params)
	}
	full := ErrAllocation.New("reseller", "Brightweb", "what", "accounts", "limit", 1, "total", 2)
	if full.Message != "Brightweb may have up to 1 account across its customers, and this would make it 2." {
		t.Errorf("allocation full = %q", full.Message)
	}
	// A meter is named by the message, and its amounts are numbers it
	// writes in the meter's unit; a meter the panel doesn't know is named
	// as its module calls it.
	for _, tt := range []struct {
		meter        string
		limit, total int64
		want         string
	}{
		{MeterSites, 50, 51, "Brightweb may have up to 50 of sites across its customers, and this would make it 51."},
		{MeterAssistant, 1_000_000, 1_250_000, "Brightweb may have up to 1,000,000 of assistant budget across its customers, and this would make it 1,250,000."},
		{MeterDisk, 100 * gib, 150 * gib, "Brightweb may have up to 100 GiB of disk space across its customers, and this would make it 150 GiB."},
		{MeterBandwidth, 3 * gib / 2, 2048 * gib, "Brightweb may have up to 1.5 GiB of bandwidth across its customers, and this would make it 2 TiB."},
		{MeterMailSent, 500, 1200, "Brightweb may have up to 500/h of sending rate across its customers, and this would make it 1,200/h."},
		{"shop.orders", 10, 12, "Brightweb may have up to 10 of shop.orders across its customers, and this would make it 12."},
	} {
		if got := ErrAllocation.New(allocationParams("Brightweb", tt.meter, tt.limit, tt.total)...).Message; got != tt.want {
			t.Errorf("%s: %q", tt.meter, got)
		}
	}
	if e := ErrAllocation.New(allocationParams("Brightweb", MeterMailStorage, 3*gib/2, 2*gib)...); e.Params["meter"] != "mail_storage" ||
		e.Params["unit"] != "bytes" || e.Params["limit"] != 1.5 || e.Params["limitSymbol"] != "GiB" || e.Params["total"] != 2.0 {
		t.Errorf("params of a meter past the allocation = %v", e.Params)
	}
	// A plan's limit past the allocation, or none where it caps one.
	ctx := context.Background()
	st := store.NewMemory(store.Kinds())
	seller := Reseller.New(store.ServerScope(), ResellerSpec{Name: "Brightweb",
		Allocation: Allocation{Limits: map[string]int64{MeterDisk: 10 * gib, MeterMailSent: 100, MeterSites: 10}}})
	seller.ID = store.NewID(Reseller.Info().Prefix)
	seller.Scope = store.ResellerScope(seller.ID)
	res, err := Reseller.Encode(seller)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, res) }); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		meter   string
		limit   int64
		limited bool
		want    string
	}{
		{MeterDisk, 20 * gib, true, "Brightweb may sell up to 10 GiB of disk space, and this asks for 20 GiB."},
		{MeterMailSent, 0, false, "Brightweb may sell up to 100/h of sending rate, and this asks for no limit."},
		{MeterSites, 12, true, "Brightweb may sell up to 10 of sites, and this asks for 12."},
	} {
		spec := PlanSpec{Limits: map[string]int64{MeterDisk: 10 * gib, MeterMailSent: 100, MeterSites: 10}}
		if tt.limited {
			spec.Limits[tt.meter] = tt.limit
		} else {
			delete(spec.Limits, tt.meter)
		}
		err := checkPlanAllocation(ctx, st, seller.ID, spec)
		if got := fieldMessage(err, "spec.limits."+tt.meter, ErrOutsideAllocation); got != tt.want {
			t.Errorf("%s: %v", tt.meter, err)
		}
	}
	for _, tt := range []struct{ state, action, want string }{
		{"active", ActionUnsuspendAccount, "The account is active, so it can't be unsuspended."},
		{"active", ActionReinstateAccount, "The account is active, so it can't be reinstated."},
		{"suspended", ActionSuspendAccount, "The account is suspended, so it can't be suspended."},
		{"terminated", ActionTerminateAccount, "The account is terminated, so it can't be terminated."},
		{"throttled", ActionThrottleAccount, "The account is slowed down, so it can't be slowed down."},
		{"full_speed", ActionUnthrottle, "The account is at full speed, so it can't be sped up again."},
	} {
		if got := ErrWrongState.New("state", tt.state, "action", tt.action).Message; got != tt.want {
			t.Errorf("%s, %s: %q", tt.state, tt.action, got)
		}
	}
	if got := ErrAccountReadOnly.New("account", "Acme", "state", "terminated").Message; got != "The account Acme is terminated, so only its reseller or the server's admins can change it." {
		t.Errorf("a terminated account = %q", got)
	}
	if got := ErrLimitReached.New("limit", 5, "what", "Mailboxes", "meter", meterKey(MeterMailboxes), "count", 5).Message; got != "The account's plan allows 5 of mailboxes, and it has 5. Choose a bigger plan or remove one first." {
		t.Errorf("a limit reached = %q", got)
	}
	if got := ErrLimitReached.New("limit", 1, "what", "Mailing lists", "meter", meterKey("lists.lists"), "count", 1).Message; got != "The account's plan allows 1 of Mailing lists, and it has 1. Choose a bigger plan or remove one first." {
		t.Errorf("a limit of a meter the panel doesn't know = %q", got)
	}
	// Each meter the panel knows is named in the catalog's words.
	for _, m := range knownMeters {
		got := i18n.FormatIn(i18n.English, meterSelect("title"), map[string]any{"meter": meterKey(m.Name), "title": m.Title})
		if want := words("en", "hosting.meter."+m.Name, nil); got != want {
			t.Errorf("%s is named %q, and the catalog calls it %q", m.Name, got, want)
		}
	}
	for reason, want := range map[string]string{
		"missing":       "there is no such plan",
		"deleting":      "it is being deleted",
		"reseller_plan": "it is a reseller's plan, and the account is the server's own customer",
		"not_sold":      "the account's reseller doesn't sell it",
		"retired":       "it is retired",
	} {
		if got := ErrPlanNotOffered.New("plan", "Gold", "reason", reason).Message; got != "Gold isn't a plan this account can be on: "+want+"." {
			t.Errorf("%s: %q", reason, got)
		}
	}
}
