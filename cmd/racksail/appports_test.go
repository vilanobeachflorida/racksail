package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/containers"
)

// homeApps are the apps the catalog here offers.
var homeApps = []string{"photos", "music"}

// homeRecipe is an app like most of the official catalog's: its domain may be
// left empty, and only people signed in to the panel open it.
const homeRecipe = `format: 1
kind: app
id: NAME
name: NAME
version: "1.0.0"
summary: An app people have at home.
description: An app people have at home.
license: MIT
licenseClass: open-source
homepage: https://example.com/
source: https://example.com/
categories: [media]
maintainers: [{name: Example, github: example}]
requires: {modules: [containers], memoryMB: 64, diskMB: 64}
inputs:
  - name: domain
    type: domain
    label: Domain
    description: Where it is served. Leave it empty for a temporary name under the server's.
resources:
  - name: app
    kind: containers.app
    spec:
      name: NAME
      image: registry.example.com/NAME:1.0.0
      web:
        port: 8080
        publish: true
        host: "${inputs.domain}"
        access: panel
        healthPath: /
health:
  - {type: resource, target: app, timeoutSeconds: 60}
`

// On the simulated server they say which app answers, who the edge said
// signed in, and the cookies that came along.
func init() {
	for _, name := range homeApps {
		sim.RegisterImage("registry.example.com/"+name, sim.Image{
			Ports: func(system.ContainerSpec) []uint16 { return []uint16{8080} },
			Serve: func(_ *sim.Machine, _ sim.Container, w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, name+" user="+r.Header.Get("Remote-User")+" cookie="+r.Header.Get("Cookie"))
			},
		})
	}
}

// homeCatalog serves a catalog of the apps, signed with a key of the test's,
// and returns what the catalog's settings are.
func homeCatalog(t *testing.T) recipes.CatalogSpec {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	idx := recipes.Index{Catalog: "home", Built: time.Now().UTC().Truncate(time.Second)}
	for _, name := range homeApps {
		file, data := "apps/"+name+"/recipe.yaml", []byte(strings.ReplaceAll(homeRecipe, "NAME", name))
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		files[file] = data
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		idx.Items = append(idx.Items, recipes.IndexItem{
			ID: r.ID, Kind: r.Kind, Name: r.Name, Version: r.Version, Revision: r.Revision, Summary: r.Summary,
			LicenseClass: r.LicenseClass, Categories: r.Categories, Requires: r.Requires,
			Path: file, SHA256: digest, Files: []recipes.IndexFile{{Path: file, SHA256: digest, Size: int64(len(data))}},
		})
	}
	idx.Format = recipes.IndexFormatOf(idx.Items)
	if files[recipes.IndexName], err = json.Marshal(idx); err != nil {
		t.Fatal(err)
	}
	files[recipes.SignatureName] = ed25519.Sign(key, files[recipes.IndexName])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return recipes.CatalogSpec{Name: "home", Title: "Apps at home", URL: srv.URL, Keys: []string{base64.StdEncoding.EncodeToString(pub)}}
}

// A server at home is often called no more than nas, and names under that
// lead nowhere. Apps of the catalog installed there without a domain get
// ports of the server instead: the ones their previews showed, open in its
// firewall, served with the panel's own certificate, and each behind a
// sign-in of its own, though browsers send every port of a server the same
// cookies. Removing an app closes its port.
func TestCatalogAppsHavePortsOnAServerWithoutAFullName(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	// Such a server's panel has no hostname set, and speaks HTTPS with a
	// certificate it made itself.
	cfg.Panel.Hostname, cfg.Panel.Insecure = "", false
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	dev, err := d.core.identity.Developer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	apiServer, err := d.core.apiServer(identity.DevAuthenticator{Service: d.core.identity, User: dev}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer apiServer.Close()
	panel := httptest.NewUnstartedServer(d.core.handler(apiServer))
	panel.TLS = &tls.Config{Certificates: []tls.Certificate{*d.core.services.OwnCA.Certificate()}}
	panel.StartTLS()
	defer panel.Close()
	// The edge reaches the panel on a socket of its own.
	socket, err := net.Listen("unix", filepath.Join(dir, "panel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	servePanelSocket(ctx, socket, d.core.handler(apiServer), slog.New(slog.DiscardHandler))
	d.core.publishing.UsePanel(edge.Upstream{Network: "unix", Address: socket.Addr().String()}, panel.URL)

	// The marketplace offers the apps here and nothing else.
	st := d.core.services.Store
	admin := &auth.Actor{Type: auth.ActorUser, ID: dev, Name: "developer", Source: auth.SourceUI, Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	finish := func(id, job store.ID) {
		t.Helper()
		if _, err := d.core.queue.Wait(ctx, job); err != nil {
			t.Fatal(err)
		}
		if final, err := d.core.services.Pipeline.Get(ctx, id); err != nil || final.State != changeset.StateApplied {
			t.Fatalf("%s ended %s: %s (%v)", final.Title, final.State, final.Error, err)
		}
	}
	submit := func(change changeset.Change) {
		t.Helper()
		cs, err := d.core.services.Pipeline.Submit(ctx, changeset.Request{Actor: admin, Changes: []changeset.Change{change}})
		if err != nil {
			t.Fatal(err)
		}
		finish(cs.ID, cs.Job)
	}
	catalogs, _, err := recipes.CatalogKind.List(ctx, st, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range catalogs {
		submit(changeset.Change{Op: changeset.OpDelete, Kind: recipes.CatalogKind.Name(), ID: c.ID})
	}
	for _, id := range []string{"network", "containers", "marketplace"} {
		if d.core.manager.State(id) == modules.StateOff {
			res, _ := d.core.services.Modules.Resource(id)
			submit(changeset.Change{Op: changeset.OpAction, Kind: modules.Kind.Name(), ID: res, Action: "turn_on"})
		}
	}
	spec, err := json.Marshal(homeCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	submit(changeset.Change{Op: changeset.OpCreate, Kind: recipes.CatalogKind.Name(), Scope: store.ServerScope(), Spec: spec})

	// Turning modules on leaves the queue work, such as installing the
	// firewall, which a preview shows until it is done.
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		st := d.core.runner.Stats()
		if st.Resyncs > 0 && st.Queued == st.Waiting && st.Running == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server doesn't come to rest: %+v", st)
		}
	}

	// The browser is on a device that got the server's file and trusts
	// nothing else. It reaches the panel and the apps at the same address,
	// and keeps cookies as browsers do: for the address, whatever the port.
	_, file, err := d.core.services.OwnCA.File(ctx)
	if err != nil {
		t.Fatal(err)
	}
	trusted := x509.NewCertPool()
	if !trusted.AppendCertsFromPEM(file) {
		t.Fatalf("the server's file holds no certificate: %s", file)
	}
	jar, _ := cookiejar.New(nil)
	stay := false
	browser := &http.Client{Jar: jar, Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: trusted}},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			if stay {
				return http.ErrUseLastResponse
			}
			return nil
		}}
	post := func(path string, body, into any) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, panel.URL+"/api/v1"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		answer, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatalf("POST %s: %d %s", path, resp.StatusCode, answer)
		}
		if err := json.Unmarshal(answer, into); err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
	}
	visit := func(port int, path string) (*http.Response, string, error) {
		resp, err := browser.Get("https://127.0.0.1:" + strconv.Itoa(port) + path)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp, string(body), err
	}

	// install installs an app as the panel's install screen does with its
	// domain left empty: a preview, which is then applied.
	install := func(item string) (port int, app *store.Object[containers.AppSpec, containers.AppStatus]) {
		t.Helper()
		var offered struct {
			TemporaryNames *bool `json:"temporaryNames"`
		}
		resp, err := browser.Get(panel.URL + "/api/v1/marketplace/items/home/" + item)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(&offered); err != nil || offered.TemporaryNames == nil || *offered.TemporaryNames {
			t.Errorf("the install screen says %s gets a temporary name: %v (%v)", item, offered.TemporaryNames, err)
		}
		var preview, applied changeset.ChangeSet
		post("/catalog/install?dryRun=true", recipes.InstallInput{Source: recipes.Source{Catalog: "home", Item: item}, Scope: store.ServerScope()}, &preview)
		for _, c := range preview.Changes {
			if c.Kind == publishing.PublicationKind.Name() {
				var pub publishing.PublicationSpec
				if err := json.Unmarshal(c.After, &pub); err != nil {
					t.Fatal(err)
				}
				if port = pub.Port; pub.Host != "" {
					t.Errorf("%s is previewed at %s", item, pub.Host)
				}
			}
		}
		if port == 0 {
			t.Fatalf("the preview shows no port for %s: %+v", item, preview.Changes)
		}
		post("/changesets/"+string(preview.ID)+"/apply", struct{}{}, &applied)
		finish(applied.ID, applied.Job)
		apps, _, err := containers.AppKind.List(ctx, st, store.Query{})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range apps {
			if a.Spec.Name == item {
				app = a
			}
		}
		if app == nil || app.Status.Web == nil || app.Status.Web.Port != port || app.Status.Web.URL != "" || app.Status.Web.Note != "" {
			t.Fatalf("%s was previewed at port %d, and its web interface is %+v", item, port, app)
		}
		return port, app
	}
	// open says whether the firewall lets everyone reach a port.
	fw, err := capabilities.Firewall.Get(d.core.services.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	open := func(port int) bool {
		t.Helper()
		all, err := fw.(capabilities.AllFirewallOpenings).AllOpenings(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		for _, openings := range all {
			for _, o := range openings {
				if o.Protocol == "tcp" && int(o.Port) == port && len(o.From) == 0 && len(o.To) == 0 {
					return true
				}
			}
		}
		return false
	}

	photos, app := install("photos")
	music, _ := install("music")
	if photos == music {
		t.Fatalf("both apps are at port %d", music)
	}
	if !open(photos) || !open(music) {
		t.Errorf("the firewall lets people reach port %d: %v, and %d: %v", photos, open(photos), music, open(music))
	}
	for deadline := time.Now().Add(15 * time.Second); len(d.edge.Health().Ports) < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the edge doesn't serve the ports: %+v", d.edge.Health())
		}
	}

	// The panel signs the browser in, which comes back to the page it
	// wanted; the app sees who it is and nothing of the sign-in.
	resp, body, err := visit(photos, "/albums?year=2026")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://127.0.0.1:" + strconv.Itoa(photos) + "/albums?year=2026"; resp.StatusCode != http.StatusOK || resp.Request.URL.String() != want {
		t.Fatalf("the browser ended at %s: %d %s", resp.Request.URL, resp.StatusCode, body)
	}
	if body != "photos user=developer cookie=" {
		t.Errorf("the app got %q", body)
	}
	if served := resp.TLS.PeerCertificates[0]; !served.Equal(d.core.services.OwnCA.Certificate().Leaf) {
		t.Error("the app isn't served with the panel's certificate")
	}

	// Signed in there, the browser isn't at the other app, which sends it to
	// the panel too, though it gets every cookie the address has.
	stay = true
	if resp, body, err := visit(music, "/"); err != nil || resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), panel.URL+"/") {
		t.Errorf("one app's sign-in at the other: %+v %s (%v)", resp, body, err)
	}
	if resp, body, err := visit(photos, "/"); err != nil || resp.StatusCode != http.StatusOK || body != "photos user=developer cookie=" {
		t.Errorf("signed in, the app answers %+v %s (%v)", resp, body, err)
	}
	stay = false
	if resp, body, err := visit(music, "/"); err != nil || resp.StatusCode != http.StatusOK || body != "music user=developer cookie=" {
		t.Errorf("signing in at the other app = %+v %s (%v)", resp, body, err)
	}

	// The port goes with the app.
	submit(changeset.Change{Op: changeset.OpDelete, Kind: containers.AppKind.Name(), ID: app.ID})
	if open(photos) || !open(music) {
		t.Errorf("with the first app removed, the firewall lets people reach port %d: %v, and %d: %v", photos, open(photos), music, open(music))
	}
	for deadline := time.Now().Add(15 * time.Second); len(d.edge.Health().Ports) != 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("with the app removed, the edge serves %+v", d.edge.Health())
		}
	}
	browser.CloseIdleConnections()
	if resp, body, err := visit(photos, "/"); err == nil {
		t.Errorf("the removed app's port answers %d %s", resp.StatusCode, body)
	}
	if resp, body, err := visit(music, "/"); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("the other app = %+v %s (%v)", resp, body, err)
	}
}
