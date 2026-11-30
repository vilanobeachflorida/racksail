package cluster

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A new account goes where placement puts it, web2 here, unless it is
// labelled to stay on the panel's own server, as an account a migration
// brings is, whose data the migration puts there.
func TestAccountLabelledToStayOnThePanel(t *testing.T) {
	e, _, web2, _ := clusterOfTwo(t)
	ctx := t.Context()
	open := func(slug string, labels map[string]string) store.ID {
		t.Helper()
		acct := store.NewID(account.Kind.Info().Prefix)
		e.MustApply(t, changeset.Request{Title: "Open " + slug, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: acct, Scope: store.AccountScope(acct), Labels: labels,
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: slug, Name: "Account " + slug}),
		}}})
		return acct
	}
	if r, err := e.Store.Get(ctx, open("placed", nil)); err != nil || r.Server != web2 {
		t.Errorf("an account placement put = %+v, %v", r, err)
	}
	if r, err := e.Store.Get(ctx, open("migrated", map[string]string{capabilities.PlaceOnPanelLabel: "true"})); err != nil || r.Server != "" {
		t.Errorf("an account labelled to stay on the panel's own server = %+v, %v", r, err)
	}
}
