package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/containers"
)

// turnOn turns a module on.
func (s *stickServer) turnOn(id string) {
	s.t.Helper()
	res, ok := s.core.services.Modules.Resource(id)
	if !ok {
		s.t.Fatalf("there is no module %s", id)
	}
	if s.core.manager.State(id) == modules.StateOff {
		s.must(changeset.Change{Op: changeset.OpAction, Kind: modules.Kind.Name(), ID: res, Action: "turn_on"})
	}
}

// create makes a resource of the server's.
func (s *stickServer) create(kind, prefix string, spec any, secrets map[string]string) store.ID {
	s.t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		s.t.Fatal(err)
	}
	id := store.NewID(prefix)
	s.must(changeset.Change{Op: changeset.OpCreate, Kind: kind, ID: id, Scope: store.ServerScope(), Spec: raw, Secrets: secrets})
	return id
}

// post sends something to the panel's API as its developer, and reads what
// it answers into out.
func (s *stickServer) post(path string, body, out any) {
	s.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	s.ask(http.MethodPost, path, raw, out)
}

// ask asks the panel's API something as its developer.
func (s *stickServer) ask(method, path string, body []byte, out any) {
	s.t.Helper()
	dev, err := s.core.identity.Developer(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	server, err := s.core.apiServer(identity.DevAuthenticator{Service: s.core.identity, User: dev}, true)
	if err != nil {
		s.t.Fatal(err)
	}
	defer server.Close()
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	answer, _ := io.ReadAll(rec.Body)
	if rec.Code >= 300 {
		s.t.Fatalf("%s %s: %d %s", method, path, rec.Code, answer)
	}
	if err := json.Unmarshal(answer, out); err != nil {
		s.t.Fatal(err)
	}
}

// done waits for a job, which must succeed.
func (s *stickServer) done(id store.ID) *jobs.Job {
	s.t.Helper()
	job, err := s.core.queue.Wait(s.t.Context(), id)
	if err != nil || job.State != jobs.StateSucceeded {
		s.t.Fatalf("the job = %+v (%v)", job, err)
	}
	return job
}

// jobsOf returns the jobs of a type, newest first.
func (s *stickServer) jobsOf(typ string) []*jobs.Job {
	s.t.Helper()
	list, _, err := s.core.queue.List(s.t.Context(), jobs.Filter{Type: typ, Limit: 100})
	if err != nil {
		s.t.Fatal(err)
	}
	return list
}

// copyFiles copies a directory of a simulated server to another.
func copyFiles(t *testing.T, from, to *sim.Machine, dir string) {
	t.Helper()
	list, err := from.Backend().Files.ReadDir(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	client := agent.NewLocal(to.Backend(), slog.New(slog.DiscardHandler))
	if _, err := agent.EnsureDir.Call(t.Context(), client, agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.IsDir() {
			copyFiles(t, from, to, e.Path)
			continue
		}
		data, err := from.Backend().Files.ReadFile(t.Context(), e.Path, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := to.Backend().Files.WriteFile(t.Context(), e.Path, data, 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
}

// takeState gives the panel of a simulated server the state the agent put in
// its place there: racksail dev keeps its own elsewhere.
func (s *stickServer) takeState() {
	s.t.Helper()
	files := s.machine.Backend().Files
	// The agent starts the panel once all of it is there.
	s.wait("the restored panel's state", func() bool {
		if _, err := files.Stat(s.t.Context(), system.RestoredStateFile); err != nil {
			return false
		}
		st, err := s.machine.Backend().Units.Status(s.t.Context(), system.PanelUnit)
		return err == nil && st.Active()
	})
	s.close(s.t.Context())
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "secrets"} {
		if err := os.RemoveAll(filepath.Join(s.cfg.Paths.State, name)); err != nil {
			s.t.Fatal(err)
		}
	}
	var take func(dir string)
	take = func(dir string) {
		list, err := files.ReadDir(s.t.Context(), dir)
		if err != nil {
			s.t.Fatal(err)
		}
		for _, e := range list {
			to := filepath.Join(s.cfg.Paths.State, strings.TrimPrefix(e.Path, system.StateDir))
			if e.Path == system.StateDir+"/backups" {
				continue
			}
			if e.IsDir() {
				if err := os.MkdirAll(to, 0o700); err != nil {
					s.t.Fatal(err)
				}
				take(e.Path)
				continue
			}
			data, err := files.ReadFile(s.t.Context(), e.Path, 0)
			if err == nil {
				err = os.WriteFile(to, data, 0o600)
			}
			if err != nil {
				s.t.Fatal(err)
			}
		}
	}
	take(system.StateDir)
	// The server ran for a while before, so this isn't its first start with
	// this version.
	if err := os.WriteFile(filepath.Join(s.cfg.Paths.State, versionFile), []byte(updates.Build().Version+"\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
	s.start()
}

// notes is the file the app of a notesServer keeps.
const notes = "/srv/racksail/apps/notes/data/notes.txt"

// notesServer is a server with an app, and with a policy that backs up all of
// it.
type notesServer struct {
	*stickServer
	key         string
	app, policy store.ID
}

func newNotesServer(t *testing.T) notesServer {
	t.Helper()
	s := notesServer{stickServer: newServerOn(t, devMachine{})}
	s.turnOn("containers")
	s.turnOn("backups")
	s.app = s.create(containers.AppKind.Name(), containers.AppKind.Info().Prefix, containers.AppSpec{
		Name: "notes", Image: "ghcr.io/example/notes:1", Volumes: []containers.AppVolume{{Name: "data", Path: "/data"}},
	}, nil)
	s.keep("remember the milk")
	s.key = s.backupKey()
	dest := s.create(backups.Destination.Name(), backups.Destination.Info().Prefix, backups.DestinationSpec{Name: "offsite", Type: backups.TypeLocal}, nil)
	s.policy = s.create(backups.Policy.Name(), backups.Policy.Info().Prefix, backups.PolicySpec{
		Name: "everything", Target: backups.Target{Server: true}, Frequency: backups.FrequencyDaily, Destinations: []store.ID{dest},
	}, nil)
	return s
}

// keep writes the app's file.
func (s notesServer) keep(text string) {
	s.t.Helper()
	if err := s.machine.Backend().Files.WriteFile(s.t.Context(), notes, []byte(text), 0o600, system.Owner{}); err != nil {
		s.t.Fatal(err)
	}
}

// backUp has the policy run, and returns its job.
func (s notesServer) backUp() store.ID {
	s.t.Helper()
	s.must(changeset.Change{Op: changeset.OpAction, Kind: backups.Policy.Name(), ID: s.policy, Action: "run"})
	s.wait("the backup to start", func() bool { return len(s.jobsOf("backups.run")) == 1 })
	return s.jobsOf("backups.run")[0].ID
}

// workedOut waits for a backup's job, all of which must have worked.
func (s notesServer) workedOut(job store.ID) {
	s.t.Helper()
	if j := s.done(job); !strings.Contains(string(j.Result), backups.OutcomeSucceeded) {
		s.t.Fatalf("the backup ended with %s", j.Result)
	}
}

// restartWhile restarts the panel once what begin starts has restic do
// something at the destination, which it does again after that.
func (s notesServer) restartWhile(does string, begin func()) {
	s.t.Helper()
	unit := "racksail-backup-" + does + "-offsite-"
	running := make(chan struct{}, 10)
	sim.RegisterTransient(unit, func(ctx context.Context, _ *sim.Machine, _ sim.TransientUnit) (system.Output, error) {
		running <- struct{}{}
		<-ctx.Done()
		return system.Output{}, ctx.Err()
	})
	defer sim.RegisterTransient(unit, nil)
	begin()
	select {
	case <-running:
	case <-time.After(time.Minute):
		s.t.Fatalf("restic didn't %s", does)
	}
	s.close(context.Background())
	sim.RegisterTransient(unit, nil)
	s.start()
}

// A backup and a restore that run when the panel is updated or the server
// restarts go on afterwards, as the same ones.
func TestBackupsAndRestoresGoOnAfterARestart(t *testing.T) {
	ctx := t.Context()
	s := newNotesServer(t)
	var backup, restore store.ID
	s.restartWhile("backup", func() { backup = s.backUp() })
	s.workedOut(backup)

	s.keep("nothing")
	var there struct {
		Points []backups.PointView `json:"points"`
	}
	s.ask(http.MethodGet, "/backups/points?source=backup", nil, &there)
	if len(there.Points) != 1 {
		t.Fatalf("the backups are %+v", there.Points)
	}
	s.restartWhile("restore", func() {
		restore = s.create(backups.Restore.Name(), backups.Restore.Info().Prefix, backups.RestoreSpec{
			Point: there.Points[0].ID, Resources: []backups.RestoreResource{{ID: s.app}}, Replace: true,
		}, nil)
	})
	job := s.jobsOf("backups.restore")
	if len(job) != 1 {
		t.Fatalf("the restores are %+v", job)
	}
	s.done(job[0].ID)
	s.wait("the restore's end", func() bool {
		o, err := backups.Restore.Get(ctx, s.core.services.Store, restore)
		return err == nil && o.Status.State == backups.StateDone && o.Status.Job == job[0].ID
	})
	if data, err := s.machine.Backend().Files.ReadFile(ctx, notes, 0); err != nil || string(data) != "remember the milk" {
		t.Errorf("the app's file is %q, %v", data, err)
	}
	s.wait("the app", func() bool {
		o, err := containers.AppKind.Get(ctx, s.core.services.Store, s.app)
		return err == nil && o.Status.Phase == store.PhaseReady
	})
	list, _, err := s.core.timeline.QueryEvents(ctx, events.Query{Types: []string{backups.EventRunFailed, backups.EventRunPartial, backups.EventRestoreFailed}, Limit: 10})
	if err != nil || len(list) > 0 {
		t.Errorf("it was said that something failed: %+v, %v", list, err)
	}
}

// A server that is lost comes back on a new one from its backup: its panel's
// settings first, then everything they describe, set up in order, then the
// data.
func TestAServerComesBackFromItsBackup(t *testing.T) {
	ctx := t.Context()
	old := newNotesServer(t)
	app, pol := old.app, old.policy
	// Someone's files on its shares, by the number they have here.
	const shareUser, number = "racksail-share-anna", 640
	if err := old.machine.Backend().Users.CreateUser(ctx, system.User{Name: shareUser, UID: number, Home: "/nonexistent", System: true}); err != nil {
		t.Fatal(err)
	}
	old.workedOut(old.backUp())

	// The new one's system is on another filesystem, without the old one's
	// tools for its disks.
	s := newServerOn(t, devMachine{ext4: true})
	copyFiles(t, old.machine, s.machine, "/srv/racksail/backups/offsite")
	old.close(ctx)
	s.turnOn("backups")
	source := backups.ServerSource{Destination: backups.DestinationSpec{Name: "offsite", Type: backups.TypeLocal}, Key: old.key}
	var there backups.ServerBackups
	s.post("/backups/server/backups", source, &there)
	if len(there.Backups) != 1 {
		t.Fatalf("the backups of the server are %+v", there.Backups)
	}
	var restore backups.ServerRestore
	s.post("/backups/server/restore", map[string]any{"source": source, "snapshot": there.Backups[0].Snapshot}, &restore)
	s.takeState()

	s.wait("everything to be set up", s.core.services.IsSetUp)
	if _, err := os.Stat(filepath.Join(s.cfg.Paths.State, path.Base(system.RestoredStateFile))); err == nil {
		t.Error("the panel would set everything up again after its next start")
	}
	if u, err := s.machine.Backend().Users.LookupUser(ctx, shareUser); err != nil || u.UID != number {
		t.Errorf("the owner of files on the shares is %+v (%v), not number %d", u, err, number)
	}
	if list := s.jobsOf("backups.run"); len(list) != 1 || list[0].State != jobs.StateFailed || list[0].Error.Code != jobs.ErrInterrupted.Code {
		t.Errorf("the backup the old server was making goes on as %+v", list)
	}
	s.wait("the app's data", func() bool {
		data, err := s.machine.Backend().Files.ReadFile(ctx, notes, 0)
		return err == nil && string(data) == "remember the milk"
	})
	s.wait("the app", func() bool {
		o, err := containers.AppKind.Get(ctx, s.core.services.Store, app)
		return err == nil && o.Status.Phase == store.PhaseReady
	})
	calls := s.machine.Calls()
	put := slices.IndexFunc(calls, func(c sim.Call) bool {
		return c.Area == "files" && c.Op == "rename" && strings.HasSuffix(c.Target, " "+notes)
	})
	if started := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "containers" && c.Op == "start" && c.Target == "notes" }); put < 0 || started < put {
		t.Errorf("the app started as %d, and its data was put back as %d", started, put)
	}
	timeline := func(q events.Query) []events.Event {
		t.Helper()
		q.Limit = 200
		list, _, err := s.core.timeline.QueryEvents(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	s.wait("the end of the restore", func() bool { return len(timeline(events.Query{Types: []string{backups.EventServerBack}})) > 0 })
	s.wait("the server to settle", func() bool {
		st := s.core.runner.Stats()
		return st.Resyncs > 0 && st.Queued == 0 && st.Running == 0
	})
	// Nothing went wrong on the way, and nothing that was set up counts as
	// changed by hand.
	for _, e := range timeline(events.Query{MinSeverity: events.SeverityWarning}) {
		if e.Type != backups.EventServerRestored {
			t.Errorf("the panel warned of %s: %s", e.Type, e.Message)
		}
	}
	// The backup it came from had worked, which its panel couldn't know yet.
	if o, err := backups.Policy.Get(ctx, s.core.services.Store, pol); err != nil || o.Status.Last == nil || o.Status.Last.Outcome != backups.OutcomeSucceeded || !o.Status.LastSuccess.Equal(there.Backups[0].Time) {
		t.Errorf("the policy's last backup is %+v (%v), not the one of %s", o.Status, err, there.Backups[0].Time)
	}
}
