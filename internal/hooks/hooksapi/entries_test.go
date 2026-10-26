package hooksapi

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

const navManifest = `
format: 1
id: site-guard
name: Site guard
version: 1.0.0
license: Apache-2.0
source: https://example.com/site-guard
author: Example
description: Guards sites.
apiVersions: [v1]
permissions:
  hooks: []
ui:
  - {type: nav, label: Site guard, icon: shield, path: /overview}
`

const quietManifest = `
format: 1
id: quiet
name: Quiet
version: 1.0.0
license: Apache-2.0
source: https://example.com/quiet
author: Example
description: Adds nothing to the panel.
apiVersions: [v1]
permissions:
  hooks: []
`

// serveAddon answers an add-on's health checks on its socket.
func serveAddon(t *testing.T, dir, id string) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(dir, id+".sock"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(hooks.AddonHealth{Status: "ok", Version: "1.0.0", APIVersion: "v1"})
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// The stream of add-ons' entries starts with them as they are, and sends
// them again whenever they change, whoever changed them, so the panel's
// rail never offers what no longer runs; an add-on that starts without
// any entries changes nobody's, so it sends nothing.
func TestAddonEntriesStream(t *testing.T) {
	dir, err := os.MkdirTemp("", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	serveAddon(t, dir, "site-guard")
	serveAddon(t, dir, "quiet")
	e := modulestest.New(t, modulestest.Options{
		Kinds: []store.Kind{addons.Addon, addons.AccountAddon},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			svc.Addons = addons.NewRuntime(addons.Options{
				Registry: svc.Hooks.Registry, Store: svc.Store, Kinds: svc.Kinds, Agent: svc.Agent, Events: svc.Events, Audit: svc.Audit,
				Tokens: addons.NewMemoryTokens(), SafeMode: addons.OpenSafeMode(filepath.Join(dir, "state"), nil),
				TokenDir: filepath.Join(dir, "tokens"), SocketDir: dir, Log: slog.New(slog.DiscardHandler),
			})
			return svc.Addons.Reconcilers()
		},
	}, &boxes{modules.NewBase([]byte(`hardware: {arch: [amd64, arm64]}
id: net
name: Net
description: A module for tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: operations
profiles: [all-in-one]
required: true
dependencies: {}
cost: {idleMemoryMB: 4, activeMemoryMB: 40, diskMB: 10}
upstream: []
`))})
	install := func(manifest string) (store.ID, addons.AddonSpec) {
		t.Helper()
		man, err := hooks.ParseAddonManifest([]byte(manifest))
		if err != nil {
			t.Fatal(err)
		}
		spec := addons.AddonSpec{
			ID: man.ID, Manifest: manifest, Enabled: true, Approved: man.Permissions,
			Package: addons.Package{URL: "https://example.com/" + man.ID + "-1.0.0.tar.gz", SHA256: strings.Repeat("ab", 32), Size: 1 << 20, Format: "tar.gz"},
		}
		raw, _ := json.Marshal(spec)
		cs := e.MustApply(t, changeset.Request{Actor: e.Admin, Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: addons.Addon.Name(), Scope: store.ServerScope(), Spec: raw}}})
		e.Settle(t)
		if _, _, _, _, ok := e.Services.Addons.Running(man.ID); !ok {
			t.Fatalf("%s isn't running: %v", man.ID, e.Services.Addons.Instances())
		}
		return cs.Changes[0].ID, spec
	}
	guard, guardSpec := install(navManifest)

	srv := httptest.NewServer(api.New(api.Options{Dev: true, Modules: e.Registry, Services: e.Services, Log: slog.New(slog.DiscardHandler)}).Handler())
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/addons/entries/stream", nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("the stream = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sent := make(chan EntriesChange, 8)
	go func() {
		defer close(sent)
		scan := bufio.NewScanner(resp.Body)
		event := ""
		for scan.Scan() {
			line := scan.Text()
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event = name
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok && event == "entries" {
				var change EntriesChange
				if err := json.Unmarshal([]byte(data), &change); err != nil {
					t.Errorf("an event that isn't entries: %s", data)
				}
				sent <- change
			}
		}
	}()
	next := func() []UIEntry {
		t.Helper()
		select {
		case change, ok := <-sent:
			if !ok {
				t.Fatal("the stream ended")
			}
			return change.Entries
		case <-time.After(10 * time.Second):
			t.Fatal("the stream sent nothing")
		}
		return nil
	}

	if got := next(); len(got) != 1 || got[0].Addon != "site-guard" || got[0].Point != hooks.ExtendNav || got[0].UI.Label != "Site guard" {
		t.Fatalf("the entries as the stream opens = %+v", got)
	}
	install(quietManifest)
	guardSpec.Enabled = false
	off, _ := json.Marshal(guardSpec)
	e.MustApply(t, changeset.Request{Actor: e.Admin, Changes: []changeset.Change{{Op: changeset.OpUpdate, ID: guard, Kind: addons.Addon.Name(), Spec: off}}})
	e.Settle(t)
	if got := next(); len(got) != 0 {
		t.Errorf("the entries once the add-on is off = %+v", got)
	}
}
