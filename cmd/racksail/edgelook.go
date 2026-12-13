package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// edgeLook dresses the edge's own pages for routes without an error
// template of their own, such as the panel's and what the panel
// publishes, and for names no route serves, in the server's theme, as a
// site's pages are in its host's.
type edgeLook struct {
	themes *themes.Service
	store  store.Reader
	router edge.LookSetter
	log    *slog.Logger
	kick   chan struct{}
	retry  time.Duration
}

// newEdgeLook returns nil for a router whose edge takes no look.
func newEdgeLook(looks *themes.Service, st store.Reader, router edge.Router, log *slog.Logger) *edgeLook {
	setter, ok := router.(edge.LookSetter)
	if !ok {
		return nil
	}
	return &edgeLook{themes: looks, store: st, router: setter, log: log, kick: make(chan struct{}, 1), retry: time.Minute}
}

// Hooks follow changes of the themes. A reseller's theme dresses only its
// customers' sites, but a change set may change both, and setting the
// same look again changes nothing.
func (l *edgeLook) Hooks() []hooks.Registration {
	if l == nil {
		return nil
	}
	var out []hooks.Registration
	for _, op := range []string{"create", "update", "delete"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(themes.Kind.Name(), op, changeset.StageApplied), Kind: hooks.Observe,
			Owner: hooks.OwnerCore + ":edge", Label: "The edge's pages",
			OnObserve: func(context.Context, *hooks.Context) { l.changed() },
		})
	}
	return out
}

// changed has the look set again.
func (l *edgeLook) changed() {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// look is the server's theme's error template, or empty for Racksail's
// while the server has none. Without the theme's files, it is the
// theme's colors and name alone, along with the error.
func (l *edgeLook) look(ctx context.Context, obj *store.Object[themes.ThemeSpec, themes.ThemeStatus]) (string, error) {
	if obj == nil {
		return "", nil
	}
	pkg, brand, err := l.themes.Package(ctx, l.store, store.ServerScope())
	if err != nil {
		t, perr := obj.Spec.Parse()
		if perr != nil {
			return "", errors.Join(err, perr)
		}
		pkg, brand = &theme.Package{Theme: *t}, obj.Spec.BrandName
	}
	if brand == "" {
		brand = "Racksail"
	}
	page, ok := edge.FitErrorTemplate(pkg, brand)
	if !ok {
		return "", errors.Join(err, errors.New("the server's theme's error template is too large for the edge"))
	}
	return page, err
}

// apply sets the look as the server's theme is now. While the theme
// can't be read, the edge keeps the look it has.
func (l *edgeLook) apply(ctx context.Context) error {
	obj, err := themes.Of(ctx, l.store, store.ServerScope())
	if err != nil {
		return err
	}
	look, err := l.look(ctx, obj)
	if serr := l.router.SetLook(ctx, look); serr != nil {
		return serr
	}
	return err
}

// run sets the look at start and after every change of the themes,
// trying again a while later when it can't be set or wasn't complete.
func (l *edgeLook) run(ctx context.Context) {
	if l == nil {
		return
	}
	for {
		var retry <-chan time.Time
		if err := l.apply(ctx); err != nil && ctx.Err() == nil {
			l.log.Warn("dressing the edge's pages in the server's theme", "error", err)
			retry = time.After(l.retry)
		}
		select {
		case <-ctx.Done():
			return
		case <-l.kick:
		case <-retry:
		}
	}
}
