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
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"

	// The home module's agent operation asks the address echo service.
	_ "github.com/vilanobeachflorida/racksail/modules/home"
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
}

func newPanel(t *testing.T, actor *auth.Actor) *panel {
	t.Helper()
	m := sim.New(sim.Options{Hostname: "web1"})
	kinds := store.NewKindRegistry()
	discard := slog.New(slog.DiscardHandler)
	state := t.TempDir()
	services := &modules.Services{
		Config: config.Config{Paths: config.Paths{State: state}}, Store: store.NewMemory(kinds), Kinds: kinds,
		Authorizer: auth.NewRoleAuthorizer(nil), Agent: agent.NewLocal(m.Backend(), discard), Log: discard,
	}
	srv := api.New(api.Options{Auth: signedIn{actor}, Services: services, Log: discard})
	return &panel{h: srv.Handler(), m: m, state: state}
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
	// The simulated server has 8 GiB.
	if w.Server.Hostname != "web1" || w.Server.ModelSize != "medium" || w.Server.MemoryBytes != 8<<30 || w.Restore != nil {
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

func TestChecksOfAServerBehindNAT(t *testing.T) {
	p := newPanel(t, admin)
	ctx := context.Background()
	err := p.m.Backend().Network.ApplyConfig(ctx, map[string][]byte{
		"50-racksail-enp1s0.network": []byte("[Match]\nName=enp1s0\n\n[Network]\nAddress=192.168.1.10/24\nGateway=192.168.1.1\nDHCP=no\nIPv6AcceptRA=no\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	p.m.SetDownload("https://ipv4.icanhazip.com/", []byte("198.51.100.7\n"))
	p.m.SetDNS("home.example.com", netip.MustParseAddr("198.51.100.7"))
	var c SetupChecks
	if code := p.do(t, http.MethodPost, "/api/v1/setup/checks", SetupCheckInput{Name: "home.example.com"}, &c); code != http.StatusOK {
		t.Fatalf("checks = %d", code)
	}
	a := c.Addresses
	if !a.NAT || a.IPv4 != "198.51.100.7" || a.IPv6 != "" || len(a.Local) != 1 || a.Local[0].Address != "192.168.1.10" || a.Local[0].Public {
		t.Errorf("addresses = %+v", a)
	}
	// The router's address is the server's as far as its names go.
	if c.Name.State != NameHere {
		t.Errorf("name = %+v", c.Name)
	}
}

func TestModelSizes(t *testing.T) {
	for memory, want := range map[int64]string{2 << 30: "", 4 << 30: "small", 8 << 30: "medium", 15_900 << 20: "large", 64 << 30: "large"} {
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
