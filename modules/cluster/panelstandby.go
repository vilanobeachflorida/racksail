package cluster

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// A standby panel keeps what a server of the cluster needs to become the
// panel: Litestream, a service of its own beside the panel, streams the
// panel's database into a replica directory in the panel's state
// directory as it changes, the module ships the replica and the panel's
// encrypted secrets to the standby every minute, and the key the secrets
// are encrypted with goes there once, sealed for that server under a name
// of its own, since the standby's own panel has a key too. On the standby,
// sudo racksail agent promote has the agent restore the database from the
// replica, put the secrets and their key in place and start the panel.

// litestreamRelease is the release of Litestream the module installs, with
// the SHA-256 GitHub made of each build when it was published.
var litestreamRelease = modules.Release{
	Version: "0.5.21",
	Files: map[string]modules.Download{
		"amd64": {URL: "https://github.com/benbjohnson/litestream/releases/download/v0.5.21/litestream-0.5.21-linux-x86_64.tar.gz", SHA256: "c6bf22d41d4d33a1b7bdcab72babba74f412d20b3404ac4079dd32902c914cb6", Size: 18494208},
		"arm64": {URL: "https://github.com/benbjohnson/litestream/releases/download/v0.5.21/litestream-0.5.21-linux-arm64.tar.gz", SHA256: "9633042e7586712b44412c8e4326175cb27ffd23f44696a2cea82100685be066", Size: 16775414},
	},
}

// Where what Litestream works with goes.
const (
	// ReplicaDir holds the replica of the panel's database shipped to the
	// standby.
	ReplicaDir = DataDir + "/panel/replica"
	// SecretsDir holds the copy of the panel's encrypted secrets shipped
	// to the standby.
	SecretsDir = DataDir + "/panel/secrets"
	// KeyCredential is the credential the standby keeps the panel's key
	// sealed in.
	KeyCredential = "racksail-standby-secrets-key"
	// PromotedFile, in the panel's state directory, is where promoting
	// notes when it made the standby the panel, for the module to find
	// when the panel starts there.
	PromotedFile = "cluster-promoted"
)

// LitestreamDir is where Litestream is installed, and LitestreamBinary
// the program.
func LitestreamDir() string    { return modules.RuntimeDir("litestream", litestreamRelease.Version) }
func LitestreamBinary() string { return LitestreamDir() + "/litestream" }

// panelUser is the user the panel runs as, and Litestream's service with
// it.
const panelUser = "racksail"

// panelReplica is where Litestream writes the replica on the panel's
// server: in the panel's state directory, the only one the panel's sandbox
// lets it write, and litestreamConfigPath is its configuration. Both are in
// the platform's state directory, where the agent writes, rather than
// wherever the panel's configuration keeps its state, which racksail dev
// points at its data directory.
func panelReplica(state string) string         { return path.Join(state, "replica") }
func litestreamConfigPath(state string) string { return path.Join(state, "litestream.yml") }

// litestreamArchive is the download of Litestream for an architecture,
// checked against the checksum pinned here.
func litestreamArchive(arch string) (*system.Archive, error) {
	if arch == "" {
		arch = "amd64"
	}
	f, ok := litestreamRelease.Files[arch]
	if !ok {
		return nil, ErrArchitecture.New("arch", arch)
	}
	return &system.Archive{URL: f.URL, SHA256: f.SHA256, Size: f.Size, Format: string(system.FormatTarGz)}, nil
}

// Downloads are Litestream's builds.
func Downloads() []modules.Download { return litestreamRelease.Downloads() }

// litestreamConfigFile renders Litestream's configuration: the panel's
// database, streamed into the replica directory.
func litestreamConfigFile(database, replica string, sync time.Duration) []byte {
	var b strings.Builder
	b.WriteString("# Written by Racksail's cluster module for the standby panel.\n")
	b.WriteString("dbs:\n")
	b.WriteString("  - path: " + strconv.Quote(database) + "\n")
	b.WriteString("    replica:\n")
	b.WriteString("      type: file\n")
	b.WriteString("      path: " + strconv.Quote(replica) + "\n")
	b.WriteString("      sync-interval: " + sync.String() + "\n")
	return []byte(b.String())
}

// PanelStandbySpec keeps a standby panel on a server of the cluster.
type PanelStandbySpec struct {
	Server store.ID `json:"server" doc:"The server of the cluster that keeps the replica and can become the panel"`
	// SyncSeconds is how often Litestream writes what changed.
	SyncSeconds int `json:"syncSeconds,omitempty" minimum:"1" maximum:"60" doc:"How often Litestream writes what changed in the panel's database to the replica, in seconds; 1 when left out"`
}

// PanelStandbyStatus is how the standby panel stands.
type PanelStandbyStatus struct {
	store.Status
	Version   string     `json:"version,omitempty" doc:"The Litestream release that streams the database"`
	Shipped   *time.Time `json:"shipped,omitempty" doc:"When the replica last reached the standby"`
	Bytes     int64      `json:"bytes,omitempty" doc:"What the last shipment sent, in bytes"`
	KeyCopied bool       `json:"keyCopied,omitempty" doc:"Whether the key the panel's secrets are encrypted with is on the standby"`
	KeyServer store.ID   `json:"keyServer,omitempty" doc:"The server the key was copied to"`
	Error     string     `json:"error,omitempty" doc:"Why the last shipment failed"`
	// PromotedServer is the server promoting made the panel, which the
	// standby panel restored with the database still names.
	PromotedServer store.ID `json:"promotedServer,omitempty" doc:"The server that became the panel through promote while this standby panel named it; nothing is shipped there, since it is the panel now"`
}

// PanelStandby is the cluster.panel_standby kind, one per installation.
var PanelStandby = store.Define[PanelStandbySpec, PanelStandbyStatus](store.KindInfo{
	Name: "cluster.panel_standby", Prefix: "panelstandby", Scope: store.ScopeServer, Singleton: true,
	Title: "Standby panel", Plural: "standby-panel",
	Description: "Keeps a server of the cluster ready to become the panel: Litestream streams the panel's database into a replica as it changes, " +
		"which goes to that server every minute with the panel's secrets and the key they are encrypted with. If the panel's server is lost, " +
		"run sudo racksail agent promote on the standby: it restores the database from the replica, puts the secrets in place and starts the panel there.",
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskLow, Delete: store.RiskMedium},
	Actions: []store.Action{{
		Name: "ship", Title: "Ship now", Summary: "Send the replica to the standby now",
		Description: "Sends what the replica gained since it last went, with the panel's secrets, to the standby now rather than within the minute, " +
			"as just before taking the panel's server down.",
		Risk: store.RiskLow, Long: true, Past: "shipped", ChangeTitle: "Ship the panel's replica to its standby",
	}},
	UI: store.UIHints{
		Icon: "database", TitleField: "server",
		Columns: []store.Column{{Field: "spec.server"}, {Field: "status.shipped", Format: "date"}, {Field: "status.phase", Format: "status"}},
	},
	// The replica is a copy of the panel's database, which backups keep.
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[PanelStandbySpec, PanelStandbyStatus]) error {
	var f fields
	if !obj.Spec.Server.Valid() {
		f.bad("server", "name the server of the cluster that keeps the replica")
	}
	return f.err()
})

func (s PanelStandbySpec) sync() time.Duration {
	if s.SyncSeconds <= 0 {
		return time.Second
	}
	return time.Duration(s.SyncSeconds) * time.Second
}

// panelStandbyReconciler installs Litestream on the panel's server and has
// it run there as a service.
type panelStandbyReconciler struct{ m *Module }

func (r *panelStandbyReconciler) Plan(ctx context.Context, obj *store.Object[PanelStandbySpec, PanelStandbyStatus], req reconcile.Request) (reconcile.Plan, error) {
	state := system.StateDir
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{
			// Stopped first, so nothing writes the replica while it goes.
			agent.RemoveUnit.Titled("Stop and remove Litestream's service", agent.UnitInput{Name: LitestreamUnit}),
			agent.RemovePath.Titled("Delete Litestream's configuration", agent.RemovePathInput{Path: litestreamConfigPath(state)}),
			agent.RemovePath.Titled("Delete the replica of the panel's database", agent.RemovePathInput{Path: panelReplica(state), Recursive: true}),
			// What this server kept while it stood by for another panel,
			// before promoting made it the panel.
			agent.RemovePath.Titled("Delete what was shipped here from another panel", agent.RemovePathInput{Path: path.Dir(ReplicaDir), Recursive: true}),
		}}, nil
	}
	a, err := litestreamArchive(req.Facts.Arch)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := modules.InstallSteps(ctx, req.Read, r.m.Manifest(), "litestream", modules.Install{Version: litestreamRelease.Version, Archive: a})
	if err != nil {
		return reconcile.Plan{}, fmt.Errorf("installing Litestream: %w", err)
	}
	owner := system.Owner{User: panelUser, Group: panelUser}
	steps = append(steps,
		agent.EnsureDir.Titled("Make the replica's directory", agent.EnsureDirInput{Path: panelReplica(state), Mode: 0o700, Owner: owner}),
		EnsureLitestream.Titled("Run Litestream beside the panel", LitestreamInput{Version: litestreamRelease.Version, SyncSeconds: int(obj.Spec.sync() / time.Second)}),
	)
	return reconcile.Plan{Steps: steps}, nil
}

func (r *panelStandbyReconciler) Apply(ctx context.Context, obj *store.Object[PanelStandbySpec, PanelStandbyStatus], plan reconcile.Plan, ex reconcile.Executor) (PanelStandbyStatus, error) {
	st := obj.Status
	if svc := r.m.services(); svc != nil {
		if fresh, err := PanelStandby.Get(ctx, svc.Store, obj.ID); err == nil {
			st = fresh.Status
		}
	}
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, time.Now()); err != nil {
		return st, err
	}
	if obj.Deleted() {
		r.m.dropPanelCopies(ctx, obj.ID, obj.Spec.Server, st.KeyServer)
		return st, nil
	}
	st.Version = litestreamRelease.Version
	st.Status.Phase, st.Status.Message = panelStandbyPhase(obj.Spec, st)
	return st, nil
}

// panelStandbyPhase is the phase of a standby panel whose Litestream was
// set up: degraded while shipping fails or the standby is the panel now,
// pending until the first shipment.
func panelStandbyPhase(spec PanelStandbySpec, st PanelStandbyStatus) (store.Phase, string) {
	switch {
	case promotedHere(spec, st), st.Error != "":
		return store.PhaseDegraded, st.Error
	case st.Shipped == nil:
		return store.PhasePending, "Waiting for the replica to reach the standby."
	}
	return store.PhaseReady, ""
}

// PlanAction implements reconcile.ActionPlanner: shipping now sends the
// standby what the minute's shipment would.
func (r *panelStandbyReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := PanelStandby.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Action != "ship" {
		return reconcile.ActionPlan{}, fmt.Errorf("unknown action %s", req.Action)
	}
	if promotedHere(obj.Spec, obj.Status) {
		name := string(obj.Spec.Server)
		if req.Read != nil {
			name = serverLabel(ctx, req.Read, obj.Spec.Server)
		}
		return reconcile.ActionPlan{}, ErrPanelPromoted.New("server", name)
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{
		{Type: system.EffectFile, Action: "receive", Target: ReplicaDir, Server: string(obj.Spec.Server)},
	}}}, nil
}

// ApplyAction implements reconcile.ActionApplier, failing when the replica
// didn't reach the standby.
func (r *panelStandbyReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "ship" {
		return nil, fmt.Errorf("unknown action %s", req.Action)
	}
	return nil, r.m.shipStandbyPanel(ctx)
}

// promotedHere reports whether the standby panel names the server that
// became the panel, which can't stand by for itself.
func promotedHere(spec PanelStandbySpec, st PanelStandbyStatus) bool {
	return st.PromotedServer != "" && st.PromotedServer == spec.Server
}

// promotedPanel runs when the panel starts. On a standby that promoting
// just made the panel, the standby panel restored with the database names
// this very server: it ships nothing more there, and says what to do,
// until it is removed or names another server.
func (m *Module) promotedPanel(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return
	}
	marker := path.Join(system.StateDir, PromotedFile)
	f, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: marker, MaxBytes: 256}, agent.CallOptions{})
	if err != nil {
		return
	}
	when := strings.TrimSpace(string(f.Content))
	list, _, err := PanelStandby.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil {
		return
	}
	for _, ps := range list {
		if ps.Deleted() {
			continue
		}
		if err := svc.Store.Write(ctx, store.WriteMeta{Actor: "module:cluster"}, func(tx store.Tx) error {
			cur, err := PanelStandby.Get(ctx, tx, ps.ID)
			if err != nil {
				return err
			}
			st := cur.Status
			st.PromotedServer = cur.Spec.Server
			st.Error = "The server this standby panel names became the panel at " + when +
				", so nothing is shipped there any more. Remove the standby panel, or have it name another server of the cluster."
			st.Status.Phase, st.Status.Message = store.PhaseDegraded, st.Error
			raw, err := json.Marshal(st)
			if err != nil {
				return err
			}
			return tx.UpdateStatus(ctx, ps.ID, raw)
		}); err != nil {
			// The note stays for the next start.
			return
		}
	}
	_, _ = agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: marker}, agent.CallOptions{})
}

// checkPanelStandby refuses a standby panel on a server that isn't a
// joined server of the cluster.
func (m *Module) checkPanelStandby(ctx context.Context, rd store.Reader, spec PanelStandbySpec) error {
	srv, err := Server.Get(ctx, rd, spec.Server)
	if err != nil || srv.Deleted() || srv.Status.JoinedAt == nil {
		return ErrNoServer.New("server", string(spec.Server))
	}
	return nil
}

// shipPanel takes the replica of the panel's database and the panel's
// secrets to the standby, installing Litestream there the first time, and
// the key the secrets are encrypted with once.
func (m *Module) shipPanel(ctx context.Context) {
	// The status says what went wrong.
	_ = m.shipStandbyPanel(ctx)
}

// shipStandbyPanel ships once, as the minute's shipment and Ship now do,
// one at a time, and returns why the replica didn't reach the standby.
func (m *Module) shipStandbyPanel(ctx context.Context) error {
	m.shipping.Lock()
	defer m.shipping.Unlock()
	svc := m.services()
	if svc == nil {
		return ErrHubUnavailable.New("reason", "the cluster module hasn't started")
	}
	list, _, err := PanelStandby.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil {
		return err
	}
	if len(list) == 0 || list[0].Deleted() {
		return nil
	}
	ps := list[0]
	if promotedHere(ps.Spec, ps.Status) {
		return nil
	}
	sent, keyed, err := m.ship(ctx, ps)
	// systemd starts Litestream again by itself, so only one that stays
	// down counts, as in the health report.
	down, since := m.litestreamFailure(ctx)
	if down != "" && time.Since(since) <= litestreamGrace {
		down = ""
	}
	now := time.Now().UTC()
	_ = svc.Store.Write(ctx, store.WriteMeta{Actor: "module:cluster"}, func(tx store.Tx) error {
		cur, err2 := PanelStandby.Get(ctx, tx, ps.ID)
		if err2 != nil {
			return err2
		}
		st := cur.Status
		if keyed {
			st.KeyServer = ps.Spec.Server
		}
		st.KeyCopied = st.KeyServer != "" && st.KeyServer == cur.Spec.Server
		if err != nil {
			st.Error = err.Error()
			st.Status.Phase, st.Status.Message = store.PhaseDegraded, "The replica didn't reach the standby: "+st.Error
		} else {
			st.Error, st.Shipped, st.Bytes, st.PromotedServer = "", &now, sent, ""
			if down != "" {
				st.Error = "Litestream isn't running on the panel's server, so the replica doesn't follow the panel's database: " + down
				st.Status.Phase, st.Status.Message = store.PhaseDegraded, st.Error
			} else if st.Status.Phase == store.PhasePending || st.Status.Phase == store.PhaseDegraded {
				st.Status.Phase, st.Status.Message = store.PhaseReady, ""
			}
		}
		raw, err2 := json.Marshal(st)
		if err2 != nil {
			return err2
		}
		return tx.UpdateStatus(ctx, ps.ID, raw)
	})
	if keyed && ps.Status.KeyServer != "" && ps.Status.KeyServer != ps.Spec.Server {
		// The standby moved to another server, which now has everything;
		// the one before keeps nothing of the panel's.
		m.dropPanelCopies(ctx, ps.ID, ps.Status.KeyServer)
	}
	return err
}

// ship sends the replica and the secrets to the standby, and the key when
// that server doesn't have it yet, which keyed reports.
func (m *Module) ship(ctx context.Context, ps *store.Object[PanelStandbySpec, PanelStandbyStatus]) (sent int64, keyed bool, err error) {
	svc := m.services()
	standby, err := m.agentOf(ctx, ps.Spec.Server)
	if err != nil {
		return 0, false, err
	}
	srv, err := Server.Get(ctx, svc.Store, ps.Spec.Server)
	if err != nil {
		return 0, false, err
	}
	if err := putLitestream(ctx, standby, srv, ps.ID); err != nil {
		return 0, false, err
	}
	state := system.StateDir
	sent, err = shipReplica(ctx, svc.Agent, standby, panelReplica(state), ReplicaDir, ps.ID)
	if err != nil {
		return sent, false, err
	}
	staging := path.Join(DataDir, "panel", "ship")
	n, err := copyPaths(ctx, svc.Agent, standby, []string{path.Join(state, "secrets")}, staging, ps.ID)
	sent += n
	if err != nil {
		return sent, false, err
	}
	// The secrets stay beside the replica, owned by root, until promoting
	// puts them where the standby's own panel keeps its own.
	if err := placeArchive(ctx, standby, path.Join(staging, archiveName(0)), SecretsDir, system.Owner{}, ps.ID); err != nil {
		return sent, false, err
	}
	if ps.Status.KeyCopied && ps.Status.KeyServer == ps.Spec.Server {
		return sent, false, nil
	}
	key, err := m.panelKey(ctx, state, ps.ID)
	if err != nil {
		return sent, false, err
	}
	in := agent.SealCredentialInput{Name: KeyCredential, Value: key}
	_, err = agent.SealCredential.Call(ctx, standby, in, agent.CallOptions{Owner: ps.ID})
	if agent.ErrConflict.Is(err) {
		// What the credential holds is the key of a panel this server
		// stood by for before.
		if _, err = agent.RemoveCredential.Call(ctx, standby, agent.CredentialInput{Name: KeyCredential}, agent.CallOptions{Owner: ps.ID}); err == nil {
			_, err = agent.SealCredential.Call(ctx, standby, in, agent.CallOptions{Owner: ps.ID})
		}
	}
	if err != nil {
		return sent, false, err
	}
	return sent, true, nil
}

// putLitestream installs on the standby what restores the replica there,
// unless it has it. Servers are upgraded after the panel, and until then
// their agents take no Litestream but the release their own Racksail has:
// the replica goes to such a standby all the same, since promoting it
// restores with what is there.
func putLitestream(ctx context.Context, standby agent.Client, srv *store.Object[ServerSpec, ServerStatus], owner store.ID) error {
	a, err := litestreamArchive(srv.Status.Arch)
	if err != nil {
		return err
	}
	a.Dest = LitestreamDir()
	opts := agent.CallOptions{Owner: owner}
	if st, err := agent.StatPath.Call(ctx, standby, agent.PathInput{Path: LitestreamBinary()}, opts); err == nil && st.Exists {
		return nil
	}
	if _, err = agent.InstallArchive.Call(ctx, standby, agent.InstallArchiveInput{Archive: *a}, opts); !agent.ErrInvalidInput.Is(err) {
		return err
	}
	if _, err := InstalledLitestream(ctx, standby); err != nil {
		return ErrSkew.New("server", srv.Spec.Name, "version", srv.Status.Version, "panel", updates.Build().Version,
			"reason", "it has no Litestream yet, and takes only the one its own Racksail installs; upgrade it first")
	}
	return nil
}

// shipReplica brings the standby's copy of the replica up to date file by
// file. Litestream never changes a file of the replica once written, it
// only adds files and deletes them, so a file there with the same name and
// size is the same file: only what is new goes over, not the whole replica
// every minute, and what Litestream deleted here goes there too.
func shipReplica(ctx context.Context, from, to agent.Client, src, dst string, owner store.ID) (int64, error) {
	up, ok := from.(agent.Streamer)
	down, ok2 := to.(agent.Streamer)
	if !ok || !ok2 {
		return 0, errors.New("the servers' agents can't stream files here")
	}
	here, err := replicaFiles(ctx, from, src, owner)
	if err != nil {
		return 0, err
	}
	there, err := replicaFiles(ctx, to, dst, owner)
	if err != nil {
		return 0, err
	}
	var sent int64
	made := map[string]bool{}
	for _, rel := range slices.Sorted(maps.Keys(here)) {
		if size, ok := there[rel]; ok && size == here[rel] {
			continue
		}
		target := path.Join(dst, rel)
		if dir := path.Dir(target); !made[dir] {
			if _, err := agent.EnsureDir.Call(ctx, to, agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, agent.CallOptions{Owner: owner}); err != nil {
				return sent, err
			}
			made[dir] = true
		}
		pr, pw := io.Pipe()
		c := &counter{r: pr}
		read := make(chan error, 1)
		go func() {
			err := up.Download(ctx, path.Join(src, rel), pw)
			pw.CloseWithError(err)
			read <- err
		}()
		err := down.Upload(ctx, agent.UploadInput{Path: target, Mode: 0o600}, c)
		pr.CloseWithError(err)
		if rerr := <-read; errors.Is(rerr, system.ErrNotFound) || agent.ErrNotFound.Is(rerr) {
			// Litestream compacted it away since the listing.
			delete(here, rel)
			continue
		}
		if err != nil {
			return sent, err
		}
		sent += c.n
	}
	for rel := range there {
		if _, ok := here[rel]; !ok {
			if _, err := agent.RemovePath.Call(ctx, to, agent.RemovePathInput{Path: path.Join(dst, rel)}, agent.CallOptions{Owner: owner}); err != nil {
				return sent, err
			}
		}
	}
	return sent, nil
}

// replicaFiles lists the files under dir by their path in it, with their
// sizes, leaving out those Litestream is still writing; a missing dir has
// none.
func replicaFiles(ctx context.Context, c agent.Client, dir string, owner store.ID) (map[string]int64, error) {
	out := map[string]int64{}
	var walk func(rel string) error
	walk = func(rel string) error {
		list, err := agent.ListDir.Call(ctx, c, agent.PathInput{Path: path.Join(dir, rel)}, agent.CallOptions{Owner: owner})
		if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range list.Entries {
			name := path.Join(rel, path.Base(e.Path))
			switch {
			case e.IsDir():
				if err := walk(name); err != nil {
					return err
				}
			case e.Mode.IsRegular() && !strings.HasSuffix(name, ".tmp"):
				out[name] = e.Size
			}
		}
		return nil
	}
	return out, walk("")
}

// panelKey returns the key the panel's secrets are encrypted with: the
// sealed credential, or the key file on a machine where it couldn't be
// sealed.
func (m *Module) panelKey(ctx context.Context, state string, owner store.ID) ([]byte, error) {
	svc := m.services()
	v, err := agent.UnsealCredential.Call(ctx, svc.Agent, agent.CredentialInput{Name: system.SecretsCredential}, agent.CallOptions{Owner: owner})
	if err == nil {
		return v.Value, nil
	}
	if !agent.ErrNotFound.Is(err) {
		return nil, err
	}
	f, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: path.Join(state, "secrets.key"), MaxBytes: 4096}, agent.CallOptions{Owner: owner})
	if err != nil {
		return nil, fmt.Errorf("the key the panel's secrets are encrypted with is neither sealed as %s nor in a key file: %w", system.SecretsCredential, err)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(f.Content)))
	if err != nil {
		return nil, fmt.Errorf("the panel's key file isn't a hex key: %w", err)
	}
	return key, nil
}

// dropPanelCopies removes what a standby panel shipped to servers: the
// replica, the secrets and the key. A server that doesn't answer keeps
// them; removing it from the cluster takes them away with it.
func (m *Module) dropPanelCopies(ctx context.Context, owner store.ID, servers ...store.ID) {
	done := map[store.ID]bool{}
	for _, server := range servers {
		// No server is the panel's own, whose replica Litestream writes.
		if server == "" || done[server] {
			continue
		}
		done[server] = true
		client, err := m.agentOf(ctx, server)
		if err != nil {
			continue
		}
		_, _ = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: path.Dir(ReplicaDir), Recursive: true}, agent.CallOptions{Owner: owner})
		_, _ = agent.RemoveCredential.Call(ctx, client, agent.CredentialInput{Name: KeyCredential}, agent.CallOptions{Owner: owner})
	}
}
