package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var (
	docOnce sync.Once
	docRaw  []byte
	docErr  error
)

// apiDocument is the API document the core's operations make, which the
// commands under test are built from.
func apiDocument() ([]byte, error) {
	docOnce.Do(func() {
		docRaw, docErr = api.New(api.Options{Modules: modules.Default(), Services: &modules.Services{}, Documented: true}).OpenAPI()
	})
	return docRaw, docErr
}

// binaryDocument is the API document of the binary, modules' operations
// included, as spec/openapi.json has it.
func binaryDocument() ([]byte, error) {
	return os.ReadFile(filepath.Join("..", "..", "spec", "openapi.json"))
}

func kindInfo(name string) (*store.KindInfo, bool) {
	k, ok := store.Kinds().Get(name)
	if !ok {
		return nil, false
	}
	return k.Info(), true
}

func ownerInfo(level store.ScopeLevel) (*store.KindInfo, bool) {
	k, ok := store.Kinds().OwnerKind(level)
	if !ok {
		return nil, false
	}
	return k.Info(), true
}

// isolate keeps a test's profiles and environment to itself.
func isolate(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "racksail", "cli.json")
	t.Setenv(ConfigEnv, path)
	for _, env := range []string{ServerEnv, TokenEnv, ProfileEnv} {
		t.Setenv(env, "")
		os.Unsetenv(env)
	}
	return path
}

// run runs the command line and returns what it wrote.
func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	return runWith(t, apiDocument, stdin, args...)
}

// runWith runs the command line with the commands a document makes.
func runWith(t *testing.T, document func() ([]byte, error), stdin string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "racksail", SilenceErrors: true, SilenceUsage: true}
	root.AddGroup(&cobra.Group{ID: "client", Title: "Manage a server:"})
	if err := AddCommands(root, Config{Document: document, Kind: kindInfo, Owner: ownerInfo, Options: &Options{}, Group: "client"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

// panel stands in for a panel: it answers with the handlers a test gives
// and records what it was sent.
type panel struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*sent
	routes   map[string]func(w http.ResponseWriter, r *sent)
}

type sent struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	// Body is a JSON body; Raw is the body as it came, of the length the
	// request said.
	Body   map[string]any
	Raw    []byte
	Length int64
	ctx    context.Context
}

func newPanel(t *testing.T) *panel {
	p := &panel{routes: map[string]func(http.ResponseWriter, *sent){}}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := &sent{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone(), Length: r.ContentLength, ctx: r.Context()}
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			s.Raw = raw
			if r.Header.Get("Content-Type") == "application/json" {
				dec := json.NewDecoder(bytes.NewReader(raw))
				dec.UseNumber()
				if err := dec.Decode(&s.Body); err != nil {
					t.Errorf("%s %s sent %s: %v", r.Method, r.URL.Path, raw, err)
				}
			}
		}
		p.mu.Lock()
		p.requests = append(p.requests, s)
		handle := p.routes[r.Method+" "+r.URL.Path]
		p.mu.Unlock()
		if handle == nil {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, `{"status":404,"code":"core.not_found","detail":"Nothing is at %s."}`, r.URL.Path)
			return
		}
		handle(w, s)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *panel) on(route string, handle func(w http.ResponseWriter, r *sent)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.routes[route] = handle
}

// json answers with a JSON document.
func (p *panel) json(route string, status int, body string) {
	p.on(route, func(w http.ResponseWriter, _ *sent) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
}

func (p *panel) last(method, path string) *sent {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.requests) - 1; i >= 0; i-- {
		if r := p.requests[i]; r.Method == method && r.Path == path {
			return r
		}
	}
	return nil
}

func jsonOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

const changeSetJSON = `{"id":"chg_1","title":"Create webhook","changes":[{"op":"create","kind":"core.webhook","id":"whk_1",
	"scope":{"level":"server"},"diff":[{"path":"url","op":"add","after":"https://hooks.example.com/x"},{"path":"secret","op":"add","sensitive":true}],
	"source":{"type":"request"}}],"effects":[{"type":"package","action":"install","target":"curl","downloadBytes":2048}],
	"risk":"medium","estimate":{"downloadBytes":2048,"diskBytes":0,"memoryBytes":0},"state":"%s","dryRun":%t,"job":"%s","createdAt":"2026-10-15T10:00:00Z"}`

// Flags fill the request body as the kind's schema says: the spec's fields
// by their own names, labels as key=value, secret fields in secrets, and
// --set for anything else.
func TestCreateFromFlags(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/core/webhooks", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("s3cr3t\n"), 0o600)
	out, err := run(t, "", "webhook", "create", "--server", p.URL,
		"--url", "https://hooks.example.com/x", "--events", "web.site.*,*.failed", "--events", "core.*",
		"--min-severity", "warning", "--owner", "acct_123", "--labels", "team=ops", "--labels", "env=prod",
		"--secret", "@"+secret, "--on-server", "srv_1", "--set", "spec.description=from --set", "--dry-run")
	if err != nil {
		t.Fatal(err, out)
	}
	r := p.last("POST", "/api/v1/core/webhooks")
	if r.Query.Get("dryRun") != "true" {
		t.Errorf("query = %v", r.Query)
	}
	want := `{"labels":{"env":"prod","team":"ops"},"secrets":{"secret":"s3cr3t"},"server":"srv_1","spec":{"description":"from --set",` +
		`"events":["web.site.*","*.failed","core.*"],"minSeverity":"warning","owner":{"id":"acct_123","level":"account"},"url":"https://hooks.example.com/x"}}`
	if got := jsonOf(r.Body); got != want {
		t.Errorf("body =\n%s\nwant\n%s", got, want)
	}
	for _, s := range []string{"Create webhook (medium risk)", "create core.webhook whk_1", `+ url: "https://hooks.example.com/x"`,
		"+ secret: (secret)", "install package curl, downloading 2 KiB", "This is a preview: nothing was changed."} {
		if !strings.Contains(out, s) {
			t.Errorf("preview lacks %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "s3cr3t") {
		t.Error("the preview shows the secret")
	}
}

// An update starts from what the panel has, with its revision, so flags
// change only what they name.
func TestUpdateStartsFromTheCurrentSettings(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("GET /api/v1/core/webhooks/whk_1", http.StatusOK, `{"id":"whk_1","kind":"core.webhook","scope":{"level":"server"},"revision":7,
		"labels":{"team":"ops"},"spec":{"url":"https://a.example","events":["*"],"description":"old"},"status":{"phase":"ready"}}`)
	p.json("PUT /api/v1/core/webhooks/whk_1", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	if out, err := run(t, "", "webhook", "update", "whk_1", "--server", p.URL, "--description", "new", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	got := jsonOf(p.last("PUT", "/api/v1/core/webhooks/whk_1").Body)
	want := `{"labels":{"team":"ops"},"revision":7,"spec":{"description":"new","events":["*"],"url":"https://a.example"}}`
	if got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	// --replace sends only what's given.
	if out, err := run(t, "", "webhook", "update", "whk_1", "--server", p.URL, "--replace", "--url", "https://b.example", "--events", "*", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("PUT", "/api/v1/core/webhooks/whk_1").Body); got != `{"spec":{"events":["*"],"url":"https://b.example"}}` {
		t.Errorf("replace body = %s", got)
	}

	// A user is changed the same way, from the revision it was read at.
	p.json("GET /api/v1/core/users/user_1", http.StatusOK, `{"id":"user_1","kind":"core.user","scope":{"level":"server"},"revision":4,
		"spec":{"username":"ada","name":"Ada","grants":[{"role":"admin","scope":{"level":"server"}}]},"status":{"phase":"ready","passwordSet":true}}`)
	p.json("PUT /api/v1/core/users/user_1", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	if out, err := run(t, "", "user", "update", "user_1", "--server", p.URL, "--name", "Ada Lovelace", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("PUT", "/api/v1/core/users/user_1").Body); got != `{"revision":4,"spec":{"grants":[{"role":"admin","scope":{"level":"server"}}],"name":"Ada Lovelace","username":"ada"}}` {
		t.Errorf("user body = %s", got)
	}
}

// Saving a file names the file in its body, where reading one names it in
// the query, so the GET at the same path alone reads the account's folder:
// the command sends what it's given without reading anything first, and
// its help gives the path.
func TestSavingAFileSendsWhatItsGiven(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	const content = "/api/v1/files/accounts/acct_1/content"
	p.on("GET "+content, func(w http.ResponseWriter, _ *sent) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"status":422,"code":"files.not_file","detail":"The account's folder isn't a file."}`)
	})
	p.json("PUT "+content, http.StatusOK, `{"name":"index.php","path":"www/index.php","type":"file","size":5,"mode":420,
		"modTime":"2026-12-07T10:00:00Z","readable":true,"writable":true}`)
	save := []string{"account", "save-file", "acct_1", "--server", p.URL, "--path", "www/index.php", "--content", "hello"}
	if out, err := runWith(t, binaryDocument, "", save...); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("PUT", content).Body); got != `{"content":"hello","path":"www/index.php"}` {
		t.Errorf("body = %s", got)
	}
	expect := strings.Repeat("0f", 32)
	if out, err := runWith(t, binaryDocument, "", append(save, "--create", "--expect", expect, "--check")...); err != nil {
		t.Fatal(err, out)
	}
	r := p.last("PUT", content)
	if got := jsonOf(r.Body); got != `{"content":"hello","create":true,"expect":"`+expect+`","path":"www/index.php"}` || r.Query.Get("dryRun") != "true" {
		t.Errorf("checked %s with %v", got, r.Query)
	}
	before := len(p.requests)
	out, err := runWith(t, binaryDocument, "", append(save, "--dry-run")...)
	if err != nil || !strings.Contains(out, "This would send PUT "+p.URL+content+" with this body") || !strings.Contains(out, `"path": "www/index.php"`) {
		t.Errorf("dry run = %s, %v", out, err)
	}
	if len(p.requests) != before {
		t.Errorf("--dry-run sent %d requests", len(p.requests)-before)
	}
	if p.last("GET", content) != nil {
		t.Error("the command read the account's folder before saving")
	}
	help, _ := runWith(t, binaryDocument, "", "account", "save-file", "--help")
	if !strings.Contains(help, "racksail account save-file ACCOUNT --content CONTENT --path PATH\n") || strings.Contains(help, "--replace") || strings.Contains(help, "current settings") {
		t.Errorf("save-file's help:\n%s", help)
	}
}

// An account belongs to itself, so the scope of a new one is its own ID:
// the command gives it the one the request names, or a new one, when the
// request names no scope, as the panel's forms do, and its help needs none.
func TestNewAccountsBelongToThemselves(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/core/accounts", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	create := []string{"account", "create", "--server", p.URL, "--name", "Acme Inc.", "--slug", "acme", "--dry-run"}
	send := func(args []string, stdin string) map[string]any {
		t.Helper()
		if out, err := run(t, stdin, args...); err != nil {
			t.Fatal(err, out)
		}
		return p.last("POST", "/api/v1/core/accounts").Body
	}
	made := map[string]bool{}
	for range 2 {
		body := send(create, "")
		id, _ := body["id"].(string)
		if !store.ID(id).Valid() || store.ID(id).Prefix() != "acct" || jsonOf(body["scope"]) != `{"id":"`+id+`","level":"account"}` {
			t.Errorf("body = %s", jsonOf(body))
		}
		made[id] = true
	}
	if len(made) != 2 {
		t.Errorf("two accounts were given one ID: %v", made)
	}
	const chosen = "acct_01m98s0000a0b1c2d3e4f5g6h7"
	want := `{"id":"` + chosen + `","scope":{"id":"` + chosen + `","level":"account"},"spec":{"name":"Acme Inc.","slug":"acme"}}`
	if got := jsonOf(send(append(create, "--id", chosen), "")); got != want {
		t.Errorf("with --id, body = %s, want %s", got, want)
	}
	file := `{"id":"` + chosen + `","spec":{"name":"Acme Inc.","slug":"acme"}}`
	if got := jsonOf(send([]string{"account", "create", "--server", p.URL, "-f", "-", "--dry-run"}, file)); got != want {
		t.Errorf("from a file, body = %s, want %s", got, want)
	}
	// A scope the request names is the panel's to check.
	if got := jsonOf(send(append(create, "--scope", "acct_other"), "")); got != `{"scope":{"id":"acct_other","level":"account"},"spec":{"name":"Acme Inc.","slug":"acme"}}` {
		t.Errorf("with --scope, body = %s", got)
	}
	// What belongs to an account is the account's, not its own.
	p.json("POST /api/v1/core/account-policies", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	if out, err := run(t, "", "account-policy", "create", "--server", p.URL, "--name", "No PHP 7", "--type", "validate", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if body := p.last("POST", "/api/v1/core/account-policies").Body; body["scope"] != nil || body["id"] != nil {
		t.Errorf("a policy was given an owner: %s", jsonOf(body))
	}
	help, _ := run(t, "", "account", "create", "--help")
	for _, s := range []string{"racksail account create --name 'Acme Inc.' --slug acme\n", "It belongs to itself: without --scope", "its own ID when left out)"} {
		if !strings.Contains(help, s) {
			t.Errorf("help lacks %q:\n%s", s, help)
		}
	}
	if help, _ := run(t, "", "account-policy", "create", "--help"); !strings.Contains(help, "--scope acct_ID") || strings.Contains(help, "belongs to itself") {
		t.Errorf("account-policy create's help:\n%s", help)
	}
}

// Examples name what a new resource belongs to at the level its kind's
// resources belong to, and leave it out for a kind whose resources own
// themselves, as a reseller belongs to itself.
func TestExamplesNameOwnersTheKindTakes(t *testing.T) {
	reseller := &store.KindInfo{Name: "hosting.reseller", Prefix: "rsl", Scope: store.ScopeReseller, Title: "Reseller", Plural: "resellers"}
	root := &cobra.Command{Use: "racksail"}
	err := AddCommands(root, Config{
		Document: binaryDocument,
		Kind: func(name string) (*store.KindInfo, bool) {
			if name == reseller.Name {
				return reseller, true
			}
			return kindInfo(name)
		},
		Owner: func(level store.ScopeLevel) (*store.KindInfo, bool) {
			if level == store.ScopeReseller {
				return reseller, true
			}
			return ownerInfo(level)
		},
		Options: &Options{},
	})
	if err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]string{
		"reseller-policy create":  "racksail reseller-policy create --name NAME --type validate --scope reseller:rsl_ID",
		"account-policy create":   "racksail account-policy create --name NAME --type validate --scope acct_ID",
		"hosting reseller create": "racksail hosting reseller create --name 'Brightweb Hosting'",
		"account create":          "racksail account create --name 'Acme Inc.' --slug acme",
	} {
		cmd, _, err := root.Find(strings.Fields(command))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(cmd.Example); got != want {
			t.Errorf("racksail %s's example = %q, want %q", command, got, want)
		}
	}
}

// A body can come from a YAML file, which flags change further.
func TestBodyFromAFile(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/core/webhooks", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	file := filepath.Join(t.TempDir(), "hook.yaml")
	os.WriteFile(file, []byte("spec:\n  url: https://file.example\n  events: ['*']\nlabels:\n  from: file\n"), 0o600)
	if out, err := run(t, "", "webhook", "create", "--server", p.URL, "-f", file, "--description", "flag", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("POST", "/api/v1/core/webhooks").Body); got != `{"labels":{"from":"file"},"spec":{"description":"flag","events":["*"],"url":"https://file.example"}}` {
		t.Errorf("body = %s", got)
	}
	if out, err := run(t, `{"spec":{"url":"https://stdin.example","events":["*"]}}`, "webhook", "create", "--server", p.URL, "-f", "-", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("POST", "/api/v1/core/webhooks").Body); got != `{"spec":{"events":["*"],"url":"https://stdin.example"}}` {
		t.Errorf("stdin body = %s", got)
	}
}

// Sizes, owners and grants read the way people write them, and bad values
// are refused before anything is sent.
func TestValuesPeopleWrite(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/core/accounts/open", http.StatusOK, `{"changeSet":`+fmt.Sprintf(changeSetJSON, "planned", true, "")+`}`)
	if out, err := run(t, "", "account", "open", "--server", p.URL, "--slug", "acme", "--name", "Acme", "--limits-memory-max", "2G",
		"--limits-memory-high", "1.5GB", "--limits-cpu", "150", "--owner-username", "ada", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	got := jsonOf(p.last("POST", "/api/v1/core/accounts/open").Body)
	if want := `{"limits":{"cpu":150,"memoryHigh":1500000000,"memoryMax":2147483648},"name":"Acme","owner":{"username":"ada"},"slug":"acme"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	for _, args := range [][]string{
		{"account", "open", "--limits-cpu", "lots"},
		{"account", "open", "--limits-memory-max", "two gigs"},
		{"webhook", "create", "--min-severity", "loud"},
		{"webhook", "create", "--owner", "someone"},
		{"webhook", "create", "--disabled=maybe"},
	} {
		before := len(p.requests)
		if _, err := run(t, "", append(args, "--server", p.URL)...); err == nil {
			t.Errorf("%v was taken", args)
		}
		if len(p.requests) != before {
			t.Errorf("%v sent a request", args)
		}
	}
}

// Operations the panel can't preview show the request they'd send, with
// secrets hidden, and send nothing.
func TestDryRunWithoutAPreview(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	out, err := run(t, "a new password\n", "user", "password", "user_1", "--server", p.URL, "--password", "-", "--must-change", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 0 {
		t.Errorf("sent %+v", p.requests)
	}
	for _, s := range []string{"This would send PUT " + p.URL + "/api/v1/core/users/user_1/password", `"password": "(hidden)"`, `"mustChange": true`} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "a new password") {
		t.Errorf("the password shows:\n%s", out)
	}
	if hidden := hideSecrets(map[string]any{"secrets": map[string]any{"a": "b"}, "spec": map[string]any{"password": "pw", "name": "x"}}, ""); jsonOf(hidden) !=
		`{"secrets":{"a":"(hidden)"},"spec":{"name":"x","password":"(hidden)"}}` {
		t.Errorf("hidden = %s", jsonOf(hidden))
	}
}

// Problems name the flag that set the field they're about.
func TestProblemsNameFlags(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.on("POST /api/v1/core/webhooks", func(w http.ResponseWriter, _ *sent) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"status":422,"code":"core.invalid","detail":"Some values aren't valid.","errors":[
			{"location":"body.spec.url","code":"core.bad_value","message":"use https"},{"location":"body.spec.unknown","code":"core.bad_value","message":"no such field"}]}`)
	})
	_, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "http://x", "--events", "*")
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	for _, s := range []string{"Some values aren't valid. (core.invalid)", "--url: use https", "spec.unknown: no such field"} {
		if !strings.Contains(msg, s) {
			t.Errorf("error lacks %q: %s", s, msg)
		}
	}
	p.json("GET /api/v1/core/webhooks", http.StatusOK, `{}`)
	p.on("GET /api/v1/core/webhooks", func(w http.ResponseWriter, _ *sent) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"status":401,"code":"core.unauthenticated","detail":"Sign in to continue."}`)
	})
	if _, err := run(t, "", "webhook", "list", "--server", p.URL); err == nil || !strings.Contains(err.Error(), "racksail login") {
		t.Errorf("unauthenticated = %v", err)
	}
}

// A request can expect an answer of 400 or more, as the health check's 503
// with its report, and read it rather than get a problem.
func TestAnswersAStatusExpects(t *testing.T) {
	p := newPanel(t)
	p.json("GET /api/v1/health", http.StatusServiceUnavailable, `{"status":"degraded","checks":[]}`)
	c, err := NewClient(p.URL, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	resp, err := c.Do(ctx, Request{Method: http.MethodGet, Path: "/api/v1/health", Answers: []int{http.StatusServiceUnavailable}})
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected = %v, %v", resp, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"degraded"`) {
		t.Errorf("body = %s", body)
	}
	var problem *Problem
	if _, err := c.Do(ctx, Request{Method: http.MethodGet, Path: "/api/v1/health"}); !errors.As(err, &problem) || problem.Status != http.StatusServiceUnavailable {
		t.Errorf("unexpected = %v", err)
	}
}

// Applying a change follows its job: its log as it comes, and how it
// ended.
func TestFollowingTheJob(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/core/webhooks", http.StatusAccepted, fmt.Sprintf(changeSetJSON, "applying", false, "job_1"))
	attempts := 0
	p.on("GET /api/v1/jobs/job_1/stream", func(w http.ResponseWriter, r *sent) {
		w.Header().Set("Content-Type", "text/event-stream")
		attempts++
		if attempts == 1 {
			// The stream drops after the first line, as when the panel
			// restarts; the command picks it up after that line.
			io.WriteString(w, "event: job\ndata: {\"id\":\"job_1\",\"title\":\"Create webhook\",\"state\":\"running\",\"progress\":{\"done\":0,\"total\":2}}\n\n")
			io.WriteString(w, "id: 1\nevent: log\ndata: {\"seq\":1,\"time\":\"2026-10-15T10:00:00Z\",\"level\":\"INFO\",\"message\":\"Install curl\",\"attrs\":{\"step\":1}}\n\n")
			return
		}
		if r.Header.Get("Last-Event-ID") != "1" {
			t.Errorf("resumed after %q", r.Header.Get("Last-Event-ID"))
		}
		io.WriteString(w, ": keep-alive\n\n")
		io.WriteString(w, "id: 2\nevent: log\ndata: {\"seq\":2,\"time\":\"2026-10-15T10:00:01Z\",\"level\":\"INFO\",\"message\":\"Write the unit\"}\n\n")
		io.WriteString(w, "event: job\ndata: {\"id\":\"job_1\",\"title\":\"Create webhook\",\"state\":\"succeeded\",\"progress\":{\"done\":2,\"total\":2},"+
			"\"startedAt\":\"2026-10-15T10:00:00Z\",\"finishedAt\":\"2026-10-15T10:00:02Z\"}\n\n")
	})
	out, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, s := range []string{"Following job job_1", "INFO  Install curl step=1", "INFO  Write the unit", "Done in 2s."} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
	if strings.Count(out, "Install curl") != 1 {
		t.Errorf("a line came twice:\n%s", out)
	}

	// A job that fails fails the command, with its reason.
	p.on("GET /api/v1/jobs/job_1/stream", func(w http.ResponseWriter, r *sent) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: job\ndata: {\"id\":\"job_1\",\"title\":\"Create webhook\",\"state\":\"failed\",\"error\":{\"code\":\"agent.failed\",\"message\":\"the disk is full\"}}\n\n")
	})
	if _, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*"); err == nil ||
		err.Error() != "Create webhook failed: the disk is full (agent.failed)" {
		t.Errorf("failed job = %v", err)
	}
	// --detach doesn't wait, and JSON output is the change set itself.
	before := attempts
	out, err = run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*", "--detach", "-o", "json")
	if err != nil || attempts != before {
		t.Fatalf("detach = %v, %d streams", err, attempts-before)
	}
	var cs map[string]any
	if err := json.Unmarshal([]byte(out), &cs); err != nil || cs["job"] != "job_1" {
		t.Errorf("json = %s, %v", out, err)
	}
}

// A long job's stream drops now and then over its life, as when the panel
// restarts. As long as the command gets through again, it keeps following,
// however many times that adds up to; a panel it can't get through to a
// few times in a row is given up on.
func TestFollowingALongJob(t *testing.T) {
	isolate(t)
	defer func(wait time.Duration) { reconnectWait = wait }(reconnectWait)
	reconnectWait = time.Millisecond
	p := newPanel(t)
	p.json("POST /api/v1/core/webhooks", http.StatusAccepted, fmt.Sprintf(changeSetJSON, "applying", false, "job_1"))
	drops := int32(3 * reconnects)
	// The panel's handlers run on its own goroutines, apart from the test's.
	var streams atomic.Int32
	p.on("GET /api/v1/jobs/job_1/stream", func(w http.ResponseWriter, r *sent) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n := streams.Add(1); n <= drops {
			fmt.Fprintf(w, "id: %d\nevent: log\ndata: {\"seq\":%d,\"time\":\"2026-10-15T10:00:00Z\",\"level\":\"INFO\",\"message\":\"Step %d\"}\n\n", n, n, n)
			return
		}
		io.WriteString(w, "event: job\ndata: {\"id\":\"job_1\",\"title\":\"Create webhook\",\"state\":\"succeeded\"}\n\n")
	})
	out, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*")
	if err != nil {
		t.Fatalf("after %d drops: %v\n%s", drops, err, out)
	}
	if !strings.Contains(out, fmt.Sprintf("Step %d", drops)) || !strings.Contains(out, "Done.") {
		t.Errorf("output =\n%s", out)
	}

	// The connection ends before any answer, every time. Go's transport
	// may try a request again on its own, so the panel sees at least as
	// many tries as the command makes.
	streams.Store(0)
	p.on("GET /api/v1/jobs/job_1/stream", func(w http.ResponseWriter, r *sent) {
		streams.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	})
	_, err = run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*")
	if tries := streams.Load(); err == nil || !strings.Contains(err.Error(), "lost track of job job_1") || tries <= reconnects {
		t.Errorf("a panel out of reach = %v after %d tries", err, tries)
	}
}

// A body that is a file, such as a theme's package, is sent as it is, from
// the file --file names or from standard input; --check has the panel
// check it without keeping it, and --dry-run says what would be sent.
func TestBodiesThatAreFiles(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/themes/packages", http.StatusOK, `{"theme":{"name":"Acme"},"files":{"logo.svg":"sha256:ab"}}`)
	archive := filepath.Join(t.TempDir(), "acme.zip")
	content := "PK\x03\x04\x00\xffnot text"
	os.WriteFile(archive, []byte(content), 0o600)
	if out, err := run(t, "", "panel-theme", "upload", "--server", p.URL, "--file", archive); err != nil {
		t.Fatal(err, out)
	}
	r := p.last("POST", "/api/v1/themes/packages")
	if string(r.Raw) != content || r.Header.Get("Content-Type") != "application/zip" || r.Length != int64(len(content)) || r.Query.Has("dryRun") {
		t.Errorf("sent %q as %s, %d bytes, query %v", r.Raw, r.Header.Get("Content-Type"), r.Length, r.Query)
	}
	if out, err := run(t, "from standard input", "panel-theme", "upload", "--server", p.URL, "-f", "-", "--check"); err != nil {
		t.Fatal(err, out)
	}
	if r := p.last("POST", "/api/v1/themes/packages"); string(r.Raw) != "from standard input" || r.Query.Get("dryRun") != "true" {
		t.Errorf("checked %q with query %v", r.Raw, r.Query)
	}

	before := len(p.requests)
	if _, err := run(t, "", "panel-theme", "upload", "--server", p.URL); err == nil || !strings.Contains(err.Error(), "--file") {
		t.Errorf("without a file = %v", err)
	}
	if _, err := run(t, "", "panel-theme", "upload", "--server", p.URL, "--file", t.TempDir()); err == nil || !strings.Contains(err.Error(), "is a folder") {
		t.Errorf("a folder = %v", err)
	}
	out, err := run(t, "", "panel-theme", "upload", "--server", p.URL, "--file", archive, "--dry-run")
	if err != nil || !strings.Contains(out, "This would send POST "+p.URL+"/api/v1/themes/packages with "+archive+" as its body (application/zip, 14 B), and nothing was sent.") {
		t.Errorf("dry run = %s, %v", out, err)
	}
	if len(p.requests) != before {
		t.Errorf("sent %d requests without a file or with --dry-run", len(p.requests)-before)
	}
	help, _ := run(t, "", "panel-theme", "upload", "--help")
	for _, s := range []string{"--file", "application/zip", "--check", "--file - reads standard input"} {
		if !strings.Contains(help, s) {
			t.Errorf("help lacks %q:\n%s", s, help)
		}
	}
}

// A request keeps the type and sender its own header flags name, which
// the command's own only stand in for.
func TestRequestsSayWhatSentThem(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	c := &Client{Server: srv.URL, http: srv.Client()}
	for _, tc := range []struct {
		header             http.Header
		wantType, wantFrom string
	}{
		{nil, "application/octet-stream", UserAgent},
		{http.Header{"Content-Type": {"application/json"}, "User-Agent": {"GitHub-Hookshot/1"}}, "application/json", "GitHub-Hookshot/1"},
	} {
		resp, err := c.Do(context.Background(), Request{Method: http.MethodPost, Path: "/x", Header: tc.header, File: strings.NewReader(`{"ref":"main"}`), FileType: "application/octet-stream"})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got.Get("Content-Type") != tc.wantType || got.Get("User-Agent") != tc.wantFrom {
			t.Errorf("with %v: sent as %s from %s", tc.header, got.Get("Content-Type"), got.Get("User-Agent"))
		}
	}
}

// --check asks the panel about a request without doing it, so there is
// nothing to follow, even when the answer is a job that's running.
func TestCheckingARequest(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/jobs/job_1/cancel", http.StatusOK, `{"id":"job_1","type":"backup","title":"Back up acme","state":"running"}`)
	out, err := run(t, "", "job", "cancel", "job_1", "--server", p.URL, "--check")
	if err != nil {
		t.Fatal(err, out)
	}
	if r := p.last("POST", "/api/v1/jobs/job_1/cancel"); r == nil || r.Query.Get("dryRun") != "true" {
		t.Errorf("check = %+v", r)
	}
	if p.last("GET", "/api/v1/jobs/job_1/stream") != nil {
		t.Error("the command followed the job it only checked")
	}
	// Commands that answer dryRun with a preview take --dry-run for it.
	if help, _ := run(t, "", "webhook", "create", "--help"); strings.Contains(help, "--check") || !strings.Contains(help, "show the change set without applying it") {
		t.Errorf("webhook create's help:\n%s", help)
	}
	// Elsewhere --dry-run only says what would be sent, and its help
	// promises no change set.
	if help, _ := run(t, "", "job", "cancel", "--help"); !strings.Contains(help, "show the request it would send, without sending it") || strings.Contains(help, "change set without") {
		t.Errorf("job cancel's help:\n%s", help)
	}
}

// --set-file sets a field to what a file holds, as it is, such as the YAML
// of a workflow exported before.
func TestFieldsFromFiles(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/core/webhooks", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	file := filepath.Join(t.TempDir(), "description.md")
	os.WriteFile(file, []byte("Line one\n@ line two: {\"not\": \"JSON\"}\n"), 0o600)
	if out, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*",
		"--set-file", "spec.description="+file, "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	spec, _ := p.last("POST", "/api/v1/core/webhooks").Body["spec"].(map[string]any)
	if spec["description"] != "Line one\n@ line two: {\"not\": \"JSON\"}\n" {
		t.Errorf("description = %q", spec["description"])
	}
	if out, err := run(t, "from standard input", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*",
		"--set-file", "spec.description=-", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if spec, _ := p.last("POST", "/api/v1/core/webhooks").Body["spec"].(map[string]any); spec["description"] != "from standard input" {
		t.Errorf("from standard input = %q", spec["description"])
	}
	binary := filepath.Join(t.TempDir(), "logo.png")
	os.WriteFile(binary, []byte{0x89, 'P', 'N', 'G', 0xff, 0xfe}, 0o600)
	for _, set := range []string{"spec.description=" + binary, "spec.description", "=" + file, "spec.description=" + filepath.Join(t.TempDir(), "missing")} {
		before := len(p.requests)
		if _, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*", "--set-file", set); err == nil {
			t.Errorf("--set-file %s was taken", set)
		}
		if len(p.requests) != before {
			t.Errorf("--set-file %s sent a request", set)
		}
	}
}

// What an action returns is shown once it's applied.
func TestActionOutput(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/core/webhooks/whk_1/actions/test", http.StatusAccepted, `{"id":"chg_2","title":"Send a test event to a webhook","risk":"low","state":"applied",
		"changes":[{"op":"action","action":"test","kind":"core.webhook","id":"whk_1","source":{"type":"request"},"output":{"id":"dlv_1","state":"delivered","attemptCount":1}}],
		"effects":[],"estimate":{}}`)
	out, err := run(t, "", "webhook", "test", "whk_1", "--server", p.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"test core.webhook whk_1", "test returned:", "state:", "delivered"} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
}

// --all reads every page into one list.
func TestEveryPage(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.on("GET /api/v1/jobs", func(w http.ResponseWriter, r *sent) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Query.Get("cursor") {
		case "":
			io.WriteString(w, `{"jobs":[{"id":"job_1","title":"One","state":"succeeded"}],"next":"c2"}`)
		case "c2":
			io.WriteString(w, `{"jobs":[{"id":"job_2","title":"Two","state":"failed"}],"next":"c3"}`)
		default:
			io.WriteString(w, `{"jobs":[{"id":"job_3","title":"Three","state":"running"}],"next":""}`)
		}
	})
	out, err := run(t, "", "job", "list", "--server", p.URL, "--all", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Jobs []struct{ ID string } `json:"jobs"`
		Next string                `json:"next"`
	}
	if err := json.Unmarshal([]byte(out), &page); err != nil || len(page.Jobs) != 3 || page.Next != "" || page.Jobs[2].ID != "job_3" {
		t.Errorf("all = %s, %v", out, err)
	}
	out, err = run(t, "", "job", "list", "--server", p.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "job_1") || strings.Contains(out, "job_2") || !strings.Contains(out, "--cursor c2") {
		t.Errorf("first page = %s", out)
	}
	// An export is one download, not pages.
	if _, err := run(t, "", "audit", "export", "--server", p.URL, "--all"); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("an export took --all: %v", err)
	}
}

// Tables put the most telling columns first; YAML and JSON keep the
// panel's order.
// The list of modules names each by the id the module commands take, and
// says what it needs and costs, as the modules page does, rather than the
// fields a list of anything else would show.
func TestModuleList(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("GET /api/v1/modules", http.StatusOK, `{"modules":[
		{"manifest":{"id":"ai","name":"Assistant","cost":{"idleMemoryMB":0,"activeMemoryMB":1536,"diskMB":4096}},"resource":"mod_1",
			"enabled":false,"state":"off","usage":{"resources":0},"needs":["containers"],"arch":"arm64"},
		{"manifest":{"id":"mail","name":"Mail","cost":{"idleMemoryMB":64,"activeMemoryMB":512,"diskMB":300}},"resource":"mod_2",
			"enabled":true,"state":"active","usage":{"resources":12,"kinds":{"mail.mailbox":12}},"suspends":true,"arch":"arm64"}]}`)
	out, err := runWith(t, binaryDocument, "", "module", "list", "--server", p.URL)
	if err != nil {
		t.Fatal(err)
	}
	fields := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || fields(lines[0]) != "ID NAME STATE NEEDS IDLE MEMORY ACTIVE MEMORY DISK RESOURCES" {
		t.Fatalf("table =\n%s", out)
	}
	for i, want := range []string{"ai Assistant off containers 0 B 1.5 GiB 4 GiB 0", "mail Mail active 64 MiB 512 MiB 300 MiB 12"} {
		if got := fields(lines[i+1]); got != want {
			t.Errorf("row %d = %q, want %q", i+1, got, want)
		}
	}

	// What the list names a module is what its commands take.
	p.json("GET /api/v1/modules/ai", http.StatusOK, `{"manifest":{"id":"ai","name":"Assistant"},"enabled":false,"state":"off","usage":{"resources":0}}`)
	if out, err := runWith(t, binaryDocument, "", "module", "get", strings.Fields(lines[1])[0], "--server", p.URL); err != nil || !strings.Contains(out, "Assistant") {
		t.Errorf("getting the module listed = %q, %v", out, err)
	}
}

// The columns an operation's list is given are fields of the items it
// answers, so renaming either can't leave the list showing nothing.
func TestOperationColumnsAreAnswered(t *testing.T) {
	raw, err := binaryDocument()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for id, cols := range operationColumns {
		i := slices.IndexFunc(doc.Operations, func(op *Operation) bool { return op.ID == id })
		if i < 0 {
			t.Errorf("columns are given to %s, which no operation is", id)
			continue
		}
		answer, _ := doc.Operations[i].Success()
		answer = doc.Resolve(answer)
		var item *Schema
		for _, field := range answer.Properties {
			if field = doc.Resolve(field); field.Types.Is("array") {
				item = doc.Resolve(field.Items)
			}
		}
		if item == nil {
			t.Errorf("%s answers no list", id)
			continue
		}
		for _, c := range cols {
			s := item
			for _, part := range c.path {
				if s = doc.Resolve(s.Properties[part]); s == nil {
					break
				}
			}
			if s == nil {
				t.Errorf("the items %s answers have no %s, which its %s column shows", id, strings.Join(c.path, "."), c.header)
			}
		}
	}
}

func TestOutputFormats(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("GET /api/v1/core/accounts", http.StatusOK, `{"items":[{"id":"acct_1","kind":"core.account","scope":{"level":"account","id":"acct_1"},
		"spec":{"slug":"acme","name":"Acme Inc.","limits":{"memoryMax":2147483648}},"status":{"phase":"ready"},"createdAt":"2026-10-15T10:00:00Z"}],"next":""}`)
	out, err := run(t, "", "account", "list", "--server", p.URL)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "ID") || !strings.Contains(lines[0], "NAME") || !strings.Contains(lines[0], "SLUG") ||
		!strings.Contains(lines[1], "Acme Inc.") || !strings.Contains(lines[1], "ready") {
		t.Errorf("table =\n%s", out)
	}
	out, err = run(t, "", "account", "list", "--server", p.URL, "-o", "yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "items:\n  - id: acct_1\n    kind: core.account\n") || !strings.Contains(out, "memoryMax: 2147483648") {
		t.Errorf("yaml =\n%s", out)
	}
	out, err = run(t, "", "account", "list", "--server", p.URL, "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "{\n  \"items\": [\n    {\n      \"id\": \"acct_1\"") {
		t.Errorf("json =\n%s", out)
	}
	if _, err := run(t, "", "account", "list", "--server", p.URL, "-o", "xml"); err == nil {
		t.Error("an unknown format was taken")
	}
}

// Login checks the token with the panel and keeps it in a profile only its
// user can read; commands then call that panel with it, and never send it
// anywhere else.
func TestProfiles(t *testing.T) {
	path := isolate(t)
	p := newPanel(t)
	p.on("GET /api/v1/session", func(w http.ResponseWriter, r *sent) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer rsk_good" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"status":401,"code":"auth.token_invalid","detail":"The API token isn't valid."}`)
			return
		}
		io.WriteString(w, `{"user":{"id":"user_1","name":"Ada Lovelace","username":"ada","home":{"level":"server"}},"permissions":["*.read"],
			"modules":{"web":"active"},"token":{"id":"tok_1","name":"laptop"},"stepUpMethods":[],"accounts":[{"id":"acct_1","name":"Acme","slug":"acme"}]}`)
	})
	if _, err := run(t, "rsk_bad\n", "login", "--server", p.URL, "--token-stdin"); err == nil || !strings.Contains(err.Error(), "isn't valid") {
		t.Errorf("a bad token = %v", err)
	}
	if _, err := run(t, "not-a-token\n", "login", "--server", p.URL, "--token-stdin"); err == nil || !strings.Contains(err.Error(), "rsk_") {
		t.Errorf("not a token = %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a failed login kept a profile")
	}
	out, err := run(t, "rsk_good\n", "login", "--server", p.URL, "--token-stdin", "--profile", "work")
	if err != nil || !strings.Contains(out, `as ada with the token "laptop"`) {
		t.Fatalf("login = %s, %v", out, err)
	}
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("profiles file = %v, %v", fi, err)
	}
	out, err = run(t, "", "whoami")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"ada (Ada Lovelace)", "(profile work)", `the API token "laptop"`, "*.read", "acme (acct_1)", "web (active)"} {
		if !strings.Contains(out, s) {
			t.Errorf("whoami lacks %q:\n%s", s, out)
		}
	}
	// Another server never gets the profile's token.
	other := newPanel(t)
	other.json("GET /api/v1/session", http.StatusOK, `{"user":{"id":"user_2","name":"x","home":{"level":"server"}},"permissions":[],"modules":{},"stepUpMethods":[],"accounts":[]}`)
	if _, err := run(t, "", "whoami", "--server", other.URL); err != nil {
		t.Fatal(err)
	}
	if auth := other.last("GET", "/api/v1/session").Header.Get("Authorization"); auth != "" {
		t.Errorf("another server got %q", auth)
	}
	// The environment's token goes wherever it's sent.
	t.Setenv(TokenEnv, "rsk_env")
	run(t, "", "whoami", "--server", other.URL)
	if auth := other.last("GET", "/api/v1/session").Header.Get("Authorization"); auth != "Bearer rsk_env" {
		t.Errorf("environment token = %q", auth)
	}
	os.Unsetenv(TokenEnv)
	if ua := p.last("GET", "/api/v1/session").Header.Get("User-Agent"); !strings.HasPrefix(ua, "racksail/") {
		t.Errorf("user agent %q doesn't say the requests come from the CLI", ua)
	}

	out, err = run(t, "", "profile", "list")
	if err != nil || !strings.Contains(out, "*  work") || !strings.Contains(out, p.URL) {
		t.Errorf("profiles = %s, %v", out, err)
	}
	if _, err := run(t, "", "profile", "use", "nope"); err == nil {
		t.Error("switched to a missing profile")
	}
	if _, err := run(t, "", "whoami", "--profile", "nope"); err == nil || !strings.Contains(err.Error(), "no profile called nope") {
		t.Errorf("missing profile = %v", err)
	}
	// Others mustn't read the tokens.
	if runtime.GOOS != "windows" {
		os.Chmod(path, 0o644)
		if _, err := run(t, "", "whoami"); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("a readable profiles file = %v", err)
		}
		os.Chmod(path, 0o600)
	}
	if out, err := run(t, "", "logout"); err != nil || !strings.Contains(out, "Removed the profile work") {
		t.Errorf("logout = %s, %v", out, err)
	}
	if out, _ := run(t, "", "profile", "list"); !strings.Contains(out, "No profiles yet") {
		t.Errorf("after logout = %s", out)
	}
}

// Arguments complete with what the panel lists.
func TestCompletingIDs(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("GET /api/v1/core/webhooks", http.StatusOK, `{"items":[{"id":"whk_1","spec":{"url":"https://a.example"}},{"id":"whk_2","spec":{"url":"https://b.example"}}],"next":""}`)
	p.json("GET /api/v1/core/users", http.StatusOK, `{"items":[{"id":"user_1","spec":{"username":"ada"}}],"next":""}`)
	p.json("GET /api/v1/core/users/user_1/tokens", http.StatusOK, `{"tokens":[{"id":"tok_1","name":"ci"}]}`)
	t.Setenv(ServerEnv, p.URL)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"__complete", "webhook", "get", "whk_2"}, "whk_2\thttps://b.example\n:4"},
		{[]string{"__complete", "user", "revoke-token", ""}, "user_1\tada\n:4"},
		{[]string{"__complete", "user", "revoke-token", "user_1", ""}, "tok_1\tci\n:4"},
		{[]string{"__complete", "webhook", "create", "--min-severity", ""}, "info\nnotice\nwarning\nerror\ncritical\n:4"},
	} {
		out, err := run(t, "", tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.SplitN(out, "\nCompletion ended", 2)[0]; got != tc.want {
			t.Errorf("%v = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// Streams print each event as it comes, until they're stopped.
func TestWatch(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.on("GET /api/v1/events/stream", func(w http.ResponseWriter, r *sent) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "id: 7\nevent: event\ndata: {\"id\":\"evt_1\",\"type\":\"core.webhook.created\",\"subject\":\"whk_1\",\"message\":\"made\",\"time\":\"2026-10-15T10:00:00Z\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.ctx.Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	c, err := NewClient(p.URL, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- watch(ctx, c, Request{Method: http.MethodGet, Path: "/api/v1/events/stream"}, &syncWriter{w: &out, onWrite: cancel}, "json")
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); !strings.HasPrefix(got, `{"event":"event","id":"7","data":{"id":"evt_1"`) {
		t.Errorf("event = %s", got)
	}
}

// syncWriter calls onWrite after each write, as a test's signal.
type syncWriter struct {
	mu      sync.Mutex
	w       io.Writer
	onWrite func()
}

func (s *syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.w.Write(b)
	s.onWrite()
	return n, err
}

// Commands that remove data ask first, and without a terminal to ask on
// they need --yes.
func TestConfirmingWhatRemovesData(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("DELETE /api/v1/core/users/user_1", http.StatusAccepted, fmt.Sprintf(changeSetJSON, "applying", false, "job_1"))
	_, err := run(t, "", "user", "delete", "user_1", "--server", p.URL, "--detach")
	if err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(err.Error(), "removes data") {
		t.Errorf("without --yes = %v", err)
	}
	if p.last("DELETE", "/api/v1/core/users/user_1") != nil {
		t.Fatal("the user was removed without confirming")
	}
	// A preview changes nothing, so it doesn't ask.
	p.json("DELETE /api/v1/core/users/user_1", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	if out, err := run(t, "", "user", "delete", "user_1", "--server", p.URL, "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if r := p.last("DELETE", "/api/v1/core/users/user_1"); r == nil || r.Query.Get("dryRun") != "true" {
		t.Errorf("the preview = %+v", r)
	}
	p.json("DELETE /api/v1/core/users/user_1", http.StatusAccepted, fmt.Sprintf(changeSetJSON, "applying", false, "job_1"))
	if out, err := run(t, "", "user", "delete", "user_1", "--server", p.URL, "--yes", "--detach"); err != nil {
		t.Fatal(err, out)
	}
	if r := p.last("DELETE", "/api/v1/core/users/user_1"); r == nil || r.Query.Get("dryRun") == "true" {
		t.Errorf("with --yes = %+v", r)
	}
	help, _ := run(t, "", "user", "delete", "--help")
	if !strings.Contains(help, "--yes") || !strings.Contains(help, "type what it's about") {
		t.Errorf("help doesn't say it asks:\n%s", help)
	}
}

// Making a pool formats its disks, so the panel takes the pool's name again
// in confirm: scripts give it in --confirm beside --yes, and when the panel
// refuses for want of it, the command says where it goes.
func TestConfirmingAPoolsName(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.json("POST /api/v1/storage/pools", http.StatusAccepted, fmt.Sprintf(changeSetJSON, "applying", false, "job_1"))
	pool := []string{"storage", "pool", "create", "--server", p.URL, "--name", "tank", "--type", "btrfs", "--disks", `[{"serial":"H0001"},{"serial":"H0002"}]`, "--detach"}
	_, err := runWith(t, binaryDocument, "", pool...)
	if err == nil || !strings.Contains(err.Error(), "--yes --confirm tank") || !strings.Contains(err.Error(), "--dry-run --confirm tank") {
		t.Errorf("without --yes = %v", err)
	}
	if p.last("POST", "/api/v1/storage/pools") != nil {
		t.Fatal("the pool was made without confirming")
	}
	if out, err := runWith(t, binaryDocument, "", append(pool, "--yes", "--confirm", "tank")...); err != nil {
		t.Fatal(err, out)
	}
	if r := p.last("POST", "/api/v1/storage/pools"); r == nil || r.Body["confirm"] != "tank" {
		t.Errorf("with --confirm = %+v", r)
	}
	p.on("POST /api/v1/storage/pools", func(w http.ResponseWriter, _ *sent) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"status":422,"code":"changeset.confirm_create","detail":"Creating the pool tank removes data that is there now. Type tank to confirm it."}`)
	})
	_, err = runWith(t, binaryDocument, "", append(pool, "--dry-run")...)
	if err == nil || !strings.Contains(err.Error(), "Type tank") || !strings.Contains(err.Error(), "Type it in --confirm") {
		t.Errorf("a preview without the name = %v", err)
	}
	help, _ := runWith(t, binaryDocument, "", "storage", "pool", "create", "--help")
	if !strings.Contains(help, "type what --name says again") || !strings.Contains(help, "give --confirm themselves") {
		t.Errorf("help doesn't say it asks for the name:\n%s", help)
	}
}

// On a terminal the command asks for the pool's name and sends what was
// typed in confirm; anything else changes nothing. What an operation that
// names nothing in its body is about is still its argument.
func TestTypingAPoolsName(t *testing.T) {
	raw, err := binaryDocument()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	create := &opCommand{doc: doc, op: doc.At(http.MethodPost, "/api/v1/storage/pools"), opts: &Options{}}
	tank := func() *Request { return &Request{Body: map[string]any{"spec": map[string]any{"name": "tank"}}} }
	var out bytes.Buffer
	req := tank()
	if err := create.ask(strings.NewReader("pool_1\n"), &out, nil, req); err == nil || req.Body.(map[string]any)["confirm"] != nil {
		t.Errorf("typing something else = %v, %+v", err, req.Body)
	}
	if !strings.Contains(out.String(), "removes data. Type tank to go ahead") {
		t.Errorf("asked %q", out.String())
	}
	req = tank()
	if err := create.ask(strings.NewReader("tank\n"), &out, nil, req); err != nil || req.Body.(map[string]any)["confirm"] != "tank" {
		t.Errorf("typing tank = %v, %+v", err, req.Body)
	}
	remove := &opCommand{doc: doc, op: doc.At(http.MethodDelete, "/api/v1/core/users/{id}"), opts: &Options{}}
	out.Reset()
	req = &Request{}
	if err := remove.ask(strings.NewReader("user_1\n"), &out, []string{"user_1"}, req); err != nil || req.Body != nil || !strings.Contains(out.String(), "Type user_1") {
		t.Errorf("removing a user = %v, %+v, asked %q", err, req.Body, out.String())
	}
}

// Passwords never go on the command line, where shells keep them.
func TestPasswordsStayOffTheCommandLine(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	p.on("PUT /api/v1/core/users/user_1/password", func(w http.ResponseWriter, r *sent) { w.WriteHeader(http.StatusNoContent) })
	_, err := run(t, "", "user", "password", "user_1", "--server", p.URL, "--password", "hunter2 hunter2")
	if err == nil || !strings.Contains(err.Error(), "history") {
		t.Errorf("a password on the command line = %v", err)
	}
	if len(p.requests) != 0 {
		t.Fatalf("sent %+v", p.requests)
	}
	file := filepath.Join(t.TempDir(), "password")
	os.WriteFile(file, []byte("from a file\n"), 0o600)
	if out, err := run(t, "", "user", "password", "user_1", "--server", p.URL, "--password", "@"+file); err != nil {
		t.Fatal(err, out)
	}
	if got := p.last("PUT", "/api/v1/core/users/user_1/password").Body["password"]; got != "from a file" {
		t.Errorf("from a file = %q", got)
	}
	if out, err := run(t, "from standard input\n", "user", "password", "user_1", "--server", p.URL, "--password", "-"); err != nil {
		t.Fatal(err, out)
	}
	if got := p.last("PUT", "/api/v1/core/users/user_1/password").Body["password"]; got != "from standard input" {
		t.Errorf("from standard input = %q", got)
	}

	// The fields a kind's forms take as passwords, such as a webhook's
	// signing secret, are read the same way, and go in the secrets as they
	// are, whatever they start with.
	p.json("POST /api/v1/core/webhooks", http.StatusOK, fmt.Sprintf(changeSetJSON, "planned", true, ""))
	before := len(p.requests)
	_, err = run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*", "--secret", "s3cr3t", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "--secret takes -") || len(p.requests) != before {
		t.Errorf("a signing secret on the command line = %v", err)
	}
	if out, err := run(t, "@not-a-file\n", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*", "--secret", "-", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("POST", "/api/v1/core/webhooks").Body["secrets"]); got != `{"secret":"@not-a-file"}` {
		t.Errorf("secrets = %s", got)
	}
	if help, _ := run(t, "", "webhook", "create", "--help"); !strings.Contains(help, "- asks for it, or reads it from standard input, and @file reads it from a file") {
		t.Errorf("help doesn't say how --secret is read:\n%s", help)
	}
	// Nor does a value for the secrets by their paths, though an empty
	// one, which clears a secret, reveals nothing.
	before = len(p.requests)
	_, err = run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*", "--secrets", "secret=s3cr3t", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "--secrets secret takes secret=@file") || len(p.requests) != before {
		t.Errorf("a secret on the command line = %v", err)
	}
	if out, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*", "--secrets", "secret=@"+file, "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("POST", "/api/v1/core/webhooks").Body["secrets"]); got != `{"secret":"from a file"}` {
		t.Errorf("secrets from a file = %s", got)
	}
	if out, err := run(t, "", "webhook", "create", "--server", p.URL, "--url", "https://x.example", "--events", "*", "--secret", "", "--dry-run"); err != nil {
		t.Fatal(err, out)
	}
	if got := jsonOf(p.last("POST", "/api/v1/core/webhooks").Body["secrets"]); got != `{"secret":""}` {
		t.Errorf("a cleared secret = %s", got)
	}
}

// logout --revoke has the profile's token revoke itself before the profile
// goes.
func TestLogoutRevokes(t *testing.T) {
	isolate(t)
	p := newPanel(t)
	revoked := false
	p.on("GET /api/v1/session", func(w http.ResponseWriter, r *sent) {
		if revoked || r.Header.Get("Authorization") != "Bearer rsk_good" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"status":401,"code":"auth.token_invalid","detail":"The API token isn't valid."}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"user":{"id":"user_1","name":"Ada","username":"ada","home":{"level":"server"}},"permissions":["*"],
			"modules":{},"token":{"id":"tok_1","name":"laptop"},"stepUpMethods":[],"accounts":[]}`)
	})
	p.on("DELETE /api/v1/me/tokens/tok_1", func(w http.ResponseWriter, r *sent) {
		revoked = r.Header.Get("Authorization") == "Bearer rsk_good"
		w.WriteHeader(http.StatusNoContent)
	})
	for _, name := range []string{"work", "spare"} {
		if out, err := run(t, "rsk_good\n", "login", "--server", p.URL, "--token-stdin", "--profile", name); err != nil {
			t.Fatal(err, out)
		}
	}
	out, err := run(t, "", "logout", "--profile", "work", "--revoke")
	if err != nil || !revoked || !strings.Contains(out, `Its token "laptop" was revoked`) {
		t.Fatalf("logout --revoke = %s, %v", out, err)
	}
	// A token the panel no longer takes needs nothing more.
	out, err = run(t, "", "logout", "--profile", "spare", "--revoke")
	if err != nil || !strings.Contains(out, "no longer worked") {
		t.Errorf("a token that no longer works = %s, %v", out, err)
	}
	if out, _ := run(t, "", "profile", "list"); !strings.Contains(out, "No profiles yet") {
		t.Errorf("after logging out of both = %s", out)
	}
}

// Without a server or a profile, commands call the panel of the server
// they run on.
func TestTheLocalPanelByDefault(t *testing.T) {
	isolate(t)
	if _, err := os.Stat(system.ConfigFile); err == nil {
		t.Skip("this machine is a Racksail server, whose racksail.toml says where its panel is")
	}
	c, err := (&Options{Output: "table"}).Connect()
	if err != nil {
		t.Fatal(err)
	}
	if c.Server != DefaultServer {
		t.Errorf("server = %s, want %s", c.Server, DefaultServer)
	}
}
