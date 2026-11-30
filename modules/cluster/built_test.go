package cluster

import (
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The builder builds and keeps the runtimes it makes on the panel's own
// server alone: an account with a site on one doesn't move to another
// server, and a site on another server can't be given one.
func TestBuiltRuntimeStaysOnThePanel(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, newSitesModule())
	e.TurnOn(t, "web")
	move := func(acct store.ID) error {
		_, err := e.Submit(t, changeset.Request{Title: "Move the account", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
			Spec: modulestest.JSON(t, MoveSpec{Account: acct, To: web2}),
		}}})
		return err
	}
	site := func(scope store.Scope, spec string) store.ID {
		t.Helper()
		id := store.NewID(siteKind.Info().Prefix)
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: siteKind.Name(), Scope: scope}, Spec: json.RawMessage(spec)})
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}

	stock := e.Account(t)
	site(stock, `{"name":"blog","runtime":{"version":"8.4"}}`)
	if err := move(stock.ID); err != nil {
		t.Errorf("moving an account whose site runs on a stock runtime: %v", err)
	}
	built := e.Account(t)
	site(built, `{"name":"shop","runtime":{"version":"8.4","builder":true}}`)
	if err := move(built.ID); !ErrMoveBuilt.Is(err) {
		t.Errorf("moving an account whose site runs on a build of the builder's: %v", err)
	}

	// A site on web2, as after a move, can't be given a build.
	if err := (&servers{m: m}).Moved(ctx, stock.ID, web2); err != nil {
		t.Fatal(err)
	}
	away := site(stock, `{"name":"docs"}`)
	if err := (&servers{m: m}).Moved(ctx, away, web2); err != nil {
		t.Fatal(err)
	}
	r, err := e.Store.Get(ctx, away)
	if err != nil {
		t.Fatal(err)
	}
	update := func(spec string) error {
		_, err := e.Submit(t, changeset.Request{Title: "Change docs", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: siteKind.Name(), ID: away, Revision: r.Revision, Spec: json.RawMessage(spec),
		}}})
		return err
	}
	if err := update(`{"name":"docs","runtime":{"version":"8.4","build":"0123456789abcdef"}}`); !ErrBuiltElsewhere.Is(err) {
		t.Errorf("giving a site on web2 a build: %v", err)
	}
	if err := update(`{"name":"docs","runtime":{"version":"8.4"}}`); err != nil {
		t.Errorf("giving a site on web2 a stock runtime: %v", err)
	}
	_, err = e.Submit(t, changeset.Request{Title: "Add wiki on web2", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), Scope: stock, Server: web2, Spec: json.RawMessage(`{"name":"wiki","runtime":{"builder":true}}`),
	}}})
	if !ErrBuiltElsewhere.Is(err) {
		t.Errorf("adding a site on web2 that the builder makes a runtime for: %v", err)
	}
}
