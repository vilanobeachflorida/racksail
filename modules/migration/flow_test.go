package migration

import (
	"context"
	"io/fs"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// importer stands in for a module's part of the portable account archive:
// it takes items of its types, makes nothing of its own, and puts a mark
// beside each piece of data it is given, so the test sees the load run.
type importer struct {
	types []capabilities.ItemType
	mu    sync.Mutex
	got   []capabilities.ArchiveImport
}

func (f *importer) Kinds() []string                { return nil }
func (f *importer) Types() []capabilities.ItemType { return f.types }
func (f *importer) Export(context.Context, store.Reader, *store.Resource, string) (capabilities.ArchiveExport, error) {
	return capabilities.ArchiveExport{}, nil
}

func (f *importer) Import(_ context.Context, _ store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	f.mu.Lock()
	f.got = append(f.got, req)
	f.mu.Unlock()
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	mine := map[string]bool{}
	for _, it := range req.Items {
		plan.IDs[it.Key] = store.NewID("item")
		mine[it.Key] = true
	}
	for _, d := range req.Data {
		if mine[d.Item] {
			plan.Steps = append(plan.Steps, agent.WriteFile.Titled("Import "+d.Item, agent.WriteFileInput{Path: d.Path + ".loaded", Content: []byte(d.Item), Mode: 0o600}))
		}
	}
	return plan, nil
}

func (f *importer) imports() []capabilities.ArchiveImport {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

type flow struct {
	*modulestest.Env
	m     *Module
	src   *remotetest.Source
	web   *importer
	mail  *importer
	table *edge.Table
}

func newFlow(t *testing.T, addr string) *flow {
	return newFlowOf(t, addr, fixtures.CWP(), cwp.Queries)
}

func newFlowOf(t *testing.T, addr string, fixture fs.FS, queries map[string]string) *flow {
	t.Helper()
	web := &importer{types: []capabilities.ItemType{capabilities.ItemSite, capabilities.ItemCronJob}}
	dbs := &importer{types: []capabilities.ItemType{capabilities.ItemDatabase, capabilities.ItemDatabaseUser}}
	mail := &importer{types: []capabilities.ItemType{capabilities.ItemMailDomain, capabilities.ItemMailbox, capabilities.ItemMailAlias, capabilities.ItemAutoresponder}}
	plans := &importer{types: []capabilities.ItemType{capabilities.ItemPlan}}
	m := New()
	e := modulestest.New(t, modulestest.Options{
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			return []reconcile.Reconciler{account.Reconciler(svc.Kinds)}
		},
	},
		modulestest.StandIn("web", capabilities.Archive.Provide(web)),
		modulestest.StandIn("databases", capabilities.Archive.Provide(dbs)),
		modulestest.StandIn("mail", capabilities.Archive.Provide(mail)),
		modulestest.StandIn("hosting", capabilities.Archive.Provide(plans)),
		modulestest.StandIn("dns"), modulestest.StandIn("files"), modulestest.StandIn("storage"),
		modulestest.StandIn("shares"), modulestest.StandIn("containers"), modulestest.StandIn("vms"),
		m,
	)
	table := edge.NewTable()
	e.Services.Edge = table
	for _, id := range []string{"web", "databases", "mail", "hosting", ID} {
		e.TurnOn(t, id)
	}
	src := remotetest.Serve(t, addr, fixture, queries)
	return &flow{Env: e, m: m, src: src, web: web, mail: mail, table: table}
}

// create makes a migration from the simulated CWP server, signing in as
// root with its password.
func (f *flow) create(t *testing.T, cutover CutoverSettings) store.ID {
	t.Helper()
	_, keys, err := remote.LookupHostKeys(context.Background(), f.Agent, f.src.Addr.String(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Fingerprint != f.src.Fingerprint {
		t.Fatalf("host keys = %+v", keys)
	}
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Old CWP", Source: cwp.Name, Cutover: cutover,
		Settings: source.Settings{SSH: &source.SSHSettings{Host: f.src.Addr.String(), User: "root", HostKey: keys[0].Fingerprint}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.ssh.password": f.src.Info.Passwords["root"]},
	}}})
	return id
}

func (f *flow) act(t *testing.T, id store.ID, action string, input any) {
	t.Helper()
	ch := changeset.Change{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: action}
	if input != nil {
		ch.Input = modulestest.JSON(t, input)
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{ch}})
	f.Settle(t)
	if mig := f.get(t, id); mig.Status.Failed != "" {
		t.Fatalf("%s failed: %s", action, mig.Status.Failed)
	}
}

func (f *flow) get(t *testing.T, id store.ID) *store.Object[MigrationSpec, MigrationStatus] {
	t.Helper()
	mig, err := Migration.Get(context.Background(), f.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return mig
}

func (f *flow) exists(t *testing.T, p string) bool {
	t.Helper()
	_, err := f.Machine.Backend().Files.Stat(context.Background(), p)
	return err == nil
}

// import imports every chosen account, as the import operation does.
func (f *flow) importAll(t *testing.T, id store.ID, names ...string) *changeset.ChangeSet {
	t.Helper()
	ctx := context.Background()
	plan, err := f.m.buildImport(ctx, f.get(t, id), names)
	if err != nil {
		t.Fatal(err)
	}
	plan.req.Actor = f.Admin
	cs := f.MustApply(t, plan.req)
	if err := f.m.recordImport(ctx, f.get(t, id), cs, plan.record, f.Admin); err != nil {
		t.Fatal(err)
	}
	f.Settle(t)
	return cs
}

// A migration from a CWP server, from its scan to its rollback, on the
// simulated server, with the modules that import standing in.
func TestMigrationFromCWP(t *testing.T) {
	f := newFlow(t, "192.0.2.101")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{UpdateSource: true, TTL: 120})
	staging := remote.StagingDir(id)
	if !f.exists(t, staging) {
		t.Fatal("the migration has no staging directory")
	}

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if mig.Status.Stage != StageScanned || mig.Status.Inventory == nil || len(mig.Status.Inventory.Accounts) != 3 {
		t.Fatalf("after the scan: %+v", mig.Status)
	}
	plan := mig.Status.Plan
	if plan == nil || plan.Blocked || len(plan.Accounts) != 3 || plan.Accounts[2].Slug != "olduser" {
		t.Fatalf("plan = %+v", plan)
	}
	if !slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return w.Code == "no_importer" && w.Params["type"] == "dns_zone" }) {
		t.Errorf("the plan doesn't say nothing imports zones: %+v", plan.Warnings)
	}
	if rep := mig.Status.Htaccess["site:shop.example.com"]; !rep.Apache {
		t.Errorf("shop's .htaccess = %+v", rep)
	}

	// Old_User stays behind.
	mig.Spec.Selection.Accounts = []AccountChoice{{Source: "Old_User", Skip: true}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	if p := f.get(t, id).Status.Plan; !p.Accounts[2].Skip {
		t.Fatalf("Old_User isn't skipped: %+v", p.Accounts)
	}

	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if mig.Status.Stage != StageSynced {
		t.Fatalf("after the copy: %s, transfers %+v", mig.Status.Stage, mig.Status.Transfers)
	}
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" {
			t.Errorf("%s %s: %s", tr.Item, tr.Data, tr.Error)
		}
	}
	site := stagedPath(t, mig, "site:example.com", "files")
	if !f.exists(t, site+"/index.php") || !f.exists(t, site+"/.htaccess") || f.exists(t, site+"/shop") {
		t.Errorf("example.com's files weren't copied as they should be into %s", site)
	}
	if !f.exists(t, stagedPath(t, mig, "database:acme_wp", "dump")) || !f.exists(t, stagedPath(t, mig, "mailbox:jo@example.com", "mail")+"/.Sent/cur") {
		t.Error("a dump or a mailbox wasn't copied")
	}
	if secrets := f.m.sourceSecrets(ctx, id); !slices.ContainsFunc(secrets, func(s capabilities.ArchiveSecret) bool {
		return s.Item == "mailbox:jo@example.com" && strings.HasPrefix(s.Value, "{SHA512-CRYPT}")
	}) {
		t.Errorf("the source's secrets = %+v", secrets)
	}

	cs := f.importAll(t, id)
	mig = f.get(t, id)
	if mig.Status.Stage != StageImported || len(mig.Status.Imports) != 1 || mig.Status.Imports[0].State != "loaded" {
		t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
	}
	rec := mig.Status.Imports[0]
	if len(rec.Accounts) != 2 || rec.Resources["site:example.com"] == "" {
		t.Fatalf("the import made %+v", rec)
	}
	acct, err := account.Kind.Get(ctx, f.Store, rec.Accounts["acme"])
	if err != nil || acct.Spec.Slug != "acme" {
		t.Fatalf("acme's account: %v %+v", err, acct)
	}
	if !f.exists(t, site+".loaded") {
		t.Error("the load didn't put the site's files in place")
	}
	var mailReq *capabilities.ArchiveImport
	for _, req := range f.mail.imports() {
		if req.Scope.ID == rec.Accounts["acme"] {
			mailReq = &req
		}
	}
	if mailReq == nil {
		t.Fatal("the mail module wasn't asked to import acme's mail")
	}
	if h, ok := mailReq.Secret("mailbox:jo@example.com", "passwordHash"); !ok || !strings.HasPrefix(h, "{SHA512-CRYPT}") {
		t.Errorf("jo's mailbox came without its hash: %q", h)
	}
	if d, ok := mailReq.DataOf("mailbox:jo@example.com", "mail"); !ok || !d.Unpacked {
		t.Errorf("jo's mail = %+v", d)
	}

	// Previews: every imported site at a name of its own.
	mig = f.get(t, id)
	routes, _ := f.table.Routes(ctx)
	var previews []edge.Route
	for _, r := range routes {
		if r.Owner == id {
			previews = append(previews, r)
		}
	}
	if len(mig.Status.Previews) != 4 || len(previews) != 4 {
		t.Fatalf("previews = %+v, routes %+v", mig.Status.Previews, previews)
	}
	for _, r := range previews {
		if r.Handler.Type != edge.HandlePreview || r.Validate() != nil {
			t.Errorf("preview route %+v", r)
		}
	}
	if ok, _ := f.m.approveName(ctx, strings.TrimPrefix(mig.Status.Previews[0].URL, "https://")); !ok {
		t.Error("a preview's name isn't approved for a certificate")
	}

	// The switch: TTLs first, then the zones point here on the old server.
	f.act(t, id, ActionPrepareCutover, nil)
	lowered, ok := f.src.Sim.Written("/var/named/example.com.db")
	if !ok || !strings.Contains(string(lowered), "\t120\tIN\tA\t198.51.100.24") {
		t.Fatalf("the lowered zone:\n%s", lowered)
	}
	if mig = f.get(t, id); mig.Status.Cutover == nil || mig.Status.Cutover.WaitUntil.IsZero() {
		t.Fatalf("cutover = %+v", mig.Status.Cutover)
	}
	var before, after int
	hookReg := hooks.Registration{Point: hooks.MigrationCutoverBefore, Kind: hooks.Validate, Owner: "module:test",
		OnValidate: func(context.Context, *hooks.Context) error { before++; return nil }}
	f.Hooks.Registry.Register(hookReg)
	f.Hooks.Registry.Register(hooks.Registration{Point: hooks.MigrationCutoverAfter, Kind: hooks.Observe, Owner: "module:test",
		OnObserve: func(context.Context, *hooks.Context) { after++ }})
	f.act(t, id, ActionCutover, CutoverInput{FinalSync: true})
	mig = f.get(t, id)
	own, _ := remote.OwnAddresses(ctx, f.Agent)
	var here netip.Addr
	for _, a := range own {
		if a.Is4() && a.IsGlobalUnicast() {
			here = a
			break
		}
	}
	switched, _ := f.src.Sim.Written("/var/named/example.com.db")
	if mig.Status.Stage != StageCutover || !strings.Contains(string(switched), "\tIN\tA\t"+here.String()) || strings.Contains(string(switched), "\tIN\tA\t198.51.100.24") {
		t.Fatalf("after the switch, %s with the zone:\n%s", mig.Status.Stage, switched)
	}
	if !strings.Contains(string(switched), "HINFO") {
		t.Error("the switch lost a record the archive doesn't carry")
	}
	if before != 1 || after == 0 {
		t.Errorf("cutover hooks ran %d and %d times", before, after)
	}
	if len(mig.Status.Cutover.Manual) == 0 {
		t.Error("without a DNS module, the switch lists no records to change by hand")
	}

	f.act(t, id, ActionCatchUp, nil)
	if mig = f.get(t, id); mig.Status.Cutover.CatchUps != 1 {
		t.Errorf("catch-ups = %d", mig.Status.Cutover.CatchUps)
	}

	f.act(t, id, ActionRollback, nil)
	mig = f.get(t, id)
	if mig.Status.Stage != StageRolledBack || mig.Status.Imports[0].State != "rolled_back" {
		t.Fatalf("after the rollback: %s %+v", mig.Status.Stage, mig.Status.Imports)
	}
	if _, err := account.Kind.Get(ctx, f.Store, rec.Accounts["acme"]); err == nil {
		t.Error("the rollback left acme's account")
	}
	restored, _ := f.src.Sim.Written("/var/named/example.com.db")
	if !strings.Contains(string(restored), "198.51.100.24") || !strings.Contains(string(restored), "\t14400\tIN\tA") {
		t.Errorf("the old server's zone wasn't put back:\n%s", restored)
	}
	if got, _ := f.Pipeline.Get(ctx, cs.ID); got.State != changeset.StateUndone {
		t.Errorf("the import is %s", got.State)
	}
	if routes, _ := f.table.Routes(ctx); slices.ContainsFunc(routes, func(r edge.Route) bool { return r.Owner == id }) {
		t.Error("the rollback left the previews")
	}

	f.act(t, id, ActionFinish, nil)
	if f.exists(t, staging) {
		t.Error("finishing left the copies")
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: KindMigration, ID: id}}})
	if f.exists(t, remote.StagingRoot) {
		t.Error("deleting the last migration left the staging root")
	}
}

// stagedPath is where a migration keeps an item's data.
func stagedPath(t *testing.T, mig *store.Object[MigrationSpec, MigrationStatus], key, data string) string {
	t.Helper()
	for _, a := range mig.Status.Inventory.Accounts {
		for _, it := range a.Items {
			if it.Key == key {
				d, _ := it.DataNamed(data)
				p, _ := dataPath(mig.ID, a.Account.Slug, key, d)
				return p
			}
		}
	}
	t.Fatalf("no item %s", key)
	return ""
}
