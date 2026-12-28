package main

import (
	"bytes"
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
	dev, err := s.core.identity.Developer(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	server, err := s.core.apiServer(identity.DevAuthenticator{Service: s.core.identity, User: dev}, true)
	if err != nil {
		s.t.Fatal(err)
	}
	defer server.Close()
	raw, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1"+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	answer, _ := io.ReadAll(rec.Body)
	if rec.Code >= 300 {
		s.t.Fatalf("POST %s: %d %s", path, rec.Code, answer)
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
	s.wait("the restored panel's state", func() bool {
		_, err := files.Stat(s.t.Context(), system.RestoredStateFile)
		return err == nil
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

// A server that is lost comes back on a new one from its backup: its panel's
// settings first, then everything they describe, set up in order, then the
// data.
func TestAServerComesBackFromItsBackup(t *testing.T) {
	ctx := t.Context()
	const notes = "/srv/racksail/apps/notes/data/notes.txt"
	old := newServerOn(t, devMachine{})
	old.turnOn("containers")
	old.turnOn("backups")
	app := old.create(containers.AppKind.Name(), containers.AppKind.Info().Prefix, containers.AppSpec{
		Name: "notes", Image: "ghcr.io/example/notes:1", Volumes: []containers.AppVolume{{Name: "data", Path: "/data"}},
	}, nil)
	if err := old.machine.Backend().Files.WriteFile(ctx, notes, []byte("remember the milk"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	var shown backups.Ceremony
	old.post("/backups/key/ceremony", struct{}{}, &shown)
	var kept changeset.ChangeSet
	old.post("/backups/key/ceremony/"+shown.Ceremony+"/confirm", map[string]string{"key": shown.Key}, &kept)
	old.done(kept.Job)
	dest := old.create(backups.Destination.Name(), backups.Destination.Info().Prefix, backups.DestinationSpec{Name: "offsite", Type: backups.TypeLocal}, nil)
	pol := old.create(backups.Policy.Name(), backups.Policy.Info().Prefix, backups.PolicySpec{
		Name: "everything", Target: backups.Target{Server: true}, Frequency: backups.FrequencyDaily, Destinations: []store.ID{dest},
	}, nil)
	old.must(changeset.Change{Op: changeset.OpAction, Kind: backups.Policy.Name(), ID: pol, Action: "run"})
	old.wait("the backup to start", func() bool { return len(old.jobsOf("backups.run")) == 1 })
	if job := old.done(old.jobsOf("backups.run")[0].ID); !strings.Contains(string(job.Result), backups.OutcomeSucceeded) {
		t.Fatalf("the backup ended with %s", job.Result)
	}

	s := newServerOn(t, devMachine{})
	copyFiles(t, old.machine, s.machine, "/srv/racksail/backups/offsite")
	old.close(ctx)
	s.turnOn("backups")
	source := backups.ServerSource{Destination: backups.DestinationSpec{Name: "offsite", Type: backups.TypeLocal}, Key: shown.Key}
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
	put := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "files" && c.Op == "write" && c.Target == notes })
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
	for _, e := range timeline(events.Query{}) {
		if strings.HasSuffix(e.Type, ".drifted") {
			t.Errorf("what was set up counts as changed by hand: %s", e.Message)
		}
	}
	// The backup it came from had worked, which its panel couldn't know yet.
	if o, err := backups.Policy.Get(ctx, s.core.services.Store, pol); err != nil || o.Status.Last == nil || o.Status.Last.Outcome != backups.OutcomeSucceeded || !o.Status.LastSuccess.Equal(there.Backups[0].Time) {
		t.Errorf("the policy's last backup is %+v (%v), not the one of %s", o.Status, err, there.Backups[0].Time)
	}
}
