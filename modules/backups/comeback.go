package backups

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A server that is restored comes back in two steps. The panel starts with the
// old one's settings and sets up what they describe. Then the data follows,
// that of every account and the server's own: each thing from the best of the
// backups that hold it, and what can take hours in a restore of its own, so
// nothing else waits for it. What works with data that isn't back yet doesn't
// start until it is. Backups go on without it and copies wait, or they would
// have the good ones that hold it deleted in time. A restore that fails is
// tried again, and at last left to a person.
//
// The marker that the restore left on this machine says that a server comes
// back here. How far it is, is kept with the module's other facts, which are
// in the panel's database and so in every backup of it: those of another
// machine's comeback mean nothing here.

// comebackID is what the facts of a server's comeback are kept under.
const comebackID = store.ID("server_restore")

const (
	// comebackEvery is how often a comeback under way is looked after, and
	// comebackPause how often one is that waits for a person, or that couldn't
	// go on.
	comebackEvery = 5 * time.Second
	comebackPause = time.Minute
	// setUpWithin is how long the server may take to set up what the restored
	// settings describe before its data comes back all the same.
	setUpWithin = time.Hour
	// mountedFor is how long a storage pool is mounted before it is looked at:
	// those of ZFS mount the folders on them one after another.
	mountedFor = 30 * time.Second
	// listedWithin is how long a destination may take to list its backups, and
	// listTries how often the one the server was restored from is asked before
	// the backups at others are taken instead.
	listedWithin = 5 * time.Minute
	listTries    = 10
	// settlesWithin is how long nothing is backed up or copied by itself while
	// data still comes back. After that it is, without what isn't back.
	settlesWithin = 24 * time.Hour
)

// comebackAgain is how long after it failed a restore of a comeback is tried
// again, each time.
var comebackAgain = []time.Duration{10 * time.Minute, time.Hour, 5 * time.Hour}

// comeback is how far a restored server's data is back. Snapshot and Began say
// which restore of a server it is about, as its marker has them.
type comeback struct {
	Snapshot    string    `json:"snapshot"`
	Began       time.Time `json:"began"`
	Destination store.ID  `json:"destination,omitempty"`
	// Pools are the storage pools that are mounted. Held are the places on
	// them that had files soon after they were, which stay as they are, and
	// Empty those that had none, whose data comes back whatever someone puts
	// there until then.
	Pools []comebackPool `json:"pools,omitempty"`
	Held  []string       `json:"held,omitempty"`
	Empty []string       `json:"empty,omitempty"`
	// Tries is how often it was tried to work out what comes back from where,
	// and Planned when that was done.
	Tries   int            `json:"tries,omitempty"`
	Planned time.Time      `json:"planned,omitzero"`
	Parts   []comebackPart `json:"parts,omitempty"`
	// Lacking is what no backup has the data of, and no disk of the server
	// has kept.
	Lacking []string `json:"lacking,omitempty"`
	// Told is the last event published about it, and Ended when nothing was
	// under way any more.
	Told  string    `json:"told,omitempty"`
	Ended time.Time `json:"ended,omitzero"`
}

// comebackPool is a storage pool of a server that comes back, since when it is
// mounted, and whether it was looked at which places on it have no files.
type comebackPool struct {
	ID     store.ID  `json:"id"`
	Since  time.Time `json:"since"`
	Looked bool      `json:"looked,omitempty"`
}

// comebackPart is what one restore of a comeback puts back.
type comebackPart struct {
	ID     store.ID        `json:"id"`
	Scope  store.Scope     `json:"scope"`
	Point  string          `json:"point"`
	Pieces []comebackPiece `json:"pieces"`
	// Long says that it may take hours.
	Long bool `json:"long,omitempty"`
	// Made says that the restore was made. Until then, Tries is how often that
	// was refused, the last time at Tried; from then on how often it was tried
	// again. Error is why it isn't done.
	Made  bool      `json:"made,omitempty"`
	Tries int       `json:"tries,omitempty"`
	Tried time.Time `json:"tried,omitzero"`
	Error string    `json:"error,omitempty"`
	// Settled says that nothing more is to come of it, and Dropped that this is
	// so because someone deleted its restore.
	Settled bool `json:"settled,omitempty"`
	Dropped bool `json:"dropped,omitempty"`
}

// comebackPiece is a resource whose data comes back, or a folder: Name is its
// ID, or its path, and What how people call it. Dirs are where its files are.
// With are others whose data lies there too and comes back with it.
type comebackPiece struct {
	Name string   `json:"name"`
	What string   `json:"what"`
	Dirs []string `json:"dirs,omitempty"`
	With []string `json:"with,omitempty"`
}

// spec is the restore that puts a part back.
func (p comebackPart) spec() RestoreSpec {
	spec := RestoreSpec{Point: p.Point, Replace: true, NoSnapshot: true, KeepPools: true, Description: "Restoring the server"}
	for _, t := range p.Pieces {
		if path.IsAbs(t.Name) {
			spec.Paths = append(spec.Paths, t.Name)
		} else {
			spec.Resources = append(spec.Resources, RestoreResource{ID: store.ID(t.Name)})
		}
	}
	return spec
}

// restoredFrom is the marker of the restore that made this server the one it
// is, while its data isn't all back; nil for any other server.
func (m *Module) restoredFrom(ctx context.Context, svc *modules.Services) (*ServerRestoreMarker, error) {
	m.mu.Lock()
	marker, known := m.marker, m.markerKnown
	m.mu.Unlock()
	if known || svc == nil || svc.Agent == nil {
		return marker, nil
	}
	raw, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: markerFile, MaxBytes: markerMaxBytes}, agent.CallOptions{})
	if err != nil && (ctx.Err() != nil || agent.ErrUnreachable.Is(err)) {
		return nil, err
	}
	if err == nil {
		marker = &ServerRestoreMarker{}
		if err = json.Unmarshal(raw.Content, marker); err != nil {
			marker = nil
		}
	}
	if err != nil && !isGone(err) && svc.Log != nil {
		svc.Log.Error("backups: reading what a server's restore left to be put back", "file", markerFile, "error", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.marker, m.markerKnown = marker, true
	return marker, nil
}

// comebackOf is how far the comeback is that a marker is about.
func (m *Module) comebackOf(ctx context.Context, marker *ServerRestoreMarker) (comeback, error) {
	c, _, err := factsOf[comeback](ctx, m.records(), comebackID)
	if err == nil && (c.Snapshot != marker.Snapshot || !c.Began.Equal(marker.Started)) {
		c = comeback{Snapshot: marker.Snapshot, Began: marker.Started}
	}
	return c, err
}

// keepComeback notes how far a comeback is, if that is news.
func (m *Module) keepComeback(ctx context.Context, c comeback) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if was, err := m.records().Facts(ctx, comebackID); err == nil && bytes.Equal(was, raw) {
		return nil
	}
	return m.records().UpdateFacts(ctx, comebackID, func(json.RawMessage) (json.RawMessage, error) { return raw, nil })
}

// comingBack reports whether a restored server's data is still on its way, so
// that nothing is backed up, copied or deleted by itself yet.
func (m *Module) comingBack(ctx context.Context, svc *modules.Services, now time.Time) bool {
	marker, err := m.restoredFrom(ctx, svc)
	if err != nil || marker == nil {
		return err != nil
	}
	c, err := m.comebackOf(ctx, marker)
	return err != nil || c.Planned.IsZero() || c.Ended.IsZero() && now.Sub(c.Planned) < settlesWithin
}

// comeBack puts back the data of a server that was restored, until nothing of
// it is outstanding.
func (m *Module) comeBack(ctx context.Context) {
	svc := m.services()
	if svc == nil || waitsForPool(ctx, svc) {
		return
	}
	said := ""
	for {
		wait, err := m.comeBackStep(ctx, svc)
		if err != nil {
			wait = comebackPause
			if msg := err.Error(); msg != said && svc.Log != nil && ctx.Err() == nil {
				said = msg
				svc.Log.Warn("backups: putting back the data of the restored server", "error", err)
			}
		} else if wait == 0 {
			return
		}
		var setUp <-chan struct{}
		if !svc.IsSetUp() {
			setUp = svc.SetUp
		}
		select {
		case <-ctx.Done():
			return
		case <-setUp:
		case <-time.After(wait):
		}
	}
}

// comeBackStep takes the comeback of a restored server as far as it goes now,
// and answers with when to look after it again: never when it is over.
func (m *Module) comeBackStep(ctx context.Context, svc *modules.Services) (time.Duration, error) {
	marker, err := m.restoredFrom(ctx, svc)
	if err != nil {
		return 0, err
	}
	if marker == nil {
		raw, err := m.records().Facts(ctx, comebackID)
		if err == nil && len(raw) > 0 {
			err = m.records().DeleteFacts(ctx, comebackID)
		}
		return 0, err
	}
	c, err := m.comebackOf(ctx, marker)
	if err != nil {
		return 0, err
	}
	soon, err := m.lookAtPools(ctx, svc, marker, &c)
	if err != nil {
		return 0, err
	}
	if !svc.IsSetUp() && m.since() < setUpWithin {
		return comebackEvery, nil
	}
	if c.Planned.IsZero() {
		if soon {
			return comebackEvery, nil
		}
		c.Tries++
		planned := c
		if err := m.planComeback(ctx, svc, marker, &planned); err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if kept := m.keepComeback(ctx, c); kept != nil {
				return 0, kept
			}
			return 0, err
		}
		c = planned
		c.Planned = m.clock()
		if err := m.keepComeback(ctx, c); err != nil {
			return 0, err
		}
	}
	if c.Told == "" {
		m.tellRestored(ctx, svc, marker, c)
		c.Told = EventServerRestored
	}
	err = m.makeParts(ctx, svc, &c)
	busy := false
	if err == nil {
		busy, err = m.lookAtParts(ctx, svc, &c)
	}
	open := slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return !p.Settled })
	switch {
	case err != nil:
	case busy:
		c.Ended = time.Time{}
	case c.Ended.IsZero():
		c.Ended = m.clock()
		if open || slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return !p.Made }) {
			m.tellUnfinished(ctx, svc, marker, c)
			c.Told = EventServerUnfinished
		}
	}
	if kept := m.keepComeback(ctx, c); kept != nil || err != nil {
		return 0, cmp.Or(err, kept)
	}
	if err := m.goOnWithout(ctx, svc); err != nil {
		return 0, err
	}
	switch {
	case busy:
		return comebackEvery, nil
	case open:
		return comebackPause, nil
	}
	// What couldn't even be asked for stays an alert.
	if c.Told != EventServerBack && !slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return !p.Made }) {
		m.tellBack(ctx, svc, marker, c)
		c.Told = EventServerBack
		if err := m.keepComeback(ctx, c); err != nil {
			return 0, err
		}
	}
	// The marker goes first. The other way round, a panel that stops in between
	// would put everything back again, over what changed since.
	if _, err := agent.RemovePath.Call(ctx, svc.Agent, agent.RemovePathInput{Path: markerFile}, agent.CallOptions{}); err != nil {
		return 0, err
	}
	m.mu.Lock()
	m.marker = nil
	m.mu.Unlock()
	return 0, m.records().DeleteFacts(ctx, comebackID)
}

// since is how long ago the module was started.
func (m *Module) since() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Since(m.started)
}

// lookAtPools notes which places on the server's storage pools have files, soon
// after each pool is mounted, and reports whether one was mounted too shortly
// ago to be looked at. Shares open before their data is back, and what someone
// puts into one meanwhile doesn't make it one whose files survived.
func (m *Module) lookAtPools(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker, c *comeback) (soon bool, err error) {
	// Each restore looks for itself at what couldn't be looked at here.
	p, err := poolsOn(ctx, svc, "", svc.Agent)
	if err != nil {
		return false, ctx.Err()
	}
	now := m.clock()
	var look []int
	p.list = slices.DeleteFunc(p.list, func(o capabilities.StoragePool) bool {
		if !p.mounted[o.Mount] || slices.ContainsFunc(o.DiskMounts, func(d string) bool { return !p.mounted[d] }) {
			return true
		}
		i := slices.IndexFunc(c.Pools, func(known comebackPool) bool { return known.ID == o.ID })
		if i < 0 {
			i = len(c.Pools)
			c.Pools = append(c.Pools, comebackPool{ID: o.ID, Since: now})
		}
		switch {
		case c.Pools[i].Looked:
			return true
		case now.Sub(c.Pools[i].Since) < mountedFor:
			soon = true
			return true
		}
		look = append(look, i)
		return false
	})
	if len(look) > 0 {
		work, err := m.everything(ctx, svc, marker)
		if err != nil {
			return soon, err
		}
		var on []string
		for _, w := range work {
			on = append(on, slices.DeleteFunc(w.allPaths(false), func(dir string) bool { return !p.holds(dir) })...)
		}
		held, err := heldOn(ctx, svc.Agent, on)
		if err != nil {
			return soon, ctx.Err()
		}
		for _, i := range look {
			c.Pools[i].Looked = true
		}
		c.Held = append(c.Held, held...)
		c.Empty = append(c.Empty, slices.DeleteFunc(dedupe(on), func(dir string) bool { return slices.Contains(held, dir) })...)
		for _, part := range c.Parts {
			if part.Made && !part.Settled {
				found(ctx, m, part.ID, c.begin(part))
			}
		}
	}
	return soon, m.keepComeback(ctx, *c)
}

// begin notes for the restore of a part what it is told besides its settings:
// whether it may take hours, and which of its places on storage pools have to be
// filled, whatever is there by the time it starts.
func (c comeback) begin(p comebackPart) func(*restoreFacts) {
	return func(f *restoreFacts) {
		f.Long = p.Long
		for _, t := range p.Pieces {
			for _, dir := range t.Dirs {
				if slices.Contains(c.Empty, dir) && !slices.Contains(f.Begun, dir) {
					f.Begun = append(f.Begun, dir)
				}
			}
		}
	}
}

// everything is all the data that the server and its accounts have by their
// settings, with the further folders that backups take.
func (m *Module) everything(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker) ([]scopeWork, error) {
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	dirs, err := furtherFolders(ctx, svc, marker)
	if err != nil {
		return nil, err
	}
	return newResolver(svc, data).resolve(ctx, Target{Server: true, AllAccounts: true, Paths: dirs})
}

// furtherFolders are the folders that belong to no resource and are backed up
// all the same: those of the backup the server was restored from, the ones it
// went without included, and those that policies name.
func furtherFolders(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker) ([]string, error) {
	dirs := slices.Clone(marker.Server.Paths)
	for _, l := range marker.Server.Lacks {
		dirs = append(dirs, l.Path)
	}
	policies, err := listAll(ctx, svc.Store, Policy.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range policies {
		pol, err := Policy.Decode(res)
		if err != nil {
			return nil, err
		}
		if !pol.Deleted() {
			dirs = append(dirs, pol.Spec.Target.Paths...)
		}
	}
	return dedupe(dirs), nil
}

// planComeback works out what of a restored server's data comes back, and from
// which backup.
func (m *Module) planComeback(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker, c *comeback) error {
	work, err := m.everything(ctx, svc, marker)
	if err != nil {
		return err
	}
	dirs, err := furtherFolders(ctx, svc, marker)
	if err != nil {
		return err
	}
	if c.Destination, err = destinationOf(ctx, svc, marker); err != nil {
		return err
	}
	points, err := m.pointsUntil(ctx, svc, marker, c.Destination)
	if err != nil {
		return err
	}
	// What ran on the cluster's other servers is still there, and isn't put back
	// over with what a backup took of it.
	resources := map[store.ID]workResource{}
	for _, w := range work {
		for _, res := range w.Resources {
			if res.Resource.Server == "" {
				resources[res.Resource.ID] = res
			}
		}
		for _, l := range w.Lacks {
			// Where its files belong can't be told now, such as those on a pool
			// that is gone, which its restore will say.
			res, err := svc.Store.Get(ctx, l.Resource)
			if err != nil && !store.ErrNotFound.Is(err) {
				return err
			}
			if err == nil && res.Server == "" {
				resources[l.Resource] = workResource{Resource: res, Title: titleOf(svc.Kinds, res)}
			}
		}
	}
	from, err := m.bestSources(ctx, svc, c, points, func(id store.ID) bool { _, ok := resources[id]; return ok }, dirs)
	if err != nil {
		return err
	}
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return err
	}
	// The server's own comes first, such as what its network works with, then
	// the accounts. Of what may take hours, that comes first of which all is
	// still there, which takes none, then what programs wait for.
	const first, then, last = 0, 1, 2
	rank := map[store.ID]int{}
	for _, scope := range slices.SortedFunc(maps.Keys(from), func(a, b store.Scope) int { return cmp.Compare(a.ID, b.ID) }) {
		for _, src := range from[scope] {
			i := slices.IndexFunc(points[scope], func(p Point) bool { return p.ID == src.Point })
			for _, part := range partsOf(svc, data, points[scope][i], src) {
				part.ID, part.Scope = store.NewID(Restore.Info().Prefix), scope
				gone := func(t comebackPiece) bool { return !holdsAll(c.Held, t.Dirs) }
				files := func(t comebackPiece) bool { return !waitsForData(data, resources, t.Name) }
				switch {
				case !part.Long && scope.Level != store.ScopeAccount, part.Long && !slices.ContainsFunc(part.Pieces, gone):
					rank[part.ID] = first
				case !part.Long, !slices.ContainsFunc(part.Pieces, files):
					rank[part.ID] = then
				default:
					rank[part.ID] = last
				}
				c.Parts = append(c.Parts, part)
			}
		}
	}
	slices.SortStableFunc(c.Parts, func(a, b comebackPart) int { return cmp.Compare(rank[a.ID], rank[b.ID]) })
	c.Lacking = lackingOf(svc, work, c.Parts, c.Held)
	return nil
}

// waitsForData reports whether what comes back is the data of a program that
// waits for it, such as an app, rather than files such as a share's.
func waitsForData(data capabilities.DataContributions, resources map[store.ID]workResource, name string) bool {
	res, ok := resources[store.ID(name)]
	if !ok {
		return false
	}
	b, ok := data.Backup(res.Resource.Kind)
	return ok && b.Stop != nil && !b.Large
}

// destinationOf is the destination a server was restored from, as its panel
// knows it. The repository's ID tells it wherever it is now, as on a disk that
// was mounted somewhere else for the restore.
func destinationOf(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker) (store.ID, error) {
	list, err := listAll(ctx, svc.Store, Destination.Name(), nil)
	if err != nil {
		return "", err
	}
	var best store.ID
	sure := 0
	for _, res := range list {
		d, err := Destination.Decode(res)
		if err != nil {
			return "", err
		}
		if d.Deleted() {
			continue
		}
		n := 0
		if marker.Repository != "" && d.Status.Repository != "" {
			if d.Status.Repository != marker.Repository {
				continue
			}
			n += 2
		}
		if display(d.Spec) == marker.Location {
			n++
		}
		if n > sure {
			best, sure = d.ID, n
		}
	}
	return best, nil
}

// pointsUntil are the backups of each account and of the server that were taken
// until the one the server was restored from, wherever they are. The restored
// panel learns only now of that one, which was still being taken when its state
// was saved.
func (m *Module) pointsUntil(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker, dest store.ID) (map[store.Scope][]Point, error) {
	if server := marker.Server; dest != "" && len(server.Resources)+len(server.Paths)+len(server.Lacks) > 0 {
		p := Point{
			ID: backupPointID(dest, marker.Snapshot), Source: SourceBackup, Time: marker.Time, Scope: store.ServerScope(), Origin: marker.Policy, Destination: dest,
			Snapshot: marker.Snapshot, Resources: server.Resources, Paths: server.Paths, Panel: true, Lacks: server.Lacks,
		}
		if err := m.records().PutPoints(ctx, []Point{p}); err != nil {
			return nil, err
		}
	}
	points := map[store.Scope][]Point{}
	f := PointFilter{Source: SourceBackup, Before: marker.Time.Add(time.Minute), Limit: maxPage}
	for {
		page, next, err := m.records().Points(ctx, f)
		if err != nil {
			return nil, err
		}
		for _, p := range page {
			if p.Server == "" {
				points[p.Scope] = append(points[p.Scope], p)
			}
		}
		if next == "" {
			return points, nil
		}
		f.Cursor = next
	}
}

// bestSources says which backups the data of each account, and of the server,
// comes back from: the newest that hold it, before others those at the
// destination the server was restored from. The panel's state may list backups
// that were deleted since, so each destination is asked which it has.
func (m *Module) bestSources(ctx context.Context, svc *modules.Services, c *comeback, points map[store.Scope][]Point, wanted func(store.ID) bool, dirs []string) (map[store.Scope][]source, error) {
	asked, away := map[store.ID]bool{}, map[store.ID]bool{}
	when := func(p Point) time.Time {
		switch {
		case away[p.Destination]:
			return p.Time.AddDate(-100, 0, 0)
		case p.Destination != c.Destination:
			return p.Time.Add(-24 * time.Hour)
		}
		return p.Time
	}
	installed := m.withRestic(ctx, svc, "", svc.Agent)
	for {
		from := map[store.Scope][]source{}
		var next store.ID
		for scope, list := range points {
			slices.SortStableFunc(list, func(a, b Point) int { return cmp.Or(when(b).Compare(when(a)), cmp.Compare(a.ID, b.ID)) })
			var further []string
			if scope == store.ServerScope() {
				further = dirs
			}
			from[scope] = sourcesOf(list, wanted, further)
			for _, src := range from[scope] {
				i := slices.IndexFunc(list, func(p Point) bool { return p.ID == src.Point })
				if d := list[i].Destination; !asked[d] && (next == "" || d == c.Destination) {
					next = d
				}
			}
		}
		if next == "" {
			return from, nil
		}
		asked[next] = true
		held, err := map[string]bool(nil), installed
		if err == nil {
			held, err = m.backupsAt(ctx, svc, next)
		}
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil && next == c.Destination && c.Tries < listTries:
			return nil, err
		case err != nil:
			away[next] = true
			if svc.Log != nil {
				svc.Log.Warn("backups: a destination can't say which backups it has, so the restored server's data comes from others where they have it", "destination", next, "error", err)
			}
			continue
		}
		for scope := range points {
			points[scope] = slices.DeleteFunc(points[scope], func(p Point) bool { return p.Destination == next && !held[p.Snapshot] })
		}
	}
}

// backupsAt lists the backups a destination has, by their snapshots' IDs.
func (m *Module) backupsAt(ctx context.Context, svc *modules.Services, dest store.ID) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, listedWithin)
	defer cancel()
	repo, err := m.repoOf(ctx, svc, dest, nil)
	if err != nil {
		return nil, err
	}
	res, err := ListSnapshots.Call(ctx, svc.Agent, SnapshotsInput{Repo: repo, Tags: []string{"racksail"}}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, s := range res.Snapshots {
		out[s.ID] = true
	}
	return out, nil
}

// partsOf splits what comes back from one backup into restores. A folder, and
// what an app waits for or is large, get one of their own, unless the folders
// of some lie in one another. Everything else, such as an account's sites with
// their databases, comes back together.
func partsOf(svc *modules.Services, data capabilities.DataContributions, p Point, src source) []comebackPart {
	var w serverRestore
	pieces := map[string]comebackPiece{}
	add := func(name, what string, dirs []string) {
		w.pieces = append(w.pieces, piece{name, what})
		for _, dir := range dirs {
			w.places = append(w.places, placement{DataPlace{From: dir, To: dir}, name})
		}
		pieces[name] = comebackPiece{Name: name, What: what, Dirs: dirs, With: src.With[name]}
	}
	alone := map[string]bool{}
	for _, id := range src.Resources {
		pr, _ := p.Holds(id)
		b, _ := data.Backup(pr.Kind)
		alone[string(id)] = b.Stop != nil && !b.Together || b.Large
		add(string(id), kindTitle(svc.Kinds, pr.Kind)+" "+cmp.Or(pr.Title, string(id)), pr.Paths)
	}
	for _, dir := range src.Paths {
		alone[dir] = true
		add(dir, dir, []string{dir})
	}
	rest := comebackPart{Point: p.ID}
	var out []comebackPart
	for _, group := range w.apart() {
		part := comebackPart{Point: p.ID}
		for _, t := range group.pieces {
			part.Pieces = append(part.Pieces, pieces[t.name])
			part.Long = part.Long || alone[t.name]
		}
		if part.Long {
			out = append(out, part)
		} else {
			rest.Pieces = append(rest.Pieces, part.Pieces...)
		}
	}
	if len(rest.Pieces) > 0 {
		out = append(out, rest)
	}
	return out
}

// lackingOf is what of all the data there should be comes back in no part, but
// for what is at the places held, where it never went.
func lackingOf(svc *modules.Services, work []scopeWork, parts []comebackPart, held []string) []string {
	named := map[string]bool{}
	dirs := slices.Clone(held)
	for _, p := range parts {
		for _, t := range p.Pieces {
			named[t.Name] = true
			for _, name := range t.With {
				named[name] = true
			}
			dirs = append(dirs, t.Dirs...)
		}
	}
	var out []string
	for _, w := range work {
		for _, res := range w.Resources {
			if res.Resource.Server == "" && !named[string(res.Resource.ID)] && !holdsAll(dirs, res.Paths) {
				out = append(out, kindTitle(svc.Kinds, res.Resource.Kind)+" "+res.Title)
			}
		}
		for _, l := range w.Lacks {
			if l.Server == "" && !named[string(l.Resource)] {
				out = append(out, l.What)
			}
		}
		for _, dir := range w.Paths {
			if !named[dir] && !underAny(dir, dirs) {
				out = append(out, dir)
			}
		}
	}
	return out
}

// makeParts makes the restores of a comeback that aren't there yet: all in one
// change set, or one after another when that is refused, so that one that can't
// be made keeps no other from being made.
func (m *Module) makeParts(ctx context.Context, svc *modules.Services, c *comeback) error {
	now := m.clock()
	var todo []*comebackPart
	for i := range c.Parts {
		p := &c.Parts[i]
		if p.Made || p.Settled {
			continue
		}
		// The panel may have stopped right after they were made.
		_, err := svc.Store.Get(ctx, p.ID)
		switch {
		case err == nil:
			p.Made, p.Tries, p.Error = true, 0, ""
		case !store.ErrNotFound.Is(err):
			return err
		case p.Tries == 0 || !now.Before(p.Tried.Add(comebackAgain[p.Tries-1])):
			todo = append(todo, p)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	refused := make([]error, len(todo))
	if err := m.makeRestores(ctx, svc, *c, todo...); err != nil {
		for i, p := range todo {
			if refused[i] = err; len(todo) > 1 {
				refused[i] = m.makeRestores(ctx, svc, *c, p)
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for i, p := range todo {
		if refused[i] == nil {
			p.Made, p.Tries, p.Error = true, 0, ""
			continue
		}
		p.Tries, p.Tried, p.Error = p.Tries+1, now, i18n.From(refused[i]).Message
		if p.Settled = p.Tries > len(comebackAgain); p.Settled {
			if err := m.records().DeleteFacts(ctx, p.ID); err != nil {
				return err
			}
		}
		if svc.Log != nil {
			svc.Log.Warn("backups: making a restore of the restored server's data", "what", p.Pieces[0].What, "error", refused[i])
		}
	}
	return nil
}

// makeRestores makes the restores of some parts of a comeback in one change
// set.
func (m *Module) makeRestores(ctx context.Context, svc *modules.Services, c comeback, parts ...*comebackPart) error {
	req := changeset.Request{Title: "Put back the data of the restored server", Actor: systemActor()}
	for _, p := range parts {
		// What they go by comes first: one may start before this returns.
		if err := updateFacts(ctx, m.records(), p.ID, c.begin(*p)); err != nil {
			return err
		}
		spec, err := json.Marshal(p.spec())
		if err != nil {
			return err
		}
		req.Changes = append(req.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Restore.Name(), ID: p.ID, Scope: p.Scope, Spec: spec})
	}
	_, err := svc.Pipeline.Submit(ctx, req)
	return err
}

// lookAtParts sees how the restores of a comeback go, has one that failed tried
// again when it is time, and reports whether any is still to end.
func (m *Module) lookAtParts(ctx context.Context, svc *modules.Services, c *comeback) (bool, error) {
	now := m.clock()
	busy := false
	since, err := m.putBackSince(ctx, svc.Store, *c)
	if err != nil {
		return false, err
	}
	for i := range c.Parts {
		p := &c.Parts[i]
		if p.Settled || !p.Made {
			busy = busy || !p.Settled
			continue
		}
		obj, err := Restore.Get(ctx, svc.Store, p.ID)
		if store.ErrNotFound.Is(err) || err == nil && obj.Deleted() {
			p.Settled, p.Dropped = true, true
			continue
		}
		if err != nil {
			return false, err
		}
		f, _, err := factsOf[restoreFacts](ctx, m.records(), p.ID)
		if err != nil {
			return false, err
		}
		switch f.State {
		case StateDone:
			p.Settled, p.Error = true, ""
			continue
		case StateFailed:
			p.Error = f.Error
		default:
			p.Error, busy = "", true
			continue
		}
		if len(p.left(f, since)) == 0 {
			p.Settled = true
			continue
		}
		// One that a person stopped is theirs.
		if j, err := svc.Jobs.Get(ctx, f.Job); err == nil && j.State == jobs.StateCanceled || p.Tries >= len(comebackAgain) {
			continue
		}
		busy = true
		if now.Before(f.Finished.Add(comebackAgain[p.Tries])) {
			continue
		}
		if _, err := m.restoreAgain(ctx, svc, obj); err != nil && !ErrNotFailed.Is(err) {
			return false, err
		}
		p.Tries, p.Error = p.Tries+1, ""
	}
	return busy, nil
}

// putBack is what restores put back in its place: the data of resources, and
// what is in directories.
type putBack struct {
	ids  map[store.ID]bool
	dirs []string
}

// has reports whether a resource whose files are in some directories is back,
// or a folder.
func (b putBack) has(name string, dirs ...string) bool {
	if path.IsAbs(name) {
		dirs = []string{name}
	}
	return b.ids[store.ID(name)] || holdsAll(b.dirs, dirs)
}

// putBackSince is what the restores that someone made since a comeback was
// planned put back.
func (m *Module) putBackSince(ctx context.Context, rd store.Reader, c comeback) (putBack, error) {
	out := putBack{ids: map[store.ID]bool{}}
	list, err := listAll(ctx, rd, Restore.Name(), nil)
	if err != nil {
		return out, err
	}
	for _, res := range list {
		obj, err := Restore.Decode(res)
		if err != nil {
			return out, err
		}
		if obj.Spec.To != "" || slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return p.ID == obj.ID }) {
			continue
		}
		f, _, err := factsOf[restoreFacts](ctx, m.records(), obj.ID)
		if err != nil {
			return out, err
		}
		if f.State != StateDone || !f.Finished.After(c.Planned) {
			continue
		}
		out.dirs = append(out.dirs, obj.Spec.Paths...)
		for _, rr := range obj.Spec.Resources {
			out.ids[cmp.Or(rr.Into, rr.ID)] = true
		}
	}
	return out, nil
}

// left are the pieces of a part that aren't back, each with only what of With
// isn't either, by what its restore put back and what others did since.
func (p comebackPart) left(f restoreFacts, since putBack) []comebackPiece {
	if p.Settled || f.State == StateDone {
		return nil
	}
	var out []comebackPiece
	for _, t := range p.Pieces {
		if slices.Contains(f.Back, t.Name) || since.has(t.Name, t.Dirs...) {
			continue
		}
		t.With = slices.DeleteFunc(slices.Clone(t.With), func(name string) bool { return since.has(name) })
		out = append(out, t)
	}
	return out
}

// outstanding is the data of a restored server that isn't back: all of it while
// it isn't known yet what comes back, or the data of some resources, and what
// is in some directories.
type outstanding struct {
	all  bool
	ids  map[store.ID]bool
	dirs []string
}

func (o outstanding) none() bool { return !o.all && len(o.ids)+len(o.dirs) == 0 }

// at reports whether what is at a path isn't back: all of it, or some.
func (o outstanding) at(dir string) (all, some bool) {
	all = o.all || underAny(dir, o.dirs)
	return all, all || slices.ContainsFunc(o.dirs, func(d string) bool { return underAny(d, []string{dir}) })
}

// outstanding is what of a restored server's data isn't back. What the restore
// called but puts back counts as if it were.
func (m *Module) outstanding(ctx context.Context, rd store.Reader, but store.ID) (outstanding, error) {
	var out outstanding
	marker, err := m.restoredFrom(ctx, m.services())
	if err != nil || marker == nil {
		return out, err
	}
	c, err := m.comebackOf(ctx, marker)
	if err != nil {
		return out, err
	}
	if c.Planned.IsZero() {
		out.all = true
		return out, nil
	}
	since, err := m.putBackSince(ctx, rd, c)
	if err != nil {
		return out, err
	}
	out.ids = map[store.ID]bool{}
	for _, p := range c.Parts {
		if p.Settled || p.ID == but {
			continue
		}
		f, known, err := factsOf[restoreFacts](ctx, m.records(), p.ID)
		if err != nil {
			return out, err
		}
		if p.Made {
			// Whoever deletes a restore does without what it was to put back,
			// once it doesn't run any more.
			res, err := rd.Get(ctx, p.ID)
			if store.ErrNotFound.Is(err) || err == nil && res.Deleted() && (!known || ended(f.State)) {
				continue
			}
			if err != nil {
				return out, err
			}
		}
		for _, t := range p.left(f, since) {
			out.dirs = append(out.dirs, t.Dirs...)
			for _, name := range append([]string{t.Name}, t.With...) {
				if !path.IsAbs(name) {
					out.ids[store.ID(name)] = true
				}
			}
		}
	}
	return out, nil
}

// waitsFor are the resources that wait for data that isn't back: those it
// belongs to, those whose programs work with it, such as a site with its
// database, and those that work with files where it goes, such as a media
// server with a share. That would take what isn't there for deleted.
func (m *Module) waitsFor(ctx context.Context, svc *modules.Services, rd store.Reader, o outstanding) (map[store.ID]bool, error) {
	out := map[store.ID]bool{}
	if o.none() {
		return out, nil
	}
	maps.Copy(out, o.ids)
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	for _, kind := range data.Kinds() {
		b, ok := data.Backup(kind)
		if !ok || b.Stop == nil {
			continue
		}
		list, err := listAll(ctx, rd, kind, nil)
		if err != nil {
			return nil, err
		}
		for _, res := range list {
			if res.Deleted() || res.Server != "" || out[res.ID] {
				continue
			}
			if needsAny(ctx, b, res, o.ids) {
				out[res.ID] = true
				continue
			}
			dirs, err := opens(ctx, b, res, true)
			if err == nil && b.Reads != nil {
				var reads []string
				reads, err = b.Reads(ctx, res)
				dirs = append(dirs, reads...)
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// One whose folders can't be told doesn't run, or has none.
			if err == nil && slices.ContainsFunc(dirs, func(dir string) bool { _, some := o.at(dir); return some }) {
				out[res.ID] = true
			}
		}
	}
	return out, nil
}

// goOnWithout has what waited for a restored server's data the last time, and
// doesn't any more, reconciled, which starts it.
func (m *Module) goOnWithout(ctx context.Context, svc *modules.Services) error {
	o, err := m.outstanding(ctx, svc.Store, "")
	if err != nil {
		return err
	}
	now, err := m.waitsFor(ctx, svc, svc.Store, o)
	if err != nil {
		return err
	}
	m.mu.Lock()
	before := m.waited
	m.waited = now
	m.mu.Unlock()
	for id := range before {
		if !now[id] {
			m.refresh(id, "the data it waited for is back")
		}
	}
	return nil
}

// onlyBack has work on the panel's own server go without the data that isn't
// back since the server was restored, which it then lacks: what is there now
// would pass for a good backup of it, and have the good ones deleted in time.
func (w *scopeWork) onlyBack(svc *modules.Services, o outstanding) {
	if w.Server != "" || o.none() {
		return
	}
	var resources []workResource
	for _, res := range w.Resources {
		what := kindTitle(svc.Kinds, res.Resource.Kind) + " " + res.Title
		var paths []string
		gone, some := o.all || o.ids[res.Resource.ID], false
		for _, dir := range res.Paths {
			all, part := o.at(dir)
			if !all {
				paths = append(paths, dir)
			}
			some = some || part
		}
		if gone || some {
			w.without(Lack{Resource: res.Resource.ID, What: what}, w.Server, ErrNotBack.New("what", what))
			if gone || len(paths) == 0 {
				continue
			}
			res.Paths = paths
		}
		resources = append(resources, res)
	}
	var paths []string
	for _, dir := range w.Paths {
		all, some := o.at(dir)
		if some {
			w.without(Lack{Path: dir, What: dir}, w.Server, ErrNotBack.New("what", dir))
		}
		if !all {
			paths = append(paths, dir)
		}
	}
	w.Resources, w.Paths = resources, paths
}

// allBack fails while some of an account's data isn't back since the server was
// restored.
func (m *Module) allBack(ctx context.Context, svc *modules.Services, scope store.Scope) error {
	o, err := m.outstanding(ctx, svc.Store, "")
	if err != nil {
		return err
	}
	if o.all {
		return ErrNotBack.New("what", "The account's data")
	}
	for id := range o.ids {
		res, err := svc.Store.Get(ctx, id)
		if err == nil && res.Scope == scope {
			return ErrNotBack.New("what", resourceWhat(svc, res))
		}
		if err != nil && !store.ErrNotFound.Is(err) {
			return err
		}
	}
	return nil
}

// told is an event about a comeback, which is about the destination that the
// server was restored from, if its panel knows it.
func (c comeback) told(typ string, severity events.Severity, msg string) events.Event {
	e := events.Event{Type: typ, Severity: severity, Scope: store.ServerScope(), Message: msg}
	if c.Destination != "" {
		e.Kind, e.Subject = Destination.Name(), c.Destination
	}
	return e
}

// tellRestored says that the server was restored, and that its data follows.
func (m *Module) tellRestored(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker, c comeback) {
	accounts := map[store.ID]bool{}
	var of []string
	for _, p := range c.Parts {
		if p.Scope.Level == store.ScopeAccount {
			accounts[p.Scope.ID] = true
		}
	}
	switch n := len(accounts); {
	case n == 1:
		of = append(of, "of an account")
	case n > 1:
		of = append(of, fmt.Sprintf("of %d accounts", n))
	}
	if slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return p.Scope.Level != store.ScopeAccount }) {
		of = append(of, "of the server")
	}
	when := marker.Time.Format(time.RFC3339)
	msg := "The server was restored from its backup of " + when
	if len(of) > 0 {
		msg += ", and the data " + strings.Join(of, " and ") + " is being put back"
	}
	publish(ctx, svc, c.told(EventServerRestored, events.SeverityWarning, msg+"."+c.lacking()),
		ServerRestoredEvent{Snapshot: marker.Snapshot, Time: when, Accounts: len(accounts), Lacking: someAtMost(c.Lacking)})
}

// lacking says what no backup had anything of, after what else is said.
func (c comeback) lacking() string {
	if len(c.Lacking) == 0 {
		return ""
	}
	return " No backup holds anything of " + someOf(c.Lacking) + "."
}

// tellUnfinished says what of a restored server's data couldn't be put back.
func (m *Module) tellUnfinished(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker, c comeback) {
	ev := ServerDataEvent{Snapshot: marker.Snapshot, Time: marker.Time.Format(time.RFC3339)}
	var names []string
	for _, p := range c.Parts {
		if p.Settled && p.Made {
			continue
		}
		f := factsOr(ctx, m.records(), p.ID, restoreFacts{})
		for _, t := range p.Pieces {
			if !slices.Contains(f.Back, t.Name) {
				names = append(names, t.What)
			}
		}
		if p.Made {
			ev.Restores = append(ev.Restores, p.ID)
		}
		ev.Message = cmp.Or(ev.Message, p.Error)
	}
	msg := "Not all data of the restored server is back. " + someOf(names) + " couldn't be put back: " + strings.TrimRight(ev.Message, ".") + "."
	if len(ev.Restores) > 0 {
		msg += " Try the restores that failed again, or delete them to go on without what they were to put back."
	}
	ev.Missing = someAtMost(names)
	publish(ctx, svc, c.told(EventServerUnfinished, events.SeverityError, msg), ev)
}

// tellBack says that a restored server has its data back, all that its backups
// hold. That they lack something is worth a warning.
func (m *Module) tellBack(ctx context.Context, svc *modules.Services, marker *ServerRestoreMarker, c comeback) {
	when := marker.Time.Format(time.RFC3339)
	msg := "The data of the server that was restored from its backup of " + when + " is back"
	var dropped []string
	for _, p := range c.Parts {
		if p.Dropped {
			for _, t := range p.Pieces {
				dropped = append(dropped, t.What)
			}
		}
	}
	if len(dropped) > 0 {
		msg += ", but for " + someOf(dropped) + ", whose restore was deleted"
	}
	severity := events.SeverityNotice
	if len(c.Lacking) > 0 {
		severity = events.SeverityWarning
	}
	publish(ctx, svc, c.told(EventServerBack, severity, msg+"."+c.lacking()),
		ServerDataEvent{Snapshot: marker.Snapshot, Time: when, Missing: someAtMost(slices.Concat(dropped, c.Lacking))})
}
