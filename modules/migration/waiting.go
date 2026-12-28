package migration

import (
	"bytes"
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// waiting tells the modules that run what an import made to start it once its
// data is in place, which comes after everything was made. An app that starts
// before that sets itself up anew, and its own data then finds its place taken.
type waiting struct{}

// waits is in the status of a migration with an import that has something
// wait, as the store keeps it. A status holds all the source has, and this is
// asked whenever an app or a site is reconciled, so one without it isn't
// decoded.
var waits = []byte(`"waiting":true`)

// Awaiting implements capabilities.DataRestores.
func (waiting) Awaiting(ctx context.Context, rd store.Reader) (map[store.ID]bool, error) {
	out := map[store.ID]bool{}
	for cursor := ""; ; {
		page, err := rd.List(ctx, store.Query{Kind: KindMigration, Cursor: cursor, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if r.Deleted() || !bytes.Contains(r.Status, waits) {
				continue
			}
			mig, err := Migration.Decode(r)
			if err != nil {
				return nil, err
			}
			// What a preview would make is there once it is applied.
			for _, rec := range slices.Concat(mig.Status.Pending, mig.Status.Imports) {
				if !rec.Waiting {
					continue
				}
				for _, id := range rec.Resources {
					out[id] = true
				}
			}
		}
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

// startWaiting has what imports made that waited for its data reconciled,
// which starts it, now that nothing holds it any more.
func (m *Module) startWaiting(recs []ImportRecord) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	for _, rec := range recs {
		if !rec.Waiting {
			continue
		}
		for _, id := range rec.Resources {
			svc.Modules.Enqueue(id, "the import it waited for ended")
		}
	}
}
