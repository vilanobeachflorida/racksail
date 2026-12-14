package migration

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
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
// With a note, it notes each item it takes with that code.
type importer struct {
	types []capabilities.ItemType
	mu    sync.Mutex
	got   []capabilities.ArchiveImport
	note  string
}

func (f *importer) Kinds() []string { return nil }

func (f *importer) Types() []capabilities.ItemType {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.types)
}
func (f *importer) Export(context.Context, store.Reader, *store.Resource, string) (capabilities.ArchiveExport, error) {
	return capabilities.ArchiveExport{}, nil
}

func (f *importer) Import(_ context.Context, _ store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	f.mu.Lock()
	f.got = append(f.got, req)
	note := f.note
	f.mu.Unlock()
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	mine := map[string]bool{}
	for _, it := range req.Items {
		plan.IDs[it.Key] = store.NewID("item")
		mine[it.Key] = true
		if note != "" {
			plan.Notes = append(plan.Notes, capabilities.ItemNote{Key: it.Key, Code: note, Message: it.Key + " came over otherwise"})
		}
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
	return newFlowWith(t, addr, fixture, queries)
}

// newFlowWith is a flow whose other modules stand in, those importing with
// importers that keep what they are asked, unless a module is given with
// the id, such as a stand-in with an importer of zones or the files of
// accounts, or the module itself. Modules given of other ids come too,
// such as one a module given depends on.
func newFlowWith(t *testing.T, addr string, fixture fs.FS, queries map[string]string, given ...modules.Module) *flow {
	t.Helper()
	used := map[string]bool{}
	module := func(id string, standIn modules.Module) modules.Module {
		used[id] = true
		for _, s := range given {
			if s.Manifest().ID == id {
				return s
			}
		}
		return standIn
	}
	standIn := func(id string) modules.Module { return module(id, modulestest.StandIn(id)) }
	web := &importer{types: []capabilities.ItemType{capabilities.ItemSite, capabilities.ItemCronJob}}
	dbs := &importer{types: []capabilities.ItemType{capabilities.ItemDatabase, capabilities.ItemDatabaseUser}}
	mail := &importer{types: []capabilities.ItemType{capabilities.ItemMailDomain, capabilities.ItemMailbox, capabilities.ItemMailAlias, capabilities.ItemAutoresponder}}
	plans := &importer{types: []capabilities.ItemType{capabilities.ItemPlan}}
	m := New()
	mods := []modules.Module{
		module("web", modulestest.StandIn("web", capabilities.Archive.Provide(web))),
		module("databases", modulestest.StandIn("databases", capabilities.Archive.Provide(dbs))),
		module("mail", modulestest.StandIn("mail", capabilities.Archive.Provide(mail))),
		module("hosting", modulestest.StandIn("hosting", capabilities.Archive.Provide(plans))),
		standIn("dns"), standIn("files"), standIn("storage"),
		standIn("shares"), standIn("containers"), standIn("vms"), standIn("network"),
	}
	for _, s := range given {
		if !used[s.Manifest().ID] {
			mods = append(mods, s)
		}
	}
	e := modulestest.New(t, modulestest.Options{
		// Accounts come with users for their owners.
		Kinds: []store.Kind{identity.UserKind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			return []reconcile.Reconciler{account.Reconciler(svc.Kinds)}
		},
	}, append(mods, m)...)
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
	// As the API does with an import applied as it is asked for: kept
	// pending before its changes go in, then promoted to one of the
	// migration's imports.
	if err := f.m.addPending(ctx, id, plan.record); err != nil {
		t.Fatal(err)
	}
	cs := f.MustApply(t, plan.req)
	if err := f.m.promote(ctx, id, cs.ID, f.Admin, madeBy(plan.record)); err != nil {
		t.Fatal(err)
	}
	// The change set's applied event promotes it too, and whichever comes
	// first starts the load: settling before its job is there would find
	// nothing to wait for.
	waitFor(t, f, id, func(st MigrationStatus) bool {
		r := importRecord(&st, cs.ID)
		return r != nil && (r.Job != "" || r.State != "loading")
	})
	f.Settle(t)
	return cs
}

// With a module here that imports certificates, the CWP server's comes
// over: the plan offers it, the copy stages its chain and keeps its key,
// and the import hands both to that module.
func TestCertificatesComeOverFromCWP(t *testing.T) {
	f := newFlow(t, "192.0.2.111")
	ctx := context.Background()
	f.web.mu.Lock()
	f.web.types = append(f.web.types, capabilities.ItemCertificate)
	f.web.mu.Unlock()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool { return w.Code == "no_importer" && w.Params["type"] == "certificate" }) {
		t.Errorf("the plan says nothing imports certificates: %+v", mig.Status.Plan.Warnings)
	}
	mig.Spec.Selection.Accounts = []AccountChoice{{Source: "Old_User", Skip: true}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	const key = "certificate:example.com"
	pem := stagedPath(t, mig, key, "pem")
	if !f.exists(t, pem) {
		t.Fatalf("the certificate's chain wasn't staged at %s", pem)
	}
	if !slices.ContainsFunc(f.m.sourceSecrets(ctx, id), func(s capabilities.ArchiveSecret) bool {
		return s.Item == key && s.Name == "key" && strings.Contains(s.Value, "PRIVATE KEY")
	}) {
		t.Fatal("the copy didn't keep the certificate's key")
	}

	f.importAll(t, id)
	var got *capabilities.ArchiveImport
	for _, req := range f.web.imports() {
		if slices.ContainsFunc(req.Items, func(it capabilities.ArchiveItem) bool { return it.Key == key }) {
			got = &req
		}
	}
	if got == nil {
		t.Fatal("the certificate wasn't offered to the module that imports certificates")
	}
	if d, ok := got.DataOf(key, "pem"); !ok || d.Path != pem {
		t.Errorf("the certificate's chain came as %+v, not %s", d, pem)
	}
	if k, ok := got.Secret(key, "key"); !ok || !strings.Contains(k, "PRIVATE KEY") {
		t.Error("the certificate's key didn't come with it")
	}
}

// A mailbox that has never received mail has no Maildir on CWP yet, as
// one used only to send a site's mail, and it comes over empty: copying
// a Maildir that isn't there failed, and held back the import of its
// whole account.
func TestMailboxWithoutMaildirFromCWP(t *testing.T) {
	boxes, err := fs.ReadFile(fixtures.CWP(), "mysql/mailboxes.tsv")
	if err != nil {
		t.Fatal(err)
	}
	boxes = append(boxes, "noreply@example.com\t$1$cwpsalt3$gGPBA94Hj/TESkhVd7J6g/\tWebsite\texample.com/noreply/\t0\texample.com\t1\n"...)
	f := newFlowWith(t, "192.0.2.118", overlay{FS: fixtures.CWP(), files: fstest.MapFS{"mysql/mailboxes.tsv": {Data: boxes}}}, cwp.Queries)
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if !slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool {
		return w.Item == "mailbox:noreply@example.com" && strings.Contains(w.Message, "comes over empty")
	}) {
		t.Errorf("the plan doesn't say noreply@example.com comes over empty: %+v", mig.Status.Plan.Warnings)
	}
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" || tr.Item == "mailbox:noreply@example.com" {
			t.Errorf("%s %s was copied: %s", tr.Item, tr.Data, tr.Error)
		}
	}
	f.importAll(t, id, "acme")
	var got *capabilities.ArchiveImport
	for _, req := range f.mail.imports() {
		if slices.ContainsFunc(req.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "mailbox:noreply@example.com" }) {
			got = &req
		}
	}
	if got == nil {
		t.Fatal("noreply@example.com wasn't imported")
	}
	if _, ok := got.DataOf("mailbox:noreply@example.com", "mail"); ok {
		t.Error("noreply@example.com came with mail")
	}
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
	if plan.Accounts[0].Owner != "jo@example.com" || plan.Accounts[2].Owner != "" {
		t.Errorf("the accounts' owners: %+v", plan.Accounts)
	}
	if !slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return w.Code == "no_importer" && w.Params["type"] == "dns_zone" }) {
		t.Errorf("the plan doesn't say nothing imports zones: %+v", plan.Warnings)
	}
	if rep := mig.Status.Htaccess["site:shop.example.com"]; !rep.Apache {
		t.Errorf("shop's .htaccess = %+v", rep)
	}
	// The copies read the source over SSH, signed in with a password.
	if !slices.Contains(mig.Status.Software, "rsync") || !slices.Contains(mig.Status.Software, "sshpass") {
		t.Errorf("the copies need %v", mig.Status.Software)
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
		// Sites' files, and their password files, are read as their
		// accounts' own users, and the rest as root.
		want := ""
		if strings.HasPrefix(tr.Item, "site:") {
			want = tr.Account
		}
		if tr.ReadAs != want {
			t.Errorf("%s %s was read as %q", tr.Item, tr.Data, tr.ReadAs)
		}
	}
	site := stagedPath(t, mig, "site:example.com", "files")
	if !f.exists(t, site+"/index.php") || !f.exists(t, site+"/.htaccess") || f.exists(t, site+"/shop") {
		t.Errorf("example.com's files weren't copied as they should be into %s", site)
	}
	if !f.exists(t, stagedPath(t, mig, "database:acme_wp", "dump")) || !f.exists(t, stagedPath(t, mig, "mailbox:jo@example.com", "mail")+"/.Sent/cur") {
		t.Error("a dump or a mailbox wasn't copied")
	}
	secrets := f.m.sourceSecrets(ctx, id)
	if !slices.ContainsFunc(secrets, func(s capabilities.ArchiveSecret) bool {
		return s.Item == "mailbox:jo@example.com" && strings.HasPrefix(s.Value, "{SHA512-CRYPT}")
	}) {
		t.Errorf("the source's secrets = %+v", secrets)
	}
	if slices.ContainsFunc(secrets, func(s capabilities.ArchiveSecret) bool { return strings.HasPrefix(s.Item, "certificate:") }) {
		t.Error("the migration keeps the keys of certificates nothing here imports")
	}

	// What an importer made otherwise than the source has it stays on the
	// import's record, for the Copies tab to say.
	f.web.mu.Lock()
	f.web.note = "came_otherwise"
	f.web.mu.Unlock()
	cs := f.importAll(t, id)
	mig = f.get(t, id)
	if mig.Status.Stage != StageImported || len(mig.Status.Imports) != 1 || mig.Status.Imports[0].State != "loaded" {
		t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
	}
	rec := mig.Status.Imports[0]
	if len(rec.Accounts) != 2 || rec.Resources["site:example.com"] == "" {
		t.Fatalf("the import made %+v", rec)
	}
	if !slices.ContainsFunc(rec.Notes, func(n capabilities.ItemNote) bool { return n.Key == "site:example.com" && n.Code == "came_otherwise" }) {
		t.Errorf("the record's notes = %+v", rec.Notes)
	}
	acct, err := account.Kind.Get(ctx, f.Store, rec.Accounts["acme"])
	if err != nil || acct.Spec.Slug != "acme" {
		t.Fatalf("acme's account: %v %+v", err, acct)
	}
	owners, err := f.Store.List(ctx, store.Query{Kind: identity.KindUser, Index: map[string]string{"username": "acme"}})
	if err != nil || len(owners.Items) != 1 {
		t.Fatalf("acme's owner: %v %+v", err, owners)
	}
	if owner, err := identity.UserKind.Decode(owners.Items[0]); err != nil || owner.Spec.Email != "jo@example.com" ||
		len(owner.Spec.Grants) != 1 || owner.Spec.Grants[0].Role != auth.RoleOwner || owner.Spec.Grants[0].Scope != store.AccountScope(acct.ID) {
		t.Errorf("acme's owner: %v %+v", err, owner)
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
	aliased := slices.IndexFunc(mig.Status.Previews, func(p PreviewLink) bool { return len(p.Hosts) > 1 })
	if aliased < 0 {
		t.Fatalf("no preview has its aliases' names: %+v", mig.Status.Previews)
	}
	for _, h := range mig.Status.Previews[aliased].Hosts {
		if ok, _ := f.m.approveName(ctx, strings.ToUpper(h)); !ok {
			t.Errorf("the preview name %s isn't approved for a certificate", h)
		}
	}
	if ok, _ := f.m.approveName(ctx, "elsewhere-084sn02q.example.net"); ok {
		t.Error("a name no preview has is approved for a certificate")
	}

	// The switch: TTLs first, then the zones point here on the old server.
	f.act(t, id, ActionPrepareCutover, nil)
	lowered, ok := f.src.Sim.Written("/var/named/example.com.db")
	if !ok || !strings.Contains(string(lowered), "\t120\tIN\tA\t198.51.100.24") {
		t.Fatalf("the lowered zone:\n%s", lowered)
	}
	if mig = f.get(t, id); mig.Status.Cutover == nil || mig.Status.Cutover.WaitUntil.IsZero() || mig.Status.Cutover.TTLLoweredAt.IsZero() ||
		len(mig.Status.Cutover.LowerByHand) != 0 || !slices.Equal(mig.Status.Cutover.SourceZones, []string{"bluebird.example.org", "example.com", "example.net"}) {
		t.Fatalf("cutover = %+v", mig.Status.Cutover)
	}
	before := 0
	observed := make(chan struct{}, 1)
	hookReg := hooks.Registration{Point: hooks.MigrationCutoverBefore, Kind: hooks.Validate, Owner: "module:test",
		OnValidate: func(context.Context, *hooks.Context) error { before++; return nil }}
	f.Hooks.Registry.Register(hookReg)
	f.Hooks.Registry.Register(hooks.Registration{Point: hooks.MigrationCutoverAfter, Kind: hooks.Observe, Owner: "module:test",
		OnObserve: func(context.Context, *hooks.Context) {
			select {
			case observed <- struct{}{}:
			default:
			}
		}})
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
	if before != 1 {
		t.Errorf("the hook before the switch ran %d times", before)
	}
	// Observers run in the background once the switch is done.
	select {
	case <-observed:
	case <-time.After(10 * time.Second):
		t.Error("the hook after the switch never ran")
	}
	if c := mig.Status.Cutover; len(c.Manual)+len(c.Missing)+len(c.Remove) != 0 {
		t.Errorf("the old server's zones point here, yet the switch lists records to set: %+v", c)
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

// An import whose change set was applied while nothing waited for it, as
// when the panel stopped before its hook ran, is found from its accounts'
// history the next time the migration is reconciled; a preview nobody
// applied is forgotten after a day.
func TestPendingCaughtUp(t *testing.T) {
	f := newFlow(t, "192.0.2.103")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	plan, err := f.m.buildImport(ctx, f.get(t, id), []string{"bluebird"})
	if err != nil {
		t.Fatal(err)
	}
	plan.req.Actor = f.Admin
	cs := f.MustApply(t, plan.req)
	if mig := f.get(t, id); len(mig.Status.Imports) != 0 {
		t.Fatalf("an import nothing waited for was recorded: %+v", mig.Status.Imports)
	}
	if err := f.m.addPending(ctx, id, plan.record); err != nil {
		t.Fatal(err)
	}
	old, err := f.m.buildImport(ctx, f.get(t, id), []string{"acme"})
	if err != nil {
		t.Fatal(err)
	}
	old.record.At = time.Now().Add(-25 * time.Hour)
	if err := f.m.addPending(ctx, id, old.record); err != nil {
		t.Fatal(err)
	}
	if err := f.m.catchUpPending(ctx, f.get(t, id)); err != nil {
		t.Fatal(err)
	}
	f.Settle(t)
	mig := f.get(t, id)
	if len(mig.Status.Imports) != 1 || mig.Status.Imports[0].ChangeSet != cs.ID || mig.Status.Imports[0].State != "loaded" {
		t.Fatalf("imports = %+v", mig.Status.Imports)
	}
	if len(mig.Status.Pending) != 0 {
		t.Errorf("pending = %+v", mig.Status.Pending)
	}
}

// An import previewed and then applied by its ID, as from the changes
// screen, becomes one of the migration's imports, whose data the load
// puts in place, without the import operation waiting for it.
func TestImportPreviewAppliedByID(t *testing.T) {
	f := newFlow(t, "192.0.2.105")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	plan, err := f.m.buildImport(ctx, f.get(t, id), []string{"acme"})
	if err != nil {
		t.Fatal(err)
	}
	plan.req.Actor, plan.req.DryRun = f.Admin, true
	preview, err := f.Pipeline.Submit(ctx, plan.req)
	if err != nil {
		t.Fatal(err)
	}
	plan.record.ChangeSet = preview.ID
	if err := f.m.addPending(ctx, id, plan.record); err != nil {
		t.Fatal(err)
	}
	applied, err := f.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: f.Admin, ChangeSet: preview.ID})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var mig *store.Object[MigrationSpec, MigrationStatus]
	for {
		f.Settle(t)
		mig = f.get(t, id)
		if len(mig.Status.Imports) == 1 && mig.Status.Imports[0].State == "loaded" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(mig.Status.Imports) != 1 || mig.Status.Imports[0].State != "loaded" || len(mig.Status.Pending) != 0 {
		t.Fatalf("after the preview %s was applied as %s: imports %+v, pending %+v", preview.ID, applied.ID, mig.Status.Imports, mig.Status.Pending)
	}
	if mig.Status.Stage != StageImported {
		t.Errorf("stage = %s", mig.Status.Stage)
	}
	if site := stagedPath(t, mig, "site:example.com", "files"); !f.exists(t, site+".loaded") {
		t.Error("the load didn't put the site's files in place")
	}
}

// importedZone imports acme from the CWP fixture with a DNS importer
// standing in, the selection skipping some items, and returns the zone of
// example.com the DNS module was asked to import, with this server's
// addresses.
func importedZone(t *testing.T, addr string, skip ...string) (*capabilities.DNSZoneItem, []netip.Addr) {
	t.Helper()
	zones := &importer{types: []capabilities.ItemType{capabilities.ItemDNSZone}}
	f := newFlowWith(t, addr, fixtures.CWP(), cwp.Queries, modulestest.StandIn("dns", capabilities.Archive.Provide(zones)))
	f.TurnOn(t, "dns")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	if p := f.get(t, id).Status.Plan; slices.ContainsFunc(p.Warnings, func(w Warning) bool { return w.Code == "no_importer" && w.Params["type"] == "dns_zone" }) {
		t.Errorf("the plan says nothing imports zones: %+v", p.Warnings)
	}
	if len(skip) > 0 {
		mig := f.get(t, id)
		mig.Spec.Selection.Skip = skip
		f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	}
	f.act(t, id, ActionSync, nil)
	f.importAll(t, id, "acme")
	addrs, err := f.m.serverAddresses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var zone *capabilities.DNSZoneItem
	for _, req := range zones.imports() {
		for _, it := range req.Items {
			if it.Key == "dns_zone:example.com" {
				zone = it.DNSZone
			}
		}
	}
	if zone == nil {
		t.Fatal("the DNS module wasn't asked to import example.com's zone")
	}
	for _, a := range f.get(t, id).Status.Inventory.Accounts {
		for _, it := range a.Items {
			if it.Key == "dns_zone:example.com" && !slices.ContainsFunc(it.DNSZone.Records, func(r capabilities.DNSRecord) bool { return r.Value == "198.51.100.24" }) {
				t.Error("pointing the zone here changed what the scan found")
			}
		}
	}
	return zone, addrs
}

// A zone that comes over leads here: the old server's zone has A records
// only, which lead to this server's IPv4 addresses. With example.com's
// mail coming over too, its MX and SPF policy are the mail module's to
// keep, so the source's go; with its mail left behind, they stay, the SPF
// policy letting this server send the domain's mail.
func TestZonesPointHere(t *testing.T) {
	addressRecords := func(t *testing.T, zone *capabilities.DNSZoneItem, addrs []netip.Addr) {
		t.Helper()
		var got []string
		for _, r := range zone.Records {
			if r.Type == capabilities.DNSA || r.Type == capabilities.DNSAAAA {
				got = append(got, r.Name+" "+r.Value)
			}
			if strings.Contains(r.Value, "198.51.100.24") {
				t.Errorf("a record still leads to the old server: %+v", r)
			}
		}
		for _, name := range []string{"example.com", "mail.example.com", "shop.example.com"} {
			for _, a := range addrs {
				if a.Is4() && !slices.Contains(got, name+" "+a.String()) {
					t.Errorf("%s doesn't lead to %s: %q", name, a, got)
				}
			}
		}
		if len(got) != 3 {
			t.Errorf("address records: %q", got)
		}
	}
	isSPF := func(r capabilities.DNSRecord) bool {
		return r.Type == capabilities.DNSTXT && strings.HasPrefix(r.Value, "v=spf1")
	}

	zone, addrs := importedZone(t, "192.0.2.107")
	addressRecords(t, zone, addrs)
	if slices.ContainsFunc(zone.Records, func(r capabilities.DNSRecord) bool { return r.Type == capabilities.DNSMX || isSPF(r) }) {
		t.Errorf("the zone keeps the source's mail policies beside the mail module's: %+v", zone.Records)
	}

	zone, addrs = importedZone(t, "192.0.2.111", "mail_domain:example.com")
	addressRecords(t, zone, addrs)
	for _, a := range addrs {
		if a.Is4() && !slices.ContainsFunc(zone.Records, func(r capabilities.DNSRecord) bool {
			return isSPF(r) && r.Value == "v=spf1 +a +mx +ip4:"+a.String()+" ~all"
		}) {
			t.Errorf("the SPF policy doesn't name %s: %+v", a, zone.Records)
		}
	}
	if !slices.ContainsFunc(zone.Records, func(r capabilities.DNSRecord) bool {
		return r.Type == capabilities.DNSMX && r.Value == "10 mail.example.com"
	}) {
		t.Errorf("the zone lost its MX record: %+v", zone.Records)
	}
}

// The password files that a site's protected directories read come over
// into the account's .htpasswds directory, and the site's copied
// .htaccess names them there before its files are put in place.
func TestPasswordFilesComeOver(t *testing.T) {
	files := capabilitiestest.NewFiles()
	f := newFlowWith(t, "192.0.2.108", fixtures.CWP(), cwp.Queries, modulestest.StandIn("files", capabilities.Files.Provide(files)))
	f.TurnOn(t, "files")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if !slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool {
		return w.Code == "htaccess_passwords" && w.Params["files"] == "/home/acme/private/shop.htpasswd"
	}) {
		t.Errorf("the plan doesn't say shop's password file comes over: %+v", mig.Status.Plan.Warnings)
	}
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	staged := stagedPath(t, mig, "site:shop.example.com", "htpasswd-1")
	if !f.exists(t, staged) {
		t.Fatalf("shop's password file wasn't copied to %s", staged)
	}
	f.importAll(t, id, "acme")
	mig = f.get(t, id)
	if len(mig.Status.Imports) != 1 {
		t.Fatalf("imports = %+v", mig.Status.Imports)
	}
	acct := mig.Status.Imports[0].Accounts["acme"]
	r, err := files.Open(ctx, acct, ".htpasswds/shop.example.com/htpasswd-1")
	if err != nil {
		t.Fatalf("shop's password file isn't in the account's files: %v", err)
	}
	data, _ := io.ReadAll(r)
	_ = r.Close()
	if !strings.Contains(string(data), "staff:") {
		t.Errorf("shop's password file holds %q", data)
	}
	root, _ := files.Root(ctx, f.Store, acct)
	site := stagedPath(t, mig, "site:shop.example.com", "files")
	ht, err := f.Machine.Backend().Files.ReadFile(ctx, site+"/.htaccess", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if want := root + "/.htpasswds/shop.example.com/htpasswd-1"; !strings.Contains(string(ht), want) || strings.Contains(string(ht), "/home/acme/private") {
		t.Errorf("shop's copied .htaccess doesn't name %s:\n%s", want, ht)
	}
}

// overlay is a fixture with some of its files replaced or added.
type overlay struct {
	fs.FS
	files fstest.MapFS
}

func (o overlay) Open(name string) (fs.File, error) {
	if _, ok := o.files[name]; ok {
		return o.files.Open(name)
	}
	return o.FS.Open(name)
}

// A site's .htaccess files are its account's own, so the password files
// they name come over only from the account's home, through no link that
// leads out of it, read as the account's user, and only once the copy is
// a password file; the plan lists the rest for setting by hand.
func TestPasswordFilesStayWithinHomes(t *testing.T) {
	ht := "AuthType Basic\nAuthName \"Staff\"\nAuthUserFile /home/acme/private/shop.htpasswd\nAuthGroupFile /etc/httpd/groups\n" +
		"AuthUserFile /home/acme/linked/shadow\nAuthUserFile /home/acme/notes.txt\nAuthUserFile /home/bluebird/.htpasswd\nRequire valid-user\n"
	fixture := overlay{FS: fixtures.CWP(), files: fstest.MapFS{
		"files/home/acme/public_html/shop/.htaccess": {Data: []byte(ht)},
		"files/home/acme/notes.txt":                  {Data: []byte("[client]\nuser=root\npassword=secret\n")},
		"files/etc/shadow":                           {Data: []byte("root:$6$salt$hash:19000:0:99999:7:::\n")},
		"files/home/bluebird/.htpasswd":              {Data: []byte("bird:$apr1$x$y\n")},
	}}
	files := capabilitiestest.NewFiles()
	f := newFlowWith(t, "192.0.2.110", fixture, cwp.Queries, modulestest.StandIn("files", capabilities.Files.Provide(files)))
	f.src.Sim.Links = map[string]string{"/home/acme/linked": "/etc"}
	f.TurnOn(t, "files")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	outside := func(file string) bool {
		return slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool {
			return w.Code == "htaccess_password_outside" && w.Params["file"] == file && w.Params["home"] == "/home/acme"
		})
	}
	if !outside("/etc/httpd/groups") || !outside("/home/bluebird/.htpasswd") {
		t.Errorf("the plan doesn't list the files outside acme's home: %+v", mig.Status.Plan.Warnings)
	}
	if rep := mig.Status.Htaccess["site:shop.example.com"]; rep.Home != "/home/acme" || rep.User != "acme" {
		t.Errorf("the site's password files are bound to %q as %q", rep.Home, rep.User)
	}

	// The link leads out of the home, so its copy fails and the others go
	// on.
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionSync}}})
	f.Settle(t)
	mig = f.get(t, id)
	errs := map[string]string{}
	for _, tr := range mig.Status.Transfers {
		if tr.Item == "site:shop.example.com" {
			errs[tr.Data] = tr.Error
		}
	}
	if len(errs) != 4 || !strings.Contains(errs["htpasswd-1"], "once its links are followed") || errs["htpasswd-2"] != "" || errs["htpasswd-3"] != "" {
		t.Fatalf("the copies of shop's password files went %q", errs)
	}
	if !f.exists(t, stagedPath(t, mig, "site:shop.example.com", "htpasswd-3")) || f.exists(t, stagedPath(t, mig, "site:shop.example.com", "htpasswd-1")) {
		t.Error("the copies are not what the checks let through")
	}
	for _, argv := range f.src.Sim.Ran() {
		if slices.Contains(argv, "/home/acme/linked/shadow") && argv[0] != "/usr/bin/readlink" {
			t.Errorf("the source ran %q", argv)
		}
	}

	// The copy that isn't a password file stays behind, and the site's
	// .htaccess names the one that came over where it is now.
	f.importAll(t, id, "acme")
	mig = f.get(t, id)
	acct := mig.Status.Imports[0].Accounts["acme"]
	if _, err := files.Open(ctx, acct, ".htpasswds/shop.example.com/htpasswd-3"); err != nil {
		t.Errorf("shop's password file isn't in the account's files: %v", err)
	}
	if _, err := files.Open(ctx, acct, ".htpasswds/shop.example.com/htpasswd-2"); err == nil {
		t.Error("a copy that isn't a password file was put in the account's files")
	}
	root, _ := files.Root(ctx, f.Store, acct)
	staged, err := f.Machine.Backend().Files.ReadFile(ctx, stagedPath(t, mig, "site:shop.example.com", "files")+"/.htaccess", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{root + "/.htpasswds/shop.example.com/htpasswd-3", "AuthUserFile /home/acme/notes.txt", "AuthGroupFile /etc/httpd/groups"} {
		if !strings.Contains(string(staged), want) {
			t.Errorf("shop's copied .htaccess doesn't have %q:\n%s", want, staged)
		}
	}
}

// The source's own items, such as a home server's share groups, come
// over at the server, beside the accounts, and only once.
func TestServerItemsImport(t *testing.T) {
	shares := &importer{types: []capabilities.ItemType{capabilities.ItemShareGroup}}
	f := newFlowWith(t, "192.0.2.109", fixtures.CWP(), cwp.Queries, modulestest.StandIn("shares", capabilities.Archive.Provide(shares)))
	f.TurnOn(t, "shares")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	group := capabilities.ArchiveItem{Type: capabilities.ItemShareGroup, Key: "share_group:family", Title: "family",
		ShareGroup: &capabilities.ShareGroupItem{Name: "family"}}
	if err := f.m.setStatus(ctx, id, func(st *MigrationStatus) { st.Inventory.Items = append(st.Inventory.Items, group) }); err != nil {
		t.Fatal(err)
	}
	mig := f.get(t, id)
	mig.Spec.Selection.Accounts = []AccountChoice{{Source: "acme", Skip: true}, {Source: "Old_User", Skip: true}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	plan := f.get(t, id).Status.Plan
	if plan.Blocked || !slices.Equal(plan.Server, []string{"share_group:family"}) {
		t.Fatalf("plan = %+v", plan)
	}
	f.act(t, id, ActionSync, nil)
	f.importAll(t, id)
	got := shares.imports()
	if len(got) != 1 || got[0].Scope != store.ServerScope() || len(got[0].Items) != 1 || got[0].Items[0].Key != group.Key {
		t.Fatalf("the shares module was asked %+v", got)
	}
	mig = f.get(t, id)
	if len(mig.Status.Imports) != 1 || !slices.Equal(mig.Status.Imports[0].ServerItems, []string{group.Key}) || len(mig.Status.Imports[0].Accounts) != 1 {
		t.Errorf("imports = %+v", mig.Status.Imports)
	}
	if _, err := f.m.buildImport(ctx, f.get(t, id), nil); !ErrNothingToCopy.Is(err) {
		t.Errorf("importing again: %v", err)
	}
}

// An import of the source's own items alone makes no account: what it
// makes of the items finds it once its change set is applied, and forgets
// its preview once that is long gone.
func TestServerOnlyImportFound(t *testing.T) {
	f := newFlow(t, "192.0.2.110")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{})
	made := store.NewID(identity.PrefixUser)
	cs := f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: identity.KindUser, ID: made, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, identity.UserSpec{Username: "family", Name: "Family"}),
	}}})
	rec := ImportRecord{Resources: map[string]store.ID{"share_group:family": made}, ServerItems: []string{"share_group:family"}}
	if err := f.m.addPending(ctx, id, rec); err != nil {
		t.Fatal(err)
	}
	if err := f.m.promote(ctx, id, cs.ID, f.Admin, madeBy(rec)); err != nil {
		t.Fatal(err)
	}
	f.Settle(t)
	mig := f.get(t, id)
	if len(mig.Status.Imports) != 1 || mig.Status.Imports[0].ChangeSet != cs.ID || len(mig.Status.Pending) != 0 {
		t.Fatalf("imports %+v, pending %+v", mig.Status.Imports, mig.Status.Pending)
	}
	// With nothing to put in place, the load ends about as soon as it is
	// queued, which leaves the migration free once more.
	waitFor(t, f, id, func(st MigrationStatus) bool { return st.Job == "" && st.Work == "" })

	stale := ImportRecord{ChangeSet: store.NewID("chg"), At: time.Now().Add(-pendingFor - time.Hour),
		Resources: map[string]store.ID{"share_group:others": store.NewID("shg")}, ServerItems: []string{"share_group:others"}}
	if err := f.m.addPending(ctx, id, stale); err != nil {
		t.Fatal(err)
	}
	if err := f.m.catchUpPending(ctx, f.get(t, id)); err != nil {
		t.Fatal(err)
	}
	if p := f.get(t, id).Status.Pending; len(p) != 0 {
		t.Errorf("a preview long gone is still pending: %+v", p)
	}
}

// An account whose owner's username is taken here comes over without a
// user for its owner, which the plan says first.
func TestOwnerTaken(t *testing.T) {
	f := newFlow(t, "192.0.2.106")
	ctx := context.Background()
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: identity.KindUser, ID: store.NewID(identity.PrefixUser), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, identity.UserSpec{Username: "bluebird", Name: "Someone else"}),
	}}})
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	plan := f.get(t, id).Status.Plan
	if !slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return w.Code == "owner_taken" && w.Account == "bluebird" }) {
		t.Errorf("the plan doesn't say bluebird's owner is taken: %+v", plan.Warnings)
	}
	if plan.Accounts[1].Source != "bluebird" || plan.Accounts[1].Owner != "" {
		t.Errorf("bluebird's plan: %+v", plan.Accounts[1])
	}
	f.act(t, id, ActionSync, nil)
	f.importAll(t, id, "bluebird")
	users, err := f.Store.List(ctx, store.Query{Kind: identity.KindUser, Index: map[string]string{"username": "bluebird"}})
	if err != nil || len(users.Items) != 1 || users.Items[0].Scope != store.ServerScope() {
		t.Errorf("bluebird's users: %v %+v", err, users)
	}
}

// When the migration may not change the old server's zones, preparing
// changes nothing there and lists the domains whose TTLs to lower, and the
// switch lists every record that pointed at the old server, pointing here.
func TestSwitchByHand(t *testing.T) {
	f := newFlow(t, "192.0.2.102")
	ctx := context.Background()
	id := f.create(t, CutoverSettings{TTL: 120})
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	mig.Spec.Selection.Accounts = []AccountChoice{{Source: "Old_User", Skip: true}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	f.act(t, id, ActionSync, nil)
	f.importAll(t, id)

	f.act(t, id, ActionPrepareCutover, nil)
	c := f.get(t, id).Status.Cutover
	if c == nil || c.PreparedAt.IsZero() || !c.TTLLoweredAt.IsZero() || !c.WaitUntil.IsZero() || c.TTL != 120 || len(c.SourceZones) != 0 {
		t.Fatalf("after preparing: %+v", c)
	}
	for _, d := range []string{"bluebird.example.org", "example.com", "example.net", "shop.example.com"} {
		if !slices.Contains(c.LowerByHand, d) {
			t.Errorf("%s isn't among the domains to lower by hand: %q", d, c.LowerByHand)
		}
	}
	zoneFiles := []string{"/var/named/bluebird.example.org.db", "/var/named/example.com.db", "/var/named/example.net.db"}
	for _, z := range zoneFiles {
		if _, ok := f.src.Sim.Written(z); ok {
			t.Errorf("preparing wrote %s on the old server", z)
		}
	}

	f.act(t, id, ActionCutover, CutoverInput{})
	c = f.get(t, id).Status.Cutover
	addrs, err := f.m.serverAddresses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{"bluebird.example.org", "example.com", "example.net", "mail.example.com", "shop.example.com", "www.bluebird.example.org"} {
		for _, a := range addrs {
			if a.Is4() {
				want = append(want, name+" A "+a.String()+" 120")
				// The SPF policy that let the old server send example.com's
				// mail lets this one.
				if name == "example.com" {
					want = append(want, name+" TXT v=spf1 +a +mx +ip4:"+a.String()+" ~all 120")
				}
			}
		}
	}
	if len(want) == 0 {
		t.Fatalf("the simulated server has no IPv4 address: %v", addrs)
	}
	var got []string
	for _, r := range c.Manual {
		got = append(got, fmt.Sprintf("%s %s %s %d", r.Name, r.Type, r.Value, r.TTL))
	}
	if !slices.Equal(got, want) {
		t.Errorf("records to make by hand:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(c.Missing) != 0 || len(c.Remove) != 0 || len(c.Nameservers) != 0 || len(c.SourceZones) != 0 {
		t.Errorf("without a DNS module or changes to the old server: %+v", c)
	}
	for _, z := range zoneFiles {
		if _, ok := f.src.Sim.Written(z); ok {
			t.Errorf("the switch wrote %s on the old server", z)
		}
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
