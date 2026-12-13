package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The edge's own pages for routes without an error template of their
// own, such as the panel's and what it publishes, and for names no route
// serves, wear the server's theme and name from when it is set, and
// Racksail's again once it goes. Setting the look is tried again while the
// edge can't take it.
func TestTheEdgesPagesFollowTheServersTheme(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	dev, err := d.core.identity.Developer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	admin := &auth.Actor{Type: auth.ActorUser, ID: dev, Name: "developer", Source: auth.SourceUI, Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	submit := func(changes ...changeset.Change) {
		t.Helper()
		cs, err := d.core.services.Pipeline.Submit(ctx, changeset.Request{Actor: admin, Changes: changes})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.core.queue.Wait(ctx, cs.Job); err != nil {
			t.Fatal(err)
		}
		if final, _ := d.core.services.Pipeline.Get(ctx, cs.ID); final.State != changeset.StateApplied {
			t.Fatalf("the change set ended %s: %s", final.State, final.Error)
		}
	}
	table := d.edge.Table()
	until := func(what string, ok func(look string) bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !ok(table.Look()); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s; the look is:\n%s", what, table.Look())
			}
		}
	}

	th := theme.Default()
	th.ID, th.Name = "acme", "Acme"
	doc, err := th.JSON()
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(themes.ThemeSpec{Theme: doc, BrandName: "Acme Hosting"})
	if err != nil {
		t.Fatal(err)
	}
	submit(changeset.Change{Op: changeset.OpCreate, Kind: themes.Kind.Name(), Scope: store.ServerScope(), Spec: spec})
	until("the edge's pages never wore the server's theme", func(look string) bool {
		return strings.Contains(look, "Acme Hosting") && strings.Contains(look, edge.MarkTitle) && strings.Contains(look, edge.MarkRequestID)
	})

	obj, err := themes.Of(ctx, d.core.services.Store, store.ServerScope())
	if err != nil || obj == nil {
		t.Fatalf("the server's theme = %v, %v", obj, err)
	}
	submit(changeset.Change{Op: changeset.OpDelete, Kind: themes.Kind.Name(), ID: obj.ID})
	until("the edge's pages kept the server's theme after it went", func(look string) bool { return look == "" })

	// An edge that can't take the look is asked again.
	flaky := &flakyLooks{fail: 2}
	l := &edgeLook{themes: d.core.themes, store: d.core.services.Store, router: flaky, log: slog.New(slog.DiscardHandler), kick: make(chan struct{}, 1), retry: 10 * time.Millisecond}
	submit(changeset.Change{Op: changeset.OpCreate, Kind: themes.Kind.Name(), Scope: store.ServerScope(), Spec: spec})
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.run(runCtx)
	}()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(flaky.last(), "Acme Hosting"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the look was never set again after the edge refused it %d times", flaky.fail)
		}
	}
	stop()
	<-done
}

// flakyLooks refuses the first looks it is given.
type flakyLooks struct {
	mu    sync.Mutex
	fail  int
	tries int
	look  string
}

func (f *flakyLooks) SetLook(_ context.Context, look string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tries++
	if f.tries <= f.fail {
		return errors.New("the edge is restarting")
	}
	f.look = look
	return nil
}

func (f *flakyLooks) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.look
}
