package setupapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

type signedIn struct{ actor *auth.Actor }

func (s signedIn) Authenticate(context.Context, *http.Request) (*auth.Actor, error) {
	return s.actor.Clone(), nil
}

var admin = &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "ada", Source: auth.SourceUI,
	Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}

type panel struct {
	h     http.Handler
	m     *sim.Machine
	state string
	log   *events.Log
	svc   *modules.Services
}

func newPanel(t *testing.T, actor *auth.Actor) *panel {
	t.Helper()
	return panelOn(t, actor, sim.New(sim.Options{Hostname: "web1"}))
}

func panelOn(t *testing.T, actor *auth.Actor, m *sim.Machine) *panel {
	t.Helper()
	kinds := store.NewKindRegistry()
	discard := slog.New(slog.DiscardHandler)
	state := t.TempDir()
	log := events.NewMemory(0)
	services := &modules.Services{
		Config: config.Config{Paths: config.Paths{State: state}}, Store: store.NewMemory(kinds), Kinds: kinds,
		Authorizer: auth.NewRoleAuthorizer(nil), Agent: agent.NewLocal(m.Backend(), discard), Log: discard,
		Events: log, Audit: log,
	}
	srv := api.New(api.Options{Auth: signedIn{actor}, Services: services, Log: discard})
	return &panel{h: srv.Handler(), m: m, state: state, log: log, svc: services}
}

// audited returns the audit records of the wizard, oldest first.
func (p *panel) audited(t *testing.T) []events.AuditRecord {
	t.Helper()
	recs, _, err := p.log.QueryAudit(context.Background(), events.Query{Types: []string{string(PermManage)}})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(recs)
	return recs
}

// published returns the wizard's events, oldest first.
func (p *panel) published(t *testing.T) []events.Event {
	t.Helper()
	evs, _, err := p.log.QueryEvents(context.Background(), events.Query{Types: []string{"core.setup.*"}})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(evs)
	return evs
}

func (p *panel) do(t *testing.T, method, path string, body any, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	p.h.ServeHTTP(rec, req)
	if out != nil && rec.Code < 300 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, rec.Body.String())
		}
	}
	if rec.Code >= 300 && out != nil {
		t.Logf("%s %s = %d: %s", method, path, rec.Code, rec.Body.String())
	}
	return rec.Code
}

func stateOf(w SetupWizard, id string) string {
	for _, s := range w.Steps {
		if s.ID == id {
			return s.State
		}
	}
	return ""
}

func TestTheWizardKeepsItsProgress(t *testing.T) {
	p := newPanel(t, admin)
	var w SetupWizard
	if code := p.do(t, http.MethodGet, "/api/v1/setup", nil, &w); code != http.StatusOK {
		t.Fatalf("get = %d", code)
	}
	if w.Finished || len(w.Steps) != len(StepIDs) || stateOf(w, StepProfile) != StateTodo {
		t.Errorf("a new wizard = %+v", w.SetupProgress)
	}
	// The simulated server has 8 GiB, which suits a small model.
	if w.Server.Hostname != "web1" || w.Server.ModelSize != "small" || w.Server.MemoryBytes != 8<<30 || w.Restore != nil {
		t.Errorf("server = %+v, restore %+v", w.Server, w.Restore)
	}

	change := SetupProgressChange{Steps: []SetupStepChange{{ID: StepProfile, State: StateDone}, {ID: StepAssistant, State: StateSkipped}}}
	if code := p.do(t, http.MethodPut, "/api/v1/setup?dryRun=true", change, &w); code != http.StatusOK || stateOf(w, StepProfile) != StateDone {
		t.Fatalf("dry run = %d, %+v", code, w.Steps)
	}
	if _, err := os.Stat(filepath.Join(p.state, ProgressFile)); !os.IsNotExist(err) {
		t.Errorf("a dry run saved the progress: %v", err)
	}
	if code := p.do(t, http.MethodPut, "/api/v1/setup", change, &w); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	finished := true
	if code := p.do(t, http.MethodPut, "/api/v1/setup", SetupProgressChange{Finished: &finished}, &w); code != http.StatusOK {
		t.Fatalf("finish = %d", code)
	}
	if code := p.do(t, http.MethodGet, "/api/v1/setup", nil, &w); code != http.StatusOK {
		t.Fatalf("get = %d", code)
	}
	if !w.Finished || w.FinishedBy != "ada" || w.FinishedAt == nil || stateOf(w, StepProfile) != StateDone || stateOf(w, StepAssistant) != StateSkipped || stateOf(w, StepName) != StateTodo {
		t.Errorf("after saving = %+v", w.SetupProgress)
	}
	for _, s := range w.Steps {
		if s.ID == StepProfile && (s.By != "ada" || s.At == nil) {
			t.Errorf("profile step = %+v", s)
		}
	}
	info, err := os.Stat(filepath.Join(p.state, ProgressFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("progress file = %v, %v", info, err)
	}

	// Steps it doesn't have and states it doesn't know are refused.
	bad := map[string]any{"steps": []map[string]string{{"id": "dance", "state": "done"}}}
	if code := p.do(t, http.MethodPut, "/api/v1/setup", bad, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("an unknown step = %d", code)
	}

	// A restore the installer handed over shows until it starts, with
	// why it didn't when it couldn't.
	if err := os.WriteFile(filepath.Join(p.state, installer.RestoreFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.do(t, http.MethodGet, "/api/v1/setup", nil, &w)
	if w.Restore == nil || w.Restore.Error != "" {
		t.Errorf("waiting restore = %+v", w.Restore)
	}
	if err := os.WriteFile(filepath.Join(p.state, RestoreErrorFile), []byte("the destination holds no backup of a whole server\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.do(t, http.MethodGet, "/api/v1/setup", nil, &w)
	if w.Restore == nil || w.Restore.Error != "the destination holds no backup of a whole server" {
		t.Errorf("failed restore = %+v", w.Restore)
	}
}

// A server that runs from a USB stick needs a place for its own data before
// anything else.
func TestTheWizardStartsWithTheDataOnAStick(t *testing.T) {
	p := panelOn(t, admin, sim.New(sim.Options{Hostname: "nas1", Stick: true}))
	var w SetupWizard
	if code := p.do(t, http.MethodGet, "/api/v1/setup", nil, &w); code != http.StatusOK {
		t.Fatalf("get = %d", code)
	}
	if len(w.Steps) != len(StepIDs)+1 || w.Steps[0].ID != StepData || w.Steps[0].State != StateTodo || w.Steps[1].ID != StepProfile {
		t.Errorf("a new wizard = %+v", w.Steps)
	}
	if code := p.do(t, http.MethodPut, "/api/v1/setup", SetupProgressChange{Steps: []SetupStepChange{{ID: StepData, State: StateSkipped}}}, &w); code != http.StatusOK || stateOf(w, StepData) != StateSkipped {
		t.Fatalf("skipping = %d, %+v", code, w.Steps)
	}

	// Where the data is says more than what someone marked.
	for _, tt := range []struct {
		stick *system.StickFact
		want  string
	}{
		{nil, ""},
		{&system.StickFact{Phase: system.StickNew}, StateSkipped},
		{&system.StickFact{Phase: system.StickReady}, StateDone},
	} {
		at := time.Now()
		w := SetupWizard{SetupProgress: SetupProgress{Steps: []SetupStep{{ID: StepData, State: StateSkipped, At: &at, By: "ada"}, {ID: StepProfile, State: StateTodo}}}}
		w.withData(tt.stick)
		if got := stateOf(w, StepData); got != tt.want || stateOf(w, StepProfile) != StateTodo {
			t.Errorf("with %+v the steps are %+v", tt.stick, w.Steps)
		}
	}
}

// Each save is kept in the audit log as the admin who made it, and what
// became of the wizard is published.
func TestTheWizardIsAudited(t *testing.T) {
	p := newPanel(t, admin)
	var w SetupWizard
	change := SetupProgressChange{Steps: []SetupStepChange{{ID: StepProfile, State: StateDone}, {ID: StepBackups, State: StateSkipped}}}
	if code := p.do(t, http.MethodPut, "/api/v1/setup?dryRun=true", change, &w); code != http.StatusOK {
		t.Fatalf("dry run = %d", code)
	}
	if recs, evs := p.audited(t), p.published(t); len(recs) != 0 || len(evs) != 0 {
		t.Errorf("a dry run recorded %+v and published %+v", recs, evs)
	}
	if code := p.do(t, http.MethodPut, "/api/v1/setup", change, &w); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	// Skipping it again is recorded, but it was skipped already.
	if code := p.do(t, http.MethodPut, "/api/v1/setup", SetupProgressChange{Steps: []SetupStepChange{{ID: StepBackups, State: StateSkipped}}}, &w); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	finished, again := true, false
	for _, f := range []*bool{&finished, &again} {
		if code := p.do(t, http.MethodPut, "/api/v1/setup", SetupProgressChange{Finished: f}, &w); code != http.StatusOK {
			t.Fatalf("finished=%v = %d", *f, code)
		}
	}

	recs := p.audited(t)
	want := []string{
		"Marked the setup wizard's steps: profile done, backups skipped",
		"Marked the setup wizard's steps: backups skipped",
		"Finished the setup wizard",
		"Offered the setup wizard again",
	}
	if len(recs) != len(want) {
		t.Fatalf("audit records = %+v", recs)
	}
	for i, r := range recs {
		if r.Summary != want[i] || r.Actor.Name != "ada" || r.Outcome != events.OutcomeSuccess || r.Scope != store.ServerScope() {
			t.Errorf("record %d = %+v, want %q", i, r, want[i])
		}
	}
	if !strings.Contains(string(recs[0].Details), `"state":"skipped"`) {
		t.Errorf("details = %s", recs[0].Details)
	}

	evs := p.published(t)
	types := make([]string, 0, len(evs))
	for _, e := range evs {
		types = append(types, e.Type)
		if e.Actor == nil || e.Actor.Name != "ada" || e.Scope != store.ServerScope() || e.Message == "" {
			t.Errorf("event = %+v", e)
		}
	}
	if !slices.Equal(types, []string{StepSkipped.Name, WizardFinished.Name, WizardReopened.Name}) {
		t.Fatalf("events = %v", types)
	}
	var skipped, done SetupEvent
	if err := json.Unmarshal(evs[0].Data, &skipped); err != nil || skipped.Step != StepBackups {
		t.Errorf("skipped = %+v, %v", skipped, err)
	}
	if err := json.Unmarshal(evs[1].Data, &done); err != nil || !slices.Equal(done.Done, []string{StepProfile}) || !slices.Equal(done.Skipped, []string{StepBackups}) || len(done.Todo) != 5 {
		t.Errorf("finished = %+v, %v", done, err)
	}
	if evs[1].Message != "The setup wizard was finished, with 1 of its 7 steps done." {
		t.Errorf("message = %q", evs[1].Message)
	}
}

func TestOnlyAdminsSeeTheWizard(t *testing.T) {
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "pat", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(store.NewID("acct"))}}}
	p := newPanel(t, owner)
	if code := p.do(t, http.MethodGet, "/api/v1/setup", nil, nil); code != http.StatusForbidden {
		t.Errorf("get = %d", code)
	}
	if code := p.do(t, http.MethodPost, "/api/v1/setup/checks", SetupCheckInput{}, nil); code != http.StatusForbidden {
		t.Errorf("checks = %d", code)
	}
	finished := true
	if code := p.do(t, http.MethodPut, "/api/v1/setup", SetupProgressChange{Finished: &finished}, nil); code != http.StatusForbidden {
		t.Errorf("save = %d", code)
	}
}

func TestChecksOfAServerWithItsOwnAddress(t *testing.T) {
	p := newPanel(t, admin)
	server := netip.MustParseAddr("203.0.113.10")
	p.m.SetDNS("server1.example.com", server)
	p.m.SetDNS("ns1.example.com", server)
	p.m.SetDNS("ns2.example.com", netip.MustParseAddr("198.51.100.53"))
	p.m.SetDNS("www.example.com", server, netip.MustParseAddr("198.51.100.80"))
	var c SetupChecks
	in := SetupCheckInput{Name: "Server1.Example.com.", Nameservers: []string{"ns1.example.com", "ns2.example.com", "ns3.example.com", "not a name"}, Mail: true}
	if code := p.do(t, http.MethodPost, "/api/v1/setup/checks", in, &c); code != http.StatusOK {
		t.Fatalf("checks = %d", code)
	}
	if c.Addresses.IPv4 != "203.0.113.10" || c.Addresses.IPv6 != "2001:db8::10" || c.Addresses.NAT || c.Addresses.Error != "" {
		t.Errorf("addresses = %+v", c.Addresses)
	}
	if c.Name == nil || c.Name.Name != "server1.example.com" || c.Name.State != NameHere {
		t.Errorf("name = %+v", c.Name)
	}
	want := []string{NameHere, NameElsewhere, NameMissing, NameInvalid}
	if len(c.Nameservers) != len(want) {
		t.Fatalf("nameservers = %+v", c.Nameservers)
	}
	for i, s := range want {
		if c.Nameservers[i].State != s {
			t.Errorf("%s = %+v, want %s", in.Nameservers[i], c.Nameservers[i], s)
		}
	}
	if c.Mail == nil || !c.Mail.Open || c.Mail.Greeting == "" {
		t.Errorf("mail = %+v", c.Mail)
	}
	// The simulated provider named the addresses after its own domain.
	if len(c.Reverse) != 2 || c.Reverse[0].State != ReverseOther || c.Reverse[0].Names[0] != "web1.racksail.test" {
		t.Errorf("reverse = %+v", c.Reverse)
	}

	// Once the provider names them after the server, they match; a name
	// pointing partly elsewhere says so; a provider blocking port 25 shows.
	p.m.SetPTR(server, "server1.example.com.")
	p.m.SetPTR(netip.MustParseAddr("2001:db8::10"))
	p.m.SetReachable(MailProbe, false, "")
	in = SetupCheckInput{Name: "www.example.com", Mail: true}
	if code := p.do(t, http.MethodPost, "/api/v1/setup/checks", SetupCheckInput{Name: "server1.example.com", Mail: true}, &c); code != http.StatusOK {
		t.Fatalf("checks = %d", code)
	}
	if c.Reverse[0].State != ReverseMatch || c.Reverse[1].State != ReverseMissing {
		t.Errorf("reverse = %+v", c.Reverse)
	}
	if c.Mail.Open || c.Mail.Error == "" {
		t.Errorf("blocked mail = %+v", c.Mail)
	}
	if code := p.do(t, http.MethodPost, "/api/v1/setup/checks", in, &c); code != http.StatusOK || c.Name.State != NamePartly {
		t.Errorf("partly = %d, %+v", code, c.Name)
	}
}

// manifestOnly is a module that is only its manifest.
type manifestOnly struct{ man *modules.Manifest }

func (m manifestOnly) Manifest() *modules.Manifest { return m.man }

// edgeKeeping is the edge keeping its ports open.
type edgeKeeping struct {
	modules.Publishing
	kept map[string]string
}

func (e edgeKeeping) KeptPorts(context.Context, store.Reader) (map[string]string, error) {
	return e.kept, nil
}

// behindNAT gives the simulated server only a private address, behind a
// router the internet sees at public.
func behindNAT(t *testing.T, p *panel, public string) {
	t.Helper()
	err := p.m.Backend().Network.ApplyConfig(context.Background(), map[string][]byte{
		"50-racksail-enp1s0.network": []byte("[Match]\nName=enp1s0\n\n[Network]\nAddress=192.168.1.10/24\nGateway=192.168.1.1\nDHCP=no\nIPv6AcceptRA=no\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	p.m.SetDownload("https://ipv4.icanhazip.com/", []byte(public+"\n"))
}

func TestChecksOfAServerBehindNAT(t *testing.T) {
	p := newPanel(t, admin)
	behindNAT(t, p, "198.51.100.7")
	p.m.SetDNS("home.example.com", netip.MustParseAddr("198.51.100.7"))
	// Mail is on and DNS isn't; the panel listens on 9443, and the edge
	// keeps the web's ports open.
	reg := modules.NewRegistry()
	for _, man := range []*modules.Manifest{
		{ID: "network", Name: "Network", Required: true, Ports: []modules.Port{{Port: 22, Protocol: "tcp"}, {Port: 8443, Protocol: "tcp"}}},
		{ID: "mail", Name: "Mail", Required: true, Ports: []modules.Port{{Port: 993, Protocol: "tcp"}, {Port: 25, Protocol: "tcp"}}},
		{ID: "dns", Name: "DNS", Ports: []modules.Port{{Port: 53, Protocol: "udp"}, {Port: 53, Protocol: "tcp"}}},
	} {
		if err := reg.Add(manifestOnly{man}, nil); err != nil {
			t.Fatal(err)
		}
	}
	p.svc.Modules = modules.NewManager(reg, modules.ManagerOptions{Log: slog.New(slog.DiscardHandler)})
	p.svc.Config.Panel.Listen = "[::]:9443"
	p.svc.Publishing = edgeKeeping{kept: map[string]string{"tcp/443": "Edge", "udp/443": "Edge", "tcp/25": "Edge", "tcp/80": "Edge"}}

	var c SetupChecks
	if code := p.do(t, http.MethodPost, "/api/v1/setup/checks", SetupCheckInput{Name: "home.example.com"}, &c); code != http.StatusOK {
		t.Fatalf("checks = %d", code)
	}
	a := c.Addresses
	if !a.NAT || a.IPv4 != "198.51.100.7" || a.IPv6 != "" || len(a.Local) != 1 || a.Local[0].Address != "192.168.1.10" || a.Local[0].Public {
		t.Errorf("addresses = %+v", a)
	}
	want := []SetupPort{
		{Port: 25, Protocol: "tcp", For: "Mail"},
		{Port: 80, Protocol: "tcp", For: "Edge"},
		{Port: 443, Protocol: "tcp", For: "Edge"},
		{Port: 443, Protocol: "udp", For: "Edge"},
		{Port: 993, Protocol: "tcp", For: "Mail"},
		{Port: 9443, Protocol: "tcp", For: panelName},
	}
	if !slices.Equal(a.Forward, want) {
		t.Errorf("forward = %+v", a.Forward)
	}
	// The router's address is the server's as far as its names go.
	if c.Name.State != NameHere {
		t.Errorf("name = %+v", c.Name)
	}
}

// Behind the carrier's own NAT nothing can be forwarded, and nothing is
// said to be.
func TestChecksOfAServerBehindCarrierNAT(t *testing.T) {
	p := newPanel(t, admin)
	behindNAT(t, p, "100.64.20.7")
	var c SetupChecks
	if code := p.do(t, http.MethodPost, "/api/v1/setup/checks", SetupCheckInput{}, &c); code != http.StatusOK {
		t.Fatalf("checks = %d", code)
	}
	if a := c.Addresses; !a.NAT || !a.CarrierNAT || a.Forward != nil {
		t.Errorf("addresses = %+v", a)
	}
}

// The wizard suggests the size of model the assistant's model picker
// recommends, from 4, 16 and 32 GB as the assistant's page says.
func TestModelSizes(t *testing.T) {
	for memory, want := range map[int64]string{2 << 30: "", 4 << 30: "small", 8 << 30: "small", 15_900 << 20: "medium", 31_400 << 20: "large", 64 << 30: "large"} {
		if got := ModelSize(memory); got != want {
			t.Errorf("ModelSize(%d) = %q, want %q", memory, got, want)
		}
	}
}

// The summary and description of an operation document the API, label the
// CLI's help and describe the assistant's tools.
func TestOperationsAreDescribed(t *testing.T) {
	_, a := humatest.New(t)
	register(a, &modules.Services{})
	count := 0
	for path, item := range a.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{http.MethodGet: item.Get, http.MethodPost: item.Post, http.MethodPut: item.Put} {
			if op == nil {
				continue
			}
			count++
			if op.Summary == "" || op.Description == "" {
				t.Errorf("%s %s (%s) needs a summary and a description", method, path, op.OperationID)
			}
		}
	}
	if count != 3 {
		t.Fatalf("%d operations were registered", count)
	}
}

// The steps' description, which the API reference publishes, names every
// choice the start step offers by what its title says it sets up, as
// "Add a mail domain" names a mail domain.
func TestTheStartStepIsDescribedByItsChoices(t *testing.T) {
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var titles map[string]string
	if err := json.Unmarshal(read("ui/src/app/onboarding/messages/wizard/en.json"), &titles); err != nil {
		t.Fatal(err)
	}
	field, _ := reflect.TypeFor[SetupStep]().FieldByName("ID")
	doc := field.Tag.Get("doc")
	_, start, ok := strings.Cut(doc, StepStart+" (")
	if !ok {
		t.Fatalf("the steps' description doesn't describe the start step: %s", doc)
	}
	choices := regexp.MustCompile(`add\(\s*"(\w+)",[\s\S]*?\bm\.(start\w+),`).FindAllSubmatch(read("ui/src/app/onboarding/start.tsx"), -1)
	if len(choices) < 8 {
		t.Fatalf("found %d of the start step's choices", len(choices))
	}
	for _, c := range choices {
		title := titles["onboarding."+string(c[2])]
		_, object, _ := strings.Cut(title, " ")
		if object == "" {
			t.Errorf("the %s choice's title is %q", c[1], title)
			continue
		}
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(object) + `\b`).MatchString(start) {
			t.Errorf("the start step's description doesn't name %s, which its %s choice sets up (%q):\n%s", object, c[1], title, doc)
		}
	}
}
