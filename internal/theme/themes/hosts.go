package themes

import (
	"context"
	"errors"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// The pages the edge answers visitors with itself, such as a missing file
// or a site that doesn't answer, wear the theme of whoever hosts what they
// stand in for, as a site's do: a reseller's panel at its host name, a
// mail domain's setup addresses and what a reseller's customers publish
// wear the reseller's theme. The edge wears the server's theme itself for
// every route without an error template of its own, so the routes of what
// the server hosts need none.

// ResellerOf is the reseller that hosts what is in scope: the reseller of
// an account, or a reseller itself. It is empty for the server's own and
// for the accounts of no reseller.
func ResellerOf(ctx context.Context, rd store.Reader, scope store.Scope) (store.ID, error) {
	switch scope.Level {
	case store.ScopeReseller:
		return scope.ID, nil
	case store.ScopeAccount:
		acct, err := account.Kind.Get(ctx, rd, scope.ID)
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return acct.Spec.Reseller, nil
	}
	return "", nil
}

// ErrorTemplate is the error template of the routes of what is in scope,
// for their edge.Rules: its reseller's theme's, with the reseller's brand,
// while the reseller has a theme of its own, and empty while the server's
// theme dresses them, which the edge has already. Without the theme's
// files, it is the theme's colors and name alone, along with the error.
func (s *Service) ErrorTemplate(ctx context.Context, rd store.Reader, scope store.Scope) (string, error) {
	reseller, err := ResellerOf(ctx, rd, scope)
	if err != nil || reseller == "" {
		return "", err
	}
	host := store.ResellerScope(reseller)
	own, err := Of(ctx, rd, host)
	if err != nil || own == nil {
		return "", err
	}
	pkg, brand, err := s.Package(ctx, rd, host)
	if err != nil {
		t, perr := own.Spec.Parse()
		if perr != nil {
			return "", errors.Join(err, perr)
		}
		pkg, brand = &theme.Package{Theme: *t}, own.Spec.BrandName
	}
	if brand == "" {
		brand = "Racksail"
	}
	page, ok := edge.FitErrorTemplate(pkg, brand)
	if !ok {
		return "", errors.Join(err, errors.New("the reseller's theme's error template is too large for the edge"))
	}
	return page, err
}

// ResellersChanged lists the resellers whose own themes the change set a
// hook observes created, changed or deleted, which dress what they host.
func ResellersChanged(c *hooks.Context) []store.ID {
	if c == nil || c.ChangeSet == nil {
		return nil
	}
	var out []store.ID
	for _, i := range c.Changes {
		if i < 0 || i >= len(c.ChangeSet.Changes) {
			continue
		}
		ch := c.ChangeSet.Changes[i]
		if ch.Kind == Kind.Name() && ch.Scope.Level == store.ScopeReseller && !slices.Contains(out, ch.Scope.ID) {
			out = append(out, ch.Scope.ID)
		}
	}
	return out
}

// ChangedHooks are the hooks that follow every change of the themes, for
// what has routes dressed in them: changed has what a reseller hosts
// whose theme changed set again.
func ChangedHooks(owner, label string, changed func(ctx context.Context, resellers []store.ID)) []hooks.Registration {
	var out []hooks.Registration
	for _, op := range []string{"create", "update", "delete"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Kind.Name(), op, changeset.StageApplied), Kind: hooks.Observe, Owner: owner, Label: label,
			OnObserve: func(ctx context.Context, c *hooks.Context) {
				if resellers := ResellersChanged(c); len(resellers) > 0 {
					changed(ctx, resellers)
				}
			},
		})
	}
	return out
}
