package capabilities

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Restores is backups.restores: what waits for a restore to put its data
// back. The backups module provides it; the modules whose resources are
// programs that keep files open use it, containers for apps and stacks and
// home for the mesh network.
var Restores = Define[DataRestores](Info{
	Name: "backups.restores", Title: "Restores under way",
	Description: "Says whose data a restore is putting back, so nothing starts on files that are about to be replaced.",
})

// DataRestores says what waits for its data.
type DataRestores interface {
	// Awaiting are the resources that mustn't start before a restore has
	// put their data back: those it stopped while their files are put in
	// place, and those it was asked to hold until then, such as an app made
	// for the data of one that is gone. Whatever becomes of the restore,
	// they are reconciled once it ends, which starts them. One of them that
	// runs still goes on until the restore stops it (Backup.Stop).
	Awaiting(ctx context.Context, rd store.Reader) (map[store.ID]bool, error)
}

// AwaitsData reports whether a resource waits for a restore to put its data
// back. While nothing provides restores, none does.
func AwaitsData(ctx context.Context, r *Registry, rd store.Reader, id store.ID) (bool, error) {
	waiting, err := AllAwaiting(ctx, r, rd)
	return waiting[id], err
}

// AllAwaiting are all the resources that wait for a restore to put their
// data back.
func AllAwaiting(ctx context.Context, r *Registry, rd store.Reader) (map[store.ID]bool, error) {
	if !Restores.Available(r) {
		return nil, nil
	}
	restores, err := Restores.Get(r)
	if err != nil {
		return nil, err
	}
	return restores.Awaiting(ctx, rd)
}
