package backups

import (
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where the module keeps what it works with on the server. Everything is
// root's alone. It sits in the panel's state directory, where the dumps
// other modules write for a backup may go, and the panel's own backups
// leave it out.
const (
	// WorkDir holds the module's work on the server.
	WorkDir = system.StateDir + "/backups"
	// StagingDir holds what a backup takes beside files, such as database
	// dumps and the settings of an account's resources, and what a restore
	// brings back before it is put in place, one directory per account.
	StagingDir = WorkDir + "/staging"
	// PointsDir keeps the dumps of snapshots taken on request, each
	// snapshot's in a directory of its own with a description of it.
	PointsDir = WorkDir + "/points"
	// CacheDir is restic's cache, which makes backups read less from
	// their destinations.
	CacheDir = WorkDir + "/cache"
	// ArchivesDir holds account archives made for download or moving.
	ArchivesDir = WorkDir + "/archives"
	// RunDir holds what one restic run needs and nobody else may read,
	// such as its credentials, only while it runs. systemd reads a run's
	// environment file as root and restic runs what it names, so it is
	// root's alone and outside every location the agent's general file
	// operations reach, unlike /run/racksail beside it.
	RunDir = "/run/racksail-backups"
	// LocalRepositories is where local destinations keep their
	// repositories when no storage pool takes them.
	LocalRepositories = "/srv/racksail/backups"
	// ReplicasDir is where a standby server receives the subvolumes
	// replicated to it, one directory per server they come from.
	ReplicasDir = "/srv/racksail/replicas"
)

// Racksail's own units for backups: the slice every restic run goes in, at
// the lowest priority the server gives, and the prefix of their units.
const (
	backupSlice = "racksail-backups.slice"
	unitPrefix  = "racksail-backup-"
)

// prefixRun starts the IDs of backup runs.
const prefixRun = "bkrun"

// Labels of the read-only snapshots the module takes with SnapshotPaths:
// for a backup run, which the run removes once its data is copied; on a
// schedule, kept as restore points; and on request, before something
// risky. None of them is a change set's, so the change pipeline's cleanup
// leaves them alone; what work that was cut off leaves of them, sweep
// deletes.
const (
	labelRun      = "bkrun_"
	labelSchedule = "bksched_"
	labelRequest  = "bkreq_"
	labelReplica  = "bkrepl_"
)

var labelPattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,63}$`)

// idPart is the part of an ID that tells it apart, lowercase and safe in
// labels, unit names and paths.
func idPart(id store.ID) string {
	s := string(id)
	if i := strings.LastIndexByte(s, '_'); i >= 0 {
		s = s[i+1:]
	}
	return strings.ToLower(s)
}

// stagingOf is where an account's, or the server's, part of a backup is
// put together, and where a restore of it brings data back to.
func stagingOf(scope store.Scope) string {
	if scope.Level == store.ScopeServer || scope.ID == "" {
		return StagingDir + "/server"
	}
	return StagingDir + "/" + idPart(scope.ID)
}

// restoreStaging is where one restore brings its data back to before it
// puts it in place.
func restoreStaging(restore store.ID) string { return StagingDir + "/restore-" + idPart(restore) }

// pointDir is where a snapshot taken on request keeps its dumps and its
// description.
func pointDir(label string) string { return PointsDir + "/" + label }

// archiveDir is where an account archive is made, and archiveFile the
// archive packed for download.
func archiveDir(archive store.ID) string  { return ArchivesDir + "/" + idPart(archive) }
func archiveFile(archive store.ID) string { return ArchivesDir + "/" + idPart(archive) + ".tar.zst" }

// localRepository is where a local destination without a pool keeps its
// repository.
func localRepository(name string) string { return LocalRepositories + "/" + name }

// snapshotLocation is where the data at original is inside a snapshot of
// the subvolume source taken at snap.
func snapshotLocation(snap agent.Snapshot, original string) (string, bool) {
	switch {
	case original == snap.Source:
		return snap.Path, true
	case strings.HasPrefix(original, strings.TrimSuffix(snap.Source, "/")+"/"):
		return path.Join(snap.Path, strings.TrimPrefix(original, strings.TrimSuffix(snap.Source, "/"))), true
	}
	return "", false
}

// replicated reports whether a replication of paths sends one of the snapshots
// that hold them. Those of the system's own subvolumes can't be sent. One of
// all that lies directly on a disk, which disks lists, goes along when that is
// what the replication is of, or the server's own data; for a folder of a pool
// it would take the rest of the pool with it.
func replicated(s agent.Snapshot, disks, paths []string) bool {
	if agent.CheckRead(s.Path) != nil {
		return false
	}
	return !slices.Contains(disks, s.Path) || slices.Contains(paths, s.Source) || underAny(s.Source, []string{serverData})
}

// leftOut are the folders among paths, and those below them, that a
// replication's snapshots go without. The system's own aren't among them,
// which replications don't take.
func leftOut(paths []string, snaps agent.SnapshotResult) []string {
	var out []string
	for _, p := range dedupe(slices.Concat(paths, snaps.Unprotected)) {
		held := !slices.Contains(snaps.Unprotected, p) &&
			slices.ContainsFunc(snaps.Snapshots, func(s agent.Snapshot) bool { _, holds := snapshotLocation(s, p); return holds })
		if !held && underAny(p, restoreRoots) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// serverData is where the server keeps the data of its accounts and apps.
const serverData = "/srv/racksail"

// Where data may be restored to, beside its own place: under an account's
// directory, the accounts' area and the data disks.
var restoreRoots = []string{serverData, system.DataDisksDir}

// around are those of some paths that are at, below or above one of others.
func around(paths, others []string) []string {
	var out []string
	for _, p := range paths {
		if underAny(p, others) || slices.ContainsFunc(others, func(o string) bool { return underAny(o, []string{p}) }) {
			out = append(out, p)
		}
	}
	return out
}

// underAny reports whether p is one of roots or below one of them.
func underAny(p string, roots []string) bool {
	for _, r := range roots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// byPath orders paths so that a folder comes right before all that is below
// it, as its name ends before any other character.
func byPath(a, b string) int {
	return strings.Compare(strings.ReplaceAll(a, "/", "\x00"), strings.ReplaceAll(b, "/", "\x00"))
}
