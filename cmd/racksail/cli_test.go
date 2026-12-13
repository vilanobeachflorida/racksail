package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Every operation of the binary that API tokens may use has a command,
// modules' included, or one that does what people mean by it has it in
// its place, and the ones only people in the panel may use have none.
func TestEveryOperationHasACommand(t *testing.T) {
	root := newRootCommand()
	if root.PersistentPreRunE != nil {
		t.Fatal(root.PersistentPreRunE(root, nil))
	}
	raw, err := api.New(api.Options{Modules: modules.Default(), Services: &modules.Services{}, Documented: true}).OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := cli.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*cli.Operation{}
	for _, op := range doc.Operations {
		byID[op.ID] = op
	}
	for _, op := range doc.Operations {
		words := cli.CommandPath(op)
		cmd, rest, err := root.Find(words)
		found := err == nil && len(rest) == 0 && cmd.Name() == words[len(words)-1]
		calls := op.ID
		if by := cli.ReplacedBy(op.ID); by != "" {
			// What takes the operation's place does the same: it is of the
			// kind and operation, and asks for the permission, it does.
			in := byID[by]
			if in == nil || in.Kind != op.Kind || in.Operation != op.Operation || in.Permission != op.Permission || !slices.Equal(cli.CommandPath(in), words) {
				t.Errorf("%s's command is %v's, which doesn't do what it does", op.ID, by)
			}
			calls = by
		}
		switch {
		case !op.Session && found && cmd.Name() != "whoami" && cmd.Annotations[cli.OperationAnnotation] != calls:
			t.Errorf("racksail %s calls %s, not %s", strings.Join(words, " "), cmd.Annotations[cli.OperationAnnotation], calls)
		case op.Session && found && cmd.Name() != "whoami":
			t.Errorf("%s is only for people in the panel, but racksail %s calls it", op.ID, strings.Join(words, " "))
		case !op.Session && !found:
			t.Errorf("%s has no command: racksail %s", op.ID, strings.Join(words, " "))
		case !op.Session && op.Mutating() && !op.Stream && cmd.Flags().Lookup("dry-run") == nil:
			t.Errorf("racksail %s changes something but has no --dry-run", strings.Join(words, " "))
		case !op.Session && op.FileType != "" && cmd.Flags().Lookup("file") == nil:
			t.Errorf("racksail %s sends a file, as %s, but has no --file", strings.Join(words, " "), op.FileType)
		case !op.Session && !op.DryRun && op.Param("query", "dryRun") != nil && cmd.Flags().Lookup("check") == nil:
			t.Errorf("the panel can check what racksail %s asks without doing it, but it has no --check", strings.Join(words, " "))
		}
	}
}

// racksail module has one command for each thing it does to a module,
// which takes the module's name and does what people mean by it: turning
// a module on turns on the modules it needs, and removing one deletes its
// resources unless they are kept.
func TestModulesHaveACommandEach(t *testing.T) {
	root := newRootCommand()
	if root.PersistentPreRunE != nil {
		t.Fatal(root.PersistentPreRunE(root, nil))
	}
	group, _, err := root.Find([]string{"module"})
	if err != nil || group.Name() != "module" {
		t.Fatalf("racksail module isn't a group: %v", err)
	}
	for name, id := range map[string]string{
		"list": "listModules", "get": "getModule", "turn-on": "turnOnModule", "turn-off": "turnOffModule", "remove": "removeModule",
	} {
		c, _, err := group.Find([]string{name})
		if err != nil || c.Name() != name || c.Annotations[cli.OperationAnnotation] != id {
			t.Errorf("racksail module %s calls %q, not %s (%v)", name, c.Annotations[cli.OperationAnnotation], id, err)
		}
	}
	summaries := map[string]string{}
	for _, c := range group.Commands() {
		if c.Hidden || c.Name() == "help" {
			continue
		}
		if other, ok := summaries[c.Short]; ok {
			t.Errorf("racksail module %s and %s both say %q", other, c.Name(), c.Short)
		}
		summaries[c.Short] = c.Name()
		switch op := c.Annotations[cli.OperationAnnotation]; op {
		case "listCoreModules", "getCoreModule", "turnOnCoreModule", "turnOffCoreModule", "removeCoreModule":
			t.Errorf("racksail module %s calls %s, which knows modules by their resources' IDs alone", c.Name(), op)
		}
	}
}

// A group says what it holds, whichever of its commands made it first:
// a kind's group is named after the kind, as it reads in a sentence.
func TestCommandGroupsSayWhatTheyHold(t *testing.T) {
	root := newRootCommand()
	for name, want := range map[string]string{
		"addon":                    "Manage add-ons",
		"catalog":                  "Manage catalogs",
		"installation":             "Manage installed apps",
		"update-settings":          "Manage update settings",
		"notification-preferences": "Manage notification preferences",
		"inbox":                    "See what needs your attention, and dismiss it",
	} {
		c, _, err := root.Find([]string{name})
		if err != nil || c.Name() != name {
			t.Errorf("racksail %s isn't a command: %v", name, err)
			continue
		}
		if c.Short != want {
			t.Errorf("racksail %s says %q, want %q", name, c.Short, want)
		}
	}
	if c, _, err := root.Find([]string{"inboxes"}); err != nil || c.Name() != "inbox" {
		t.Error("racksail inboxes isn't racksail inbox")
	}
}

// The roles that run Racksail skip building the commands from the API.
func TestRolesSkipTheAPICommands(t *testing.T) {
	has := func(root *cobra.Command, name string) bool {
		c, _, err := root.Find([]string{name})
		return err == nil && c.Name() == name
	}
	if root := newRootCommandFor([]string{"agent", "--sim"}); has(root, "webhook") || !has(root, "agent") {
		t.Error("racksail agent built the API's commands")
	}
	if root := newRootCommandFor([]string{"webhook", "list"}); !has(root, "webhook") {
		t.Error("racksail webhook list has no command")
	}
	if root := newRootCommandFor(nil); !has(root, "account") || !has(root, "login") {
		t.Error("racksail on its own lists no client commands")
	}
	// Every command that runs Racksail is one of the roles.
	root := newRootCommand()
	for _, cmd := range root.Commands() {
		if cmd.GroupID == groupServer && !slices.Contains(roles, cmd.Name()) {
			t.Errorf("racksail %s runs Racksail but isn't in roles", cmd.Name())
		}
	}
	for _, name := range roles {
		if c, _, err := root.Find([]string{name}); err != nil || c.Name() != name || c.GroupID != groupServer {
			t.Errorf("%s is in roles but isn't a command that runs Racksail", name)
		}
	}
}

// Every role is named where the architecture's internals say what the
// binary runs.
func TestTheRolesAreDocumented(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "architecture", "internals.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, binary, ok := strings.Cut(string(doc), "\n## The binary\n")
	if !ok {
		t.Fatal("internals.md has no section on the binary")
	}
	_, run, ok := strings.Cut(binary, "\n- **Run Racksail:**")
	if !ok {
		t.Fatal("internals.md doesn't list the commands that run Racksail")
	}
	run, _, _ = strings.Cut(run, "\n")
	for _, name := range roles {
		if !strings.Contains(run, "`"+name+"`") {
			t.Errorf("internals.md doesn't say what racksail %s does", name)
		}
	}
}

// The commands work against a panel: they sign in, preview and make
// changes, follow the jobs that carry them out and read the results.
func TestCommandsAgainstAPanel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv(cli.ConfigEnv, filepath.Join(dir, "cli.json"))
	for _, env := range []string{cli.ServerEnv, cli.TokenEnv, cli.ProfileEnv} {
		os.Unsetenv(env)
	}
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
	apiServer, err := d.core.apiServer(identity.DevAuthenticator{Service: d.core.identity, User: dev}, true)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(apiServer.Handler())
	defer srv.Close()
	defer apiServer.Close()

	// An API token, made in the panel, signs the command in.
	actor, err := d.core.identity.Actor(ctx, dev, auth.Client{IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := d.core.identity.CreateToken(ctx, actor, identity.TokenInput{Name: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	cmdIn := func(stdin string, args ...string) (string, error) {
		root := newRootCommand()
		var out strings.Builder
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetIn(strings.NewReader(stdin))
		root.SetArgs(args)
		err := root.ExecuteContext(ctx)
		return out.String(), err
	}
	if out, err := cmdIn(token.Token+"\n", "login", "--server", srv.URL, "--token-stdin", "--profile", "dev"); err != nil {
		t.Fatalf("login = %s, %v", out, err)
	}
	out, err := cmdIn("", "whoami")
	if err != nil || !strings.Contains(out, `the API token "laptop"`) {
		t.Fatalf("whoami = %s, %v", out, err)
	}

	out, err = cmdIn("", "account", "open", "--slug", "acme", "--name", "Acme Inc.", "--limits-memory-max", "1G", "--owner-username", "acmeowner", "--dry-run")
	if err != nil || !strings.Contains(out, "This is a preview") || !strings.Contains(out, "racksail-accounts-acme.slice") {
		t.Fatalf("preview = %s, %v", out, err)
	}
	out, err = cmdIn("", "account", "open", "--slug", "acme", "--name", "Acme Inc.", "--limits-memory-max", "1G", "--owner-username", "acmeowner")
	if err != nil || !strings.Contains(out, "Following job") || !strings.Contains(out, "Done") || !strings.Contains(out, "acmeowner") {
		t.Fatalf("open = %s, %v", out, err)
	}
	out, err = cmdIn("", "account", "list", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items []struct {
			ID   string `json:"id"`
			Spec struct {
				Slug   string `json:"slug"`
				Limits struct {
					MemoryMax int64 `json:"memoryMax"`
				} `json:"limits"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &page); err != nil || len(page.Items) != 1 || page.Items[0].Spec.Limits.MemoryMax != 1<<30 || page.Items[0].Status.Phase != "ready" {
		t.Fatalf("accounts = %s, %v", out, err)
	}
	acct := page.Items[0].ID
	out, err = cmdIn("", "account", "update", acct, "--note", "Pays yearly")
	if err != nil || !strings.Contains(out, `+ note: "Pays yearly"`) {
		t.Fatalf("update = %s, %v", out, err)
	}
	out, err = cmdIn("", "account", "get", acct)
	if err != nil || !strings.Contains(out, "spec.note:") || !strings.Contains(out, "acme") {
		t.Errorf("get = %s, %v", out, err)
	}
	out, err = cmdIn("", "user", "list", "--scope", "account:"+acct)
	if err != nil || !strings.Contains(out, "acmeowner") || strings.Contains(out, "developer") {
		t.Errorf("the account's users = %s, %v", out, err)
	}
	out, err = cmdIn("", "audit", "list", "--action", "core.account.create")
	if err != nil || !strings.Contains(out, "laptop") {
		t.Errorf("audit = %s, %v", out, err)
	}
	// A token can't change how anyone signs in, so those operations have no
	// commands at all.
	if _, err := cmdIn("", "me", "tokens", "create"); err == nil {
		t.Error("racksail can make API tokens")
	}
	out, err = cmdIn("", "logout")
	if err != nil || !strings.Contains(out, "Removed the profile dev") {
		t.Errorf("logout = %s, %v", out, err)
	}
}

// standIn stands in for a panel: it answers the routes it's given with
// their JSON, anything else with not found, and keeps the last request to
// each route.
type standIn struct {
	*httptest.Server
	mu  sync.Mutex
	got map[string]standInRequest
}

type standInRequest struct {
	header http.Header
	query  url.Values
	body   []byte
}

func newStandIn(t *testing.T, routes map[string]string) *standIn {
	t.Helper()
	t.Setenv(cli.ConfigEnv, filepath.Join(t.TempDir(), "cli.json"))
	for _, env := range []string{cli.ServerEnv, cli.TokenEnv, cli.ProfileEnv} {
		t.Setenv(env, "")
		os.Unsetenv(env)
	}
	s := &standIn{got: map[string]standInRequest{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		route := r.Method + " " + r.URL.Path
		s.mu.Lock()
		s.got[route] = standInRequest{r.Header.Clone(), r.URL.Query(), raw}
		s.mu.Unlock()
		answer, ok := routes[route]
		if !ok {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"status":404,"code":"core.not_found","detail":"Nothing is here."}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	return s
}

// last is the last request to a route, and forgets it.
func (s *standIn) last(route string) (standInRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.got[route]
	delete(s.got, route)
	return r, ok
}

// run runs a command line against the stand-in.
func (s *standIn) run(stdin string, args ...string) (string, error) {
	root := newRootCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append(args, "--server", s.URL))
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

// preview is a change set previewed, as a stand-in answers a change.
const preview = `{"id":"chg_1","title":"Preview","changes":[],"effects":[],"risk":"low","estimate":{},"state":"planned","dryRun":true,"createdAt":"2026-12-01T10:00:00Z"}`

// A workflow goes out as the file it is, so that > saves it, and comes
// back in from that file; a delivery passed on to one of its webhooks goes
// as it came, with the type and sender it names.
func TestWorkflowsAsFiles(t *testing.T) {
	const workflow = "format: 1\nworkflow:\n  name: Deploy\n  description: |\n    Ships the site.\n    @ the top: {\"not\": \"JSON\"}\n"
	export, _ := json.Marshal(map[string]string{"filename": "deploy.yaml", "yaml": workflow})
	s := newStandIn(t, map[string]string{
		"GET /api/v1/automations/workflows/wf_1/export": string(export),
		"POST /api/v1/automations/import":               preview,
		"POST /api/v1/automations/webhooks/wf_1/trg_1":  `{"run":"run_1"}`,
	})
	out, err := s.run("", "automations", "workflow", "export", "wf_1")
	if err != nil || out != workflow {
		t.Fatalf("export = %q, %v", out, err)
	}
	file := filepath.Join(t.TempDir(), "deploy.yaml")
	if err := os.WriteFile(file, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct{ stdin, set string }{{"", "yaml=" + file}, {workflow, "yaml=-"}} {
		if out, err := s.run(source.stdin, "automations", "workflow", "import", "--scope", "server", "--set-file", source.set, "--dry-run"); err != nil {
			t.Fatalf("import --set-file %s = %s, %v", source.set, out, err)
		}
		var body struct {
			YAML  string         `json:"yaml"`
			Scope map[string]any `json:"scope"`
		}
		r, _ := s.last("POST /api/v1/automations/import")
		if err := json.Unmarshal(r.body, &body); err != nil || body.YAML != workflow || body.Scope["level"] != "server" || r.query.Get("dryRun") != "true" {
			t.Errorf("import --set-file %s sent %s with %v: %v", source.set, r.body, r.query, err)
		}
	}

	delivery := `{"ref":"refs/heads/main"}`
	if out, err := s.run(delivery, "automations", "workflow", "webhook", "wf_1", "trg_1", "--signature", "sig",
		"--file", "-", "--content-type", "application/json", "--user-agent", "GitHub-Hookshot/1"); err != nil {
		t.Fatalf("webhook = %s, %v", out, err)
	}
	r, _ := s.last("POST /api/v1/automations/webhooks/wf_1/trg_1")
	if string(r.body) != delivery || r.header.Get("Content-Type") != "application/json" || r.header.Get("User-Agent") != "GitHub-Hookshot/1" || r.query.Get("signature") != "sig" {
		t.Errorf("delivered %q as %s from %s, with %v", r.body, r.header.Get("Content-Type"), r.header.Get("User-Agent"), r.query)
	}
}

// A module's secret fields stay off the command line too, whether or not
// its forms take them as passwords: a backup destination's S3 secret key
// is read from a file or standard input.
func TestSecretsStayOffTheCommandLine(t *testing.T) {
	const route = "POST /api/v1/backups/destinations"
	s := newStandIn(t, map[string]string{route: preview})
	create := []string{"backups", "destination", "create", "--name", "offsite", "--type", "s3",
		"--s3-bucket", "backups", "--s3-access-key-id", "AKIDEXAMPLE", "--dry-run"}
	_, err := s.run("", append(create, "--s3-secret-access-key", "written-out")...)
	if err == nil || !strings.Contains(err.Error(), "--s3-secret-access-key takes @file") {
		t.Errorf("a secret key on the command line = %v", err)
	}
	if _, sent := s.last(route); sent {
		t.Error("a secret key on the command line was sent")
	}
	file := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(file, []byte("from-a-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--s3-secret-access-key", "@" + file}, {"--s3-secret-access-key", "-"}} {
		if out, err := s.run("from-a-file\n", append(create, args...)...); err != nil {
			t.Fatalf("%v = %s, %v", args, out, err)
		}
		var body struct {
			Secrets map[string]string `json:"secrets"`
		}
		r, _ := s.last(route)
		if err := json.Unmarshal(r.body, &body); err != nil || body.Secrets["s3.secretAccessKey"] != "from-a-file" {
			t.Errorf("%v sent %s: %v", args, r.body, err)
		}
	}
}
