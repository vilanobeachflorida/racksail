package capabilities

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Data is core.data: what data belongs to the resources of every kind and
// how to keep it consistent while it is copied, as each kind's module
// contributes it with modules.BackupProvider. The panel provides it from
// every module, on or off, since a module that was turned off keeps its
// data; backups, the portable account archive, migration, snapshot
// requests and uninstalls that keep data use it.
var Data = Define[DataContributions](Info{
	Name: "core.data", Title: "Data of every kind", Core: true,
	Description: "Says which directories, files and dumps hold the data of a kind's resources, and how to quiesce it while it is copied.",
})

// DataContributions answers what data belongs to resources.
type DataContributions interface {
	// Backup returns what the module of a kind contributes about its
	// resources' data; ok is false for kinds whose resources hold nothing
	// beyond their settings, which the store keeps.
	Backup(kind string) (b Backup, ok bool)
	// Kinds lists the kinds whose resources hold data, sorted.
	Kinds() []string
}

// Backup says what data belongs to resources of a kind and how to quiesce
// it, for backups, restores, snapshots and the portable account archive.
type Backup struct {
	Kind string
	// Paths returns the directories and files that hold a resource's data.
	Paths func(ctx context.Context, r *store.Resource) ([]string, error)
	// Exclude are patterns of what under Paths isn't worth keeping, such
	// as caches and temporary files, matched as path.Match does against
	// each path relative to the directory it is under.
	Exclude []string
	// Quiesce and Resume return steps that pause and resume writes around a
	// snapshot, such as pausing an app's container. Either may be nil. What
	// was asked to pause is asked to resume whatever comes of the snapshot,
	// also when pausing it failed, so Resume does no harm to what runs.
	Quiesce func(ctx context.Context, r *store.Resource) ([]agent.Step, error)
	Resume  func(ctx context.Context, r *store.Resource) ([]agent.Step, error)
	// Stop and Start return steps that stop the program that keeps a
	// resource's files open, such as an app's container or a site's
	// services, and start it again, for a restore that replaces them: it
	// would go on with the files it opened, whatever took their place, and
	// write what it holds of them over what was put back. Both are nil for
	// what no program keeps open. What was asked to stop is asked to start
	// whatever comes of the restore, so Start does no harm to what runs,
	// and gives no steps for what a person stopped. Until then the resource
	// waits for its data, as Restores says, and its reconcile doesn't start
	// it.
	Stop  func(ctx context.Context, r *store.Resource) ([]agent.Step, error)
	Start func(ctx context.Context, r *store.Resource) ([]agent.Step, error)
	// Restored has what goes by a resource's files set right once a restore
	// has put them in place and before the program starts on them, such as
	// which of a site's releases its settings name. The files are back
	// whatever comes of it. It may be nil, and is only asked of what has a
	// Stop.
	Restored func(ctx context.Context, r *store.Resource) error
	// Uses returns the directories whose files that program may have open,
	// when they aren't just Paths: those of its own that aren't backed up,
	// and other directories of the server that it writes to.
	Uses func(ctx context.Context, r *store.Resource) ([]string, error)
	// Reads returns the other directories of the server that the program only
	// reads, such as a media server its films. No restore of those stops it,
	// but on a server that was restored it doesn't start before they are back:
	// it would take what isn't there for deleted. It may be nil.
	Reads func(ctx context.Context, r *store.Resource) ([]string, error)
	// Needs returns the other resources whose data the program works with,
	// such as a site's database. A restore that loads theirs stops it
	// meanwhile, and on a server that was restored it doesn't start before
	// that is back. It may be nil.
	Needs func(ctx context.Context, r *store.Resource) ([]store.ID, error)
	// Together says that one of these comes back with everything else of
	// its account when a server is restored, as a site does with its
	// databases, rather than by a restore of its own.
	Together bool
	// Large says that one of these can hold so much that putting it back
	// takes hours, as a share can, so nothing else of a restored server
	// waits for it.
	Large bool
	// Dump returns steps that write a consistent dump under dir, for data
	// that isn't plain files, such as databases. It may be nil. Nothing is
	// paused while dumps are written.
	Dump func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error)
	// DumpLast has backups dump the resource after the others, right before
	// files are snapshotted, as a database is, which names files that apps
	// and sites keep beside it.
	DumpLast bool
	// Restore returns steps that load a dump Dump wrote under dir back
	// into a resource. It is set whenever Dump is.
	Restore func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error)
}

// Holds reports whether a resource holds data worth keeping now: data
// Dump writes, or any of the paths Paths returns, which an app whose
// volumes are all caches has none of.
func (b Backup) Holds(ctx context.Context, r *store.Resource) (bool, error) {
	if b.Dump != nil || b.Paths == nil {
		return true, nil
	}
	paths, err := b.Paths(ctx, r)
	return len(paths) > 0, err
}
