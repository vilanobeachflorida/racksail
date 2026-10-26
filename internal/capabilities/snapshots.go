package capabilities

import (
	"context"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Snapshots is backups.snapshots: a snapshot of a resource's data taken on
// request, such as before an app is updated or a site is cloned to
// staging, and kept as a restore point. The backups module provides it;
// containers, web, databases and performance use it.
var Snapshots = Define[SnapshotRequests](Info{
	Name: "backups.snapshots", Title: "Snapshot requests",
	Description: "Takes a snapshot of a resource's data before something risky, keeps it as a restore point for a while, and puts it back when asked.",
})

// SnapshotRequests takes snapshots of resources' data when asked.
type SnapshotRequests interface {
	// Before returns the agent steps that snapshot a resource's data, as
	// its kind's data contribution names it, quiescing it while they run.
	// The consumer puts them before its own steps, as an app's update does
	// before it pulls the new image. A snapshot is named by the resource,
	// its generation and the reason, so a preview and its apply, which
	// both plan, answer the same steps for one snapshot, steps run again
	// take no second one, and the snapshot is listed as a restore point
	// once they ran.
	Before(ctx context.Context, rd store.Reader, req SnapshotRequest) ([]agent.Step, error)
	// Snapshots lists a resource's restore points, newest first.
	Snapshots(ctx context.Context, rd store.Reader, resource store.ID) ([]DataSnapshot, error)
	// Restore returns the changes that put a resource's data back as a
	// snapshot has it, which the backups module carries out as a restore.
	Restore(ctx context.Context, rd store.Reader, snapshot string) ([]changeset.Change, error)
}

// SnapshotRequest asks for a snapshot of a resource's data.
type SnapshotRequest struct {
	Resource *store.Resource
	// Reason says why, for the list of restore points, such as "Before
	// updating to 1.2.3". It names what is about to happen, since asking
	// again with the same reason while the resource's settings stay as
	// they are answers the same snapshot.
	Reason string
	// Keep is how long the snapshot is kept; the backup policy's default
	// when zero.
	Keep time.Duration
}

// DataSnapshot is a restore point of a resource's data.
type DataSnapshot struct {
	// ID names the snapshot to Restore.
	ID       string   `json:"id" doc:"The snapshot, as restoring it names it"`
	Resource store.ID `json:"resource" doc:"The resource whose data it holds"`
	Reason   string   `json:"reason" doc:"Why it was taken" example:"Before updating to 1.2.3"`
	// Taken and Expires say when it was taken and when it goes.
	Taken   time.Time `json:"taken" doc:"When it was taken"`
	Expires time.Time `json:"expires,omitzero" doc:"When it is deleted; kept until someone deletes it when left out"`
	// SizeBytes is what keeping it takes beyond the data as it is now.
	SizeBytes int64 `json:"sizeBytes,omitempty" doc:"What keeping it takes beyond the data as it is now, in bytes"`
}
