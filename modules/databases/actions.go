package databases

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func decodeInput(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return i18n.Invalid(i18n.Field("input", i18n.ErrBadValue, "reason", err.Error()))
	}
	return nil
}

func marshal(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	return raw, err
}

// keptDumps is how many dumps a database keeps as restore points.
const keptDumps = 10

// transferDir is where files are imported from and exported to for
// databases of the server's own, which have no account directory.
const transferDir = "/srv/racksail/transfer"

// filePlace is where a database's file is: in its account's directory, or
// in the transfer directory for a database of the server's own.
func filePlace(slug, rel string) (FilePlace, error) {
	if rel != "" {
		clean, err := cleanRelative(rel)
		if err != nil {
			return FilePlace{}, ErrBadPath.New("path", rel, "reason", err.Error())
		}
		rel = clean
	}
	if slug != "" {
		return FilePlace{Place: placeAccount, Account: slug, Path: rel}, nil
	}
	if rel == "" {
		return FilePlace{Place: placeDir}, nil
	}
	return FilePlace{Place: placeDir, Path: transferDir + "/" + rel}, nil
}

// usersOf lists the users with access to a database.
func usersOf(ctx context.Context, rd store.Reader, db store.ID) ([]*store.Object[UserSpec, UserStatus], error) {
	return listOf(ctx, rd, User, map[string]string{"database": string(db)})
}

// regrantSteps give a database's users their access again, as emptying a
// PostgreSQL database takes the role its users start as there. An action's
// steps are kept with its change set, so they carry no passwords: the users
// exist, and only their access changes.
func regrantSteps(ctx context.Context, req reconcile.ActionRequest, ref ServerRef, db store.ID) ([]agent.Step, error) {
	if ref.Engine != enginePostgreSQL {
		return nil, nil
	}
	users, err := usersOf(ctx, req.Read, db)
	if err != nil {
		return nil, err
	}
	var steps []agent.Step
	for _, u := range users {
		in, err := userInput(ctx, req.Read, nil, ref, u, false)
		if err != nil {
			return nil, err
		}
		steps = append(steps, EnsureUser.Titled("Give "+u.Spec.Username+" its access again", in))
	}
	return steps, nil
}

// snapshotSteps take a snapshot of a database's data before something
// risky, when the backups module keeps snapshots.
func (m *Module) snapshotSteps(ctx context.Context, rd store.Reader, r *store.Resource, reason string) ([]agent.Step, error) {
	svc := m.services()
	if svc == nil {
		return nil, nil
	}
	snaps, err := capabilities.Snapshots.Get(svc.Capabilities)
	if err != nil {
		return nil, nil
	}
	return snaps.Before(ctx, rd, capabilities.SnapshotRequest{Resource: r, Reason: reason})
}

// PlanAction implements reconcile.ActionPlanner for databases.
func (r *databaseReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Database.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	srv, ref, err := serverOf(ctx, req.Read, obj.Spec.Server)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	slug, err := accountSlug(ctx, req.Read, obj.Scope)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Action == "import" || req.Action == "export" {
		if err := r.m.filesBeside(ctx, req.Read, obj, srv); err != nil {
			return reconcile.ActionPlan{}, err
		}
	}
	name := obj.Spec.Name
	// Loads would write past the quota that locked the database.
	if (req.Action == "import" || req.Action == "restore") && obj.Status.WriteLocked && !obj.Spec.KeepWritable {
		return reconcile.ActionPlan{}, ErrWriteLocked.New("database", name)
	}
	switch req.Action {
	case "import":
		var in ImportInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		from, err := filePlace(slug, in.Path)
		if err != nil || in.Path == "" {
			if err == nil {
				err = ErrBadPath.New("path", in.Path, "reason", "name the file to load")
			}
			return reconcile.ActionPlan{}, err
		}
		var steps []agent.Step
		if in.Replace {
			snap, err := r.m.snapshotSteps(ctx, req.Read, req.Resource, "Before importing "+path.Base(in.Path))
			if err != nil {
				return reconcile.ActionPlan{}, err
			}
			steps = append(steps, snap...)
			steps = append(steps, DumpDatabase.Titled("Keep a dump of "+name+" as it is", DumpOpInput{Server: ref, Database: name, To: FilePlace{Place: placeDumps}}))
		}
		in2 := databaseInput(ref, obj.Spec)
		steps = append(steps, LoadDump.Titled("Load "+path.Base(in.Path)+" into "+name, LoadInput{
			Server: ref, Database: name, From: from, Replace: in.Replace, Charset: in2.Charset, Collation: in2.Collation,
			MaxBytes: sqlLimit(slug != "", obj.Spec.QuotaBytes),
		}))
		if in.Replace {
			more, err := regrantSteps(ctx, req, ref, obj.ID)
			if err != nil {
				return reconcile.ActionPlan{}, err
			}
			steps = append(steps, more...)
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, nil
	case "export":
		var in ExportInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		to, err := filePlace(slug, in.Path)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		if to.Place == placeDir && to.Path == "" {
			to.Path = transferDir
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			DumpDatabase.Titled("Export "+name, DumpOpInput{Server: ref, Database: name, To: to}),
		}}}, nil
	case "dump":
		var in DumpInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		title := "Dump " + name
		if in.Label != "" {
			title += ": " + in.Label
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			DumpDatabase.Titled(title, DumpOpInput{Server: ref, Database: name, To: FilePlace{Place: placeDumps}}),
		}}}, nil
	case "restore":
		var in RestoreInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if !slices.ContainsFunc(obj.Status.Dumps, func(d DumpInfo) bool { return d.Name == in.Dump }) {
			return reconcile.ActionPlan{}, ErrNoDump.New("database", name, "dump", in.Dump)
		}
		snap, err := r.m.snapshotSteps(ctx, req.Read, req.Resource, "Before restoring the dump of "+in.Dump)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		in2 := databaseInput(ref, obj.Spec)
		steps := append(snap,
			DumpDatabase.Titled("Keep a dump of "+name+" as it is", DumpOpInput{Server: ref, Database: name, To: FilePlace{Place: placeDumps}}),
			LoadDump.Titled("Restore "+name+" as it was at "+in.Dump, LoadInput{
				Server: ref, Database: name, From: FilePlace{Place: placeDumps, Name: in.Dump}, Replace: true, Charset: in2.Charset, Collation: in2.Collation,
			}),
		)
		more, err := regrantSteps(ctx, req, ref, obj.ID)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: append(steps, more...)}}, nil
	case "optimize":
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			OptimizeDatabase.Titled("Optimize "+name, DatabaseInput{Server: ref, Database: name}),
		}}}, nil
	case "measure":
		return reconcile.ActionPlan{}, nil
	}
	return reconcile.ActionPlan{}, fmt.Errorf("databases.database has no action %q", req.Action)
}

// ApplyAction implements reconcile.ActionApplier for databases: what the
// steps made shows in the database's status, and in the action's output.
func (r *databaseReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	svc := r.m.services()
	if svc == nil {
		return nil, nil
	}
	obj, err := Database.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	srv, ref, err := serverOf(ctx, req.Read, obj.Spec.Server)
	if err != nil {
		return nil, err
	}
	// What the action's steps left is on the server the database server
	// runs on.
	client, err := r.m.agentOn(ctx, srv.Server)
	if err != nil {
		return nil, err
	}
	switch req.Action {
	case "measure", "import", "restore", "optimize":
		m, err := MeasureServer.Call(ctx, client, ServerInput{Server: ref}, agent.CallOptions{Owner: obj.ID})
		if err != nil {
			return nil, err
		}
		out := MeasureOutput{}
		for _, d := range m.Databases {
			if d.Name == obj.Spec.Name {
				out = MeasureOutput{SizeBytes: d.SizeBytes, Tables: d.Tables}
			}
		}
		if err := r.m.recordSize(ctx, obj.ID, out, time.Now().UTC()); err != nil {
			return nil, err
		}
		switch req.Action {
		case "restore":
			var in RestoreInput
			if err := decodeInput(req.Input, &in); err != nil {
				return nil, err
			}
			_, err := r.m.refreshDumps(ctx, client, obj, ref, "Before restoring "+in.Dump)
			return nil, err
		case "import":
			var in ImportInput
			if err := decodeInput(req.Input, &in); err != nil || !in.Replace {
				return nil, err
			}
			_, err := r.m.refreshDumps(ctx, client, obj, ref, "Before importing "+path.Base(in.Path))
			return nil, err
		}
		if req.Action == "measure" {
			return out, nil
		}
		return nil, nil
	case "dump":
		var in DumpInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		dumps, err := r.m.refreshDumps(ctx, client, obj, ref, in.Label)
		if err != nil || len(dumps) == 0 {
			return nil, err
		}
		return DumpOutput{Name: dumps[0].Name, Path: ref.DumpDir() + "/" + obj.Spec.Name + "/" + dumps[0].Name + ".sql.gz", SizeBytes: dumps[0].SizeBytes}, nil
	case "export":
		var in ExportInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		slug, err := accountSlug(ctx, req.Read, obj.Scope)
		if err != nil {
			return nil, err
		}
		return newestExport(ctx, client, slug, obj.Spec.Name, in.Path)
	}
	return nil, nil
}

// refreshDumps reads a database's dumps from its server, through the agent
// of the server that runs on, into its status, keeping the newest ones and
// removing the rest. Dumps the status didn't know yet, the ones an action
// just made, get the label saying why.
func (m *Module) refreshDumps(ctx context.Context, client agent.Client, obj *store.Object[DatabaseSpec, DatabaseStatus], ref ServerRef, label string) ([]DumpInfo, error) {
	dir := ref.DumpDir() + "/" + obj.Spec.Name
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: dir}, agent.CallOptions{Owner: obj.ID})
	if err != nil {
		return nil, err
	}
	var dumps []DumpInfo
	for _, f := range list.Entries {
		name, ok := strings.CutSuffix(path.Base(f.Path), ".sql.gz")
		if !ok || !dumpNamePattern.MatchString(name) {
			continue
		}
		t, _ := time.Parse("20060102-150405", name)
		info := DumpInfo{Name: name, Time: t, SizeBytes: f.Size, Engine: engineTitle(ref.Engine, ref.Version), Label: label}
		if i := slices.IndexFunc(obj.Status.Dumps, func(d DumpInfo) bool { return d.Name == name }); i >= 0 {
			info.Label, info.Engine = obj.Status.Dumps[i].Label, obj.Status.Dumps[i].Engine
		}
		dumps = append(dumps, info)
	}
	sort.Slice(dumps, func(i, j int) bool { return dumps[i].Name > dumps[j].Name })
	for len(dumps) > keptDumps {
		old := dumps[len(dumps)-1]
		if _, err := agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: dir + "/" + old.Name + ".sql.gz"}, agent.CallOptions{Owner: obj.ID}); err != nil {
			return nil, err
		}
		dumps = dumps[:len(dumps)-1]
	}
	err = m.updateStatus(ctx, obj.ID, func(r *store.Resource) error {
		db, err := Database.Decode(r)
		if err != nil {
			return err
		}
		db.Status.Dumps = dumps
		return encodeStatus(r, db.Status)
	})
	return dumps, err
}

// newestExport finds the file an export just wrote, for its output. An
// export left unnamed goes where FilePlace.withDefaults puts it: the
// account's databases directory, or the transfer directory itself for a
// database of the server's own.
func newestExport(ctx context.Context, client agent.Client, slug, database, rel string) (DumpOutput, error) {
	dir, exports := transferDir, transferDir
	if slug != "" {
		dir = accountHome(slug)
		exports = dir + "/databases"
	}
	if rel != "" {
		clean, err := cleanRelative(rel)
		if err != nil {
			return DumpOutput{}, err
		}
		info, err := agent.StatPath.Call(ctx, client, agent.PathInput{Path: dir + "/" + clean}, agent.CallOptions{})
		if err != nil {
			return DumpOutput{}, err
		}
		return DumpOutput{Path: dir + "/" + clean, SizeBytes: info.Info.Size}, nil
	}
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: exports}, agent.CallOptions{})
	if err != nil {
		return DumpOutput{}, err
	}
	var best DumpOutput
	for _, f := range list.Entries {
		if b := path.Base(f.Path); strings.HasPrefix(b, database+"-") && strings.HasSuffix(b, ".sql.gz") && f.Path > best.Path {
			best = DumpOutput{Path: f.Path, SizeBytes: f.Size}
		}
	}
	return best, nil
}

// encodeStatus writes a typed status back into a resource.
func encodeStatus(r *store.Resource, status any) error {
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	r.Status = raw
	return nil
}

// updateStatus changes a resource's status with what fn makes of it. Status
// writes don't change the resource's revision, so they never conflict with
// changes of its settings.
func (m *Module) updateStatus(ctx context.Context, id store.ID, fn func(*store.Resource) error) error {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil
	}
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:databases"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, r.Status)
	})
	if store.ErrNotFound.Is(err) {
		return nil
	}
	return err
}

// recordSize keeps what measuring found of a database in its status.
func (m *Module) recordSize(ctx context.Context, id store.ID, size MeasureOutput, now time.Time) error {
	return m.updateStatus(ctx, id, func(r *store.Resource) error {
		db, err := Database.Decode(r)
		if err != nil {
			return err
		}
		db.Status.SizeBytes, db.Status.Tables, db.Status.MeasuredAt = size.SizeBytes, size.Tables, now
		return encodeStatus(r, db.Status)
	})
}
