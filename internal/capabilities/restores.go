package capabilities

import (
	"context"
	"maps"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Restores is backups.restores: what waits for its data. The backups module
// provides it for what restores and archives bring, and the migration module
// for what comes over from another server; the modules whose resources are
// programs that keep files open use it, containers for apps and stacks, web
// for sites and home for the mesh network.
var Restores = Define[DataRestores](Info{
	Name: "backups.restores", Title: "Data under way", Many: true,
	Description: "Says whose data a restore or an import is putting in place, so nothing starts without it, or on files that are about to be replaced.",
})

// DataRestores says what waits for its data.
type DataRestores interface {
	// Awaiting are the resources that mustn't start before their data is in
	// place: those a restore stopped while it puts their files back, those it
	// was asked to hold until then, such as an app made for the data of one
	// that is gone, and those an import made whose data comes after them.
	// Whatever becomes of that, they are reconciled once nothing holds them
	// any more, which starts them. One of them that runs still goes on until a
	// restore stops it (Backup.Stop).
	Awaiting(ctx context.Context, rd store.Reader) (map[store.ID]bool, error)
}

// AwaitsData reports whether a resource waits for its data. While nothing
// provides restores, none does.
func AwaitsData(ctx context.Context, r *Registry, rd store.Reader, id store.ID) (bool, error) {
	waiting, err := AllAwaiting(ctx, r, rd)
	return waiting[id], err
}

// AllAwaiting are all the resources that wait for their data.
func AllAwaiting(ctx context.Context, r *Registry, rd store.Reader) (map[store.ID]bool, error) {
	out := map[store.ID]bool{}
	for _, p := range Restores.All(r) {
		waiting, err := p.Impl.Awaiting(ctx, rd)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, waiting)
	}
	return out, nil
}
