package backups

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer/setupapi"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// stateArchive is a copy of the panel's state as a backup of the server
// holds it, with the files given, by name.
func stateArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// readStateArchive reads a copy of the panel's state, by name.
func readStateArchive(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = body
	}
}

// statePanel stands in for the panel's state with a copy whose database
// says what it is.
type statePanel struct{ db string }

// The databases that a panel can't go on with.
const (
	newerPanel  = "a newer panel's database"
	brokenState = "no database at all"
)

func (p statePanel) Save(ctx context.Context, w io.Writer) error {
	_, err := w.Write(stateArchiveBytes(map[string]string{
		stateDatabase: p.db, stateSecrets + "/bkdst_1/password": "sealed", stateKeyFile: "the old key", stateCredential: "the sealed key",
	}))
	return err
}

func (statePanel) Reads(_ context.Context, database string) (bool, error) {
	data, err := os.ReadFile(database)
	if err == nil && string(data) == brokenState {
		err = errors.New("file is not a database")
	}
	return string(data) != newerPanel, err
}

// stateArchiveBytes is stateArchive outside a test.
func stateArchiveBytes(files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = io.WriteString(tw, body)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// The panel's state names the setup wizard's progress file itself, so
// that backups doesn't link the setup API, and it has to be the file the
// wizard keeps its progress in.
func TestPanelStateNamesTheWizardsProgressFile(t *testing.T) {
	if stateSetup != setupapi.ProgressFile {
		t.Errorf("the panel's state keeps the wizard's progress as %q, but the wizard keeps it in %q", stateSetup, setupapi.ProgressFile)
	}
}

// The running panel's state is copied from its SQLite database as it is
// at one moment, with its secrets as they are kept, their key file, and
// the credential the key is sealed in.
func TestLivePanelSavesItsState(t *testing.T) {
	dir := t.TempDir()
	db, err := store.OpenDB(ctx, filepath.Join(dir, stateDatabase))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	reg := store.NewKindRegistry()
	sq, err := store.NewSQLite(ctx, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, stateSecrets, "bkdst_1"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{stateSecrets + "/bkdst_1/password": "sealed", stateKeyFile: "a key", setupapi.ProgressFile: `{"finished":true}`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	machine := newMachine()
	local := agent.NewLocal(machine.Backend(), quiet)
	if _, err := agent.SealCredential.Call(ctx, local, agent.SealCredentialInput{Name: secrets.CredentialName, Value: []byte("the sealed key")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := machine.Backend().Users.CreateUser(ctx, system.User{Name: "racksail-mail", Home: "/nonexistent", System: true}); err != nil {
		t.Fatal(err)
	}

	m := New()
	svc := &modules.Services{Store: sq, Agent: local}
	svc.Config.Paths.State = dir
	st, ok := m.stater(svc).(livePanel)
	if !ok {
		t.Fatalf("the panel's state is copied by %T", m.stater(svc))
	}
	var buf bytes.Buffer
	if err := st.Save(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	files := readStateArchive(t, buf.Bytes())
	if got := string(files[stateUsers]); got != `{"users":{"racksail-mail":799},"groups":{"racksail-mail":799}}` {
		t.Errorf("the copy holds the users of its services as %s", got)
	}
	if string(files[stateSecrets+"/bkdst_1/password"]) != "sealed" || string(files[stateKeyFile]) != "a key" || string(files[stateCredential]) != "the sealed key" {
		t.Errorf("the copy holds %v", keysOf(files))
	}
	// The setup wizard's progress comes too, so the restored panel doesn't
	// offer the wizard again.
	if string(files[setupapi.ProgressFile]) != `{"finished":true}` {
		t.Errorf("the copy holds the wizard's progress as %q", files[setupapi.ProgressFile])
	}
	copied := filepath.Join(t.TempDir(), "copy.db")
	if err := os.WriteFile(copied, files[stateDatabase], 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := store.OpenDB(ctx, copied)
	if err != nil {
		t.Fatalf("the copy of the database doesn't open: %v", err)
	}
	again.Close()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".backup-") {
			t.Errorf("copying the state left %s behind", e.Name())
		}
	}

	// Without a database the module can copy, the panel's state isn't
	// backed up.
	if st := m.stater(&modules.Services{Store: store.NewMemory(reg)}); st != nil {
		t.Errorf("a panel without SQLite copies its state with %T", st)
	}
}

func keysOf(files map[string][]byte) []string {
	var out []string
	for k := range files {
		out = append(out, k)
	}
	return out
}

// Putting a restored panel's state in place keeps the running state
// aside, puts the restored database, secrets and key file in place, seals
// the key again for this machine and leaves the restored panel a marker
// to finish with; a copy holding anything else is refused untouched.
func TestRestorePanelState(t *testing.T) {
	machine := newMachine()
	local := agent.NewLocal(machine.Backend(), quiet)
	files := machine.Backend().Files
	write := func(p, body string) {
		t.Helper()
		if _, err := agent.EnsureDir.Call(ctx, local, agent.EnsureDirInput{Path: filepath.Dir(p), Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := files.WriteFile(ctx, p, []byte(body), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string {
		data, err := files.ReadFile(ctx, p, 0)
		if err != nil {
			return ""
		}
		return string(data)
	}
	write(system.StateDir+"/"+stateDatabase, "the new panel's database")
	write(system.StateDir+"/"+stateSecrets+"/new/secret", "new")
	write(system.StateDir+"/"+setupapi.ProgressFile, "the new panel's wizard")
	archive := StagingDir + "/server-restore/state.tar.gz"
	marker := &ServerRestoreMarker{Snapshot: strings.Repeat("ab", 32), Location: "/mnt/racksail/backups", Time: time.Now().UTC().Truncate(time.Second),
		Server: ServerData{Paths: []string{"/srv/racksail/shared"}}}

	write(archive, string(stateArchive(t, map[string]string{stateDatabase: "db", "etc/passwd": "root"})))
	if _, err := RestorePanelState.Call(ctx, local, PanelStateInput{Archive: archive, Marker: marker}, agent.CallOptions{}); !ErrServerRestore.Is(err) {
		t.Errorf("a copy of the state holding more than the panel's: %v", err)
	}
	write(archive, string(stateArchive(t, map[string]string{stateSecrets + "/a": "x"})))
	if _, err := RestorePanelState.Call(ctx, local, PanelStateInput{Archive: archive, Marker: marker}, agent.CallOptions{}); !ErrServerRestore.Is(err) {
		t.Errorf("a copy of the state without its database: %v", err)
	}
	if _, err := RestorePanelState.Call(ctx, local, PanelStateInput{Archive: "/tmp/state.tar.gz", Marker: marker}, agent.CallOptions{}); err == nil {
		t.Error("a copy of the state from outside the staging")
	}
	if read(system.StateDir+"/"+stateDatabase) != "the new panel's database" || read(markerFile) != "" {
		t.Fatal("a refused copy changed the panel's state")
	}

	write(archive, string(stateArchive(t, map[string]string{
		stateDatabase: "the old panel's database", stateSecrets + "/bkdst_1/password": "old", stateKeyFile: "the old key", stateCredential: "the old sealed key",
		setupapi.ProgressFile: "the old panel's wizard", stateUsers: `{"users":{"racksail-share-anna":640},"groups":{"racksail-share-anna":640,"racksail-shares":641}}`,
	})))
	machine.ResetCalls()
	if _, err := RestorePanelState.Call(ctx, local, PanelStateInput{Archive: archive, Marker: marker}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	startsAgain(t, machine)
	// From the first of it to the last, the users, nothing can start it.
	calls := machine.Calls()
	first := slices.IndexFunc(calls, func(c sim.Call) bool {
		return c.Area == "files" && strings.Contains(c.Target, system.StateDir+"/"+stateDatabase)
	})
	last := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "users" && strings.Contains(c.Target, "racksail-share-anna") })
	for _, unit := range []string{system.PanelSocketUnit, system.AddonsSocketUnit, system.PanelUnit} {
		stop, start := slices.Index(calls, sim.Call{Area: "units", Op: "stop", Target: unit}), slices.Index(calls, sim.Call{Area: "units", Op: "start", Target: unit})
		if stop < 0 || stop > first || first > last || last > start {
			t.Errorf("%s stops as %d and starts as %d, and the state is replaced from %d to %d", unit, stop, start, first, last)
		}
	}
	if _, err := files.Stat(ctx, restoredState); err == nil || read(system.StateDir+"/"+stateDatabase) != "the old panel's database" {
		t.Errorf("the panel starts on %q", read(system.StateDir+"/"+stateDatabase))
	}
	if read(system.StateDir+"/"+stateSecrets+"/bkdst_1/password") != "old" || read(system.StateDir+"/"+stateKeyFile) != "the old key" {
		t.Error("the restored secrets aren't in place")
	}
	if read(system.StateDir+"/"+stateSecrets+"/new/secret") != "" {
		t.Error("the new panel's secrets stayed among the restored ones")
	}
	if got := read(system.StateDir + "/" + setupapi.ProgressFile); got != "the old panel's wizard" {
		t.Errorf("the wizard's progress in place is %q", got)
	}
	if read(system.RestoredStateFile) == "" {
		t.Error("nothing tells the panel that its state came from a backup")
	}
	// Files of the old server name their owners by these.
	users := machine.Backend().Users
	if u, err := users.LookupUser(ctx, "racksail-share-anna"); err != nil || u.UID != 640 || u.GID != 640 {
		t.Errorf("the user of a share is %+v, %v", u, err)
	}
	if g, err := users.LookupGroup(ctx, "racksail-shares"); err != nil || g.GID != 641 {
		t.Errorf("the shares' group is %+v, %v", g, err)
	}
	cred, err := agent.UnsealCredential.Call(ctx, local, agent.CredentialInput{Name: secrets.CredentialName}, agent.CallOptions{})
	if err != nil || string(cred.Value) != "the old sealed key" {
		t.Errorf("the key sealed for this machine = %q, %v", cred.Value, err)
	}
	var got ServerRestoreMarker
	if err := json.Unmarshal([]byte(read(markerFile)), &got); err != nil || got.Snapshot != marker.Snapshot || !got.Time.Equal(marker.Time) || len(got.Server.Paths) != 1 {
		t.Errorf("the marker = %+v, %v", got, err)
	}
	list, err := agent.ListDir.Call(ctx, local, agent.PathInput{Path: WorkDir}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	aside := ""
	for _, e := range list.Entries {
		if strings.HasPrefix(filepath.Base(e.Path), "replaced-") {
			aside = e.Path
		}
	}
	if aside == "" || read(aside+"/"+stateDatabase) != "the new panel's database" || read(aside+"/"+stateSecrets+"/new/secret") != "new" ||
		read(aside+"/"+setupapi.ProgressFile) != "the new panel's wizard" {
		t.Errorf("the replaced state wasn't kept aside: %q", aside)
	}
}

// startsAgain waits until the agent starts the panel, which it does last.
func startsAgain(t *testing.T, machine *sim.Machine) {
	t.Helper()
	eventually(t, "the panel started again", func() bool {
		return slices.Contains(machine.Calls(), sim.Call{Area: "units", Op: "start", Target: panelUnit})
	})
}

// A panel whose restored state can't be put in place, as when the disk is
// full or the running one can't be stopped, starts as it was.
func TestRestorePanelStateGoesBack(t *testing.T) {
	restored := map[string]string{
		stateDatabase: "the old panel's database", stateSecrets + "/bkdst_1/password": "old", stateKeyFile: "the old key", stateCredential: "the old sealed key",
		setupapi.ProgressFile: "the old panel's wizard",
	}
	for name, fails := range map[string]struct {
		op, target string
		times      int
	}{
		"stopping the panel":   {"units.stop", panelUnit, 10},
		"placing the database": {"files.write", system.StateDir + "/" + stateDatabase, 1},
		"placing the key":      {"files.write", system.StateDir + "/" + stateKeyFile, 1},
		"sealing the key":      {"files.write", system.CredstoreDir + "/" + secrets.CredentialName, 1},
	} {
		t.Run(name, func(t *testing.T) {
			machine := newMachine()
			local := agent.NewLocal(machine.Backend(), quiet)
			// The new panel's wizard never ran, so its state has less.
			was := files{stateDatabase: "the new panel's database", stateDatabase + "-wal": "its log", stateSecrets + "/new/secret": "new", stateKeyFile: "the new key"}
			put(t, machine, system.StateDir, was)
			credential := agent.CredentialInput{Name: secrets.CredentialName}
			if _, err := agent.SealCredential.Call(ctx, local, agent.SealCredentialInput{Name: credential.Name, Value: []byte("the new sealed key")}, agent.CallOptions{}); err != nil {
				t.Fatal(err)
			}
			archive := StagingDir + "/server-restore/state.tar.gz"
			put(t, machine, path.Dir(archive), files{path.Base(archive): string(stateArchive(t, restored))})
			for range fails.times {
				machine.FailNext(fails.op, fails.target, errors.New("no space left on device"))
			}
			if _, err := RestorePanelState.Call(ctx, local, PanelStateInput{Archive: archive, Marker: &ServerRestoreMarker{Snapshot: strings.Repeat("ab", 32), Location: "/backups"}}, agent.CallOptions{}); err != nil {
				t.Fatal(err)
			}
			startsAgain(t, machine)
			got := below(t, machine, system.StateDir)
			maps.DeleteFunc(got, func(name, _ string) bool { return strings.HasPrefix(name, "backups/") })
			if !maps.Equal(got, was) {
				t.Errorf("the panel starts with %v", got)
			}
			if cred, err := agent.UnsealCredential.Call(ctx, local, credential, agent.CallOptions{}); err != nil || string(cred.Value) != "the new sealed key" {
				t.Errorf("the key sealed for this machine is %q (%v)", cred.Value, err)
			}
			if _, err := machine.Backend().Files.Stat(ctx, markerFile); err == nil {
				t.Error("the panel would finish a restore that didn't happen")
			}
		})
	}
}

// Restoring a server from a backup of it brings back the panel's state,
// which restarts the panel as the old one; that panel then puts back each
// account's data from the same run's backups, and the server's own from
// the backup of the server. The credentials the restore was given are
// forgotten once its job ends, however it does.
func TestServerRestorePutsTheServerBack(t *testing.T) {
	te := newEnv(t)
	te.m.panelState = statePanel{db: "the old panel's database"}
	key := te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	te.write(t, "/srv/racksail/shared", map[string]string{"notes.txt": "the server's own"})
	pol := te.policy(t, PolicySpec{Name: "everything", Target: Target{Server: true, AllAccounts: true, Paths: []string{"/srv/racksail/shared"}},
		Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "changed since"})
	te.write(t, "/srv/racksail/shared", map[string]string{"notes.txt": "changed since"})
	te.advance(time.Hour)

	src := ServerSource{Destination: DestinationSpec{Name: "offsite", Type: TypeLocal}, Key: key}
	backups, _, err := te.m.serverBackups(ctx, te.Services, src)
	if err != nil || len(backups) != 1 {
		t.Fatalf("server backups = %+v, %v", backups, err)
	}
	out, err := te.m.startServerRestore(ctx, te.Services, src, backups[0].Snapshot, false)
	if err != nil || out.Body.Job == "" {
		t.Fatalf("the restore = %+v, %v", out, err)
	}
	job := te.wait(t, out.Body.Job)
	if job.State != jobs.StateSucceeded {
		t.Fatalf("the restore's job = %s %+v", job.State, job.Error)
	}
	if sourceKept(t, te, job) {
		t.Error("the restore's credentials are kept after its job")
	}
	if te.exists(StagingDir + "/server-restore") {
		t.Error("the old server's secrets stay behind")
	}
	eventually(t, "the panel's state in place", func() bool {
		return te.read(t, system.StateDir+"/"+stateDatabase) == "the old panel's database"
	})
	var marker ServerRestoreMarker
	if err := json.Unmarshal([]byte(te.read(t, markerFile)), &marker); err != nil || marker.Snapshot != backups[0].Snapshot ||
		len(marker.Server.Paths) != 1 || marker.Server.Paths[0] != "/srv/racksail/shared" {
		t.Fatalf("the marker = %+v, %v", marker, err)
	}

	// The restored panel starts and finishes the restore.
	te.startsAgain()
	te.comesBack(t)
	if te.exists(markerFile) {
		t.Error("the marker outlived the restore")
	}
	if site, notes := te.read(t, siteDir(slug, "blog")+"/index.html"), te.read(t, "/srv/racksail/shared/notes.txt"); site != "hello" || notes != "the server's own" {
		t.Errorf("back are %q and %q", site, notes)
	}
	restores, err := listAll(ctx, te.Store, Restore.Name(), nil)
	if err != nil {
		t.Fatal(err)
	}
	scopes := map[store.Scope]bool{}
	for _, res := range restores {
		scopes[res.Scope] = true
	}
	if !scopes[scope] || !scopes[store.ServerScope()] {
		t.Errorf("the restores went to %v", scopes)
	}

	// A restore whose job ends without running, as when it is canceled
	// while it waits, forgets its credentials too.
	ref, err := te.m.keepSource(ctx, te.Services, src)
	if err != nil {
		t.Fatal(err)
	}
	canceled := &jobs.Job{ID: store.NewID("job"), Type: jobServerRestore, State: jobs.StateCanceled, Args: mustJSON(serverRestoreArgs{Ref: ref, Snapshot: backups[0].Snapshot})}
	if !sourceKept(t, te, canceled) {
		t.Fatal("the source wasn't kept for the job")
	}
	te.m.serverRestoreEnded(ctx, canceled)
	if sourceKept(t, te, canceled) {
		t.Error("a canceled restore's credentials are kept")
	}
}

// A backup whose panel this one can't go on as is refused while the new
// server still has the panel it was installed with.
func TestServerRestoreChecksThePanelFirst(t *testing.T) {
	for _, tc := range []struct{ name, db, reason string }{
		{"of a newer Racksail", newerPanel, "newer version of Racksail"},
		{"damaged", brokenState, "can't be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newEnv(t)
			te.m.panelState = statePanel{db: tc.db}
			key := te.key(t)
			dest := te.destination(t, "offsite")
			pol := te.policy(t, PolicySpec{Name: "everything", Target: Target{Server: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
			if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
				t.Fatalf("the backup = %+v", rec)
			}
			src := ServerSource{Destination: DestinationSpec{Name: "offsite", Type: TypeLocal}, Key: key}
			backups, _, err := te.m.serverBackups(ctx, te.Services, src)
			if err != nil || len(backups) != 1 {
				t.Fatalf("server backups = %+v, %v", backups, err)
			}
			out, err := te.m.startServerRestore(ctx, te.Services, src, backups[0].Snapshot, false)
			if err != nil {
				t.Fatal(err)
			}
			job := te.wait(t, out.Body.Job)
			if job.State != jobs.StateFailed || job.Error.Code != ErrServerRestore.Code || !strings.Contains(job.Error.Message, tc.reason) {
				t.Errorf("the restore's job = %s %+v", job.State, job.Error)
			}
			if te.exists(markerFile) || te.exists(system.StateDir+"/"+stateDatabase) || te.exists(restoredState) {
				t.Error("the panel's state was replaced all the same")
			}
			if te.exists(StagingDir + "/server-restore") {
				t.Error("the old server's secrets stay behind")
			}
			if sourceKept(t, te, job) {
				t.Error("the restore's credentials are kept after its job")
			}
		})
	}
}

// sourceKept reports whether what a server's restore was given is still
// kept for its job.
func sourceKept(t *testing.T, te *testEnv, job *jobs.Job) bool {
	t.Helper()
	var args serverRestoreArgs
	if err := json.Unmarshal(job.Args, &args); err != nil || args.Ref == "" {
		t.Fatalf("the restore's job names no source: %s, %v", job.Args, err)
	}
	_, err := te.Services.Secrets.Get(ctx, secrets.NewRef(args.Ref, "source"))
	return err == nil
}
