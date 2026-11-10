package security

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var ctx = context.Background()

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

// lifecycleDeps are stand-ins of the modules the security module uses.
func lifecycleDeps(files *capabilitiestest.Files) []modules.Module {
	return []modules.Module{
		modulestest.StandIn("files", capabilities.Files.Provide(files)),
		modulestest.StandIn("web"),
	}
}

// TestLifecycle turns the module on, which installs nothing, uses it with
// a web-shell scan and integrity monitoring, which need nothing installed,
// and removes it: nothing it wrote or started is left.
func TestLifecycle(t *testing.T) {
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{
				{Op: changeset.OpCreate, Kind: Scan.Name(), Scope: store.ServerScope(), Spec: mustJSON(ScanSpec{Name: "nightly", WebShells: true, Schedule: ScheduleOff})},
				{Op: changeset.OpCreate, Kind: Integrity.Name(), Scope: store.ServerScope(), Spec: mustJSON(IntegritySpec{Paths: []string{"/etc"}, Schedule: ScheduleOff})},
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			scans, _, err := Scan.List(ctx, e.Store, store.Query{Limit: 10})
			if err != nil || len(scans) != 1 || scans[0].Status.Phase != store.PhaseReady {
				t.Fatalf("scans = %+v, %v", scans, err)
			}
		},
	}, lifecycleDeps(capabilitiestest.NewFiles())...)
}

type quietReporter struct{}

func (quietReporter) Progress(done, total int64, message string)        {}
func (quietReporter) Log(level slog.Level, message string, args ...any) {}

const wso = "<?php\n// Web Shell by oRb\n$auth_pass = '';\n"

// put writes a file both where scans read it and on the simulated server,
// where the agent moves it into quarantine.
func put(t *testing.T, e *modulestest.Env, files *capabilitiestest.Files, acct store.ID, slug, name, content string) {
	t.Helper()
	if err := files.MakeDir(ctx, acct, path.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := files.Create(ctx, acct, name, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte(content))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	machine := e.Machine.Backend().Files
	full := path.Join(system.AccountDir(slug), name)
	dir := "/"
	for _, part := range strings.Split(strings.TrimPrefix(path.Dir(full), "/"), "/") {
		dir = path.Join(dir, part)
		_ = machine.Mkdir(ctx, dir, 0o755, system.Owner{User: "root", Group: "root"})
	}
	if err := machine.WriteFile(ctx, full, []byte(content), 0o644, system.Owner{User: "root", Group: "root"}); err != nil {
		t.Fatal(err)
	}
}

// A scan finds a web shell in an account's files and quarantines it; the
// file is gone from the account's folder and kept where only root reads
// it, and a deploy of an upload holding a shell is refused.
func TestScanQuarantinesAndDeploysAreChecked(t *testing.T) {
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
	slug := acct.Spec.Slug
	put(t, e, files, scope.ID, slug, "sites/blog/wp-content/uploads/thumb.php", wso)
	put(t, e, files, scope.ID, slug, "sites/blog/index.php", "<?php require 'wp-blog-header.php';\n")

	e.MustApply(t, changeset.Request{Title: "Scan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Scan.Name(), Scope: scope, Spec: mustJSON(ScanSpec{Name: "mine", WebShells: true, Quarantine: true, Schedule: ScheduleOff}),
	}}})
	scans, _, err := Scan.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(scans) != 1 {
		t.Fatal(scans, err)
	}
	args := mustJSON(scanArgs{Scan: scans[0].ID, Trigger: "manual"})
	res, err := m.runScan(ctx, &jobs.Job{ID: store.NewID("job")}, args, quietReporter{})
	if err != nil {
		t.Fatal(err)
	}
	run := res.(Run)
	if run.Outcome != "found" || run.Found != 1 || run.Quarantined != 1 || run.Files != 2 {
		t.Fatalf("run = %+v", run)
	}
	rows, _ := m.records().list(ctx, recordQuery{Kind: recFinding, All: true})
	found := decodeRows[Finding](rows)
	if len(found) != 1 || found[0].State != StateQuarantined || found[0].Rule != "php.shell.wso" || found[0].Quarantine == "" {
		t.Fatalf("findings = %+v", found)
	}
	machine := e.Machine.Backend().Files
	if _, err := machine.Stat(ctx, path.Join(system.AccountDir(slug), "sites/blog/wp-content/uploads/thumb.php")); err == nil {
		t.Error("the shell is still in the account's folder")
	}
	held, err := machine.ReadFile(ctx, quarantineFolder(found[0].Quarantine)+"/file", 0)
	if err != nil || string(held) != wso {
		t.Errorf("the quarantine holds %q, %v", held, err)
	}
	if got, _ := Scan.Get(ctx, e.Store, scans[0].ID); got.Status.Last == nil || got.Status.Last.Found != 1 || got.Status.Open != 0 {
		t.Errorf("status = %+v", got.Status)
	}

	// A deploy of an upload that holds a shell is refused, and a clean one
	// goes ahead.
	for _, c := range []struct {
		name, content string
		refused       bool
	}{{"bad.zip", "<?php @eval($_POST['x']);", true}, {"good.zip", "<?php echo 'hello';", false}} {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		f, _ := zw.Create("public/index.php")
		f.Write([]byte(c.content))
		zw.Close()
		put(t, e, files, scope.ID, slug, "sites/blog/.racksail/uploads/"+c.name, buf.String())
		err := m.checkDeploy(ctx, &hooks.Context{Change: &changeset.ResourceChange{
			Op: changeset.OpAction, Action: "deploy", Kind: "web.site", ID: store.NewID("site"), Scope: scope,
			After: mustJSON(map[string]any{"name": "blog"}), Input: mustJSON(map[string]any{"upload": c.name}),
		}})
		if refused := ErrWebShell.Is(err); refused != c.refused {
			t.Errorf("deploy of %s: %v", c.name, err)
		}
	}
}
