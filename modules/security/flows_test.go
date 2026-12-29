package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var rootOwner = system.Owner{User: "root", Group: "root"}

// allowClamAV allows ClamAV in the module's settings, as an admin does.
func allowClamAV(t *testing.T, e *modulestest.Env) {
	t.Helper()
	id, _ := e.Manager.Resource("security")
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.OptIn = append(spec.OptIn, "clamav")
	e.MustApply(t, changeset.Request{Title: "Allow ClamAV", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: mustJSON(spec)}}})
}

// TestLifecycleWithClamAV uses the module with a malware scan, which
// installs ClamAV, and removes it: ClamAV, its configuration and its
// services go with it.
func TestLifecycleWithClamAV(t *testing.T) {
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			allowClamAV(t, e)
			return []changeset.Change{{Op: changeset.OpCreate, Kind: Scan.Name(), Scope: store.ServerScope(), Spec: mustJSON(ScanSpec{Name: "malware", WebShells: true, Malware: true, Schedule: ScheduleOff})}}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			if st, err := e.Machine.Backend().Units.Status(ctx, freshclamUnit); err != nil || st.ActiveState != "active" {
				t.Fatalf("the signature updater = %+v, %v", st, err)
			}
		},
	}, lifecycleDeps(capabilitiestest.NewFiles())...)
}

// ClamAV is refused until an admin allows it. Once allowed, the first
// malware scan installs and configures it, its scanner starts for the
// scan and finds the EICAR test file, and once no scan looks for malware
// its services stop.
func TestMalwareScanInstallsClamAV(t *testing.T) {
	files := capabilitiestest.NewFiles()
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(files), m)...)
	e.TurnOn(t, "files")
	e.TurnOn(t, "security")
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	put(t, e, files, scope.ID, acct.Spec.Slug, "sites/blog/eicar.com", eicar)

	scan := changeset.Change{Op: changeset.OpCreate, Kind: Scan.Name(), Scope: scope, Spec: mustJSON(ScanSpec{Name: "malware", WebShells: true, Malware: true, Schedule: ScheduleOff})}
	if _, err := e.Submit(t, changeset.Request{Title: "Scan", DryRun: true, Changes: []changeset.Change{scan}}); err == nil {
		t.Fatal("a malware scan was planned before ClamAV was allowed")
	}
	if info, err := ClamAVInfo.Call(ctx, e.Agent, ClamInfoInput{}, agent.CallOptions{}); err != nil || info.Installed {
		t.Fatalf("ClamAV before it was allowed = %+v, %v", info, err)
	}
	allowClamAV(t, e)
	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{scan}})

	info, err := ClamAVInfo.Call(ctx, e.Agent, ClamInfoInput{}, agent.CallOptions{})
	if err != nil || !info.Installed || info.Version != "1.4.3" || info.Signatures != "27460" || info.Updated == nil || info.Updater != "active" || info.Scanner == "active" {
		t.Fatalf("ClamAV = %+v, %v", info, err)
	}
	backend := e.Machine.Backend()
	conf, err := backend.Files.ReadFile(ctx, clamdConf, 0)
	if err != nil || !strings.Contains(string(conf), "FollowDirectorySymlinks false") {
		t.Fatalf("clamd.conf = %q, %v", conf, err)
	}
	// ClamAV's files are in the agent's drift ledger, so a hand edit is
	// reported.
	if err := backend.Files.WriteFile(ctx, clamdConf, append(slices.Clip(conf), "VirusEvent /bin/true\n"...), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	report, err := agent.CheckDrift.Call(ctx, e.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil || !slices.ContainsFunc(report.Drift, func(d agent.Drift) bool { return d.Target == clamdConf && d.Reason == "changed" }) {
		t.Fatalf("a hand edit of clamd.conf isn't drift: %+v, %v", report.Drift, err)
	}
	if err := backend.Files.WriteFile(ctx, clamdConf, conf, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if st, err := backend.Units.Status(ctx, freshclamUnit); err != nil || st.ActiveState != "active" {
		t.Fatalf("the signature updater = %+v, %v", st, err)
	}
	if st, err := backend.Units.Status(ctx, clamdUnit); err != nil || st.ActiveState == "active" {
		t.Fatalf("the scanner runs before a scan needs it: %+v, %v", st, err)
	}

	scans, _, err := Scan.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(scans) != 1 {
		t.Fatal(scans, err)
	}
	res, err := m.runScan(ctx, &jobs.Job{ID: store.NewID("job")}, mustJSON(scanArgs{Scan: scans[0].ID, Trigger: "manual"}), quietReporter{})
	if err != nil {
		t.Fatal(err)
	}
	if run := res.(Run); run.Outcome != "found" || run.Found != 1 {
		t.Fatalf("run = %+v", run)
	}
	rows, _ := m.records().list(ctx, recordQuery{Kind: recFinding, All: true})
	found := decodeRows[Finding](rows)
	if len(found) != 1 || found[0].Engine != "clamav" || found[0].Rule != "Eicar-Test-Signature" || found[0].Path != "sites/blog/eicar.com" {
		t.Fatalf("findings = %+v", found)
	}
	if st, _ := backend.Units.Status(ctx, clamdUnit); st.ActiveState != "active" {
		t.Errorf("the scanner wasn't started for the scan: %+v", st)
	}

	// Changing the scan once ClamAV is set up leaves the scanner, which a
	// run may be using, alone.
	spec := scans[0].Spec
	spec.Hour = 3
	e.MustApply(t, changeset.Request{Title: "Change the scan", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Scan.Name(), ID: scans[0].ID, Spec: mustJSON(spec)}}})
	if st, _ := backend.Units.Status(ctx, clamdUnit); st.ActiveState != "active" {
		t.Errorf("changing the scan stopped the scanner: %+v", st)
	}

	// Changing the module's settings has the services that run read them
	// at once: the signature updater checks as often as asked, and the
	// scanner, which no scan uses now, reads the largest file it scans.
	// The panel's reconcile queue runs, as it does in the panel.
	queueCtx, stopQueue := context.WithCancel(ctx)
	queueDone := make(chan struct{})
	go func() {
		defer close(queueDone)
		e.Runner.Run(queueCtx, time.Hour)
	}()
	e.Machine.ResetCalls()
	modID, _ := e.Manager.Resource("security")
	mod, err := modules.Kind.Get(ctx, e.Store, modID)
	if err != nil {
		t.Fatal(err)
	}
	modSpec := mod.Spec
	modSpec.Settings = map[string]any{"signatureChecks": 24, "maxFileMB": 200}
	e.MustApply(t, changeset.Request{Title: "Change the settings", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: modID, Spec: mustJSON(modSpec)}}})
	restarted := func(unit string) bool {
		return slices.ContainsFunc(e.Machine.Calls(), func(c sim.Call) bool { return c.Area == "units" && c.Op == "restart" && c.Target == unit })
	}
	deadline := time.Now().Add(10 * time.Second)
	for !restarted(freshclamUnit) || !restarted(clamdUnit) {
		if time.Now().After(deadline) {
			t.Fatalf("the services weren't restarted to read the new settings: %+v", e.Machine.Calls())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if conf, _ := backend.Files.ReadFile(ctx, freshclamConf, 0); !strings.Contains(string(conf), "Checks 24\n") {
		t.Errorf("freshclam.conf = %q", conf)
	}
	if conf, _ := backend.Files.ReadFile(ctx, clamdConf, 0); !strings.Contains(string(conf), "MaxFileSize 200M\n") {
		t.Errorf("clamd.conf = %q", conf)
	}
	stopQueue()
	<-queueDone
	// Settings as they are restart nothing.
	e.Settle(t)
	e.Machine.ResetCalls()
	if _, err := WriteClamConfig.Call(ctx, e.Agent, clamConfig(settingsFrom(ctx, e.Store), true), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if restarted(freshclamUnit) || restarted(clamdUnit) {
		t.Errorf("unchanged settings restarted a service: %+v", e.Machine.Calls())
	}

	// Uploads of more files than one call of the scanner takes are scanned
	// in batches.
	var uploaded []string
	for i := range maxClamPaths + 1 {
		name := fmt.Sprintf("sites/blog/uploads/f%03d.txt", i)
		put(t, e, files, scope.ID, acct.Spec.Slug, name, "plain text")
		uploaded = append(uploaded, name)
	}
	res, err = m.runScan(ctx, &jobs.Job{ID: store.NewID("job")}, mustJSON(scanArgs{Scan: scans[0].ID, Trigger: "upload", Account: scope.ID, Paths: uploaded}), quietReporter{})
	if err != nil {
		t.Fatalf("a scan of %d uploads = %v", len(uploaded), err)
	}
	if run := res.(Run); run.Outcome != "ok" || run.Files != int64(len(uploaded)) {
		t.Fatalf("the run of the uploads = %+v", run)
	}

	// Once idle a while, the scanner stops, and a dry run of a scan says it
	// would start it without doing so.
	m.now = func() time.Time { return time.Now().Add(clamIdle + time.Minute) }
	m.stopIdleClam(ctx, m.now())
	if st, _ := backend.Units.Status(ctx, clamdUnit); st.ActiveState == "active" {
		t.Errorf("the idle scanner still runs: %+v", st)
	}
	dry, err := ClamScan.Call(ctx, e.Agent, ClamScanInput{Paths: []string{system.AccountDir(acct.Spec.Slug) + "/sites"}}, agent.CallOptions{Check: true})
	if err != nil || !dry.Changed {
		t.Fatalf("a dry run of a scan = %+v, %v", dry, err)
	}
	if st, _ := backend.Units.Status(ctx, clamdUnit); st.ActiveState == "active" {
		t.Errorf("a dry run started the scanner: %+v", st)
	}

	e.MustApply(t, changeset.Request{Title: "No malware scan", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Scan.Name(), ID: scans[0].ID}}})
	for _, unit := range []string{freshclamUnit, clamdUnit} {
		if st, err := backend.Units.Status(ctx, unit); err != nil || st.ActiveState == "active" {
			t.Errorf("%s = %+v, %v once no scan looks for malware", unit, st, err)
		}
	}
}

// The agent moves a file into quarantine only while it holds what it was
// found with, puts it back owned by the account's user without replacing
// a file that is there now, and deletes it for good.
// Without ClamAV installed there's no scanner to stop: the idle check
// takes it as stopped rather than trying again, and warning, every minute.
// Any other failure to stop it is tried again.
func TestIdleCheckWithoutClamAV(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "files")
	e.TurnOn(t, "security")
	// The scheduler stops an idle scanner too, first as it starts, holding
	// the scanner's lock meanwhile; stopped, it leaves the test's calls the
	// only ones.
	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	idleSince := func() time.Time {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.lastScan
	}
	long := time.Now().Add(-2 * clamIdle)
	m.mu.Lock()
	m.lastScan = long
	m.mu.Unlock()

	stopped, stop := context.WithCancel(ctx)
	stop()
	m.stopIdleClam(stopped, time.Now())
	if !idleSince().Equal(long) {
		t.Fatal("a scanner that couldn't be stopped counts as stopped")
	}
	m.stopIdleClam(ctx, time.Now())
	if last := idleSince(); !last.IsZero() {
		t.Errorf("the scanner ClamAV doesn't have is still waited on, since %s", last)
	}
}

func TestQuarantineReleaseAndPurge(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	backend := e.Machine.Backend()
	const slug = "acme"
	if err := backend.Users.CreateUser(ctx, system.User{Name: slug, Home: system.AccountDir(slug), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	dir := "/"
	for _, part := range strings.Split(strings.TrimPrefix(system.AccountDir(slug), "/"), "/") {
		dir = path.Join(dir, part)
		_ = backend.Files.Mkdir(ctx, dir, 0o755, rootOwner)
	}
	file := system.AccountDir(slug) + "/shell.php"
	if err := backend.Files.WriteFile(ctx, file, []byte(wso), 0o640, rootOwner); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(wso))
	const id = "q0123456789abcdef01234567"
	in := QuarantineInput{ID: id, Account: slug, Path: "shell.php", SHA256: hex.EncodeToString(sum[:])}

	stale := in
	stale.SHA256 = strings.Repeat("0", 64)
	if _, err := Quarantine.Call(ctx, e.Agent, stale, agent.CallOptions{}); err == nil {
		t.Fatal("a file that changed since it was found went into quarantine")
	}
	if _, err := backend.Files.Stat(ctx, quarantineFolder(id)+"/file"); err == nil {
		t.Error("a refused file was left in the quarantine")
	}

	// The quarantine lives in the agent's own state, and a link put where
	// it belongs is refused rather than followed.
	if !strings.HasPrefix(QuarantineDir, system.AgentStateDir+"/") {
		t.Fatalf("the quarantine is at %s, outside the agent's state", QuarantineDir)
	}
	if err := backend.Files.RemoveAll(ctx, StateDir); err != nil {
		t.Fatal(err)
	}
	if err := backend.Files.Symlink(ctx, system.AccountDir(slug), StateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Quarantine.Call(ctx, e.Agent, in, agent.CallOptions{}); err == nil {
		t.Fatal("the quarantine followed a link")
	}
	if _, err := backend.Files.Stat(ctx, file); err != nil {
		t.Fatalf("a refused quarantine moved the file: %v", err)
	}
	if err := backend.Files.Remove(ctx, StateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Quarantine.Call(ctx, e.Agent, in, agent.CallOptions{Check: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Files.Stat(ctx, file); err != nil {
		t.Fatalf("a dry run moved the file: %v", err)
	}
	out, err := Quarantine.Call(ctx, e.Agent, in, agent.CallOptions{})
	if err != nil || out.SHA256 != in.SHA256 || out.Mode != 0o640 || !out.Changed {
		t.Fatalf("quarantine = %+v, %v", out, err)
	}
	if _, err := backend.Files.Stat(ctx, file); err == nil {
		t.Fatal("the file is still in the account's folder")
	}
	held, err := backend.Files.Stat(ctx, quarantineFolder(id)+"/file")
	if err != nil || held.Mode.Perm() != 0o600 || held.UID != 0 {
		t.Fatalf("the quarantined copy = %+v, %v", held, err)
	}

	// Putting it back never replaces a file that is there now.
	if err := backend.Files.WriteFile(ctx, file, []byte("<?php echo 1;"), 0o644, rootOwner); err != nil {
		t.Fatal(err)
	}
	back := ReleaseInput{ID: id, Account: slug, Path: "shell.php", Mode: out.Mode}
	if _, err := Release.Call(ctx, e.Agent, back, agent.CallOptions{}); err == nil {
		t.Fatal("putting the file back replaced the one there now")
	}
	if err := backend.Files.Remove(ctx, file); err != nil {
		t.Fatal(err)
	}
	// Nor goes into another account's files, whoever asks.
	if err := backend.Users.CreateUser(ctx, system.User{Name: "other", Home: system.AccountDir("other"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	_ = backend.Files.Mkdir(ctx, system.AccountDir("other"), 0o755, rootOwner)
	elsewhere := back
	elsewhere.Account = "other"
	for _, check := range []bool{true, false} {
		if _, err := Release.Call(ctx, e.Agent, elsewhere, agent.CallOptions{Check: check}); err == nil {
			t.Fatalf("the file went into another account's files (dry run %v)", check)
		}
	}
	if _, err := backend.Files.Stat(ctx, system.AccountDir("other")+"/shell.php"); err == nil {
		t.Fatal("the file is in another account's files")
	}
	if _, err := Release.Call(ctx, e.Agent, back, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	user, err := backend.Users.LookupUser(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	info, err := backend.Files.Stat(ctx, file)
	if err != nil || info.Mode.Perm() != 0o640 || info.UID != user.UID {
		t.Fatalf("the file put back = %+v, %v", info, err)
	}
	if _, err := backend.Files.Stat(ctx, quarantineFolder(id)); err == nil {
		t.Error("the quarantine still holds the file it put back")
	}

	// Deleting it for good, and again once it is gone, which changes
	// nothing.
	if _, err := Quarantine.Call(ctx, e.Agent, QuarantineInput{ID: id, Account: slug, Path: "shell.php"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := Purge.Call(ctx, e.Agent, PurgeInput{ID: id}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("purge = %+v, %v", res, err)
	}
	if _, err := backend.Files.Stat(ctx, quarantineFolder(id)); err == nil {
		t.Error("the quarantined file is still there")
	}
	if res, err := Purge.Call(ctx, e.Agent, PurgeInput{ID: id}, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("purge again = %+v, %v", res, err)
	}

	// Removing the module keeps the quarantine with its data and deletes it
	// without.
	if err := backend.Files.WriteFile(ctx, file, []byte(wso), 0o640, rootOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := Quarantine.Call(ctx, e.Agent, QuarantineInput{ID: id, Account: slug, Path: "shell.php"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if plan, err := m.PlanTransition(ctx, modules.TransitionRequest{Remove: true, KeepData: true}); err != nil || len(plan.Steps) != 0 {
		t.Fatalf("removal keeping data = %+v, %v", plan, err)
	}
	plan, err := m.PlanTransition(ctx, modules.TransitionRequest{Remove: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, plan.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Files.Stat(ctx, StateDir); err == nil {
		t.Error("removing the module without its data left its state")
	}
}

// Integrity monitoring records a baseline the first time, then reports
// what changed, appeared and went, leaving out what its patterns exclude,
// and accepting the changes records a new baseline.
func TestIntegrityBaselineAndChanges(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	backend := e.Machine.Backend()
	const watched = "/etc/racksail-test"
	write := func(name, content string) {
		t.Helper()
		if err := backend.Files.WriteFile(ctx, watched+"/"+name, []byte(content), 0o644, rootOwner); err != nil {
			t.Fatal(err)
		}
	}
	if err := backend.Files.Mkdir(ctx, watched, 0o755, rootOwner); err != nil {
		t.Fatal(err)
	}
	write("a.conf", "one")
	write("b.conf", "two")
	write("noise.log", "noise")
	e.MustApply(t, changeset.Request{Title: "Integrity", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Integrity.Name(), Scope: store.ServerScope(),
		Spec: mustJSON(IntegritySpec{Paths: []string{watched}, Exclude: []string{"*.log"}, Schedule: ScheduleOff}),
	}}})
	objs, _, err := Integrity.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(objs) != 1 {
		t.Fatal(objs, err)
	}
	run := func(baseline bool) any {
		t.Helper()
		res, err := m.runIntegrity(ctx, &jobs.Job{ID: store.NewID("job")}, mustJSON(integrityArgs{Integrity: objs[0].ID, Baseline: baseline}), quietReporter{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if b, ok := run(false).(BaselineSummary); !ok || b.Files != 2 {
		t.Fatalf("the first baseline = %+v", b)
	}

	write("a.conf", "changed")
	if err := backend.Files.Remove(ctx, watched+"/b.conf"); err != nil {
		t.Fatal(err)
	}
	write("c.conf", "new")
	write("noise.log", "more noise")
	c, ok := run(false).(CheckSummary)
	if !ok || c.Changed != 1 || c.Added != 1 || c.Removed != 1 {
		t.Fatalf("check = %+v", c)
	}
	if obj, err := Integrity.Get(ctx, e.Store, objs[0].ID); err != nil || obj.Status.Last == nil || obj.Status.Last.Changed != 1 || obj.Status.Baseline == nil {
		t.Errorf("status = %+v, %v", obj.Status, err)
	}
	// The attention inbox shows the changes to those who may see them, and
	// again once they differ, even when they count the same; a check that
	// finds the same changes leaves a dismissal be.
	inboxItem := func() inbox.Item {
		t.Helper()
		items, err := m.inboxItems(ctx, inbox.Query{All: true, Now: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID == "security.integrity" {
				return it
			}
		}
		t.Fatalf("inbox = %+v", items)
		return inbox.Item{}
	}
	first := inboxItem()
	if first.Access.Permission != PermIntegrityRead || first.Access.Resource != nil {
		t.Errorf("the item's access = %+v", first.Access)
	}
	run(false)
	if again := inboxItem(); again.Version != first.Version {
		t.Errorf("the same changes are a new item: %q, then %q", first.Version, again.Version)
	}
	write("a.conf", "changed again")
	if c, ok := run(false).(CheckSummary); !ok || c.Changed != 1 || c.Added != 1 || c.Removed != 1 {
		t.Fatalf("check = %+v", c)
	}
	if other := inboxItem(); other.Version == first.Version {
		t.Errorf("other changes that count the same keep the version %q", other.Version)
	}

	if b, ok := run(true).(BaselineSummary); !ok || b.Files != 2 {
		t.Fatalf("the accepted baseline = %+v", b)
	}
	if c, ok := run(false).(CheckSummary); !ok || c.Changed+c.Added+c.Removed != 0 {
		t.Fatalf("after accepting = %+v", c)
	}

	// The digests are keyed with a key only root reads, and a file only
	// some may read goes without its size.
	if err := backend.Files.WriteFile(ctx, watched+"/secret.conf", []byte("hunter2"), 0o600, rootOwner); err != nil {
		t.Fatal(err)
	}
	key, err := backend.Files.Stat(ctx, integrityKeyFile)
	if err != nil || key.Mode.Perm() != 0o600 || key.UID != 0 || !strings.HasPrefix(integrityKeyFile, system.AgentStateDir+"/") {
		t.Fatalf("the integrity key = %+v, %v", key, err)
	}
	out, err := HashFiles.Call(ctx, e.Agent, HashInput{Paths: []string{watched}}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	plain := sha256.Sum256([]byte("hunter2"))
	for _, f := range out.Files {
		switch path.Base(f.Path) {
		case "secret.conf":
			if f.Size != 0 || f.Digest == "" || f.Digest == hex.EncodeToString(plain[:]) {
				t.Errorf("the private file = %+v", f)
			}
		case "a.conf":
			if f.Size == 0 {
				t.Errorf("the public file has no size: %+v", f)
			}
		}
	}

	// A new key changes every digest: the checks say contents can't be
	// compared, still compare the rest, and leave the baseline alone until
	// someone accepts a new one.
	if err := backend.Files.Remove(ctx, integrityKeyFile); err != nil {
		t.Fatal(err)
	}
	if _, err := HashFiles.Call(ctx, e.Agent, HashInput{Paths: []string{watched}}, agent.CallOptions{}); err == nil {
		t.Fatal("files were hashed without the key")
	}
	if _, err := EnsureIntegrityKey.Call(ctx, e.Agent, agent.Empty{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if c, ok := run(false).(CheckSummary); !ok || !c.Rekeyed || c.Changed != 0 || c.Added != 1 {
		t.Fatalf("the check with a new key = %+v", c)
	}
	items, err := m.inboxItems(ctx, inbox.Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(items, func(it inbox.Item) bool { return it.Code == "integrity_rekeyed" }) {
		t.Fatalf("inbox = %+v", items)
	}
	if b, ok := run(true).(BaselineSummary); !ok || b.Files != 3 {
		t.Fatalf("the baseline with the new key = %+v", b)
	}
	if c, ok := run(false).(CheckSummary); !ok || c.Rekeyed || c.Changed+c.Added+c.Removed != 0 {
		t.Fatalf("after accepting the new key = %+v", c)
	}
}

// Changing what is watched never absorbs a change: a file left out keeps
// its place in the baseline and is compared again once it is watched
// again, and only files the baseline never covered join it on their own.
func TestIntegrityWatchChangesKeepTheBaseline(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	backend := e.Machine.Backend()
	const watched, more = "/etc/racksail-test", "/etc/racksail-more"
	for _, dir := range []string{watched, more} {
		if err := backend.Files.Mkdir(ctx, dir, 0o755, rootOwner); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, content string) {
		t.Helper()
		if err := backend.Files.WriteFile(ctx, p, []byte(content), 0o755, rootOwner); err != nil {
			t.Fatal(err)
		}
	}
	write(watched+"/sshd", "the real one")
	write(watched+"/motd", "hello")
	write(more+"/cron", "daily")
	spec := IntegritySpec{Paths: []string{watched}, Schedule: ScheduleOff}
	e.MustApply(t, changeset.Request{Title: "Integrity", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Integrity.Name(), Scope: store.ServerScope(), Spec: mustJSON(spec),
	}}})
	objs, _, err := Integrity.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(objs) != 1 {
		t.Fatal(objs, err)
	}
	id := objs[0].ID
	setSpec := func(s IntegritySpec) {
		t.Helper()
		e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Integrity.Name(), ID: id, Spec: mustJSON(s)}}})
	}
	run := func() any {
		t.Helper()
		res, err := m.runIntegrity(ctx, &jobs.Job{ID: store.NewID("job")}, mustJSON(integrityArgs{Integrity: id}), quietReporter{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if b, ok := run().(BaselineSummary); !ok || b.Files != 2 {
		t.Fatalf("the first baseline = %+v", b)
	}

	// Left out, changed, and watched again.
	spec.Exclude = []string{"sshd"}
	setSpec(spec)
	write(watched+"/sshd", "a trojan")
	if c, ok := run().(CheckSummary); !ok || c.Changed+c.Added+c.Removed != 0 {
		t.Fatalf("while left out = %+v", c)
	}
	spec.Exclude = nil
	setSpec(spec)
	c, ok := run().(CheckSummary)
	if !ok || c.Changed != 1 || c.Added+c.Removed != 0 {
		t.Fatalf("once watched again = %+v", c)
	}
	if last, _ := m.checkOf(ctx, id); len(last.Changes) != 1 || path.Base(last.Changes[0].Path) != "sshd" {
		t.Fatalf("changes = %+v", last.Changes)
	}

	// A new folder's files join the baseline, and are checked from then on.
	spec.Paths = []string{watched, more}
	setSpec(spec)
	if c, ok := run().(CheckSummary); !ok || c.Changed != 1 || c.Added != 0 {
		t.Fatalf("with a new folder = %+v", c)
	}
	write(more+"/cron", "hourly")
	if c, ok := run().(CheckSummary); !ok || c.Changed != 2 {
		t.Fatalf("after changing the new folder's file = %+v", c)
	}

	// A file that appears in a folder while it isn't watched is reported
	// once it is watched again, even with changes accepted meanwhile.
	spec.Paths = []string{watched}
	setSpec(spec)
	run()
	write(more+"/backdoor", "nc -l")
	if _, err := m.runIntegrity(ctx, &jobs.Job{ID: store.NewID("job")}, mustJSON(integrityArgs{Integrity: id, Baseline: true}), quietReporter{}); err != nil {
		t.Fatal(err)
	}
	spec.Paths = []string{watched, more}
	setSpec(spec)
	if c, ok := run().(CheckSummary); !ok || c.Changed != 1 || c.Added != 1 {
		t.Fatalf("once the folder is watched again = %+v", c)
	}
	added := ""
	if last, _ := m.checkOf(ctx, id); len(last.Changes) == 2 {
		for _, ch := range last.Changes {
			if ch.Change == "added" {
				added = ch.Path
			}
		}
	}
	if added != more+"/backdoor" {
		t.Fatalf("added %q", added)
	}
}

// While Files and terminal is off, scans wait and say so in their status
// and the attention inbox rather than fail each minute; a run started
// anyway is kept as failed, so the schedule waits for its next time.
func TestScansWaitWhileFilesIsOff(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Scan.Name(), Scope: store.ServerScope(), Spec: mustJSON(ScanSpec{Name: "hourly", WebShells: true, Schedule: ScheduleHourly}),
	}}})
	scans, _, err := Scan.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(scans) != 1 {
		t.Fatal(scans, err)
	}
	id := scans[0].ID
	m.tick(ctx)
	queued := func() int {
		t.Helper()
		list, _, err := e.Queue.List(ctx, jobs.Filter{Type: jobScan, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if n := queued(); n != 0 {
		t.Fatalf("%d scans started while Files and terminal is off", n)
	}
	if got, _ := Scan.Get(ctx, e.Store, id); got.Status.Waiting != waitingFiles {
		t.Fatalf("status = %+v", got.Status)
	}
	items, err := m.inboxItems(ctx, inbox.Query{All: true})
	if err != nil || len(items) != 1 || items[0].Code != "scan_waiting" {
		t.Fatalf("inbox = %+v, %v", items, err)
	}

	if _, err := m.runScan(ctx, &jobs.Job{ID: store.NewID("job")}, mustJSON(scanArgs{Scan: id, Trigger: "manual"}), quietReporter{}); !ErrNoFiles.Is(err) {
		t.Fatalf("a run without Files and terminal = %v", err)
	}
	got, _ := Scan.Get(ctx, e.Store, id)
	if got.Status.Last == nil || got.Status.Last.Outcome != "failed" {
		t.Fatalf("the failed run isn't kept: %+v", got.Status)
	}

	// Back on, the scan stops waiting, and its schedule counts from the
	// failed run.
	e.TurnOn(t, "files")
	m.tick(ctx)
	if got, _ := Scan.Get(ctx, e.Store, id); got.Status.Waiting != "" {
		t.Fatalf("status once Files and terminal is on = %+v", got.Status)
	}
	if n := queued(); n != 0 {
		t.Errorf("%d scans started right after a failed run", n)
	}
}

// A scan that waits when the panel stops runs once it is back, and turning the
// module off ends it.
func TestAScanThatWaitsRunsAfterARestart(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "files")
	e.TurnOn(t, "security")
	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Scan.Name(), Scope: store.ServerScope(), Spec: mustJSON(ScanSpec{Name: "hourly", WebShells: true}),
	}}})
	scans, _, err := Scan.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(scans) != 1 {
		t.Fatal(scans, err)
	}
	later := func(d time.Duration) store.ID {
		t.Helper()
		job, err := e.Services.Jobs.Enqueue(ctx, jobScan, scanArgs{Scan: scans[0].ID, Trigger: "manual"}, jobs.Options{Resource: scans[0].ID, RunAfter: time.Now().Add(d)})
		if err != nil {
			t.Fatal(err)
		}
		return job.ID
	}
	soon := later(300 * time.Millisecond)
	e.Restart(t, nil)
	if j, err := e.Queue.Wait(ctx, soon); err != nil || j.State != jobs.StateSucceeded {
		t.Errorf("after a restart the scan = %+v, %v", j, err)
	}
	never := later(time.Hour)
	e.TurnOff(t, "security")
	if j, err := e.Queue.Get(ctx, never); err != nil || j.State != jobs.StateCanceled {
		t.Errorf("once the module is off the scan = %+v, %v", j, err)
	}
}

// A file uploaded through the file manager is scanned by each scan that
// scans uploads and reads the account's files, and what it finds reaches
// the attention inbox of those who may see the account's files, and no one
// else's.
func TestUploadsAreScannedIntoTheInbox(t *testing.T) {
	files := capabilitiestest.NewFiles()
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(files), m)...)
	e.TurnOn(t, "files")
	e.TurnOn(t, "security")
	scope, other := e.Account(t), e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Scan.Name(), Scope: scope, Spec: mustJSON(ScanSpec{Name: "uploads", WebShells: true, OnUpload: true, Schedule: ScheduleOff}),
	}}})
	put(t, e, files, scope.ID, acct.Spec.Slug, "sites/blog/wp-content/uploads/cache.php", "<?php system($_GET['c']);")
	if err := e.Events.Publish(ctx, events.Event{
		Type: "files.upload.finished", Severity: events.SeverityInfo, Scope: scope,
		Data: mustJSON(filesEvent{Account: scope.ID, Paths: []string{"sites/blog/wp-content/uploads/cache.php"}}),
	}); err != nil {
		t.Fatal(err)
	}
	var found []Finding
	deadline := time.Now().Add(10 * time.Second)
	for len(found) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		rows, _ := m.records().list(ctx, recordQuery{Kind: recFinding, All: true})
		found = decodeRows[Finding](rows)
	}
	if len(found) != 1 || found[0].Rule != "php.exec.request" || found[0].Path != "sites/blog/wp-content/uploads/cache.php" {
		t.Fatalf("findings after the upload = %+v", found)
	}
	e.Settle(t)
	runs, _ := m.records().list(ctx, recordQuery{Kind: recRun, All: true})
	if r := decodeRows[Run](runs); len(r) != 1 || r[0].Trigger != "upload" {
		t.Errorf("runs = %+v", r)
	}

	items, err := m.inboxItems(ctx, inbox.Query{Scopes: []store.Scope{scope}})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Code != "web_shell_found" || items[0].Params["path"] != found[0].Path || items[0].Access.Permission != PermFindingRead {
		t.Fatalf("the account's inbox = %+v", items)
	}
	if items, _ := m.inboxItems(ctx, inbox.Query{Scopes: []store.Scope{other}}); len(items) != 0 {
		t.Errorf("another account's inbox = %+v", items)
	}

	// Marked as safe, it leaves the inbox.
	f := found[0]
	f.State = StateIgnored
	if err := m.putFinding(ctx, f); err != nil {
		t.Fatal(err)
	}
	if items, _ := m.inboxItems(ctx, inbox.Query{All: true}); len(items) != 0 {
		t.Errorf("the inbox after marking it safe = %+v", items)
	}
}

// Files the file manager puts in place otherwise than by uploading them,
// by saving, extracting, copying, moving, renaming or bringing them back
// from the trash, are scanned as uploads are, by each scan that scans new
// files: an archive extracted into a folder that holds the paths a scan
// reads has those paths scanned, and files outside them aren't.
func TestFilesPutInPlaceAreScanned(t *testing.T) {
	files := capabilitiestest.NewFiles()
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(files), m)...)
	e.TurnOn(t, "files")
	e.TurnOn(t, "security")
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Scan.Name(), Scope: scope, Spec: mustJSON(ScanSpec{Name: "sites", WebShells: true, OnUpload: true, Schedule: ScheduleOff, Paths: []string{"sites"}}),
	}}})
	put(t, e, files, scope.ID, acct.Spec.Slug, "sites/blog/saved.php", "<?php system($_GET['c']);")
	put(t, e, files, scope.ID, acct.Spec.Slug, "sites/blog/theme/unpacked.php", "<?php eval($_POST['x']);")
	put(t, e, files, scope.ID, acct.Spec.Slug, "sites/blog/restored.php", "<?php system($_REQUEST['c']);")
	put(t, e, files, scope.ID, acct.Spec.Slug, "private/kept.php", "<?php system($_GET['c']);")
	placed := func(typ string, paths ...string) {
		t.Helper()
		if err := e.Events.Publish(ctx, events.Event{Type: typ, Severity: events.SeverityInfo, Scope: scope,
			Data: mustJSON(filesEvent{Account: scope.ID, Paths: paths})}); err != nil {
			t.Fatal(err)
		}
	}
	findings := func(want int) []Finding {
		t.Helper()
		var found []Finding
		for deadline := time.Now().Add(10 * time.Second); len(found) < want && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
			rows, _ := m.records().list(ctx, recordQuery{Kind: recFinding, All: true})
			found = decodeRows[Finding](rows)
		}
		e.Settle(t)
		rows, _ := m.records().list(ctx, recordQuery{Kind: recFinding, All: true})
		return decodeRows[Finding](rows)
	}

	// Saved, and saved outside what the scan reads.
	placed("files.file.written", "sites/blog/saved.php", "private/kept.php")
	if found := findings(1); len(found) != 1 || found[0].Path != "sites/blog/saved.php" {
		t.Fatalf("findings after saving = %+v", found)
	}
	// Extracted into the account's folder, which holds the sites the
	// scan reads.
	placed("files.file.written", "")
	found := findings(3)
	var paths []string
	for _, f := range found {
		paths = append(paths, f.Path)
	}
	slices.Sort(paths)
	if want := []string{"sites/blog/restored.php", "sites/blog/saved.php", "sites/blog/theme/unpacked.php"}; !slices.Equal(paths, want) {
		t.Fatalf("findings after extracting = %v", paths)
	}
	// Brought back from the trash.
	placed("files.file.restored", "sites/blog/restored.php")
	var r []Run
	for deadline := time.Now().Add(10 * time.Second); len(r) < 3 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		runs, _ := m.records().list(ctx, recordQuery{Kind: recRun, All: true})
		r = decodeRows[Run](runs)
	}
	if len(r) != 3 {
		t.Fatalf("runs = %+v", r)
	}
	for _, run := range r {
		if run.Trigger != "files" {
			t.Errorf("a run of new files the file manager put in place was started by %q", run.Trigger)
		}
	}
}

// What a scan finds shows once in the attention inbox, as the module's own
// item, not again as the alert of its event, and goes once the file is
// quarantined.
func TestFindingsShowOnceInTheInbox(t *testing.T) {
	files := capabilitiestest.NewFiles()
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(files), m)...)
	e.TurnOn(t, "files")
	e.TurnOn(t, "security")
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Scan.Name(), Scope: scope, Spec: mustJSON(ScanSpec{Name: "uploads", WebShells: true, OnUpload: true, Schedule: ScheduleOff}),
	}}})
	put(t, e, files, scope.ID, acct.Spec.Slug, "sites/blog/cache.php", "<?php system($_GET['c']);")
	if err := e.Events.Publish(ctx, events.Event{Type: "files.upload.finished", Severity: events.SeverityInfo, Scope: scope,
		Data: mustJSON(filesEvent{Account: scope.ID, Paths: []string{"sites/blog/cache.php"}})}); err != nil {
		t.Fatal(err)
	}
	var found []Finding
	for deadline := time.Now().Add(10 * time.Second); len(found) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		rows, _ := m.records().list(ctx, recordQuery{Kind: recFinding, All: true})
		found = decodeRows[Finding](rows)
	}
	e.Settle(t)
	if len(found) != 1 {
		t.Fatalf("findings = %+v", found)
	}
	sources := []inbox.Registration{{Name: "alerts", Source: inbox.Alerts{Events: e.Events}}}
	for _, r := range m.InboxSources(e.Services) {
		r.Owner = "security"
		sources = append(sources, r)
	}
	box := inbox.New(t.Context(), inbox.Options{Sources: sources})
	about := func() []string {
		t.Helper()
		res, err := box.List(ctx, inbox.Query{All: true}, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range res.Items {
			if it.Params["path"] == found[0].Path || (it.Event != nil && it.Event.Type == EventFindingCreated) {
				out = append(out, it.ID)
			}
		}
		return out
	}
	if got := about(); len(got) != 1 || got[0] != "security.finding/"+found[0].ID {
		t.Errorf("the inbox shows the finding as %v", got)
	}
	f := found[0]
	if _, err := m.quarantine(ctx, &f, "test"); err != nil {
		t.Fatal(err)
	}
	if err := m.putFinding(ctx, f); err != nil {
		t.Fatal(err)
	}
	if got := about(); len(got) != 0 {
		t.Errorf("the inbox still shows a quarantined finding as %v", got)
	}
}

// What a scan reads of files put at a path: all of them below one of its
// paths, and otherwise its paths below them.
func TestWithin(t *testing.T) {
	for _, c := range []struct {
		p     string
		roots []string
		want  []string
	}{
		{"sites/blog/a.php", nil, []string{"sites/blog/a.php"}},
		{"", nil, []string{""}},
		{"sites/blog/a.php", []string{"sites"}, []string{"sites/blog/a.php"}},
		{"sites", []string{"sites"}, []string{"sites"}},
		{"", []string{"sites", "public_html"}, []string{"sites", "public_html"}},
		{"sites", []string{"sites/blog", "sitesmore", "mail"}, []string{"sites/blog"}},
		{"private/a.php", []string{"sites"}, nil},
	} {
		if got := within(c.p, c.roots); !slices.Equal(got, c.want) {
			t.Errorf("within(%q, %q) = %q, want %q", c.p, c.roots, got, c.want)
		}
	}
}

// A burst of uploads past what the subscription holds is read back from
// the timeline, each upload handed over once.
func TestDroppedUploadsAreCaughtUp(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	feed := followFiles(ctx, m.services())
	if feed == nil || feed.log == nil {
		t.Fatal("the uploads aren't followed from the timeline")
	}
	defer feed.sub.Close()
	const burst = 300
	for i := range burst {
		if err := e.Events.Publish(ctx, events.Event{
			Type: eventUploadFinished, Severity: events.SeverityInfo, Scope: store.ServerScope(),
			Data: mustJSON(filesEvent{Paths: []string{fmt.Sprintf("u%d", i)}}),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if feed.sub.Dropped() == 0 {
		t.Fatal("the burst fit the subscription")
	}
	seen := map[int64]bool{}
	handle := func(ev events.Event) {
		if seen[ev.Seq] {
			t.Fatalf("upload %d handed over twice", ev.Seq)
		}
		seen[ev.Seq] = true
	}
	for len(feed.sub.C) > 0 {
		ev := <-feed.sub.C
		if feed.take(ev) {
			handle(ev)
		}
		if err := feed.catchUp(ctx, handle); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != burst {
		t.Fatalf("%d of %d uploads handed over", len(seen), burst)
	}
}
