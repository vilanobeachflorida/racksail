package security

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// web2 stands in for a cluster of the panel's own server and one more, a
// simulated server of its own with an edge of its own.
type web2 struct {
	id      store.ID
	panel   agent.Client
	machine *sim.Machine
	agent   agent.Client
	edge    *edge.Table
	// away has the server's agent not answer.
	away atomic.Bool
}

func (w *web2) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: netip.MustParseAddr("10.0.0.10"), Online: true},
		{ID: w.id, Name: "web2", Address: netip.MustParseAddr("10.0.0.12"), Online: true, Roles: []string{"web"}},
	}, nil
}

func (w *web2) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	if server == "" {
		return w.panel, nil
	}
	if w.away.Load() {
		return nil, fmt.Errorf("dial tcp 10.0.0.12:7443: connect: connection refused")
	}
	return w.agent, nil
}

func (w *web2) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func (w *web2) Edge(ctx context.Context, server store.ID) (edge.Router, error) { return w.edge, nil }

// A site that runs on another server of the cluster has what its deploys
// put live checked there, where its files are: a shell in an upload is
// refused, a clean one goes live once its release is read there, and a
// release that check refuses never goes live, what it found taken from
// that server once the deploy fails.
func TestDeployOnAnotherServerIsChecked(t *testing.T) {
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil), edge: edge.NewTable()}
	mod := New()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("databases", capabilities.Databases.Provide(capabilitiestest.NewDatabases())),
		modulestest.StandIn("hosting", capabilities.Plans.Provide(capabilitiestest.NewPlans())),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())),
		modulestest.StandIn("files", capabilities.Files.Provide(capabilitiestest.NewFiles())),
		modulestest.StandIn("cluster", capabilities.Servers.Provide(w)),
		web.New(), mod)
	for _, id := range []string{"network", "web", "databases", "hosting", "backups", "files", "cluster", "security"} {
		e.TurnOn(t, id)
	}
	w.panel = e.Agent

	// The account runs on web2, with its user there.
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(acct.Spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, w.agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, scope.ID)
		if err != nil {
			return err
		}
		r.Server = w.id
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	env := &webEnv{Env: e, m: mod, scope: scope, slug: acct.Spec.Slug}
	blog := store.NewID("site")
	e.MustApply(t, changeset.Request{Title: "Add blog on web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), ID: blog, Scope: scope, Server: w.id,
		Spec: mustJSON(web.SiteSpec{Name: "blog", Domains: []web.SiteDomain{{Name: "blog.example.com"}}, Stack: web.StackStatic, Source: web.SiteSource{Type: web.SourceUpload}}),
	}}})
	uploadZip := func(name string, data []byte) {
		t.Helper()
		dir := path.Join(system.AccountDir(env.slug), "sites", "blog", ".racksail", "uploads")
		if _, err := agent.EnsureDir.Call(ctx, w.agent, agent.EnsureDirInput{Path: dir, Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := m.Backend().Files.WriteFile(ctx, path.Join(dir, name), data, 0o644, system.Owner{User: env.slug, Group: env.slug}); err != nil {
			t.Fatal(err)
		}
	}
	upload := func(name string, files map[string]string) { t.Helper(); uploadZip(name, zipOf(t, files)) }

	upload("u0000000000000001.zip", map[string]string{"index.php": "<?php echo 'hello';", "x.php": evalShell})
	if _, err := env.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000001.zip"}); !ErrWebShell.Is(err) {
		t.Fatalf("the deploy of a shell on web2 = %v", err)
	}
	if found := env.findings(t); len(found) != 1 || found[0].Entry != "x.php" {
		t.Fatalf("findings = %+v", found)
	}

	// The clean upload's release is read where it is built, on web2, as
	// the release is only there, before it is marked complete; it isn't
	// read again once live.
	upload("u0000000000000002.zip", map[string]string{"index.php": "<?php echo 'hello';"})
	cs, err := env.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000002.zip"})
	if err != nil {
		t.Fatalf("the clean deploy on web2 = %v", err)
	}
	live := env.siteObj(t, blog).Status.Release
	if live == "" {
		t.Fatalf("the clean release isn't live: %s", env.siteObj(t, blog).Status.Message)
	}
	if !slices.ContainsFunc(cs.Changes[0].Steps, func(s agent.Step) bool { return s.Op == CheckRelease.Name() }) {
		t.Errorf("the deploy on web2 didn't read its release: %+v", cs.Changes[0].Steps)
	}
	env.awaitObserved(t, blog, live)
	if n := env.releaseJobs(t, live); n != 0 {
		t.Errorf("the release read before it went live was read %d times once live", n)
	}
	if found := env.findings(t); len(found) != 1 {
		t.Errorf("findings after the clean deploy = %+v", found)
	}

	// A shell hidden in an image past what the hook reads in time is
	// refused by that read, so the release never goes live, and what it
	// found is taken from web2, where it was kept, once the deploy fails.
	entries := [][2]string{{"index.php", "<?php echo 2;"}}
	for i := range 40 {
		entries = append(entries, [2]string{fmt.Sprintf("media/%02d.jpg", i), "\xff\xd8\xff\xe0JFIF photo"})
	}
	entries = append(entries, [2]string{"media/zz-shell.jpg", "GIF89a" + evalShell})
	uploadZip("u0000000000000003.zip", zipInOrder(t, entries))
	steppingClock(t)
	why := env.fails(t, changeset.Request{Title: "Deploy on web2", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "deploy", Input: mustJSON(web.DeployInput{Upload: "u0000000000000003.zip"}),
	}}})
	if !strings.Contains(why, "zz-shell.jpg") {
		t.Errorf("the refusal on web2 says %q", why)
	}
	if got := env.siteObj(t, blog).Status.Release; got != live {
		t.Fatalf("live %q after the release was refused on web2, wanted %q", got, live)
	}
	f := env.awaitFinding(t, "zz-shell.jpg")
	if !strings.HasPrefix(f.Path, "sites/blog/releases/") || f.State != StateOpen {
		t.Errorf("the finding of the refused release = %+v", f)
	}
	refused := env.refusals(t)
	if i := slices.IndexFunc(refused, func(r DeployRefusal) bool { return r.File == f.Path }); len(refused) != 2 || i < 0 || refused[i].Release == "" || refused[i].Finding != f.ID {
		t.Errorf("refusals = %+v", refused)
	}

	// While web2 can't be reached, what a deploy puts live there can't be
	// read, so the deploy is refused, saying which server to wait for and
	// nothing of how reaching it failed.
	upload("u0000000000000004.zip", map[string]string{"index.php": "<?php echo 4;"})
	w.away.Store(true)
	_, err = env.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000004.zip"})
	w.away.Store(false)
	var away *i18n.Error
	for e := err; e != nil && away == nil; e = errors.Unwrap(e) {
		if ie, ok := e.(*i18n.Error); ok && ie.Code == ErrCheckerAway.Code {
			away = ie
		}
	}
	if away == nil || away.Params["site"] != "blog" || away.Params["server"] != "web2" || len(away.Params) != 2 {
		t.Errorf("the deploy while web2 is away = %v (%+v)", err, away)
	}
	if shown := i18n.From(err).Message; !strings.Contains(shown, "web2") || strings.Contains(shown, "connection refused") {
		t.Errorf("the deploy while web2 is away says %q", shown)
	}
	if got := env.siteObj(t, blog).Status.Release; got != live {
		t.Errorf("live %q after the deploy that couldn't be checked, wanted %q", got, live)
	}
}

// runOn has an account run on a server of the cluster, with its user
// there.
func runOn(t *testing.T, e *modulestest.Env, client agent.Client, acct store.ID, server store.ID) string {
	t.Helper()
	obj, err := account.Kind.Get(ctx, e.Store, acct)
	if err != nil {
		t.Fatal(err)
	}
	if client != nil {
		steps, err := account.Steps(obj.Spec, system.AccountUIDMin+1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := agent.Execute(ctx, client, steps, agent.CallOptions{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, acct)
		if err != nil {
			return err
		}
		r.Server = server
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	return obj.Spec.Slug
}

// A scan of an account that runs on another server of the cluster reads
// its files there with the rules, leaving ClamAV, which runs on the
// panel's own server, out; what it finds is quarantined there and kept
// there, and goes back there, but not once the account runs elsewhere.
func TestScanOfAccountOnAnotherServer(t *testing.T) {
	m := sim.New(sim.Options{Hostname: "web2"})
	w := &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil), edge: edge.NewTable()}
	files := capabilitiestest.NewFiles()
	mod := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(files), modulestest.StandIn("cluster", capabilities.Servers.Provide(w)), mod)...)
	for _, id := range []string{"files", "cluster", "security"} {
		e.TurnOn(t, id)
	}
	w.panel = e.Agent
	scope := e.Account(t)
	slug := runOn(t, e, w.agent, scope.ID, w.id)

	// The shell is where scans read the account's files, and on web2.
	if err := files.MakeDir(ctx, scope.ID, "sites/blog", 0o755); err != nil {
		t.Fatal(err)
	}
	fw, err := files.Create(ctx, scope.ID, "sites/blog/wso.php", 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fw.Write([]byte(wso))
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	full := path.Join(system.AccountDir(slug), "sites/blog/wso.php")
	if _, err := agent.EnsureDir.Call(ctx, w.agent, agent.EnsureDirInput{Path: path.Dir(full), Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Files.WriteFile(ctx, full, []byte(wso), 0o644, system.Owner{User: slug, Group: slug}); err != nil {
		t.Fatal(err)
	}

	allowClamAV(t, e)
	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Scan.Name(), Scope: scope, Spec: mustJSON(ScanSpec{Name: "nightly", WebShells: true, Malware: true, Quarantine: true, Schedule: ScheduleOff}),
	}}})
	scans, _, err := Scan.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(scans) != 1 {
		t.Fatal(scans, err)
	}
	// What ClamAV found before the account moved stays open, as ClamAV
	// doesn't read its files now.
	malware := Finding{Scan: scans[0].ID, Account: scope.ID, Scope: scope, Path: "sites/blog/eicar.com", Engine: "clamav", Rule: "Eicar-Test-Signature",
		Title: "Malware: Eicar-Test-Signature", Severity: SeverityCritical, State: StateOpen}
	malware.ID = malware.key()
	if err := mod.putFinding(ctx, malware); err != nil {
		t.Fatal(err)
	}
	res, err := mod.runScan(ctx, &jobs.Job{ID: store.NewID("job")}, mustJSON(scanArgs{Scan: scans[0].ID, Trigger: "manual"}), quietReporter{})
	if err != nil {
		t.Fatal(err)
	}
	if run := res.(Run); run.Outcome != "found" || run.Found != 1 || run.Quarantined != 1 {
		t.Fatalf("run = %+v", run)
	}
	if row, err := mod.records().get(ctx, recFinding, malware.ID); err != nil || decodeRows[Finding]([]recordRow{row})[0].State != StateOpen {
		t.Errorf("what ClamAV found before = %+v, %v", row, err)
	}
	if st, err := e.Machine.Backend().Units.Status(ctx, clamdUnit); err != nil || st.ActiveState == "active" {
		t.Errorf("ClamAV's scanner was started for an account on web2: %+v, %v", st, err)
	}
	rows, err := mod.records().list(ctx, recordQuery{Kind: recQuarantine, All: true})
	if err != nil {
		t.Fatal(err)
	}
	held := decodeRows[QuarantinedFile](rows)
	if len(held) != 1 || held[0].Server != w.id {
		t.Fatalf("quarantined = %+v", held)
	}
	if _, err := m.Backend().Files.Stat(ctx, full); err == nil {
		t.Error("the shell is still in the account's files on web2")
	}

	api := apiAs(t, e, mod, owner(scope.ID))
	resp := api.Post("/api/v1/security/quarantine/"+held[0].ID+"/restore", "Idempotency-Key: restore-1", map[string]any{"path": "sites/blog/wso.php.txt"})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("putting it back = %d %s", resp.Code, resp.Body)
	}
	if _, err := m.Backend().Files.Stat(ctx, full+".txt"); err != nil {
		t.Errorf("the file isn't back on web2: %v", err)
	}

	// Quarantined again, and the account moves back to the panel's own
	// server: the copy kept on web2 isn't put back.
	f := Finding{Account: scope.ID, Scope: scope, Path: "sites/blog/wso.php.txt", Engine: "rules", Title: "A web shell", Severity: SeverityCritical, State: StateOpen}
	f.ID = f.key()
	again, err := mod.quarantine(ctx, &f, "admin")
	if err != nil || again.Server != w.id {
		t.Fatalf("quarantined again = %+v, %v", again, err)
	}
	runOn(t, e, nil, scope.ID, "")
	resp = api.Post("/api/v1/security/quarantine/"+again.ID+"/restore", "Idempotency-Key: restore-2", map[string]any{})
	if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), "security.restore_moved") || !strings.Contains(resp.Body.String(), "web2") {
		t.Errorf("putting back a copy kept on web2 = %d %s", resp.Code, resp.Body)
	}
	if err := mod.purge(ctx, again, "admin"); err != nil {
		t.Fatal(err)
	}

	// A copy kept on the panel's own server isn't put back once the
	// account runs on web2, and the refusal names no server in words a
	// translation would leave as they are.
	here := QuarantinedFile{ID: newQuarantineID(), Account: scope.ID, Scope: scope, Path: "sites/blog/old.php", Reason: "A web shell", At: time.Now().UTC()}
	row, err := encodeRow(recQuarantine, here.ID, string(scope.ID), "", "", here.At, here)
	if err != nil {
		t.Fatal(err)
	}
	if err := mod.records().put(ctx, row); err != nil {
		t.Fatal(err)
	}
	runOn(t, e, nil, scope.ID, w.id)
	resp = api.Post("/api/v1/security/quarantine/"+here.ID+"/restore", "Idempotency-Key: restore-3", map[string]any{})
	refusal := decodeBody[struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	}](t, resp.Body.Bytes())
	if resp.Code != http.StatusConflict || refusal.Code != string(ErrMovedOffPanel.Code) || !reflect.DeepEqual(refusal.Params, map[string]any{"path": here.Path}) {
		t.Errorf("putting back a copy kept on the panel's own server = %d %s", resp.Code, resp.Body)
	}
}
