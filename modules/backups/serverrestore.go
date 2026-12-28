package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
// old one. That panel then puts the data back, once what its settings
// describe is made again (comeback.go).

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
	marker := &ServerRestoreMarker{Snapshot: b.Snapshot, Location: display(src.Destination), Time: b.Time, Started: m.clock(), Server: data}
	if id := store.ID(b.Policy); id.Valid() {
		marker.Policy = id
	}
	if there, err := InitRepository.Call(ctx, svc.Agent, InitInput{Repo: repo}, agent.CallOptions{Check: true}); err == nil && !there.Changed {
		marker.Repository = there.ID
	}
	r.Progress(2, 3, "Putting the panel's state in place; the panel restarts as the old one")
	r.Log(slog.LevelWarn, "The panel restarts with the restored server's settings and people; sign in as one of them")
	if _, err := RestorePanelState.Call(ctx, svc.Agent, PanelStateInput{Archive: staging + panel, Marker: marker}, agent.CallOptions{}); err != nil {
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
