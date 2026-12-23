package backups

import (
	"context"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"sort"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// tag groups the module's operations in the API reference.
const apiTag = "Backups"

// RegisterAPI implements modules.APIProvider: the time browser's restore
// points and the files in them, an overview of what is backed up, the
// backups that ran and the restore tests, the key ceremony, accounts'
// own backups and restores, archives to download and import, the host
// keys of SFTP servers, the standby servers replicas go to, and restoring
// a whole server.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	m.registerOverview(a, svc)
	m.registerPoints(a, svc)
	m.registerRecords(a, svc)
	m.registerKey(a, svc)
	m.registerAccounts(a, svc)
	m.registerArchives(a, svc)
	m.registerServer(a, svc)
}

// OwnerParam says whose backups a request is about.
type OwnerParam struct {
	Owner string `query:"owner" doc:"Whose backups: server, the default, or account:<id>"`
}

// scope reads the owner: the server or an account.
func (p OwnerParam) scope() (store.Scope, error) {
	if p.Owner == "" || p.Owner == string(store.ScopeServer) {
		return store.ServerScope(), nil
	}
	s, err := store.ParseScope(p.Owner)
	if err != nil || s.Level != store.ScopeAccount {
		return store.Scope{}, i18n.Invalid(i18n.Field("query.owner", i18n.ErrBadValue, "reason", "use server or account:<id>"))
	}
	return s, nil
}

// PointView is a restore point as the time browser shows it.
type PointView struct {
	ID     string      `json:"id" doc:"The restore point, as restores name it"`
	Source string      `json:"source" enum:"backup,snapshot,request,change" doc:"What it is: a backup at a destination, a scheduled snapshot, a snapshot taken before something risky, or one taken before a change was applied"`
	Time   time.Time   `json:"time" doc:"When it was taken"`
	Scope  store.Scope `json:"scope" doc:"Whose data it holds: an account's, or the server's"`
	// Reason says why it was taken, as people read it.
	Reason string `json:"reason" doc:"Why it was taken" example:"Before updating to 1.2.3"`
	// Origin is the policy, schedule, resource or change it was taken for,
	// and OriginName what that is called.
	Origin     store.ID `json:"origin,omitempty" doc:"The policy, schedule, resource or change it was taken for"`
	OriginName string   `json:"originName,omitempty" doc:"What the policy, schedule, resource or change is called"`
	// Destination is where a backup is, and DestinationName its name.
	Destination     store.ID        `json:"destination,omitempty" doc:"The destination a backup is at"`
	DestinationName string          `json:"destinationName,omitempty" doc:"The destination's name"`
	SizeBytes       int64           `json:"sizeBytes,omitempty" doc:"What it added when it was taken, in bytes"`
	Expires         time.Time       `json:"expires,omitzero" doc:"When it is deleted; kept as its retention says when left out"`
	Resources       []PointResource `json:"resources,omitempty" doc:"The resources whose data it holds"`
	Paths           []string        `json:"paths,omitempty" doc:"Further directories it holds"`
	Manifest        bool            `json:"manifest,omitempty" doc:"Whether it holds the settings of the account's resources, so deleted ones can be made again"`
	Panel           bool            `json:"panel,omitempty" doc:"Whether it holds the panel's settings and secrets, for restoring the whole server"`
	Lacks           []Lack          `json:"lacks,omitempty" doc:"What it should hold but doesn't, since it couldn't be read when the backup was made"`
	Server          store.ID        `json:"server,omitempty" doc:"The other server of the cluster its data was taken on; empty for the panel's own"`
}

// viewOf describes a point for the time browser, with the names of what
// it refers to as rd has them.
func viewOf(ctx context.Context, rd store.Reader, kinds *store.KindRegistry, p Point) PointView {
	v := PointView{
		ID: p.ID, Source: p.Source, Time: p.Time, Scope: p.Scope, Reason: pointReason(p), Origin: p.Origin, Destination: p.Destination,
		SizeBytes: p.SizeBytes, Expires: p.Expires, Paths: slices.Clone(p.Paths), Manifest: p.Manifest, Panel: p.Panel, Lacks: p.Lacks, Server: p.Server,
	}
	for _, r := range p.Resources {
		// Earlier releases recorded what a restore replaced as a resource's
		// that has no ID.
		if r.ID == "" {
			v.Paths = append(v.Paths, r.Paths...)
			continue
		}
		v.Resources = append(v.Resources, r)
	}
	if p.Origin != "" && p.Source != SourceChange {
		if r, err := rd.Get(ctx, p.Origin); err == nil {
			v.OriginName = titleOf(kinds, r)
		}
	}
	if p.Destination != "" {
		if d, err := Destination.Get(ctx, rd, p.Destination); err == nil {
			v.DestinationName = d.Spec.Name
		}
	}
	return v
}

// mayBrowse checks that the signed-in actor may browse the restore points
// of a scope.
func mayBrowse(ctx context.Context, svc *modules.Services, scope store.Scope) error {
	return api.Authorize(ctx, svc.Authorizer, PermPoints, auth.Target{Scope: scope})
}

// readablePoint finds a restore point the signed-in actor may browse. A
// point they may not browse is one they don't learn of: it answers as one
// that isn't there, as resources of other accounts do.
func (m *Module) readablePoint(ctx context.Context, svc *modules.Services, id string) (Point, error) {
	gone := i18n.ErrNotFound.New("what", "The restore point "+id)
	if !pointPattern.MatchString(id) {
		return Point{}, gone
	}
	p, err := m.pointOf(ctx, svc, svc.Store, id)
	if ErrNoPoint.Is(err) || store.ErrNotFound.Is(err) {
		return Point{}, gone
	}
	if err != nil {
		return Point{}, err
	}
	if err := mayBrowse(ctx, svc, p.Scope); err != nil {
		if i18n.ErrForbidden.Is(err) {
			return Point{}, gone
		}
		return Point{}, err
	}
	return p, nil
}

type pointsInput struct {
	OwnerParam
	Account     store.ID `query:"account" doc:"Narrows the server's list to one account's restore points"`
	Resource    store.ID `query:"resource" doc:"Lists the restore points that hold one resource's data"`
	Source      string   `query:"source" enum:"backup,snapshot,request,change" doc:"Lists one kind of restore point: backups, scheduled snapshots, snapshots taken before something risky, or those taken before changes"`
	Destination store.ID `query:"destination" doc:"Lists the backups at one destination"`
	Before      string   `query:"before" doc:"Lists the restore points taken at or before a moment, in RFC 3339, to go back in time" example:"2026-10-01T00:00:00Z"`
	Cursor      string   `query:"cursor" doc:"Where the previous page ended"`
	Limit       int      `query:"limit" minimum:"0" maximum:"500" doc:"How many to list; 50 when left out"`
}

// PointsOutput is a page of restore points.
type PointsOutput struct {
	Body struct {
		Points []PointView `json:"points" doc:"The restore points, newest first"`
		Next   string      `json:"next,omitempty" doc:"The cursor of the next page"`
	}
}

type pointInput struct {
	Point string `path:"point" doc:"The restore point, as listBackupsPoints names it"`
}

// PointOutput is one restore point.
type PointOutput struct {
	Body PointView
}

type filesInput struct {
	Point string `path:"point" doc:"The restore point, as listBackupsPoints names it"`
	Dir   string `query:"dir" doc:"The directory whose contents are listed, as it was on the server; the restore point's own directories when left out"`
	Limit int    `query:"limit" minimum:"0" maximum:"10000" doc:"The most entries listed; 1000 when left out"`
}

// FilesOutput is what a restore point holds in a directory.
type FilesOutput struct {
	Body struct {
		Dir       string      `json:"dir,omitempty" doc:"The directory listed; empty for the restore point's own directories"`
		Entries   []FileEntry `json:"entries" doc:"The files and directories in it"`
		Truncated bool        `json:"truncated,omitempty" doc:"Whether there were more than the limit"`
	}
}

func (m *Module) registerPoints(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "listBackupsPoints", Method: http.MethodGet, Path: api.Prefix + "/backups/points", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List restore points",
		Description: "Lists the moments data can be restored from, newest first: backups at every destination, scheduled snapshots, snapshots taken " +
			"before something risky and those taken before changes were applied. An account's people see their account's; the server's people see every " +
			"account's and the server's own. Filter by account, resource, kind of restore point, destination or moment.",
	}
	api.Describe(&op, api.Info{Kind: Restore.Name(), Operation: "points", Permission: string(PermPoints), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *pointsInput) (*PointsOutput, error) {
		scope, err := in.scope()
		if err != nil {
			return nil, err
		}
		f := PointFilter{Source: in.Source, Destination: in.Destination, Cursor: in.Cursor, Limit: in.Limit}
		if in.Before != "" {
			t, err := time.Parse(time.RFC3339, in.Before)
			if err != nil {
				return nil, i18n.Invalid(i18n.Field("query.before", i18n.ErrBadValue, "reason", "use a moment in RFC 3339, such as 2026-10-01T00:00:00Z"))
			}
			f.Before = t
		}
		switch {
		case in.Resource != "":
			res, err := svc.Store.Get(ctx, in.Resource)
			if err != nil {
				return nil, err
			}
			if err := api.AuthorizeRead(ctx, svc.Authorizer, res.Meta); err != nil {
				return nil, err
			}
			if err := mayBrowse(ctx, svc, res.Scope); err != nil {
				return nil, err
			}
			f.Resource = res.ID
			// A point of the server's that holds the resource, such as
			// one a change across accounts took, lists every account's
			// resources it holds, so only the server's people see it.
			if res.Scope.Level != store.ScopeServer && mayBrowse(ctx, svc, store.ServerScope()) != nil {
				f.Scopes = []store.Scope{res.Scope}
			}
		case scope.Level == store.ScopeAccount:
			if err := mayBrowse(ctx, svc, scope); err != nil {
				return nil, err
			}
			f.Scopes = []store.Scope{scope}
		default:
			if err := mayBrowse(ctx, svc, scope); err != nil {
				return nil, err
			}
			if in.Account != "" {
				f.Scopes = []store.Scope{store.AccountScope(in.Account)}
			}
		}
		if f.Source == "" || f.Source == SourceRequest {
			if err := m.syncRequests(ctx, svc); err != nil && svc.Log != nil {
				svc.Log.Warn("reading the snapshots taken on request", "error", err)
			}
		}
		points, next, err := m.records().Points(ctx, f)
		if err != nil {
			return nil, err
		}
		out := &PointsOutput{}
		out.Body.Points = make([]PointView, 0, len(points))
		for _, p := range points {
			out.Body.Points = append(out.Body.Points, viewOf(ctx, svc.Store, svc.Kinds, p))
		}
		out.Body.Next = next
		return out, nil
	})

	op = huma.Operation{
		OperationID: "getBackupsPoint", Method: http.MethodGet, Path: api.Prefix + "/backups/points/{point}", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Show a restore point",
		Description: "Shows a restore point: when it was taken and why, where it is, and the resources and directories whose data it holds.",
	}
	api.Describe(&op, api.Info{Kind: Restore.Name(), Operation: "point", Permission: string(PermPoints), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *pointInput) (*PointOutput, error) {
		p, err := m.readablePoint(ctx, svc, in.Point)
		if err != nil {
			return nil, err
		}
		return &PointOutput{Body: viewOf(ctx, svc.Store, svc.Kinds, p)}, nil
	})

	op = huma.Operation{
		OperationID: "listBackupsPointFiles", Method: http.MethodGet, Path: api.Prefix + "/backups/points/{point}/files", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List the files in a restore point",
		Description: "Lists the files and directories a restore point holds in a directory, as they were when it was taken, with their sizes and when they " +
			"last changed, to choose what to restore. Without a directory it lists the directories the restore point holds.",
	}
	api.Describe(&op, api.Info{Kind: Restore.Name(), Operation: "point-files", Permission: string(PermPoints), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *filesInput) (*FilesOutput, error) {
		p, err := m.readablePoint(ctx, svc, in.Point)
		if err != nil {
			return nil, err
		}
		out := &FilesOutput{}
		if in.Dir == "" {
			out.Body.Entries = rootsOf(p)
			return out, nil
		}
		if checkPath(in.Dir) != nil || !pointHoldsPath(p, in.Dir) {
			return nil, ErrNotInPoint.New("point", p.ID, "what", in.Dir)
		}
		limit := in.Limit
		if limit == 0 {
			limit = 1000
		}
		entries, truncated, err := m.pointFiles(ctx, svc, p, in.Dir, limit)
		if err != nil {
			return nil, err
		}
		out.Body.Dir, out.Body.Entries, out.Body.Truncated = in.Dir, entries, truncated
		return out, nil
	})
}

// rootsOf are the directories a restore point holds, as the time browser
// starts from them.
func rootsOf(p Point) []FileEntry {
	out := []FileEntry{}
	seen := map[string]bool{}
	for _, dir := range p.AllPaths() {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, FileEntry{Name: path.Base(dir), Type: "dir", Path: dir})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// pointFiles lists what a restore point holds in a directory: from its
// repository for a backup, and from its snapshot otherwise.
func (m *Module) pointFiles(ctx context.Context, svc *modules.Services, p Point, dir string, limit int) ([]FileEntry, bool, error) {
	if p.Source == SourceBackup {
		repo, err := m.repoOf(ctx, svc, p.Destination, nil)
		if err != nil {
			return nil, false, err
		}
		res, err := ListFiles.Call(ctx, svc.Agent, FilesInput{Repo: repo, Snapshot: p.Snapshot, Dir: dir, Limit: limit}, agent.CallOptions{})
		if err != nil {
			return nil, false, err
		}
		return res.Entries, res.Truncated, nil
	}
	// The snapshot is read on the server it is on.
	server, ok := snapshotServer(p, dir)
	if !ok {
		server = p.Server
	}
	at, ok := inSnapshot(p, server, dir)
	if !ok {
		// Dumps of a snapshot taken on request are files of their own.
		if p.Source == SourceRequest && underAny(dir, []string{PointsDir}) {
			at = dir
		} else {
			return nil, false, ErrNotInPoint.New("point", p.ID, "what", dir)
		}
	}
	client, err := agentOn(ctx, svc, server)
	if err != nil {
		return nil, false, err
	}
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: at}, agent.CallOptions{})
	if err != nil {
		return nil, false, err
	}
	out := make([]FileEntry, 0, min(len(list.Entries), limit))
	for _, e := range list.Entries {
		if len(out) == limit {
			return out, true, nil
		}
		name := path.Base(e.Path)
		out = append(out, FileEntry{
			Name: name, Type: entryType(e.Mode), Path: path.Join(dir, name), Size: e.Size, Mode: uint32(e.Mode),
			MTime: e.ModTime, UID: e.UID, GID: e.GID,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, false, nil
}

// entryType names a file's type as restic does.
func entryType(mode fs.FileMode) string {
	switch {
	case mode.IsDir():
		return "dir"
	case mode&fs.ModeSymlink != 0:
		return "symlink"
	case mode&fs.ModeNamedPipe != 0:
		return "fifo"
	case mode&fs.ModeSocket != 0:
		return "socket"
	case mode&fs.ModeCharDevice != 0:
		return "chardev"
	case mode&fs.ModeDevice != 0:
		return "dev"
	case mode.IsRegular():
		return "file"
	}
	return "irregular"
}

// Coverage is how a policy backs up what an overview is about.
type Coverage struct {
	Policy store.ID `json:"policy" doc:"The policy"`
	Name   string   `json:"name" doc:"Its name"`
	// Frequency is how often it backs the owner up: its own, or what the
	// account's plan allows.
	Frequency   string      `json:"frequency" enum:"hourly,daily,weekly" doc:"How often it backs up what the overview is about"`
	Keep        Retention   `json:"keep" doc:"How many backups it keeps"`
	Next        time.Time   `json:"next,omitzero" doc:"When it next backs up"`
	LastSuccess time.Time   `json:"lastSuccess,omitzero" doc:"When a backup of it last worked at every destination"`
	Last        *RunSummary `json:"last,omitempty" doc:"How its last backup went"`
	Paused      bool        `json:"paused,omitempty" doc:"Whether it is paused"`
}

// PlanCoverage is the backup policy of the hosting plan an account is on.
type PlanCoverage struct {
	Name    string                   `json:"name" doc:"The plan's name"`
	Backups capabilities.PlanBackups `json:"backups" doc:"How the plan has the account backed up"`
}

// Overview says how what belongs to an owner is backed up.
type Overview struct {
	Scope store.Scope `json:"scope" doc:"Whose backups the overview is about"`
	// Policies are those that take what belongs to the owner.
	Policies []Coverage `json:"policies" doc:"The policies that back up what belongs to the owner"`
	// Plan is the account's plan's backup policy, for an account on one.
	Plan *PlanCoverage `json:"plan,omitempty" doc:"The backup policy of the hosting plan the account is on"`
	// Latest are the newest restore points.
	Latest []PointView `json:"latest" doc:"The newest restore points"`
	// LastBackup is when what belongs to the owner was last backed up.
	LastBackup time.Time `json:"lastBackup,omitzero" doc:"When a backup last took what belongs to the owner"`
	// Key is the backup key, for the server's overview.
	Key *KeyState `json:"key,omitempty" doc:"The backup key, in the server's overview"`
}

// OverviewOutput is an overview of backups.
type OverviewOutput struct {
	Body Overview
}

func (m *Module) registerOverview(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "getBackupsOverview", Method: http.MethodGet, Path: api.Prefix + "/backups/overview", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Show how backups go",
		Description: "Shows how what belongs to the server or an account is backed up: the policies that take it, how often and when next, how their last " +
			"backups went, the hosting plan's backup policy for an account on one, the newest restore points, and for the server the backup key.",
	}
	api.Describe(&op, api.Info{Kind: Policy.Name(), Operation: "overview", Permission: string(PermPoints), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *OwnerParam) (*OverviewOutput, error) {
		scope, err := in.scope()
		if err != nil {
			return nil, err
		}
		if err := mayBrowse(ctx, svc, scope); err != nil {
			return nil, err
		}
		ov, err := m.overview(ctx, svc, scope)
		if err != nil {
			return nil, err
		}
		if scope.Level == store.ScopeServer {
			if actor, err := api.Actor(ctx); err == nil && svc.Authorizer.Authorize(ctx, actor, auth.KindPermission(Key.Name(), "read"), auth.Target{Scope: scope}) == nil {
				if k, err := m.keyState(ctx, svc); err == nil {
					ov.Key = &k
				}
			}
		}
		return &OverviewOutput{Body: ov}, nil
	})
}

// overview works out how what belongs to a scope is backed up.
func (m *Module) overview(ctx context.Context, svc *modules.Services, scope store.Scope) (Overview, error) {
	ov := Overview{Scope: scope, Policies: []Coverage{}, Latest: []PointView{}}
	data, _ := capabilities.Data.Get(svc.Capabilities)
	s := m.settingsOf(ctx)
	if scope.Level == store.ScopeAccount {
		if plans, err := capabilities.Plans.Get(svc.Capabilities); err == nil {
			if p, has, err := plans.Plan(ctx, svc.Store, scope.ID); err == nil && has {
				ov.Plan = &PlanCoverage{Name: p.Name, Backups: p.Backups}
			}
		}
	}
	policies, err := listAll(ctx, svc.Store, Policy.Name(), nil)
	if err != nil {
		return ov, err
	}
	for _, res := range policies {
		pol, err := Policy.Decode(res)
		if err != nil || pol.Deleted() {
			continue
		}
		pf := factsOr(ctx, m.records(), pol.ID, policyFactsOf(pol.Status))
		cov := Coverage{Policy: pol.ID, Name: pol.Spec.Name, Frequency: pol.Spec.Frequency, Keep: pol.Spec.Keep, LastSuccess: pf.LastSuccess,
			Last: pf.Last, Paused: pol.Spec.Paused}
		if scope.Level == store.ScopeAccount {
			if data == nil {
				continue
			}
			work, err := newResolver(svc, data).resolve(ctx, pol.Spec.Target)
			if err != nil {
				continue
			}
			i := slices.IndexFunc(work, func(w scopeWork) bool { return w.Scope == scope })
			if i < 0 {
				continue
			}
			if p, ok := m.planPolicies(ctx, svc, pol, work[i:i+1])[scope]; ok {
				if p.Frequency == capabilities.BackupNone {
					continue
				}
				cov.Frequency, cov.Keep = p.Frequency, p.Keep
			}
			// An account's people see the policy, not how it went for
			// the others it takes.
			cov.Last = nil
		}
		cov.Next = nextDue(cov.Frequency, string(pol.ID)+cov.Frequency, pf.Ran[cov.Frequency], pol.CreatedAt, s)
		ov.Policies = append(ov.Policies, cov)
	}
	f := PointFilter{Limit: 10}
	if scope.Level == store.ScopeAccount {
		f.Scopes = []store.Scope{scope}
	}
	points, _, err := m.records().Points(ctx, f)
	if err != nil {
		return ov, err
	}
	for _, p := range points {
		ov.Latest = append(ov.Latest, viewOf(ctx, svc.Store, svc.Kinds, p))
	}
	backups, _, err := m.records().Points(ctx, PointFilter{Scopes: f.Scopes, Source: SourceBackup, Limit: 1})
	if err != nil {
		return ov, err
	}
	if len(backups) > 0 {
		ov.LastBackup = backups[0].Time
	}
	return ov, nil
}

type runsInput struct {
	Policy store.ID `query:"policy" doc:"Lists one policy's backups; every policy's when left out"`
	Cursor string   `query:"cursor" doc:"Where the previous page ended"`
	Limit  int      `query:"limit" minimum:"0" maximum:"500" doc:"How many to list; 50 when left out"`
}

// RunsOutput is a page of backups that ran.
type RunsOutput struct {
	Body struct {
		Runs []RunRecord `json:"runs" doc:"The backups, newest first"`
		Next string      `json:"next,omitempty" doc:"The cursor of the next page"`
	}
}

type runInput struct {
	Run store.ID `path:"run" doc:"The backup's ID"`
}

// RunRecordOutput is one backup that ran.
type RunRecordOutput struct {
	Body RunRecord
}

type testsInput struct {
	Destination store.ID `query:"destination" doc:"Lists one destination's checks and restore tests; every destination's when left out"`
	Cursor      string   `query:"cursor" doc:"Where the previous page ended"`
	Limit       int      `query:"limit" minimum:"0" maximum:"500" doc:"How many to list; 50 when left out"`
}

// TestsOutput is a page of integrity checks and restore tests.
type TestsOutput struct {
	Body struct {
		Tests []TestRecord `json:"tests" doc:"The checks and restore tests, newest first"`
		Next  string       `json:"next,omitempty" doc:"The cursor of the next page"`
	}
}

func (m *Module) registerRecords(a huma.API, svc *modules.Services) {
	policyRead := auth.KindPermission(Policy.Name(), "read")
	op := huma.Operation{
		OperationID: "listBackupsRuns", Method: http.MethodGet, Path: api.Prefix + "/backups/runs", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List the backups that ran",
		Description: "Lists the backups policies ran, newest first: when, at which frequency, how each went at every destination, what they added " +
			"and what they couldn't take.",
	}
	api.Describe(&op, api.Info{Kind: Policy.Name(), Operation: "runs", Permission: string(policyRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *runsInput) (*RunsOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, policyRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		runs, next, err := m.records().Runs(ctx, in.Policy, in.Limit, in.Cursor)
		if err != nil {
			return nil, err
		}
		out := &RunsOutput{}
		out.Body.Runs, out.Body.Next = runs, next
		if out.Body.Runs == nil {
			out.Body.Runs = []RunRecord{}
		}
		return out, nil
	})

	op = huma.Operation{
		OperationID: "getBackupsRun", Method: http.MethodGet, Path: api.Prefix + "/backups/runs/{run}", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Show a backup that ran",
		Description: "Shows how one backup went: what it took, how it went at each destination, what it added and what it couldn't take.",
	}
	api.Describe(&op, api.Info{Kind: Policy.Name(), Operation: "run-record", Permission: string(policyRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *runInput) (*RunRecordOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, policyRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		rec, err := m.records().Run(ctx, in.Run)
		if err != nil {
			return nil, err
		}
		return &RunRecordOutput{Body: rec}, nil
	})

	destRead := auth.KindPermission(Destination.Name(), "read")
	op = huma.Operation{
		OperationID: "listBackupsTests", Method: http.MethodGet, Path: api.Prefix + "/backups/tests", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List integrity checks and restore tests",
		Description: "Lists the integrity checks of the destinations' repositories and the restore tests that restored a sample of their newest backups, " +
			"newest first, with what each found wrong. They run once a month, and when someone checks a destination.",
	}
	api.Describe(&op, api.Info{Kind: Destination.Name(), Operation: "tests", Permission: string(destRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *testsInput) (*TestsOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, destRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		tests, next, err := m.records().Tests(ctx, in.Destination, in.Limit, in.Cursor)
		if err != nil {
			return nil, err
		}
		out := &TestsOutput{}
		out.Body.Tests, out.Body.Next = tests, next
		if out.Body.Tests == nil {
			out.Body.Tests = []TestRecord{}
		}
		return out, nil
	})
}
