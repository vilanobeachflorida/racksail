package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Restoring a whole server starts on a newly installed one, whose panel
// has none of the old one's settings: the installer, or a person in the
// setup wizard, gives where the backups are, with the destination's
// credentials and the backup key as it was saved. The module lists the
// backups of the server there, restores the panel's state from the one
// chosen and puts it in place of the new panel's, which restarts as the
// old one. That panel then puts every account's data back from the
// backups of the same run, once their resources are made again.

// ServerSource is where a server's backups are, as someone restoring it
// has it.
type ServerSource struct {
	// Destination is the destination as the old server had it; its
	// secret fields are left empty and come in Secrets.
	Destination DestinationSpec `json:"destination" doc:"Where the backups are, as the old server's destination had it, its secret fields left empty"`
	// Secrets are the destination's credentials, by the field that held
	// each: s3.secretAccessKey, sftp.privateKey, rest.password or
	// b2.accountKey.
	Secrets map[string]string `json:"secrets,omitempty" doc:"The destination's credentials, by the field that held each, such as s3.secretAccessKey; they are used to reach the backups and not kept"`
	// Key is the backup key as it was saved.
	Key string `json:"key" doc:"The backup key as it was saved after the key ceremony; it opens the backups and is not kept until the restore puts it back"`
}

// ServerBackup is a backup of a whole server.
type ServerBackup struct {
	Snapshot string    `json:"snapshot" doc:"The backup's ID in its repository"`
	Time     time.Time `json:"time" doc:"When it was taken"`
	Host     string    `json:"host" doc:"The server it was taken of"`
	Policy   string    `json:"policy,omitempty" doc:"The policy that took it"`
}

var sourceSecretFields = map[string]bool{"s3.secretAccessKey": true, "sftp.privateKey": true, "rest.password": true, "b2.accountKey": true}

// repoFromSource is how restic reaches the backups a restore names, with
// the key as it was saved.
func (m *Module) repoFromSource(ctx context.Context, svc *modules.Services, src ServerSource) (Repo, error) {
	key, ok := normalizeKey(src.Key)
	if !ok {
		return Repo{}, ErrCeremonyTyped.New()
	}
	for field := range src.Secrets {
		if !sourceSecretFields[field] {
			return Repo{}, ErrServerRestore.New("reason", field+" isn't one of a destination's secrets")
		}
	}
	d := &store.Object[DestinationSpec, DestinationStatus]{Spec: src.Destination}
	d.ID = store.NewID(Destination.Info().Prefix)
	if err := validateDestination(ctx, d, d); err != nil && !ErrNoKey.Is(err) {
		return Repo{}, err
	}
	if d.Spec.Type == TypeProvider {
		return Repo{}, ErrServerRestore.New("reason", "an add-on's destination isn't there until the panel it belongs to is")
	}
	plain := map[string]string{}
	for k, v := range src.Secrets {
		plain["ref:"+k] = v
	}
	spec := d.Spec
	ref := func(field string) string {
		if _, ok := src.Secrets[field]; ok {
			return "ref:" + field
		}
		return ""
	}
	switch spec.Type {
	case TypeS3:
		spec.S3.SecretAccessKey = ref("s3.secretAccessKey")
	case TypeSFTP:
		spec.SFTP.PrivateKey = ref("sftp.privateKey")
	case TypeREST:
		spec.REST.Password = ref("rest.password")
	case TypeB2:
		spec.B2.AccountKey = ref("b2.accountKey")
	}
	d.Spec = spec
	repo, err := access{sec: mapSecrets(plain), hooks: hooksRegistry(svc), caps: svc.Capabilities}.location(ctx, d)
	if err != nil {
		return Repo{}, err
	}
	repo.Password = key
	if err := repo.Validate(); err != nil {
		return Repo{}, ErrServerRestore.New("reason", err.Error())
	}
	return repo, nil
}

// mapSecrets reads secrets from a map, for values that are given rather
// than kept.
type mapSecrets map[string]string

func (s mapSecrets) Get(_ context.Context, ref secrets.Ref) ([]byte, error) {
	v, ok := s[string(ref)]
	if !ok {
		return nil, store.ErrNotFound.New("what", string(ref))
	}
	return []byte(v), nil
}

// serverBackups lists the backups of whole servers at a source, newest
// first, installing restic first when it isn't.
func (m *Module) serverBackups(ctx context.Context, svc *modules.Services, src ServerSource) ([]ServerBackup, Repo, error) {
	repo, err := m.repoFromSource(ctx, svc, src)
	if err != nil {
		return nil, Repo{}, err
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, repo, err
	}
	install, err := m.installSteps(ctx, svc.Store, facts)
	if err != nil {
		return nil, repo, err
	}
	if _, err := agent.Execute(ctx, svc.Agent, install, agent.CallOptions{}, nil); err != nil {
		return nil, repo, err
	}
	list, err := ListSnapshots.Call(ctx, svc.Agent, SnapshotsInput{Repo: repo, Tags: []string{"racksail", tag("scope", "server")}}, agent.CallOptions{})
	if err != nil {
		return nil, repo, err
	}
	var out []ServerBackup
	for _, s := range list.Snapshots {
		// What of the server's runs on another server of a cluster is
		// backed up there, apart, and restores none of the panel. Nor does
		// a backup that lacks the panel's state.
		if !slices.Contains(s.Paths, stagingOf(store.ServerScope())) || s.tagValue("server") != "" || s.tagValue(tagLacks) == lacksPanel {
			continue
		}
		out = append(out, ServerBackup{Snapshot: s.ID, Time: s.Time, Host: s.Hostname, Policy: s.tagValue("policy")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, repo, nil
}

// serverRestoreArgs are what restoring a server restores. The source's
// credentials and key wait in the panel's secrets, by Ref, for the job.
type serverRestoreArgs struct {
	Ref      store.ID `json:"ref"`
	Snapshot string   `json:"snapshot"`
}

// keepSource keeps a source's credentials and key in the panel's secrets
// for the job that restores from it.
func (m *Module) keepSource(ctx context.Context, svc *modules.Services, src ServerSource) (store.ID, error) {
	raw, err := json.Marshal(src)
	if err != nil {
		return "", err
	}
	id := store.NewID("bksrv")
	return id, svc.Secrets.Put(ctx, secrets.NewRef(id, "source"), raw)
}

// runServerRestore restores the panel's state from a backup of the server
// and puts it in place, which restarts the panel as the old one.
func (m *Module) runServerRestore(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args serverRestoreArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	ref := secrets.NewRef(args.Ref, "source")
	defer svc.Secrets.Delete(context.WithoutCancel(ctx), ref)
	kept, err := svc.Secrets.Get(ctx, ref)
	if err != nil {
		return nil, ErrServerRestore.New("reason", "where the backups are is no longer known; start again")
	}
	var src ServerSource
	if err := json.Unmarshal(kept, &src); err != nil {
		return nil, err
	}
	r.Progress(0, 3, "Finding the backup")
	backups, repo, err := m.serverBackups(ctx, svc, src)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(backups, func(b ServerBackup) bool {
		return b.Snapshot == args.Snapshot || strings.HasPrefix(b.Snapshot, args.Snapshot) && len(args.Snapshot) >= 8
	})
	if i < 0 {
		return nil, ErrServerRestore.New("reason", "there's no backup of the server "+args.Snapshot+" there")
	}
	b := backups[i]
	staging := StagingDir + "/server-restore"
	panel := stagingOf(store.ServerScope()) + "/" + panelStateFile
	server := stagingOf(store.ServerScope()) + "/" + serverDataFile
	r.Progress(1, 3, "Bringing back the panel's state from "+b.Time.Format(time.RFC3339))
	if _, err := agent.Execute(ctx, svc.Agent, []agent.Step{
		agent.RemovePath.Step(agent.RemovePathInput{Path: staging, Recursive: true}),
	}, agent.CallOptions{}, nil); err != nil {
		return nil, err
	}
	// What is brought back has the old server's secrets. It isn't needed any
	// more once the agent took it over, nor when the restore ends here.
	defer agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: staging, Recursive: true}, agent.CallOptions{})
	if _, err := RestoreFiles.Call(ctx, svc.Agent, RestoreInput{Repo: repo, Snapshot: b.Snapshot, Include: []string{panel, server}, Target: staging, Verify: true, Foreground: true}, agent.CallOptions{}); err != nil {
		return nil, err
	}
	data, err := serverDataIn(ctx, svc, staging+server)
	if err != nil {
		return nil, err
	}
	if err := m.checkPanelState(ctx, svc, staging+panel); err != nil {
		return nil, err
	}
	r.Log(slog.LevelInfo, "The backup holds the server's own data too", "resources", len(data.Resources), "directories", len(data.Paths))
	r.Progress(2, 3, "Putting the panel's state in place; the panel restarts as the old one")
	r.Log(slog.LevelWarn, "The panel restarts with the restored server's settings and people; sign in as one of them")
	if _, err := RestorePanelState.Call(ctx, svc.Agent, PanelStateInput{
		Archive: staging + panel,
		Marker:  &ServerRestoreMarker{Snapshot: b.Snapshot, Location: display(src.Destination), Time: b.Time, Started: m.clock(), Server: data},
	}, agent.CallOptions{}); err != nil {
		return nil, err
	}
	r.Progress(3, 3, "The panel is restarting")
	return b, nil
}

// checkPanelState makes sure that this panel can go on with the state in an
// archive that a restore brought back, while the state it has is still in
// place.
func (m *Module) checkPanelState(ctx context.Context, svc *modules.Services, archive string) error {
	state := m.stater(svc)
	streamer, ok := svc.Agent.(agent.Streamer)
	if state == nil || !ok {
		return errors.New("the panel's state can't be restored here")
	}
	dir, err := os.MkdirTemp(svc.Config.Paths.State, ".restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	from, to := io.Pipe()
	sent := make(chan error, 1)
	go func() {
		err := streamer.Download(ctx, archive, to)
		to.CloseWithError(err)
		sent <- err
	}()
	err = readableState(ctx, state, from, dir)
	// Whatever is left is read as well: a download that is cut short counts
	// as failed in the agent's records.
	_, _ = io.Copy(io.Discard, from)
	if failed := <-sent; failed != nil {
		return failed
	}
	switch {
	case ErrCopyNewer.Is(err):
		return ErrServerRestore.New("reason", "the backup is from a newer version of Racksail than this one, so update Racksail first")
	case ErrCopyFile.Is(err):
		return ErrServerRestore.New("reason", "the panel's database in the backup can't be read")
	}
	return err
}

// serverDataIn reads what a backup of the server holds of the server's own
// data, as a restore brought it back; nothing for a backup that holds
// only the panel's state.
func serverDataIn(ctx context.Context, svc *modules.Services, file string) (ServerData, error) {
	var data ServerData
	st, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: file}, agent.CallOptions{})
	if err != nil || !st.Exists {
		return data, err
	}
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: file, MaxBytes: markerMaxBytes / 2}, agent.CallOptions{})
	if err != nil {
		return data, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw.Content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&data); err != nil {
		return data, ErrServerRestore.New("reason", "what the backup says it holds of the server can't be read")
	}
	if err := data.Validate(); err != nil {
		return data, ErrServerRestore.New("reason", err.Error())
	}
	return data, nil
}

// serverRestoreEnded forgets where the backups were, and the key, once the
// job that restores from them ended, however it did: also when it never
// ran, as when it was canceled while it waited.
func (m *Module) serverRestoreEnded(ctx context.Context, job *jobs.Job) {
	var args serverRestoreArgs
	if json.Unmarshal(job.Args, &args) != nil || args.Ref == "" {
		return
	}
	svc := m.services()
	if svc == nil || svc.Secrets == nil {
		return
	}
	if err := svc.Secrets.Delete(context.WithoutCancel(ctx), secrets.NewRef(args.Ref, "source")); err != nil && !secrets.ErrNotFound.Is(err) && svc.Log != nil {
		svc.Log.Warn("backups: forgetting what a server's restore was given", "error", err)
	}
}

// finishServerRestore finishes restoring a server, in the panel restored
// from its backup: once the resources the backup's accounts had are made
// again, each account's data is put back from its backup of the same run.
// What that one lacks, or never took, comes from the newest before it that
// holds it.
func (m *Module) finishServerRestore(ctx context.Context, svc *modules.Services) {
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: markerFile, MaxBytes: markerMaxBytes}, agent.CallOptions{})
	if err != nil {
		return
	}
	var marker ServerRestoreMarker
	if json.Unmarshal(raw.Content, &marker) != nil {
		return
	}
	log := func(msg string, args ...any) {
		if svc.Log != nil {
			svc.Log.Warn("backups: "+msg, args...)
		}
	}
	dest := m.destinationAt(ctx, svc, marker.Location)
	if dest == "" {
		log("finishing a server's restore: the restored panel has no destination at its backups' location", "location", marker.Location)
		_, _ = agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: markerFile}, agent.CallOptions{})
		return
	}
	// points are the backups of each scope, newest first.
	points := map[store.Scope][]Point{}
	f := PointFilter{Destination: dest, Source: SourceBackup, Before: marker.Time.Add(time.Minute), Limit: maxPage}
	for {
		page, next, err := m.records().Points(ctx, f)
		if err != nil {
			log("finishing a server's restore", "error", err)
			return
		}
		for _, p := range page {
			// What ran on the cluster's other servers is still there, and
			// isn't put back over with what a backup took of it.
			if p.Server == "" {
				points[p.Scope] = append(points[p.Scope], p)
			}
		}
		if next == "" {
			break
		}
		f.Cursor = next
	}
	for _, list := range points {
		slices.SortStableFunc(list, func(a, b Point) int { return b.Time.Compare(a.Time) })
	}
	// The server's own data comes back from the backup the panel's state
	// came from, which the restored panel learns of only now.
	own := points[store.ServerScope()]
	delete(points, store.ServerScope())
	if server := marker.Server; len(server.Resources) > 0 || len(server.Paths) > 0 || len(server.Lacks) > 0 {
		p := Point{
			ID: backupPointID(dest, marker.Snapshot), Source: SourceBackup, Time: marker.Time, Scope: store.ServerScope(), Destination: dest,
			Snapshot: marker.Snapshot, Resources: server.Resources, Paths: server.Paths, Panel: true, Lacks: server.Lacks,
		}
		if err := m.records().PutPoints(ctx, []Point{p}); err != nil {
			log("finishing a server's restore", "error", err)
			return
		}
		points[p.Scope] = append([]Point{p}, slices.DeleteFunc(own, func(o Point) bool { return o.ID == p.ID })...)
	}
	wanted := func(id store.ID) bool {
		res, err := svc.Store.Get(ctx, id)
		return err == nil && !res.Deleted() && res.Server == ""
	}
	from := map[store.Scope][]source{}
	for scope, list := range points {
		from[scope] = sourcesOf(list, wanted)
	}
	// Restores wait for what they put data into to be made again.
	deadline := time.Now().Add(time.Hour)
	for _, src := range slices.Concat(slices.Collect(maps.Values(from))...) {
		for _, id := range src.Resources {
			for time.Now().Before(deadline) {
				res, err := svc.Store.Get(ctx, id)
				if err != nil || res.Deleted() {
					break
				}
				var st store.Status
				if json.Unmarshal(res.Status, &st) == nil && (st.Phase == store.PhaseReady || st.Phase == store.PhaseFailed) {
					break
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
			}
		}
	}
	var changes []changeset.Change
	accounts := 0
	scopes := slices.Collect(maps.Keys(from))
	// Accounts first, then the server, in a stable order.
	sort.Slice(scopes, func(i, j int) bool {
		if (scopes[i].Level == store.ScopeServer) != (scopes[j].Level == store.ScopeServer) {
			return scopes[j].Level == store.ScopeServer
		}
		return scopes[i].ID < scopes[j].ID
	})
	for _, scope := range scopes {
		restored := false
		for _, src := range from[scope] {
			var res []RestoreResource
			for _, id := range src.Resources {
				if wanted(id) {
					res = append(res, RestoreResource{ID: id})
				}
			}
			if len(res) == 0 && len(src.Paths) == 0 {
				continue
			}
			spec, _ := json.Marshal(RestoreSpec{Point: src.Point, Resources: res, Paths: src.Paths, Replace: true, NoSnapshot: true, KeepPools: true, Description: "Restoring the server"})
			changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: Restore.Name(), ID: store.NewID(Restore.Info().Prefix), Scope: scope, Spec: spec})
			restored = true
		}
		if restored && scope.Level == store.ScopeAccount {
			accounts++
		}
	}
	if len(changes) > 0 && svc.Pipeline != nil {
		if _, err := svc.Pipeline.Submit(ctx, changeset.Request{Title: "Put back the data of the restored server", Changes: changes, Actor: systemActor()}); err != nil {
			log("finishing a server's restore", "error", err)
			return
		}
	}
	_, _ = agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: markerFile}, agent.CallOptions{})
	publish(ctx, svc, events.Event{Type: EventServerRestored, Severity: events.SeverityWarning, Kind: Destination.Name(), Subject: dest, Scope: store.ServerScope(),
		Message: fmt.Sprintf("The server was restored from its backup of %s, and the data of %d accounts and of the server is being put back.", marker.Time.Format(time.RFC3339), accounts)},
		ServerRestoredEvent{Snapshot: marker.Snapshot, Time: marker.Time.Format(time.RFC3339), Accounts: accounts})
}

// destinationAt is the destination whose repository is at a location.
func (m *Module) destinationAt(ctx context.Context, svc *modules.Services, location string) store.ID {
	list, err := listAll(ctx, svc.Store, Destination.Name(), nil)
	if err != nil {
		return ""
	}
	for _, res := range list {
		d, err := Destination.Decode(res)
		if err == nil && !d.Deleted() && display(d.Spec) == location {
			return d.ID
		}
	}
	return ""
}
