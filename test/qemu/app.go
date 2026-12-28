package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// verdictFile is where, in the logs, a trial writes how it went. A run that
// never got as far as trying the item writes none: the item isn't to blame.
const verdictFile = "app.json"

// verdict is how the trial of a catalog item went.
type verdict struct {
	// Item is the item's folder in the catalog, such as apps/jellyfin.
	Item    string `json:"item"`
	Version string `json:"version"`
	Passed  bool   `json:"passed"`
	// Step is what the trial was doing when it failed, and Reason why it
	// failed.
	Step   string `json:"step,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Notes are what a trial that went on did without.
	Notes []string `json:"notes,omitempty"`
}

// item is a catalog item: its folder and the recipe in it.
type item struct {
	dir    string
	recipe *recipes.Recipe
	// sum is the recipe's SHA-256, which an installation records.
	sum string
	// limit is how long installing or upgrading the item may take: twice
	// what its install test says, since the images come from a registry that
	// may be slow, and ten minutes at least.
	limit time.Duration
}

// readItem reads the item in a folder.
func readItem(dir string) (*item, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "recipe.yaml"))
	if err != nil {
		return nil, err
	}
	r, err := recipes.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "recipe.yaml"), err)
	}
	sum := sha256.Sum256(data)
	limit := max(2*time.Duration(r.Tests.TimeoutSeconds)*time.Second, 10*time.Minute)
	return &item{dir: dir, recipe: r, sum: hex.EncodeToString(sum[:]), limit: limit}, nil
}

// path is the item's folder in its catalog, such as apps/jellyfin.
func (it *item) path() string {
	return filepath.Base(filepath.Dir(it.dir)) + "/" + filepath.Base(it.dir)
}

// String names the item with its version, and its revision when it has one.
func (it *item) String() string {
	name := it.recipe.Name + " " + it.recipe.Version
	if it.recipe.Revision > 0 {
		name += fmt.Sprintf(" revision %d", it.recipe.Revision)
	}
	return name
}

// asks lists the kinds of the resources the item's install test names, each
// with the IDs it names.
func (it *item) asks() map[string][]string {
	out := map[string][]string{}
	for _, in := range it.recipe.Inputs {
		if id, _ := it.recipe.Tests.Inputs[in.Name].(string); in.Type == "resource" && id != "" && !slices.Contains(out[in.Kind], id) {
			out[in.Kind] = append(out[in.Kind], id)
		}
	}
	return out
}

// forAccount reports whether the item goes into a hosting account, as a
// website and what tunes one do, rather than onto the server.
func (it *item) forAccount() bool { return it.brings("web.site", "performance.preset") }

// databaseServer reports whether the item is a database server for the
// server's accounts, rather than one that comes with a website.
func (it *item) databaseServer() bool { return it.brings("databases.server") && !it.forAccount() }

// brings reports whether the item installs a resource of one of the kinds.
func (it *item) brings(kinds ...string) bool {
	return slices.ContainsFunc(it.recipe.Resources, func(r recipes.Resource) bool { return slices.Contains(kinds, r.Kind) })
}

// has reports whether the item comes to a resource of a kind: one that it
// installs, or that its install test names.
func (it *item) has(kind string) bool { return it.brings(kind) || len(it.asks()[kind]) > 0 }

// The least a machine has beyond what an item needs, for Racksail and Debian.
const (
	spareMemoryMB = 2048
	spareDiskGB   = 16
)

// readApp reads the item a run tries and the one it upgrades from, and makes
// the machine large enough for them.
func (c *Config) readApp() error {
	var err error
	if c.next, err = readItem(c.App); err != nil {
		return fmt.Errorf("-app: %w", err)
	}
	tried := []*item{c.next}
	if c.AppFrom != "" {
		if c.from, err = readItem(c.AppFrom); err != nil {
			return fmt.Errorf("-app-from: %w", err)
		}
		if c.from.path() != c.next.path() {
			return fmt.Errorf("-app-from holds %s, not %s", c.from.path(), c.next.path())
		}
		tried = append(tried, c.from)
	}
	for _, it := range tried {
		c.MemoryMB = max(c.MemoryMB, it.recipe.Requires.MemoryMB+spareMemoryMB)
		c.DiskSizeGB = max(c.DiskSizeGB, (it.recipe.Requires.DiskMB+1023)/1024+spareDiskGB)
		// Shares are on a pool, which needs a disk of its own.
		if it.has("shares.share") {
			c.Disks = max(c.Disks, 2)
		}
		c.Second = c.Second || it.has("cluster.server")
	}
	return nil
}

// trialCatalog is a catalog of one item, signed with a key made for the run,
// which the harness serves to the server it tests.
type trialCatalog struct {
	repo, work string
	key        string
	// url is where the server finds it: QEMU's user network shows the
	// host's loopback interface as 10.0.2.2.
	url    string
	served atomic.Pointer[http.Handler]
	builds int
	srv    *http.Server
}

// newTrialCatalog makes the catalog's key and starts serving it, empty until
// something is published.
func newTrialCatalog(ctx context.Context, repo, work string) (*trialCatalog, error) {
	work, err := filepath.Abs(filepath.Join(work, "catalog"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, err
	}
	t := &trialCatalog{repo: repo, work: work}
	if err := t.tool(ctx, "keygen", "-private", filepath.Join(work, "trial.key"), "-public", filepath.Join(work, "trial.pub")); err != nil {
		return nil, err
	}
	public, err := os.ReadFile(filepath.Join(work, "trial.pub"))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(public)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			t.key = line
			break
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	t.url = fmt.Sprintf("http://10.0.2.2:%d", l.Addr().(*net.TCPAddr).Port)
	t.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := t.served.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})}
	go t.srv.Serve(l)
	return t, nil
}

// tool runs the repository's catalog tool.
func (t *trialCatalog) tool(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "go", append([]string{"run", "./catalog/tool"}, args...)...)
	cmd.Dir = t.repo
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("catalog/tool %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return nil
}

// publish builds the catalog again with an item in it, in place of the one it
// had, and serves that from now on.
func (t *trialCatalog) publish(ctx context.Context, it *item) error {
	t.builds++
	build := filepath.Join(t.work, fmt.Sprintf("build%d", t.builds))
	source, out := filepath.Join(build, "source"), filepath.Join(build, "published")
	if err := os.CopyFS(filepath.Join(source, filepath.FromSlash(it.path())), os.DirFS(it.dir)); err != nil {
		return err
	}
	if err := t.tool(ctx, "index", "-dir", source, "-out", out, "-key", filepath.Join(t.work, "trial.key"), "-public", filepath.Join(t.work, "trial.pub"), "-name", "trial"); err != nil {
		return err
	}
	files := http.FileServer(http.Dir(out))
	t.served.Store(&files)
	return nil
}

func (t *trialCatalog) stop() { t.srv.Close() }

// spec is what the panel is told about the catalog, which is called title
// there.
func (t *trialCatalog) spec(title string) map[string]any {
	return map[string]any{"name": "trial", "title": title, "url": t.url, "keys": []string{t.key}}
}

// appServer is the server under test once an item can be installed on it: its
// panel, signed in to, with the harness's catalog added and whatever the
// item's install test names.
type appServer struct {
	*session
	trialServers
	catalog *trialCatalog
	// id is the catalog's, in the panel, scope where the item goes, and
	// account the hosting account, when the trial needs one.
	id             string
	scope, account map[string]string
	trialTimes
}

// trialTimes say how patient a trial is, and where the server's containers
// are asked for.
type trialTimes struct {
	// settle is how long what was installed must keep running, every how
	// often the server is asked how something goes, and patience how long it
	// may take over what is a matter of seconds, such as a restart.
	settle, every, patience time.Duration
	// engine is Docker Engine's socket on the server.
	engine string
}

// trialAccount is the hosting account a trial opens when it needs one. The
// install tests name databases after it, as names on a shared database server
// start with their account's.
const trialAccount = "acme"

// prepareApp gets the server ready for an item: the modules it needs on, the
// harness's catalog added, with the item in it, and the account and the
// resources its install test names made. Shares go on a pool on the disk
// serial, and backups are encrypted with a key.
func prepareApp(ctx context.Context, p *session, on trialServers, catalog *trialCatalog, it *item, serial string, times trialTimes) (*appServer, error) {
	a := &appServer{session: p, trialServers: on, catalog: catalog, scope: map[string]string{"level": "server"}, trialTimes: times}
	every := times.every
	if err := p.turnOnAll(ctx, append([]string{"marketplace"}, it.recipe.Requires.Modules...), every); err != nil {
		return nil, err
	}
	if err := a.addCatalog(ctx, it); err != nil {
		return nil, err
	}
	if it.forAccount() || it.databaseServer() || len(it.asks()["web.site"]) > 0 {
		var opened struct{ ChangeSet changeSet }
		if err := p.call(ctx, http.MethodPost, "/core/accounts/open", map[string]string{"slug": trialAccount, "name": "Acme"}, &opened); err != nil {
			return nil, fmt.Errorf("opening an account: %w", err)
		}
		if err := p.applied(ctx, opened.ChangeSet, every); err != nil {
			return nil, fmt.Errorf("opening an account: %w", err)
		}
		a.account = map[string]string{"level": "account", "id": opened.ChangeSet.made("core.account")}
	}
	if it.forAccount() {
		a.scope = a.account
	}
	if it.has("shares.share") {
		if err := p.makePool(ctx, serial, "btrfs", every); err != nil {
			return nil, err
		}
	}
	if it.has("backups.destination") {
		if _, err := a.makeBackupKey(ctx); err != nil {
			return nil, fmt.Errorf("making the key for backups: %w", err)
		}
	}
	for kind, ids := range it.asks() {
		for i, id := range ids {
			if err := a.provide(ctx, kind, id, fmt.Sprintf("trial%d", i+1)); err != nil {
				return nil, fmt.Errorf("making the %s the install test of %s names: %w", kind, it, err)
			}
		}
	}
	return a, nil
}

// addCatalog adds the harness's catalog to the panel, with an item in it.
func (a *appServer) addCatalog(ctx context.Context, it *item) error {
	if err := a.catalog.publish(ctx, it); err != nil {
		return fmt.Errorf("publishing %s: %w", it, err)
	}
	var set changeSet
	if err := a.call(ctx, http.MethodPost, "/core/catalogs", map[string]any{"spec": a.catalog.spec("Trial")}, &set); err != nil {
		return fmt.Errorf("adding the catalog: %w", err)
	}
	if a.id = set.made("core.catalog"); a.id == "" {
		return fmt.Errorf("the panel didn't say which catalog it added: %+v", set)
	}
	if err := a.applied(ctx, set, a.every); err != nil {
		return fmt.Errorf("adding the catalog: %w", err)
	}
	return nil
}

// provide makes the resource of a kind that an item's install test names by
// its ID. A database needs a server first.
func (a *appServer) provide(ctx context.Context, kind, id, name string) error {
	server := map[string]any{"name": name, "engine": "mariadb"}
	in := map[string]any{"id": id}
	var path string
	switch kind {
	case "shares.share":
		path, in["spec"] = "/shares/shares", map[string]any{"name": name, "protocols": map[string]bool{"smb": true}}
	case "databases.server":
		path, in["spec"] = "/databases/servers", server
	case "databases.database":
		if err := a.change(ctx, "/databases/servers", map[string]any{"spec": server}, a.every); err != nil {
			return err
		}
		path, in["scope"], in["spec"] = "/databases/databases", a.scope, map[string]any{"name": name}
	case "dns.zone":
		// The templates' tests name their domain, too.
		path, in["scope"], in["spec"] = "/dns/zones", a.scope, map[string]any{"name": "example.com"}
	case "web.site":
		path, in["scope"], in["spec"] = "/web/sites", a.account, map[string]any{"name": name, "stack": "php"}
	case "backups.destination":
		path, in["spec"] = "/backups/destinations", map[string]any{"name": name, "type": "local"}
	case "cluster.server":
		return a.joinOther(ctx, id, name)
	default:
		return errors.New("the harness can't make one")
	}
	return a.change(ctx, path, in, a.every)
}

// makeBackupKey makes the key backups are encrypted with, and returns it. The
// panel shows it once, and keeps it when it is typed back.
func (a *appServer) makeBackupKey(ctx context.Context) (string, error) {
	var shown struct{ Ceremony, Key string }
	if err := a.call(ctx, http.MethodPost, "/backups/key/ceremony", nil, &shown); err != nil {
		return "", err
	}
	return shown.Key, a.change(ctx, "/backups/key/ceremony/"+shown.Ceremony+"/confirm", map[string]string{"key": shown.Key}, a.every)
}

// offer publishes an item and has the panel fetch the catalog again.
func (a *appServer) offer(ctx context.Context, it *item) error {
	if err := a.catalog.publish(ctx, it); err != nil {
		return fmt.Errorf("publishing %s: %w", it, err)
	}
	if err := a.change(ctx, "/core/catalogs/"+a.id+"/actions/sync", struct{}{}, a.every); err != nil {
		return fmt.Errorf("fetching the catalog with %s: %w", it, err)
	}
	return nil
}

// install installs an item with the values of its install test, and returns
// the installation's ID, also when the install failed after making it.
func (a *appServer) install(ctx context.Context, it *item) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, it.limit)
	defer cancel()
	var set changeSet
	in := map[string]any{"catalog": a.id, "item": it.recipe.ID, "scope": a.scope, "inputs": it.recipe.Tests.Inputs, "acceptLicense": true}
	if err := a.call(ctx, http.MethodPost, "/catalog/install", in, &set); err != nil {
		return "", err
	}
	id := set.made("core.installation", "core.server_installation")
	if err := a.applied(ctx, set, a.every); err != nil {
		return id, err
	}
	return id, a.works(ctx, id, it)
}

// upgrade upgrades an installation to the item the catalog has now, with the
// values its install test gives the inputs it adds.
func (a *appServer) upgrade(ctx context.Context, id string, from, to *item) error {
	ctx, cancel := context.WithTimeout(ctx, to.limit)
	defer cancel()
	inputs := map[string]any{}
	for name, v := range to.recipe.Tests.Inputs {
		if !slices.ContainsFunc(from.recipe.Inputs, func(in recipes.Input) bool { return in.Name == name }) {
			inputs[name] = v
		}
	}
	if err := a.change(ctx, "/catalog/installations/"+id+"/upgrade", map[string]any{"inputs": inputs, "acceptLicense": true}, a.every); err != nil {
		return err
	}
	return a.works(ctx, id, to)
}

// works checks that an installation is of an item and stays well: its
// containers run and pass their health checks, none of them stops while the
// server settles, and its own health checks still pass after that. An
// install already ended with those checks, but an app that keeps stopping
// and starting passes them now and then. What an install leaves to be made
// after it, such as a runtime that the server compiles, is waited for.
func (a *appServer) works(ctx context.Context, id string, it *item) error {
	for making := ""; ; {
		var still string
		err := a.settles(ctx)
		if err == nil {
			still, err = a.healthy(ctx, id, it)
		}
		switch {
		case err != nil && ctx.Err() != nil && making != "":
			return fmt.Errorf("it isn't done in %s: %s", it.limit, making)
		case err != nil || still == "":
			return err
		case still != making:
			log.Printf("waiting for %s: %s", it, still)
		}
		making = still
	}
}

// settles waits until the server's containers have run for a while without
// one of them stopping. One that starts again once, as some do when they
// have set themselves up, gets the time to settle again.
func (a *appServer) settles(ctx context.Context) error {
	for tries := 0; ; tries++ {
		before, err := a.running(ctx)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("it ran for less than %s: %w", a.settle, context.Cause(ctx))
		case <-time.After(a.settle):
		}
		after, err := a.running(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(after, func(c container) bool {
			return slices.ContainsFunc(before, func(b container) bool { return b.Name == c.Name && b.State.StartedAt != c.State.StartedAt })
		})
		if i < 0 {
			return nil
		}
		if tries > 0 {
			return fmt.Errorf("the container %s keeps stopping and starting again%s", after[i].name(), a.lastLines(ctx, after[i]))
		}
	}
}

// healthy checks that an installation is of an item and that its health
// checks pass, or says what of it is still being made.
func (a *appServer) healthy(ctx context.Context, id string, it *item) (making string, err error) {
	var inst struct {
		Version, RecipeSHA256, Phase, Message string
		Health                                []struct {
			Type, Target, Message string
			OK, Pending           bool
		}
	}
	kind := "installations"
	if a.scope["level"] == "server" {
		kind = "server-installations"
	}
	if err := a.change(ctx, "/core/"+kind+"/"+id+"/actions/check", struct{}{}, a.every); err != nil {
		return "", fmt.Errorf("checking its health again: %w", err)
	}
	if err := a.call(ctx, http.MethodGet, "/marketplace/installations/"+id, nil, &inst); err != nil {
		return "", err
	}
	if inst.Version != it.recipe.Version || inst.RecipeSHA256 != it.sum {
		return "", fmt.Errorf("the panel has version %s with the recipe %.12s, not %s with %.12s", inst.Version, inst.RecipeSHA256, it.recipe.Version, it.sum)
	}
	for _, h := range inst.Health {
		switch {
		case h.Pending:
			making = h.Message
		case !h.OK:
			return "", fmt.Errorf("its health check of %s %s fails: %s", h.Type, h.Target, h.Message)
		}
	}
	if making == "" && inst.Phase != "ready" {
		return "", fmt.Errorf("it is %s: %s", inst.Phase, inst.Message)
	}
	return making, nil
}

// container is a container as Docker Engine describes it.
type container struct {
	Name    string
	LogPath string
	State   struct {
		Status    string
		ExitCode  int
		StartedAt string
		Health    *struct{ Status string }
	}
}

func (c container) name() string { return strings.TrimPrefix(c.Name, "/") }

// trouble says what keeps a container from running as it should, and nothing
// when it runs and passes its health check, if it has one. One that did its
// work and stopped is fine too, as a job that prepares a stack's database is.
func (c container) trouble() string {
	switch st := c.State; {
	case st.Status == "exited" && st.ExitCode == 0:
		return ""
	case st.Status != "running":
		return fmt.Sprintf("the container %s is %s, with exit code %d", c.name(), st.Status, st.ExitCode)
	case st.Health != nil && st.Health.Status != "healthy" && st.Health.Status != "none":
		return fmt.Sprintf("the container %s runs, but its health check is %s", c.name(), st.Health.Status)
	}
	return ""
}

// askEngine asks Docker Engine for something at its socket, in Python: a
// server has no docker command, and one that Racksail set up no curl.
const askEngine = `import http.client, json, socket, sys

def ask(method, path, body=None):
    engine = http.client.HTTPConnection("localhost")
    engine.sock = socket.socket(socket.AF_UNIX)
    engine.sock.connect(sys.argv[1])
    engine.request(method, path, body and json.dumps(body), {"Content-Type": "application/json"} if body else {})
    answer = engine.getresponse()
    return answer.status, answer.read().decode(errors="replace")
`

// containersScript prints the server's containers as Docker Engine describes
// them, one a line; a server without the engine has none.
const containersScript = `[ -S "$1" ] || exit 0
exec python3 -I - "$1" <<'END'
` + askEngine + `
status, said = ask("GET", "/containers/json?all=1")
if status != 200:
    sys.exit("the engine answered with %d: %s" % (status, said))
for one in json.loads(said):
    # One that was removed since it was listed is gone.
    status, said = ask("GET", "/containers/%s/json" % one["Id"])
    if status == 200:
        print(json.dumps(json.loads(said)))
END
`

// running waits until all the server's containers run as they should, and
// returns them. Once the time for it is up, it says what keeps one of them
// from it.
func (a *appServer) running(ctx context.Context) ([]container, error) {
	var waiting *container
	for {
		all, err := a.containers(ctx)
		switch {
		case err != nil && (ctx.Err() == nil || waiting == nil):
			return nil, err
		case err == nil:
			i := slices.IndexFunc(all, func(c container) bool { return c.trouble() != "" })
			if i < 0 {
				return all, nil
			}
			waiting = &all[i]
		}
		select {
		case <-ctx.Done():
			return nil, errors.New(waiting.trouble() + a.lastLines(ctx, *waiting))
		case <-time.After(a.every):
		}
	}
}

// containers lists the server's containers.
func (a *appServer) containers(ctx context.Context) ([]container, error) {
	out, err := a.ssh.Script(ctx, containersScript, a.engine)
	if err != nil {
		return nil, fmt.Errorf("listing the containers: %w: %s", err, bytes.TrimSpace(out))
	}
	var all []container
	for line := range bytes.Lines(out) {
		var c container
		if err := json.Unmarshal(line, &c); err != nil {
			return nil, fmt.Errorf("listing the containers: %w: %s", err, bytes.TrimSpace(line))
		}
		all = append(all, c)
	}
	return all, nil
}

// lastLines is the end of a container's output, for errors.
func (a *appServer) lastLines(ctx context.Context, c container) string {
	// The wait for the container may have used its time up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	out, err := a.ssh.Run(ctx, "sudo -n tail -n 5 "+c.LogPath)
	if err != nil {
		return ""
	}
	var lines []string
	for line := range bytes.Lines(out) {
		var said struct{ Log string }
		if json.Unmarshal(line, &said) == nil && strings.TrimSpace(said.Log) != "" {
			lines = append(lines, strings.TrimSpace(said.Log))
		}
	}
	return quote(lines)
}

// quote is what a program said, to go after what went wrong with it.
func quote(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return ": " + strings.Join(lines, " / ")
}

// uninstall removes an installation of an item with its data.
func (a *appServer) uninstall(ctx context.Context, id string, it *item) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if it.brings("ai.model") {
		if err := a.turnModelOff(ctx); err != nil {
			return err
		}
	}
	if err := a.change(ctx, "/catalog/installations/"+id+"/uninstall", map[string]bool{"keepData": false}, a.every); err != nil {
		return err
	}
	switch err := a.call(ctx, http.MethodGet, "/marketplace/installations/"+id, nil, nil); {
	case err == nil:
		return errors.New("the panel still lists it")
	case !refused(err, http.StatusNotFound):
		return err
	}
	return nil
}

// turnModelOff turns the local model service off. It answers with the first
// model that is installed, and the panel doesn't delete the one it answers
// with.
func (a *appServer) turnModelOff(ctx context.Context) error {
	var services struct{ Items []struct{ ID string } }
	if err := a.call(ctx, http.MethodGet, "/ai/local-services", nil, &services); err != nil {
		return fmt.Errorf("asking for the local model service: %w", err)
	}
	for _, s := range services.Items {
		if err := a.apply(ctx, http.MethodDelete, "/ai/local-services/"+s.ID, nil, a.every); err != nil {
			return fmt.Errorf("turning the local model service off: %w", err)
		}
	}
	return nil
}

// try tries an item: upgraded from the one before it, when there is one and
// its recipe doesn't leave upgrades to people, and then removed and installed
// anew, as the next person to install it gets it. Each time it is there, a
// database server is used, a site's scheduled jobs are run, and the program a
// module has for its work does some of that. The error is the server's or the
// run's own; what the item fails at is in the verdict.
func (a *appServer) try(ctx context.Context, from, next *item) (verdict, error) {
	v := verdict{Item: next.path(), Version: next.recipe.Version}
	var step string
	doing := func(format string, args ...any) {
		step = fmt.Sprintf(format, args...)
		log.Print(step)
	}
	failed := func(err error) (verdict, error) {
		// A run that was stopped says nothing about the item.
		if ctx.Err() != nil {
			return v, context.Cause(ctx)
		}
		v.Step, v.Reason = step, err.Error()
		return v, nil
	}
	// without notes what the trial does without, since the earlier item
	// doesn't work any more, which the new one may be the remedy for.
	without := func(format string, args ...any) {
		note := fmt.Sprintf(format, args...)
		log.Print(note)
		v.Notes = append(v.Notes, note)
	}
	// An item shows that it works by its health checks, but they don't say
	// much about a server nothing keeps a database on yet, or a backup nobody
	// restores, and nothing about what a site does while nobody looks.
	use := func(it *item, with tool) error {
		var what func(context.Context) error
		switch {
		case with != nil:
			what = func(ctx context.Context) error { return with(ctx, it.recipe.Version) }
		case it.databaseServer():
			what = a.useDatabases
		case it.forAccount():
			what = a.runJobs
		default:
			return nil
		}
		doing("using %s", it)
		ctx, cancel := context.WithTimeout(ctx, it.limit)
		defer cancel()
		return what(ctx)
	}
	with := func(it *item) tool {
		if of := toolOf(it); of != nil {
			return of(a)
		}
		return nil
	}
	var id string
	var err error
	switch {
	case from != nil && a.newer != "":
		// What comes with Racksail gets its new release with Racksail's, and
		// finds there what the one before it made.
		if err := a.offer(ctx, from); err != nil {
			return v, err
		}
		doing("installing %s", from)
		used := with(from)
		if id, err = a.install(ctx, from); err == nil {
			err = use(from, used)
		}
		if ctx.Err() != nil {
			return v, context.Cause(ctx)
		}
		if err != nil {
			without("%s doesn't work, so updating it wasn't tried: %v", from, err)
		}
		doing("updating Racksail")
		if err := a.update(ctx, a.patience); err != nil {
			return v, err
		}
		if err == nil {
			if err := use(next, used); err != nil {
				return failed(fmt.Errorf("with what %s left: %w", from, err))
			}
			limited, cancel := context.WithTimeout(ctx, next.limit)
			err := a.works(limited, id, from)
			cancel()
			if err != nil {
				return failed(err)
			}
		}
	case from != nil && next.recipe.Upgrade.Strategy != "manual":
		if err := a.offer(ctx, from); err != nil {
			return v, err
		}
		doing("installing %s", from)
		if id, err = a.install(ctx, from); err != nil {
			if ctx.Err() != nil {
				return v, context.Cause(ctx)
			}
			without("%s doesn't install, so upgrading it wasn't tried: %v", from, err)
			break
		}
		doing("upgrading %s to %s", from, next)
		if err := a.offer(ctx, next); err != nil {
			return failed(err)
		}
		if err := a.upgrade(ctx, id, from, next); err != nil {
			return failed(err)
		}
		if err := use(next, with(next)); err != nil {
			return failed(err)
		}
	}
	if id != "" {
		doing("uninstalling %s", from.recipe.Name)
		if err := a.uninstall(ctx, id, from); err != nil {
			return failed(err)
		}
	}
	if a.other != nil {
		if err := a.other.update(ctx, a.patience); err != nil {
			return v, fmt.Errorf("the second server: %w", err)
		}
	}
	doing("installing %s", next)
	if err := a.offer(ctx, next); err != nil {
		return failed(err)
	}
	if id, err = a.install(ctx, next); err != nil {
		return failed(err)
	}
	if err := use(next, with(next)); err != nil {
		return failed(err)
	}
	doing("uninstalling %s", next)
	if err := a.uninstall(ctx, id, next); err != nil {
		return failed(err)
	}
	v.Passed = true
	return v, nil
}

// tryApp tries the run's item on the server and writes how it went to the
// logs. Getting the server ready for it must finish within the time the
// server has to boot.
func tryApp(ctx context.Context, c Config, on trialServers, serial, passwordFile, logs string, times trialTimes) error {
	ready, cancel := context.WithTimeout(ctx, c.BootTimeout)
	defer cancel()
	log.Printf("getting the server ready for %s", c.next)
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	p, err := signIn(ready, on.ssh, on.url, password)
	if err != nil {
		return err
	}
	catalog, err := newTrialCatalog(ready, c.Repo, c.Work)
	if err != nil {
		return err
	}
	defer catalog.stop()
	first := c.next
	if c.from != nil {
		first = c.from
	}
	a, err := prepareApp(ready, p, on, catalog, first, serial, times)
	if err != nil {
		return fmt.Errorf("getting the server ready for %s: %w", c.next, err)
	}
	v, err := a.try(ctx, c.from, c.next)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(logs, verdictFile), append(data, '\n'), 0o644); err != nil {
		return err
	}
	if !v.Passed {
		return fmt.Errorf("%s: %s", v.Step, v.Reason)
	}
	log.Printf("%s installs, upgrades and uninstalls as it should", c.next)
	return nil
}
