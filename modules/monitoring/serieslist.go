package monitoring

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// readableSeries reads a page of up to limit of the series f selects that
// the caller may see. It reads on past those the caller may not see until
// the page is full or none are left, so only the last page is short, and
// next continues the list after the page's last series.
func (m *Module) readableSeries(ctx context.Context, db *metricsDB, f seriesFilter, limit int) (page []SeriesInfo, next string, err error) {
	access := m.newSeriesAccess()
	page = []SeriesInfo{}
	for {
		// One series more than a page says whether any are left after it.
		f.Limit = limit + 1
		batch, err := db.Series(ctx, f)
		if err != nil {
			return nil, "", err
		}
		more := len(batch) > limit
		batch = batch[:min(len(batch), limit)]
		readable, err := access.readable(ctx, batch)
		if err != nil {
			return nil, "", err
		}
		for i, s := range batch {
			if !readable[i] {
				continue
			}
			page = append(page, s)
			if len(page) < limit {
				continue
			}
			if more || slices.Contains(readable[i+1:], true) {
				return page, encodeSeriesCursor(s.key()), nil
			}
			return page, "", nil
		}
		if !more {
			return page, "", nil
		}
		after := batch[len(batch)-1].key()
		f.After = &after
	}
}

// seriesAccess decides which series the signed-in actor may see, as
// mayReadSeries does. A resource has many series, so it asks about each
// resource once however many series it has, and reads the resources of a
// batch of series together, a kind at a time, rather than one by one.
type seriesAccess struct {
	m *Module
	// server is whether the actor may see the server's own metrics, once
	// asked.
	server *bool
	// resources are the resources looked up, each with whether the actor
	// may read it; false for one that is gone.
	resources map[store.ID]bool
}

func (m *Module) newSeriesAccess() *seriesAccess {
	return &seriesAccess{m: m, resources: map[store.ID]bool{}}
}

// readable says of each series whether the actor may see it.
func (a *seriesAccess) readable(ctx context.Context, series []SeriesInfo) ([]bool, error) {
	if err := a.lookUp(ctx, series); err != nil {
		return nil, err
	}
	out := make([]bool, len(series))
	for i, s := range series {
		if !s.aboutServer() {
			out[i] = a.resources[s.Resource]
			continue
		}
		if a.server == nil {
			may := a.m.mayRead(ctx, store.ServerScope(), "", "")
			a.server = &may
		}
		out[i] = *a.server
	}
	return out, nil
}

// lookUp reads the resources of the series it hasn't looked up yet and
// decides whether the actor may read each.
func (a *seriesAccess) lookUp(ctx context.Context, series []SeriesInfo) error {
	svc := a.m.services()
	byKind := map[string][]store.ID{}
	var loose []store.ID
	for _, s := range series {
		if s.aboutServer() {
			continue
		}
		if _, ok := a.resources[s.Resource]; ok {
			continue
		}
		// Gone, unless it is found.
		a.resources[s.Resource] = false
		var kind store.Kind
		ok := false
		if svc.Kinds != nil {
			kind, ok = svc.Kinds.ForID(s.Resource)
		}
		if !ok {
			loose = append(loose, s.Resource)
			continue
		}
		name := kind.Info().Name
		byKind[name] = append(byKind[name], s.Resource)
	}
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		for ids := range slices.Chunk(byKind[kind], store.MaxLimit) {
			found, err := svc.Store.List(ctx, store.Query{Kind: kind, IDs: ids, IncludeDeleted: true, Limit: len(ids)})
			if err != nil {
				return err
			}
			for _, r := range found.Items {
				a.resources[r.ID] = a.m.mayRead(ctx, r.Scope, r.ID, r.Kind)
			}
		}
	}
	// A resource of a kind no module defines now, such as one of a module
	// that was removed, can't be listed by its kind, but can be read.
	for _, id := range loose {
		r, err := svc.Store.Get(ctx, id)
		switch {
		case store.ErrNotFound.Is(err):
			continue
		case err != nil:
			return err
		}
		a.resources[id] = a.m.mayRead(ctx, r.Scope, r.ID, r.Kind)
	}
	return nil
}

// encodeSeriesCursor makes the cursor that continues a list of series
// after the one with key.
func encodeSeriesCursor(key seriesKey) string {
	data, _ := json.Marshal([3]string{key.Name, key.Target, key.Labels})
	return base64.RawURLEncoding.EncodeToString(data)
}

// decodeSeriesCursor reads a cursor encodeSeriesCursor made.
func decodeSeriesCursor(cursor string) (seriesKey, error) {
	var parts []string
	data, err := base64.RawURLEncoding.DecodeString(cursor)
	if err == nil {
		err = json.Unmarshal(data, &parts)
	}
	if err != nil || len(parts) != 3 || parts[0] == "" {
		return seriesKey{}, i18n.ErrBadRequest.New("reason", "the cursor is malformed")
	}
	return seriesKey{Name: parts[0], Target: parts[1], Labels: parts[2]}, nil
}
