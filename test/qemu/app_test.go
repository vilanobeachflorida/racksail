package main

import (
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// shelfRecipe is an item that mounts a share, as most apps for a home do.
const shelfRecipe = `format: 1
kind: app
id: shelf
name: Shelf
version: "1.4.0"
summary: A shelf of books.
license: MIT
licenseClass: open-source
icon: icon.svg
categories: [media]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [containers, shares], memoryMB: 6144, diskMB: 20480}
inputs:
  - {name: books, type: resource, kind: shares.share, label: Books, required: true}
  - {name: domain, type: domain, label: Domain}
resources:
  - name: app
    kind: containers.app
    spec:
      name: shelf
      image: ghcr.io/example/shelf:1.4.0
      digest: sha256:6d778d41daae68f89115aa87a44ae14a96b23e71a2093da173b5a9aac4091336
      updates: {policy: manual}
health:
  - {type: resource, target: app, timeoutSeconds: 300}
upgrade: {strategy: in-place, notes: Nothing to do.}
tests:
  inputs: {books: share_05krv70k0247r5v06tyfm4p3qh, domain: shelf.example.test}
  timeoutSeconds: 900
`

// siteRecipe is an item with a website, which goes into an account, and a
// database on a server it is given.
const siteRecipe = `format: 1
kind: app
id: notes
name: Notes
version: "2.0.0"
revision: 3
summary: Notes.
license: MIT
licenseClass: open-source
icon: icon.svg
categories: [notes]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [web, databases]}
inputs:
  - {name: domain, type: domain, label: Domain, required: true}
  - {name: databaseServer, type: resource, kind: databases.server, label: Server, required: true}
resources:
  - name: site
    kind: web.site
    spec: {name: notes, domains: ["${inputs.domain}"]}
health:
  - {type: http, target: "https://${inputs.domain}/", timeoutSeconds: 60}
upgrade: {strategy: manual, notes: Deploy it again.}
tests:
  inputs: {domain: notes.example.test, databaseServer: dbserver_01kbg000000000000000000mdb}
  timeoutSeconds: 300
`

// neededRecipe is an item that is nothing without a resource it is given:
// the modules it requires, that resource's kind, the kind it installs, and
// the ID its install test names.
const neededRecipe = `format: 1
kind: app
id: needs
name: Needs
version: "1.0.0"
summary: Something for what is there.
license: MIT
licenseClass: open-source
icon: icon.svg
categories: [examples]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [%s]}
inputs:
  - {name: it, type: resource, kind: %s, label: It, required: true}
resources:
  - name: made
    kind: %s
    spec: {for: "${inputs.it}"}
health:
  - {type: resource, target: made}
tests:
  inputs: {it: %s}
  timeoutSeconds: 60
`

// modelRecipe is a model, which the local model service answers with once it
// is installed.
const modelRecipe = `format: 1
kind: model
id: tiny
name: Tiny
version: "1"
summary: A model too small to say much.
license: MIT
licenseClass: open-source
icon: icon.svg
categories: [ai]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [ai], memoryMB: 512}
downloads:
  - {url: https://models.example.com/tiny.gguf, sha256: 6d778d41daae68f89115aa87a44ae14a96b23e71a2093da173b5a9aac4091336, size: 1024}
model: {family: tiny, parameters: 1M, quantization: Q4_0, format: gguf, contextLength: 2048, size: small, capabilities: [chat]}
resources:
  - name: model
    kind: ai.model
    spec: {name: tiny}
health:
  - {type: resource, target: model}
tests:
  timeoutSeconds: 60
`

// serverRecipe is a database server for the server's accounts.
const serverRecipe = `format: 1
kind: service
id: rows
name: Rows 8.0
version: "8.0"
summary: A server that keeps rows.
license: MIT
licenseClass: open-source
icon: icon.svg
categories: [databases]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [databases]}
resources:
  - name: server
    kind: databases.server
    spec: {name: rows, engine: %s, version: "8.0"}
health:
  - {type: resource, target: server}
tests:
  timeoutSeconds: 60
`

// itemDir writes an item's folder, in a catalog of its own.
func itemDir(t *testing.T, id, recipe string) string {
	t.Helper()
	kind := "apps"
	switch {
	case strings.Contains(recipe, "\nkind: model\n"):
		kind = "models"
	case strings.Contains(recipe, "\nkind: service\n"):
		kind = "services"
	case strings.Contains(recipe, "\nkind: runtime\n"):
		kind = "runtimes"
	}
	dir := filepath.Join(t.TempDir(), kind, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"recipe.yaml": recipe, "icon.svg": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><path d="M0 0h1v1z"/></svg>`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// appPanel is a panel's API as far as trying an item goes, and the Docker
// Engine of its server. It fetches the harness's catalog and checks its
// signature as the panel does, and what it installs runs as a container.
type appPanel struct {
	t  *testing.T
	mu sync.Mutex
	// did is what it was asked to do, in order.
	did []string
	on  map[string]bool
	url string
	key ed25519.PublicKey
	// offered is the recipe in the catalog, and installed what runs.
	offered, installed *recipes.Recipe
	offeredSum, sum    string
	// broken has, by version and what is done with it, why that fails.
	broken map[string]string
	// container is what Docker says of the app's container each time it is
	// asked, the last over and over.
	containers []string
	asked      int
	phase      string
	log        string
	// making is how often a check finds that what an install or an upgrade
	// made is still being made, and left how often it still does.
	making, left int
	// limit is how long installing or upgrading an item may take, a minute
	// when it isn't set.
	limit time.Duration
	// password is the admin's, and confirmed is set once they gave it
	// again, until it lets one change through.
	password  any
	confirmed bool
	// answers is set while the local model service answers with the model
	// that is installed.
	answers bool
	// jobs are the scheduled jobs of the site that is installed.
	jobs []string
	// database is the folder the stand-in of a database's client keeps what
	// it is asked in, and what the database answers. becomes is what that
	// turns into with what is done to the database, by its name, and lets is
	// set when the server lets anyone in as its administrator.
	database string
	becomes  map[string]string
	lets     bool
	// version is what the database server runs, the recipe's at first.
	version string
	output  string
	toolServer
}

// confirm reports whether the admin confirmed that it's them, and asks them
// to when they didn't.
func (p *appPanel) confirm(w http.ResponseWriter) bool {
	if !p.confirmed {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":"auth.step_up_required","detail":"Confirm it's you to continue."}`)
		return false
	}
	p.confirmed = false
	return true
}

func (p *appPanel) problem(w http.ResponseWriter, status int, detail string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"detail":%q}`, detail)
}

// sync fetches the catalog's index and the recipe in it.
func (p *appPanel) sync() error {
	get := func(path string) []byte {
		resp, err := http.Get(strings.Replace(p.url, "10.0.2.2", "127.0.0.1", 1) + "/" + path)
		if err != nil {
			p.t.Error(err)
			return nil
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return data
	}
	idx, err := recipes.VerifyIndex(get("index.json"), get("index.json.sig"), p.key)
	if err != nil {
		return err
	}
	data := get(idx.Items[0].Path)
	sum := sha256.Sum256(data)
	p.offeredSum = hex.EncodeToString(sum[:])
	p.offered, err = recipes.Parse(data)
	return err
}

func (p *appPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var body map[string]any
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if data, _ := io.ReadAll(r.Body); r.Header.Get("Content-Type") == "application/zip" {
			body = map[string]any{"zip": data}
		} else {
			json.Unmarshal(data, &body)
		}
	}
	text := func(v any) string {
		data, _ := json.Marshal(v)
		return string(data)
	}
	done := func(format string, args ...any) {
		fmt.Fprintf(w, `{"id":"chg_1","state":"applied",`+format+`}`, args...)
	}
	what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1")
	if p.useDatabase(w, what, body) || p.useTool(w, what, body) {
		return
	}
	if id, ok := strings.CutPrefix(what, "GET /modules/"); ok {
		fmt.Fprintf(w, `{"id":%q,"state":%q}`, id, map[bool]string{true: "on", false: "off"}[p.on[id]])
		return
	}
	if id, ok := strings.CutPrefix(what, "POST /modules/"); ok {
		id = strings.TrimSuffix(id, "/actions/turn_on")
		if id == "performance" && !p.on["web"] {
			p.problem(w, http.StatusConflict, "Performance needs Web hosting to be on first.")
			return
		}
		p.on[id] = true
		p.did = append(p.did, "turn on "+id)
		done(`"changes":[]`)
		return
	}
	switch what {
	case "GET /auth/setup":
		fmt.Fprint(w, `{"required":true}`)
	case "POST /auth/setup":
		p.password = body["password"]
		fmt.Fprint(w, `{"signedIn":true}`)
	case "POST /session/step-up":
		if p.confirmed = body["password"] == p.password; !p.confirmed {
			p.problem(w, http.StatusForbidden, "that isn't the password")
		}
	case "GET /storage/inventory":
		fmt.Fprint(w, `{"disks":[{"serial":"racksail0"},{"serial":"racksail1","available":true}]}`)
	case "POST /backups/key/ceremony":
		if p.confirm(w) {
			fmt.Fprint(w, `{"ceremony":"cer_1","key":"7G2K-QW9D"}`)
		}
	case "GET /ai/local-services":
		fmt.Fprint(w, map[bool]string{true: `{"items":[{"id":"ailocal_1"}]}`, false: `{"items":[]}`}[p.answers])
	case "DELETE /ai/local-services/ailocal_1":
		p.did, p.answers = append(p.did, "turn the local model service off"), false
		done(`"changes":[]`)
	case "GET /web/sites":
		var units []string
		for _, job := range p.jobs {
			units = append(units, "racksail-site-acme-notes-job-"+job+".service", "racksail-site-acme-notes-job-"+job+".timer")
		}
		fmt.Fprintf(w, `{"items":[{"id":"site_0","spec":{"name":"empty"},"status":{}},{"id":"site_1","spec":{"name":"notes"},"status":{"units":%s}}]}`,
			text(append(units, "racksail-site-acme-notes.service")))
	case "POST /web/sites/site_1/actions/run_schedule":
		p.did = append(p.did, "run the job "+text(body["name"]))
		p.settle(w, fmt.Sprintf("job %s of %s", body["name"], p.installed.Version), `"changes":[]`)
	case "POST /storage/pools", "POST /shares/shares", "POST /databases/servers", "POST /databases/databases", "POST /dns/zones", "POST /web/sites",
		"POST /backups/destinations", "POST /backups/key/ceremony/cer_1/confirm":
		p.did = append(p.did, strings.TrimPrefix(what, "POST ")+" "+text(body))
		done(`"changes":[]`)
	case "POST /core/accounts/open":
		p.did = append(p.did, "open an account "+text(body))
		fmt.Fprint(w, `{"changeSet":{"id":"chg_1","state":"applied","changes":[{"op":"create","kind":"core.account","id":"acct_acme"}]}}`)
	case "POST /core/catalogs":
		spec := body["spec"].(map[string]any)
		p.url = spec["url"].(string)
		raw, err := base64.StdEncoding.DecodeString(spec["keys"].([]any)[0].(string))
		if err != nil {
			p.t.Error(err)
		}
		p.key = raw
		if err := p.sync(); err != nil {
			p.t.Error(err)
		}
		done(`"changes":[{"op":"create","kind":"core.catalog","id":"cat_trial"}]`)
	case "POST /core/catalogs/cat_trial/actions/sync":
		if err := p.sync(); err != nil {
			p.t.Error(err)
		}
		done(`"changes":[{"op":"action","kind":"core.catalog","id":"cat_trial"}]`)
	case "POST /catalog/install":
		p.did = append(p.did, fmt.Sprintf("install %s %s %s", p.offered.Version, text(body["scope"]), text(body["inputs"])))
		p.installed, p.sum, p.left = p.offered, p.offeredSum, p.making
		p.answers = p.offered.Kind == "model"
		p.settle(w, "install "+p.offered.Version, `"changes":[{"op":"create","kind":"containers.app","id":"app_1"},{"op":"create","kind":"core.server_installation","id":"sinst_1"}]`)
	case "POST /catalog/installations/sinst_1/upgrade":
		p.did = append(p.did, fmt.Sprintf("upgrade to %s %s", p.offered.Version, text(body["inputs"])))
		p.installed, p.sum, p.left = p.offered, p.offeredSum, p.making
		p.settle(w, "upgrade "+p.offered.Version, `"changes":[]`)
	case "POST /catalog/installations/sinst_1/uninstall":
		if p.answers {
			p.problem(w, http.StatusForbidden, "the local model service answers with it")
			return
		}
		if !p.confirm(w) {
			return
		}
		p.did = append(p.did, "uninstall "+text(body))
		p.settle(w, "uninstall "+p.installed.Version, `"changes":[]`)
		p.installed = nil
	case "POST /core/server-installations/sinst_1/actions/check", "POST /core/installations/sinst_1/actions/check":
		p.did = append(p.did, "check "+strings.Split(r.URL.Path, "/")[4])
		done(`"changes":[]`)
	case "GET /marketplace/installations/sinst_1":
		if p.installed == nil {
			p.problem(w, http.StatusNotFound, "there is no sinst_1")
			return
		}
		if p.left > 0 {
			p.left--
			fmt.Fprintf(w, `{"version":%q,"recipeSha256":%q,"phase":"applying","health":[{"type":"resource","target":"app","pending":true,"message":"app is pending: Compiling it on this server."}]}`, p.installed.Version, p.sum)
			return
		}
		fails := p.broken["check "+p.installed.Version]
		fmt.Fprintf(w, `{"version":%q,"recipeSha256":%q,"phase":%q,"health":[{"type":"resource","target":"app","ok":%t,"message":%q}]}`,
			p.installed.Version, p.sum, p.phase, fails == "", fails)
	default:
		p.problem(w, http.StatusNotFound, what)
	}
}

// useDatabase answers what is asked of the databases module once a server is
// installed, and reports whether that was it.
func (p *appPanel) useDatabase(w http.ResponseWriter, what string, body map[string]any) bool {
	if p.installed == nil || !slices.ContainsFunc(p.installed.Resources, func(r recipes.Resource) bool { return r.Kind == "databases.server" }) {
		return false
	}
	spec := p.installed.Resources[0].Spec
	server := fmt.Sprintf(`{"id":"dbserver_1","spec":{"name":"rows","engine":%q,"version":%q},"status":{"version":%[2]q,"port":3307}}`, spec["engine"], cmp.Or(p.version, "8.0"))
	made := func(kind, id string) {
		delete(body, "secrets")
		said, _ := json.Marshal(body)
		p.did = append(p.did, strings.TrimPrefix(what, "POST ")+" "+string(said))
		p.settle(w, "make "+kind, fmt.Sprintf(`"changes":[{"op":"create","kind":%q,"id":%q}]`, kind, id))
	}
	name, acts := strings.CutPrefix(what, "POST /databases/databases/db_1/actions/")
	if !acts {
		name, acts = strings.CutPrefix(what, "POST /databases/servers/dbserver_1/actions/")
	}
	switch {
	case what == "GET /databases/engines":
		fmt.Fprint(w, `{"engines":[{"id":"mysql","family":"mysql","versions":[{"version":"8.4"},{"version":"8.0"}]},{"id":"cache","family":"keyvalue"}]}`)
	case what == "GET /databases/servers":
		fmt.Fprintf(w, `{"items":[%s]}`, server)
	case what == "GET /databases/servers/dbserver_1":
		fmt.Fprint(w, server)
	case what == "POST /databases/databases":
		made("databases.database", "db_1")
	case what == "POST /databases/users":
		made("databases.user", "dbuser_1")
	case what == "GET /changesets/chg_1":
		fmt.Fprintf(w, `{"id":"chg_1","state":"applied","changes":[{"op":"action","kind":"databases.database","id":"db_1","output":%s}]}`, p.output)
	case acts:
		said, _ := json.Marshal(body)
		p.did = append(p.did, name+" "+string(said))
		p.output = cmp.Or(map[string]string{"dump": `{"name":"acme_trial-1.sql.zst"}`, "measure": `{"sizeBytes":16384}`}[name], "null")
		if name == "switch_engine" {
			p.version = body["version"].(string)
		}
		if answer := p.becomes[name]; answer != "" {
			if err := os.WriteFile(filepath.Join(p.database, "answer"), []byte(answer), 0o644); err != nil {
				p.t.Error(err)
			}
		}
		p.settle(w, name, `"changes":[]`)
	case what == "DELETE /databases/users/dbuser_1", what == "DELETE /databases/databases/db_1":
		if p.confirm(w) {
			p.did = append(p.did, "delete "+filepath.Base(what))
			p.settle(w, what, `"changes":[]`)
		}
	default:
		return false
	}
	return true
}

// settle answers a change that is applied, or fails as broken says.
func (p *appPanel) settle(w http.ResponseWriter, what, changes string) {
	if why := p.broken[what]; why != "" {
		fmt.Fprintf(w, `{"id":"chg_1","state":"failed","error":%q,%s}`, why, changes)
		return
	}
	fmt.Fprintf(w, `{"id":"chg_1","state":"applied",%s}`, changes)
}

// engine serves Docker Engine's API at a socket, as far as listing the
// containers goes, and returns the socket.
func (p *appPanel) engine() string {
	// A socket's path can't be as long as the test's own folder is.
	dir, err := os.MkdirTemp("", "engine")
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		p.t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		switch r.URL.Path {
		case "/script":
			data, _ := io.ReadAll(r.Body)
			asked := strings.Split(strings.TrimSpace(string(data)), "\n")
			said, err := p.script(asked[0], asked[1], asked[2:])
			if err != nil {
				w.WriteHeader(http.StatusTeapot)
				said = err.Error()
			}
			fmt.Fprintln(w, said)
		case "/containers/json":
			if p.installed == nil || len(p.containers) == 0 {
				fmt.Fprint(w, "[]\n")
				return
			}
			fmt.Fprint(w, `[{"Id":"0a1b","Names":["/shelf"],"ImageID":"sha256:77"},{"Id":"2c3d","Names":["/gone"],"ImageID":"sha256:77"}]`+"\n")
		case "/containers/0a1b/json":
			state := p.containers[min(p.asked, len(p.containers)-1)]
			p.asked++
			fmt.Fprintf(w, `{"Id":"0a1b","Name":"/shelf","LogPath":%q,"State":{%s}}`+"\n", p.log, state)
		default:
			http.NotFound(w, r)
		}
	})}
	go srv.Serve(l)
	p.t.Cleanup(func() { srv.Close() })
	p.t.Setenv("ENGINE", socket)
	return socket
}

// trySudo stands in for the server's sudo: it runs what it is given, but has
// the setup code itself, and is a database's client. That keeps what it is
// asked in $DATABASE, where what the database answers is, and lets nobody in
// as the administrator unless there is a file called open. What a site's job
// printed is in the account's own journal. A script that says what it does in
// its first line is for a real server: the test answers it, at $ENGINE.
const trySudo = `#!/bin/sh
[ "$1" != -n ] || shift
case "$*" in
"cat /var/lib/racksail/setup-code") echo abcd-efgh ;;
"racksail status --output json") echo '{"health":{"status":"ok","checks":[{"name":"network.firewall","status":"ok"}]},"version":{"version":"1.2.4"}}' ;;
"sh -s -- "*" acme_trial "*)
	asked=$(cat | sed -n "/END/,\$p")
	echo "$4 $5 $6 $7 $8: $asked" >>"$DATABASE/asked"
	case "$4 $asked" in
	*concat_ws*) cat "$DATABASE/answer" ;;
	stranger*) [ -e "$DATABASE/open" ] || { echo "ERROR 1045 (28000): Access denied for user 'root'@'localhost' (using password: YES)" && exit 1; } ;;
	esac
	;;
"sh -s --"*)
	script=$(cat)
	case $script in
	"# "*)
		shift 3
		printf '%s\n' "$SSH_PORT" "$(printf '%s\n' "$script" | head -n 1)" "$@" |
			curl --silent --fail-with-body --unix-socket "$ENGINE" --data-binary @- http://localhost/script ;;
	*) printf '%s\n' "$script" | "$@" ;;
	esac
	;;
"journalctl --namespace=acme --unit=racksail-site-acme-notes-job-cron.service "*) printf 'Reading the notes\n\n  They are gone.\n' ;;
*) exec "$@" ;;
esac
`

// trySSH is sshStub for more than one server, which says where it is.
const trySSH = `#!/bin/sh
while [ $# -gt 1 ]; do
	[ "$1" != -p ] || export SSH_PORT="$2"
	shift
done
exec sh -c "$1"
`

const healthy = `"Status":"running","StartedAt":"10:00","Health":{"Status":"healthy"}`

// tryOn tries an item on a stand-in of the server, and returns the verdict it
// wrote, nil when it wrote none.
func tryOn(t *testing.T, p *appPanel, next, from string) (*verdict, error) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl isn't installed")
	}
	installStubs(t, map[string]string{"ssh": trySSH, "sudo": trySudo})
	p.database = t.TempDir()
	t.Setenv("DATABASE", p.database)
	if err := os.WriteFile(filepath.Join(p.database, "answer"), []byte(cmp.Or(p.becomes[""], trialAnswer)), 0o644); err != nil {
		t.Fatal(err)
	}
	if p.lets {
		if err := os.WriteFile(filepath.Join(p.database, "open"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p.t, p.on = t, map[string]bool{"marketplace": true}
	if p.phase == "" {
		p.phase = "ready"
	}
	if p.containers == nil {
		p.containers = []string{healthy}
	}
	p.log = filepath.Join(t.TempDir(), "shelf-json.log")
	if err := os.WriteFile(p.log, []byte(`{"log":"opening the shelf\n","stream":"stdout"}`+"\n"+`{"log":"the shelf has no books\n","stream":"stderr"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(p)
	defer srv.Close()
	work := t.TempDir()
	c := Config{App: next, AppFrom: from, Repo: filepath.Join("..", ".."), Work: work, BootTimeout: time.Minute}
	if err := c.readApp(); err != nil {
		t.Fatal(err)
	}
	for _, it := range []*item{c.next, c.from} {
		if it != nil {
			it.limit = cmp.Or(p.limit, time.Minute)
		}
	}
	on := trialServers{host: &host{ssh: SSH{Key: "unused", Port: 22, User: "admin"}, url: srv.URL}}
	if p.gets != "" {
		on.newer = "http://10.0.2.2:1/racksail-newer"
	}
	if c.Second {
		on.other, on.hub = &host{ssh: SSH{Key: "unused", Port: 23, User: "admin"}, url: srv.URL, newer: on.newer}, "10.0.2.2:2"
	}
	err := tryApp(t.Context(), c, on, "racksail1", filepath.Join(work, "password"), work,
		trialTimes{settle: 10 * time.Millisecond, every: time.Millisecond, patience: time.Minute, engine: p.engine()})
	data, rerr := os.ReadFile(filepath.Join(work, verdictFile))
	if errors.Is(rerr, os.ErrNotExist) {
		return nil, err
	}
	var v verdict
	if uerr := json.Unmarshal(data, &v); uerr != nil {
		t.Fatal(uerr)
	}
	return &v, err
}

func TestTryingAnUpdate(t *testing.T) {
	p := &appPanel{}
	older := itemDir(t, "shelf", strings.Replace(shelfRecipe, "1.4.0", "1.3.0", 2))
	next := itemDir(t, "shelf", strings.Replace(shelfRecipe, "\nresources:", "\n  - {name: motto, type: string, label: Motto}\nresources:", 1))
	data, err := os.ReadFile(filepath.Join(next, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "domain: shelf.example.test}", "domain: shelf.example.test, motto: Read on}", 1))
	if err := os.WriteFile(filepath.Join(next, "recipe.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	v, err := tryOn(t, p, next, older)
	if err != nil || v == nil || !v.Passed || v.Item != "apps/shelf" || v.Version != "1.4.0" || len(v.Notes) > 0 {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	want := []string{
		"turn on containers", "turn on shares", "turn on storage",
		`/storage/pools {"confirm":"e2e","spec":{"disks":[{"serial":"racksail1"}],"layout":"single","name":"e2e","type":"btrfs"}}`,
		`/shares/shares {"id":"share_05krv70k0247r5v06tyfm4p3qh","spec":{"name":"trial1","protocols":{"smb":true}}}`,
		`install 1.3.0 {"level":"server"} {"books":"share_05krv70k0247r5v06tyfm4p3qh","domain":"shelf.example.test"}`, "check server-installations",
		`upgrade to 1.4.0 {"motto":"Read on"}`, "check server-installations",
		`uninstall {"keepData":false}`,
		`install 1.4.0 {"level":"server"} {"books":"share_05krv70k0247r5v06tyfm4p3qh","domain":"shelf.example.test","motto":"Read on"}`, "check server-installations",
		`uninstall {"keepData":false}`,
	}
	if !slices.Equal(p.did, want) {
		t.Errorf("the panel did\n%s\nwant\n%s", strings.Join(p.did, "\n"), strings.Join(want, "\n"))
	}
}

// What an install leaves to be made after it, as a runtime that the server
// compiles, is waited for, and what fails after that fails the trial. So does
// what isn't done in the time an install may take.
func TestTryingWhatTakesLongerThanItsInstall(t *testing.T) {
	next := itemDir(t, "shelf", shelfRecipe)
	p := &appPanel{making: 3}
	if v, err := tryOn(t, p, next, ""); err != nil || v == nil || !v.Passed {
		t.Errorf("what is done after three checks: %+v, %v", v, err)
	}
	checks := 0
	for _, did := range p.did {
		if strings.HasPrefix(did, "check ") {
			checks++
		}
	}
	if checks != 4 {
		t.Errorf("the panel did %q", p.did)
	}
	for _, tc := range []struct {
		name, reason string
		panel        *appPanel
	}{
		{"what breaks once it's done", "its health check of resource app fails: it doesn't compile", &appPanel{making: 2, broken: map[string]string{"check 1.4.0": "it doesn't compile"}}},
		{"what is never done", "it isn't done in 2s: app is pending: Compiling it on this server.", &appPanel{making: 1 << 30, limit: 2 * time.Second}},
	} {
		v, err := tryOn(t, tc.panel, next, "")
		if err == nil || v == nil || v.Passed || v.Step != "installing Shelf 1.4.0" || v.Reason != tc.reason {
			t.Errorf("%s: %+v, %v", tc.name, v, err)
		}
	}
}

// An item with a website goes into an account, and one whose recipe leaves
// upgrades to people is only installed. Its scheduled jobs are run once.
func TestTryingAnItemWithAWebsite(t *testing.T) {
	p := &appPanel{containers: []string{}, jobs: []string{"cron", "old-notes"}}
	v, err := tryOn(t, p, itemDir(t, "notes", siteRecipe), itemDir(t, "notes", strings.Replace(siteRecipe, "revision: 3\n", "", 1)))
	if err != nil || v == nil || !v.Passed {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	want := []string{
		"turn on web", "turn on databases", `open an account {"name":"Acme","slug":"acme"}`,
		`/databases/servers {"id":"dbserver_01kbg000000000000000000mdb","spec":{"engine":"mariadb","name":"trial1"}}`,
		`install 2.0.0 {"id":"acct_acme","level":"account"} {"databaseServer":"dbserver_01kbg000000000000000000mdb","domain":"notes.example.test"}`, "check installations",
		`run the job "cron"`, `run the job "old-notes"`,
		`uninstall {"keepData":false}`,
	}
	if !slices.Equal(p.did, want) {
		t.Errorf("the panel did\n%s\nwant\n%s", strings.Join(p.did, "\n"), strings.Join(want, "\n"))
	}
}

// The panel keeps a model the local model service answers with, so the trial
// turns that off before it removes one.
func TestTryingAModel(t *testing.T) {
	older := strings.Replace(modelRecipe, `version: "1"`, `version: "0.9"`, 1)
	p := &appPanel{containers: []string{}}
	v, err := tryOn(t, p, itemDir(t, "tiny", modelRecipe), itemDir(t, "tiny", older))
	if err != nil || v == nil || !v.Passed {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	want := []string{
		"turn on ai", `install 0.9 {"level":"server"} null`, "check server-installations", "upgrade to 1 {}", "check server-installations",
		"turn the local model service off", `uninstall {"keepData":false}`,
		`install 1 {"level":"server"} null`, "check server-installations",
		"turn the local model service off", `uninstall {"keepData":false}`,
	}
	if !slices.Equal(p.did, want) {
		t.Errorf("the panel did\n%s\nwant\n%s", strings.Join(p.did, "\n"), strings.Join(want, "\n"))
	}
}

// A database server is used each time it is there: after an upgrade and once
// it is installed afresh.
func TestTryingADatabaseServer(t *testing.T) {
	recipe := fmt.Sprintf(serverRecipe, "mysql")
	p := &appPanel{containers: []string{}}
	v, err := tryOn(t, p, itemDir(t, "rows", recipe), itemDir(t, "rows", strings.Replace(recipe, "that keeps", "with", 1)))
	if err != nil || v == nil || !v.Passed || v.Item != "services/rows" {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	using := []string{
		`/databases/databases {"scope":{"id":"acct_acme","level":"account"},"spec":{"name":"acme_trial","server":"dbserver_1"}}`,
		`/databases/users {"scope":{"id":"acct_acme","level":"account"},"spec":{"grants":[{"access":"all","database":"db_1"}],"server":"dbserver_1","username":"acme_trial"}}`,
		`import {"path":"acme_trial.sql"}`, `dump {"label":"trial"}`, `restore {"dump":"acme_trial-1.sql.zst"}`,
		`export {"path":"acme_trial.sql.gz"}`, `import {"path":"acme_trial.sql.gz","replace":true}`, "optimize {}", "measure {}",
		"restart {}", `switch_engine {"acceptWarnings":true,"engine":"mysql","version":"8.4"}`, "delete dbuser_1", "delete db_1",
	}
	want := []string{"turn on databases", `open an account {"name":"Acme","slug":"acme"}`, `install 8.0 {"level":"server"} null`, "check server-installations",
		"upgrade to 8.0 {}", "check server-installations"}
	want = append(append(want, using...), `uninstall {"keepData":false}`, `install 8.0 {"level":"server"} null`, "check server-installations")
	// The server runs the newer version from the first time on.
	want = append(append(want, slices.DeleteFunc(slices.Clone(using), func(did string) bool { return strings.HasPrefix(did, "switch_engine") })...), `uninstall {"keepData":false}`)
	if !slices.Equal(p.did, want) {
		t.Errorf("the panel did\n%s\nwant\n%s", strings.Join(p.did, "\n"), strings.Join(want, "\n"))
	}
	asked, err := os.ReadFile(filepath.Join(p.database, "asked"))
	if err != nil {
		t.Fatal(err)
	}
	var how []string
	for line := range strings.Lines(string(asked)) {
		if before, _, ok := strings.Cut(line, ": exec "); ok {
			how = append(how, before)
		}
	}
	first := []string{"file mysql 8.0 rows 3307", "socket mysql 8.0 rows 3307", "port mysql 8.0 rows 3307", "stranger mysql 8.0 rows 3307"}
	if len(how) < 20 || !slices.Equal(how[:4], first) || !slices.Contains(how, "port mysql 8.4 rows 3307") {
		t.Errorf("the clients were asked %q", how)
	}
	if !strings.Contains(string(asked), trialSQL["mysql"]) || !strings.Contains(string(asked), trialQuestion) {
		t.Errorf("the clients were asked\n%s", asked)
	}
}

// A cache keeps no databases, so there is nothing to make on it.
func TestTryingACache(t *testing.T) {
	p := &appPanel{containers: []string{}}
	v, err := tryOn(t, p, itemDir(t, "rows", fmt.Sprintf(serverRecipe, "cache")), "")
	if err != nil || v == nil || !v.Passed {
		t.Errorf("verdict = %+v, %v", v, err)
	}
	want := []string{"turn on databases", `open an account {"name":"Acme","slug":"acme"}`, `install 8.0 {"level":"server"} null`, "check server-installations", `uninstall {"keepData":false}`}
	if !slices.Equal(p.did, want) {
		t.Errorf("the panel did %q", p.did)
	}
}

func TestWhatADatabaseServerFailsAt(t *testing.T) {
	next := itemDir(t, "rows", fmt.Sprintf(serverRecipe, "mysql"))
	for _, tc := range []struct {
		name, reason string
		panel        *appPanel
	}{
		{"a database that can't be made", "making a database: the change is failed: no room", &appPanel{broken: map[string]string{"make databases.database": "no room"}}},
		{"an import that fails", "importing a file: the change is failed: ERROR 1419", &appPanel{broken: map[string]string{"import": "ERROR 1419"}}},
		{"data that didn't arrive", `after importing a file: the database answers "1 x 42 2" over the server's socket, not "2 🚀 42 2"`, &appPanel{becomes: map[string]string{"import": "1 x 42 2"}}},
		{"a dump that isn't put back", `after restoring the dump: the database answers "0" over the server's socket, not "2 🚀 42 2"`, &appPanel{becomes: map[string]string{"restore": "0"}}},
		{"a move that fails", "moving the server to version 8.4: the change is failed: out of disk", &appPanel{broken: map[string]string{"switch_engine": "out of disk"}}},
		{"a server anyone administers", "after importing a file: any user of the system can sign in as the server's administrator", &appPanel{lets: true}},
	} {
		tc.panel.containers = []string{}
		v, err := tryOn(t, tc.panel, next, "")
		if err == nil || v == nil || v.Passed || v.Step != "using Rows 8.0 8.0" || v.Reason != tc.reason {
			t.Errorf("%s: %+v, %v", tc.name, v, err)
		}
	}
}

func TestWhatATrialFailsAt(t *testing.T) {
	older := itemDir(t, "shelf", strings.Replace(shelfRecipe, "1.4.0", "1.3.0", 2))
	next := itemDir(t, "shelf", shelfRecipe)
	starting := `"Status":"running","StartedAt":"10:00","Health":{"Status":"starting"}`
	again := func(at string) string { return strings.Replace(healthy, "10:00", at, 1) }
	for _, tc := range []struct {
		name         string
		panel        *appPanel
		step, reason string
	}{
		{"an upgrade that doesn't apply", &appPanel{broken: map[string]string{"upgrade 1.4.0": "the container shelf stopped"}},
			"upgrading Shelf 1.3.0 to Shelf 1.4.0", "the change is failed: the container shelf stopped"},
		{"a health check that fails later", &appPanel{broken: map[string]string{"check 1.4.0": "app is degraded"}},
			"upgrading Shelf 1.3.0 to Shelf 1.4.0", "its health check of resource app fails: app is degraded"},
		{"a fresh install that doesn't apply", &appPanel{broken: map[string]string{"install 1.4.0": "no space left"}},
			"installing Shelf 1.4.0", "the change is failed: no space left"},
		{"what doesn't uninstall", &appPanel{broken: map[string]string{"uninstall 1.4.0": "the volume is busy"}},
			"uninstalling Shelf", "the change is failed: the volume is busy"},
	} {
		v, err := tryOn(t, tc.panel, next, older)
		if err == nil || v == nil || v.Passed || v.Step != tc.step || v.Reason != tc.reason || err.Error() != tc.step+": "+tc.reason {
			t.Errorf("%s: %+v, %v", tc.name, v, err)
		}
	}
	// Nobody sees that a site's scheduled job fails, so the trial says what
	// it printed.
	newer := itemDir(t, "notes", strings.NewReplacer("2.0.0", "2.1.0", "strategy: manual", "strategy: snapshot-then-replace").Replace(siteRecipe))
	p := &appPanel{containers: []string{}, jobs: []string{"cron"}, broken: map[string]string{"job cron of 2.1.0": "starting it: job failed"}}
	v, err := tryOn(t, p, newer, itemDir(t, "notes", siteRecipe))
	if want := "the scheduled job cron of the site notes fails: the change is failed: starting it: job failed: Reading the notes / They are gone."; err == nil || v == nil || v.Passed || v.Step != "using Notes 2.1.0 revision 3" || v.Reason != want {
		t.Errorf("a scheduled job that fails: %+v, %v", v, err)
	}
	if last := p.did[len(p.did)-2:]; !strings.HasPrefix(last[0], "check ") || last[1] != `run the job "cron"` {
		t.Errorf("the panel did %q", p.did)
	}
	// A new item has no earlier version, so its own install is what fails.
	// The first two are waited for until their time is up.
	for _, tc := range []struct {
		name, reason string
		containers   []string
		limit        time.Duration
	}{
		{"a container that stops", "the container shelf is restarting, with exit code 137: opening the shelf / the shelf has no books",
			[]string{`"Status":"restarting","ExitCode":137,"StartedAt":"10:00"`}, 4 * time.Second},
		{"a container that never gets well", "the container shelf runs, but its health check is starting: opening the shelf / the shelf has no books",
			[]string{starting}, 4 * time.Second},
		{"a container that starts again and again", "the container shelf keeps stopping and starting again: opening the shelf / the shelf has no books",
			[]string{healthy, again("10:01"), again("10:01"), again("10:02")}, 0},
	} {
		v, err := tryOn(t, &appPanel{containers: tc.containers, limit: tc.limit}, next, "")
		if err == nil || v == nil || v.Passed || v.Step != "installing Shelf 1.4.0" || v.Reason != tc.reason {
			t.Errorf("%s: %+v, %v", tc.name, v, err)
		}
	}
	for name, containers := range map[string][]string{
		"one that takes a while":              {starting, starting, healthy},
		"one that starts again once":          {healthy, again("10:01")},
		"one that did its work":               {`"Status":"exited","ExitCode":0,"StartedAt":"10:00"`},
		"one without a health check":          {`"Status":"running","StartedAt":"10:00"`},
		"one whose health check Docker skips": {`"Status":"running","StartedAt":"10:00","Health":{"Status":"none"}`},
	} {
		if v, err := tryOn(t, &appPanel{containers: containers}, next, ""); err != nil || v == nil || !v.Passed {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
	}
	if v, err := tryOn(t, &appPanel{phase: "degraded"}, next, ""); err == nil || v == nil || v.Reason != "it is degraded: " {
		t.Errorf("an installation that isn't ready: %+v, %v", v, err)
	}
}

// An earlier version that nobody can install any more doesn't keep the new
// one from being tried.
func TestAnEarlierVersionThatDoesNotInstall(t *testing.T) {
	older := itemDir(t, "shelf", strings.Replace(shelfRecipe, "1.4.0", "1.3.0", 2))
	p := &appPanel{broken: map[string]string{"install 1.3.0": "the image is gone"}}
	v, err := tryOn(t, p, itemDir(t, "shelf", shelfRecipe), older)
	if err != nil || v == nil || !v.Passed {
		t.Fatalf("verdict = %+v, %v", v, err)
	}
	if want := []string{"Shelf 1.3.0 doesn't install, so upgrading it wasn't tried: the change is failed: the image is gone"}; !slices.Equal(v.Notes, want) {
		t.Errorf("notes = %q", v.Notes)
	}
	if !slices.Contains(p.did, `uninstall {"keepData":false}`) || slices.ContainsFunc(p.did, func(d string) bool { return strings.HasPrefix(d, "upgrade") }) {
		t.Errorf("the panel did %q", p.did)
	}
}

// What an install test names is there before its item is installed, where it
// belongs: a site in an account, whose workflow may be the server's.
func TestWhatInstallTestsName(t *testing.T) {
	tail := []string{"check installations", `uninstall {"keepData":false}`}
	for _, tc := range []struct {
		name, kind, id string
		// modules are the ones the item requires, and makes what it
		// installs.
		modules, makes string
		did            []string
	}{
		{"a DNS template", "dns.zone", "zone_01h455vb4pex5vsknk084sn02q", "dns", "dns.record", []string{
			"turn on dns", `/dns/zones {"id":"zone_01h455vb4pex5vsknk084sn02q","scope":{"level":"server"},"spec":{"name":"example.com"}}`,
			`install 1.0.0 {"level":"server"} {"it":"zone_01h455vb4pex5vsknk084sn02q"}`, "check server-installations",
		}},
		{"what tunes a site", "web.site", "site_01h455vb4pex5vsknk084sn02q", "performance, web", "performance.preset", []string{
			"turn on web", "turn on performance", `open an account {"name":"Acme","slug":"acme"}`,
			`/web/sites {"id":"site_01h455vb4pex5vsknk084sn02q","scope":{"id":"acct_acme","level":"account"},"spec":{"name":"trial1","stack":"php"}}`,
			`install 1.0.0 {"id":"acct_acme","level":"account"} {"it":"site_01h455vb4pex5vsknk084sn02q"}`, "check installations",
		}},
		{"a site's workflow", "web.site", "site_01h455vb4pex5vsknk084sn02q", "automations, web", "automations.workflow", []string{
			"turn on automations", "turn on web", `open an account {"name":"Acme","slug":"acme"}`,
			`/web/sites {"id":"site_01h455vb4pex5vsknk084sn02q","scope":{"id":"acct_acme","level":"account"},"spec":{"name":"trial1","stack":"php"}}`,
			`install 1.0.0 {"level":"server"} {"it":"site_01h455vb4pex5vsknk084sn02q"}`, "check server-installations",
		}},
		{"a database's workflow", "databases.database", "db_01h455vb4pex5vsknk084sn02q", "automations, databases", "automations.workflow", []string{
			"turn on automations", "turn on databases", `/databases/servers {"spec":{"engine":"mariadb","name":"trial1"}}`,
			`/databases/databases {"id":"db_01h455vb4pex5vsknk084sn02q","scope":{"level":"server"},"spec":{"name":"trial1"}}`,
			`install 1.0.0 {"level":"server"} {"it":"db_01h455vb4pex5vsknk084sn02q"}`, "check server-installations",
		}},
		{"a backup's workflow", "backups.destination", "bkdest_01h455vb4pex5vsknk084sn02q", "automations, backups", "automations.workflow", []string{
			"turn on automations", "turn on backups", `/backups/key/ceremony/cer_1/confirm {"key":"7G2K-QW9D"}`,
			`/backups/destinations {"id":"bkdest_01h455vb4pex5vsknk084sn02q","spec":{"name":"trial1","type":"local"}}`,
			`install 1.0.0 {"level":"server"} {"it":"bkdest_01h455vb4pex5vsknk084sn02q"}`, "check server-installations",
		}},
	} {
		recipe := fmt.Sprintf(neededRecipe, tc.modules, tc.kind, tc.makes, tc.id)
		p := &appPanel{containers: []string{}}
		v, err := tryOn(t, p, itemDir(t, "needs", recipe), "")
		if err != nil || v == nil || !v.Passed {
			t.Errorf("%s: %+v, %v", tc.name, v, err)
		}
		if want := append(tc.did, tail[1:]...); !slices.Equal(p.did, want) {
			t.Errorf("%s: the panel did\n%s\nwant\n%s", tc.name, strings.Join(p.did, "\n"), strings.Join(want, "\n"))
		}
	}
}

// What goes wrong before the item is tried is no verdict on it.
func TestATrialThatNeverStarts(t *testing.T) {
	recipe := strings.Replace(strings.Replace(shelfRecipe, "kind: shares.share", "kind: mail.domain", 1), "share_05krv70k0247r5v06tyfm4p3qh", "mdom_05krv70k0247r5v06tyfm4p3qh", 1)
	v, err := tryOn(t, &appPanel{}, itemDir(t, "shelf", recipe), "")
	if v != nil || err == nil || !strings.HasSuffix(err.Error(), "making the mail.domain the install test of Shelf 1.4.0 names: the harness can't make one") {
		t.Errorf("verdict = %+v, %v", v, err)
	}
}

func TestTrialFlags(t *testing.T) {
	older := itemDir(t, "shelf", strings.Replace(shelfRecipe, "1.4.0", "1.3.0", 2))
	next := itemDir(t, "shelf", shelfRecipe)
	base := []string{"-cloud-image", "debian-13-genericcloud-amd64.qcow2", "-binary", "racksail"}
	c, err := parseFlags(append(slices.Clone(base), "-app", next, "-app-from", older))
	if err != nil {
		t.Fatal(err)
	}
	// 6144 and 20480 MB of its own, and a disk for the pool its share is on.
	if c.MemoryMB != 8192 || c.DiskSizeGB != 36 || c.Disks != 2 || len(c.Suites) != 0 || c.MemoryBudget != 0 {
		t.Errorf("config = %+v", c)
	}
	if c.next.path() != "apps/shelf" || c.next.String() != "Shelf 1.4.0" || c.from.String() != "Shelf 1.3.0" || c.next.limit != 30*time.Minute {
		t.Errorf("items = %s %s %s %s", c.next.path(), c.next, c.from, c.next.limit)
	}
	site := itemDir(t, "notes", siteRecipe)
	if c, err = parseFlags(append(slices.Clone(base), "-app", site, "-suites", "api", "-memory-budget", "90", "-memory", "16384")); err != nil ||
		c.Disks != 1 || c.MemoryMB != 16384 || len(c.Suites) != 1 || c.MemoryBudget != 90 || c.next.String() != "Notes 2.0.0 revision 3" || c.next.limit != 10*time.Minute {
		t.Errorf("config = %+v, %v", c, err)
	}
	// A program that comes with Racksail is updated with it, and some need
	// another server.
	litestream := trialTools["litestream"]
	from := []string{"-binary-from", "before/racksail"}
	if c, err = parseFlags(append(slices.Concat(base, from), "-app", litestream.item(t, "2"), "-app-from", litestream.item(t, "1"))); err != nil ||
		c.BinaryFrom != "before/racksail" || !c.Second || c.Disks != 1 {
		t.Errorf("config = %+v, %v", c, err)
	}
	if c, err = parseFlags(append(slices.Clone(base), "-app", trialTools["wsdd"].item(t, "1"))); err != nil || c.Second || c.Disks != 2 {
		t.Errorf("config = %+v, %v", c, err)
	}
	if _, err := parseFlags([]string{"-iso", "racksail-1.2.3-amd64.iso", "-app", litestream.item(t, "1")}); err == nil || !strings.Contains(err.Error(), "litestream 1 needs a second server") {
		t.Errorf("a second server starts from a cloud image: %v", err)
	}
	for want, args := range map[string][]string{
		"-binary-from needs -binary": append(slices.Clone(from), "-app", next),
		"which Shelf 1.4.0 isn't":    append(slices.Clone(from), "-app", next, "-app-from", older),
		"-app-from needs -app":       {"-app-from", older},
		"-app makes the pool":        {"-app", next, "-pool", "-disks", "2"},
		"holds apps/notes, not apps": {"-app", next, "-app-from", site},
		"-app: open ":                {"-app", filepath.Join(t.TempDir(), "apps", "none")},
	} {
		if _, err := parseFlags(append(slices.Clone(base), args...)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parseFlags(%q) must fail with %q: %v", args, want, err)
		}
	}
	if _, err := parseFlags([]string{"-usb-image", "racksail-1.2.3-amd64-usb.img.xz", "-app", next}); err == nil {
		t.Error("a server that runs from a stick tries no items")
	}
}
