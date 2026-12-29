package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/shellhost"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/vendorkey"
)

// person adds one of the server's people, who signs in by their name.
func (te *testEnv) person(t *testing.T, name string) *auth.Actor {
	t.Helper()
	id := store.NewID(identity.UserKind.Info().Prefix)
	grants := []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}
	if err := te.e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: identity.UserKind.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, identity.UserSpec{Username: name, Grants: grants}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	actor := &auth.Actor{Type: auth.ActorUser, ID: id, Name: name, SessionID: "ses_" + name, Grants: grants}
	te.actors[name] = actor
	return actor
}

func newTerminalEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWith(t, modulestest.Options{Kinds: []store.Kind{identity.UserKind}})
}

// setUp is the change with which someone sets up their assistant terminal.
func setUp(t *testing.T, by *auth.Actor, spec TerminalSpec) changeset.Request {
	t.Helper()
	return changeset.Request{Title: "Set up an assistant terminal", Actor: by, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Terminal.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}}
}

func (te *testEnv) terminal(t *testing.T, person store.ID) *store.Object[TerminalSpec, TerminalStatus] {
	t.Helper()
	obj, err := terminalOf(ctx, te.e.Store, person)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// shown reads what an open terminal shows.
type shown struct {
	mu     sync.Mutex
	text   strings.Builder
	closed string
	done   chan struct{}
}

func (s *shown) until(t *testing.T, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		text := s.text.String()
		s.mu.Unlock()
		if strings.Contains(text, want) {
			return text
		}
		if time.Now().After(deadline) {
			t.Fatalf("the terminal never showed %q: %q", want, text)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (s *shown) closedWith(t *testing.T) string {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal stayed open")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// open asks for someone's terminal and joins it.
func (te *testEnv) open(t *testing.T, who, start string) (*websocket.Conn, *shown) {
	t.Helper()
	code, body := te.do(who, http.MethodPost, "/api/v1/ai/terminal-sessions", NewTerminalSession{Start: start, Cols: 100, Rows: 30})
	if code != http.StatusOK {
		t.Fatalf("asking for the terminal = %d %s", code, body)
	}
	var tk TerminalTicket
	if err := json.Unmarshal(body, &tk); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(te.h)
	t.Cleanup(srv.Close)
	conn, res, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+tk.URL, http.Header{"X-Test-Actor": {who}})
	if err != nil {
		t.Fatalf("joining the terminal: %v, %+v", err, res)
	}
	t.Cleanup(func() { conn.Close() })
	s := &shown{done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			_, data, err := conn.ReadMessage()
			s.mu.Lock()
			if err != nil {
				if ce, ok := err.(*websocket.CloseError); ok {
					s.closed = ce.Text
				}
				s.mu.Unlock()
				return
			}
			s.text.Write(data)
			s.mu.Unlock()
		}
	}()
	return conn, s
}

func typeIn(t *testing.T, conn *websocket.Conn, line string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"type": "input", "data": line + "\r"})
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatal(err)
	}
}

// Someone sets up their assistant terminal, which installs the program
// from its vendor's own repository and gives it a user and a directory of
// its own; opens it in the panel, signs in to the program there, and has
// it use the panel's tools with their permissions; and deletes it, after
// which nothing of it is left on the server.
func TestAssistantTerminal(t *testing.T) {
	te := newTerminalEnv(t)
	ada := te.person(t, "ada")
	before := te.e.Footprint(t, "claude-code")

	var status Status
	read := func() *OwnTerminal {
		t.Helper()
		status = Status{}
		code, body := te.do("ada", http.MethodGet, "/api/v1/ai/status", nil)
		if err := json.Unmarshal(body, &status); code != http.StatusOK || err != nil {
			t.Fatalf("the status = %d %s", code, body)
		}
		return status.Terminal
	}
	if got := read(); got != nil {
		t.Errorf("before it is set up, the status says %+v", got)
	}
	if code, body := te.do("ada", http.MethodPost, "/api/v1/ai/terminal-sessions", NewTerminalSession{}); code != http.StatusConflict || !strings.Contains(string(body), "ai.terminal_none") {
		t.Errorf("opening a terminal that isn't set up = %d %s", code, body)
	}

	te.e.MustApply(t, setUp(t, ada, TerminalSpec{AcceptTerms: true}))
	obj := te.terminal(t, ada.ID)
	if obj == nil || obj.Status.Phase != store.PhaseReady || obj.Status.Version != "2.1.352-1" || obj.Spec.Program != programClaudeCode {
		t.Fatalf("the terminal = %+v", obj)
	}
	user := terminalUser(obj.ID)
	b := te.e.Machine.Backend()
	if u, err := b.Users.LookupUser(ctx, user); err != nil || !u.System || !u.Locked || u.Home != system.ProgramHome(user) {
		t.Errorf("the terminal's user = %+v, %v", u, err)
	}
	if fi, err := b.Files.Stat(ctx, system.ProgramHome(user)); err != nil || fi.Perm() != 0o700 || fi.Owner != user || fi.Group != user {
		t.Errorf("the terminal's directory = %+v, %v", fi, err)
	}
	if _, err := agent.ReadFile.Call(ctx, te.e.Agent, agent.ReadFileInput{Path: system.ProgramHome(user) + "/.claude/.credentials.json"}, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "secrets") {
		t.Errorf("reading what the program keeps through the agent: %v; want it refused", err)
	}
	te.e.RequireUnit(t, system.ProgramSocketUnit(user), "active")
	if got := read(); got == nil || *got != (OwnTerminal{ID: obj.ID, Program: programClaudeCode, Title: "Claude Code", Ready: true}) {
		t.Errorf("the status says %+v", got)
	}

	conn, s := te.open(t, "ada", "")
	s.until(t, "paste the code here")
	typeIn(t, conn, "a-code")
	s.until(t, "Signed in with your own account")
	typeIn(t, conn, "tools")
	s.until(t, "The panel offers")
	typeIn(t, conn, `call listCoreModules {}`)
	s.until(t, "tool listCoreModules answered 200")
	typeIn(t, conn, "exit")
	if got := s.closedWith(t); got != "The program ended." {
		t.Errorf("the terminal closed with %q", got)
	}

	te.e.MustApply(t, changeset.Request{Title: "Remove the terminal", Actor: ada, Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: Terminal.Name(), ID: obj.ID, Scope: store.ServerScope()},
	}})
	if left := modulestest.Leftovers(before, te.e.Footprint(t, "claude-code")); len(left) > 0 {
		t.Errorf("deleting the terminal left things behind: %v", left)
	}
}

// Two people have a terminal each: removing one leaves the program and the
// other's alone, and the last one takes the program and its repository.
func TestTheLastTerminalTakesTheProgram(t *testing.T) {
	te := newTerminalEnv(t)
	before := te.e.Footprint(t, "claude-code")
	ada, bo := te.person(t, "ada"), te.person(t, "bo")
	for _, p := range []*auth.Actor{ada, bo} {
		te.e.MustApply(t, setUp(t, p, TerminalSpec{AcceptTerms: true}))
	}
	remove := func(p *auth.Actor) {
		t.Helper()
		te.e.MustApply(t, changeset.Request{Title: "Remove a terminal", Changes: []changeset.Change{
			{Op: changeset.OpDelete, Kind: Terminal.Name(), ID: te.terminal(t, p.ID).ID, Scope: store.ServerScope()},
		}})
	}
	remove(ada)
	if got, err := te.e.Machine.Backend().Packages.Installed(ctx, "claude-code"); err != nil || len(got) != 1 {
		t.Errorf("with a terminal left, the package = %+v, %v", got, err)
	}
	other := te.terminal(t, bo.ID)
	te.e.RequireUnit(t, system.ProgramSocketUnit(terminalUser(other.ID)), "active")
	remove(bo)
	if left := modulestest.Leftovers(before, te.e.Footprint(t, "claude-code")); len(left) > 0 {
		t.Errorf("the last terminal left things behind: %v", left)
	}
}

// A server whose admin runs the program too keeps what it had: terminals
// use the repository that is there, as apt would read none of its sources
// with a second one for it, and the last one takes neither that nor the
// package along.
func TestTerminalsLeaveTheServersOwnProgram(t *testing.T) {
	const list = system.AptSourceDir + "/claude-code.list"
	const theirs = "deb [signed-by=/etc/apt/keyrings/claude-code.asc] https://downloads.claude.ai/claude-code/apt/stable stable main\n"
	for _, tc := range []struct {
		name                string
		repository, program bool
	}{
		{"its repository and the program", true, true},
		{"its repository alone", true, false},
		{"the program alone", false, true},
	} {
		te := newTerminalEnv(t)
		b := te.e.Machine.Backend()
		if tc.repository {
			if err := b.Files.WriteFile(ctx, list, []byte(theirs), 0o644, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
		if tc.program {
			src := terminalPrograms[programClaudeCode].signed(vendorkey.Simulated().Armored())
			if !tc.repository {
				if err := b.Packages.AddSource(ctx, src); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.Packages.Install(ctx, system.PackageRequest{Name: "claude-code"}); err != nil {
				t.Fatal(err)
			}
			if !tc.repository {
				if err := b.Packages.RemoveSource(ctx, src.Name); err != nil {
					t.Fatal(err)
				}
			}
		}
		before := te.e.Footprint(t, "claude-code")
		ada := te.person(t, "ada")
		te.e.MustApply(t, setUp(t, ada, TerminalSpec{AcceptTerms: true}))
		obj := te.terminal(t, ada.ID)
		if obj == nil || obj.Status.Phase != store.PhaseReady || obj.Status.Version != "2.1.352-1" {
			t.Fatalf("%s: the terminal = %+v", tc.name, obj)
		}
		if got, err := b.Packages.Sources(ctx); err != nil || (len(got) == 0) != tc.repository {
			t.Errorf("%s: Racksail's sources are %v, %v", tc.name, got, err)
		}
		te.e.MustApply(t, changeset.Request{Title: "Remove the terminal", Actor: ada, Changes: []changeset.Change{
			{Op: changeset.OpDelete, Kind: Terminal.Name(), ID: obj.ID, Scope: store.ServerScope()},
		}})
		after := te.e.Footprint(t, "claude-code")
		if left := modulestest.Leftovers(before, after); len(left) > 0 {
			t.Errorf("%s: the terminal left things behind: %v", tc.name, left)
		}
		if gone := modulestest.Leftovers(after, before); len(gone) > 0 {
			t.Errorf("%s: the terminal took things along: %v", tc.name, gone)
		}
	}
}

// Nobody gets a terminal that shares its system user with another's, and
// so its files and the sign-in in them, by choosing its ID.
func TestTerminalsShareNoSystemUser(t *testing.T) {
	// Two IDs whose terminals' system users have the same name.
	const first, second = store.ID("aiterm_01kdm00000e0080035dphptd55"), store.ID("aiterm_01kdm00000e008005mgg3rdz6g")
	if terminalUser(first) != terminalUser(second) {
		t.Skip("these two no longer have the same system user; find others")
	}
	te := newTerminalEnv(t)
	with := func(by *auth.Actor, id store.ID) changeset.Request {
		req := setUp(t, by, TerminalSpec{AcceptTerms: true})
		req.Changes[0].ID = id
		return req
	}
	refused := func(what string, req changeset.Request) {
		t.Helper()
		if _, err := te.e.Submit(t, req); !i18n.ErrInvalid.Is(err) {
			t.Errorf("%s: %v, want it refused", what, err)
		}
	}
	ada, bo := te.person(t, "ada"), te.person(t, "bo")
	te.e.MustApply(t, with(ada, first))
	refused("a terminal with another's system user", with(bo, second))
	if te.terminal(t, bo.ID) != nil {
		t.Error("it was made all the same")
	}
	te.e.MustApply(t, setUp(t, bo, TerminalSpec{AcceptTerms: true}))

	// With the first gone, its user is free again.
	te.e.MustApply(t, changeset.Request{Title: "Remove both", Actor: ada, Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: Terminal.Name(), ID: first, Scope: store.ServerScope()},
		{Op: changeset.OpDelete, Kind: Terminal.Name(), ID: te.terminal(t, bo.ID).ID, Scope: store.ServerScope()},
	}})
	te.e.Settle(t)
	te.e.MustApply(t, with(bo, second))
}

// People set up a terminal for themselves alone, once, and only when they
// accept the vendor's terms, which nobody does for them.
func TestTerminalsBelongToTheirPeople(t *testing.T) {
	te := newTerminalEnv(t)
	ada, bo := te.person(t, "ada"), te.person(t, "bo")
	refused := func(what string, req changeset.Request, want *i18n.Def) {
		t.Helper()
		if _, err := te.e.Submit(t, req); !want.Is(err) && (err == nil || !strings.Contains(err.Error(), want.Message[:20])) {
			t.Errorf("%s: %v, want %s", what, err, want.Code)
		}
	}
	refused("without accepting the terms", setUp(t, ada, TerminalSpec{}), i18n.ErrInvalid)
	refused("for someone else", setUp(t, bo, TerminalSpec{User: ada.ID, AcceptTerms: true}), ErrTerminalNotYours)
	te.e.MustApply(t, setUp(t, ada, TerminalSpec{AcceptTerms: true}))
	refused("a second one", setUp(t, ada, TerminalSpec{AcceptTerms: true}), ErrTerminalTaken)

	// Someone else may remove it, and undo that, which brings back what its
	// person accepted.
	mine := te.terminal(t, ada.ID)
	cs := te.e.MustApply(t, changeset.Request{Title: "Remove it", Actor: bo, Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: Terminal.Name(), ID: mine.ID, Scope: store.ServerScope()},
	}})
	if te.terminal(t, ada.ID) != nil {
		t.Fatal("the terminal is still there")
	}
	undo, err := te.e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: bo, ChangeSet: cs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := te.e.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	te.e.Settle(t)
	if back := te.terminal(t, ada.ID); back == nil || back.Status.Phase != store.PhaseReady || !back.Spec.AcceptTerms {
		t.Errorf("undoing its removal brought back %+v", back)
	}
}

// A person's terminal goes with them, in the same change set, and what it
// kept leaves the server even where whoever removed the person may not
// remove terminals.
func TestTerminalsGoWithTheirPeople(t *testing.T) {
	te := newTerminalEnv(t)
	before := te.e.Footprint(t, "claude-code")
	remove := func(p, by *auth.Actor) *changeset.ChangeSet {
		t.Helper()
		return te.e.MustApply(t, changeset.Request{Title: "Remove a person", Actor: by, Changes: []changeset.Change{
			{Op: changeset.OpDelete, Kind: identity.UserKind.Name(), ID: p.ID, Scope: store.ServerScope()},
		}})
	}
	ada := te.person(t, "ada")
	te.e.MustApply(t, setUp(t, ada, TerminalSpec{AcceptTerms: true}))
	cs := remove(ada, nil)
	if !slices.ContainsFunc(cs.Changes, func(c changeset.ResourceChange) bool { return c.Kind == Terminal.Name() && c.Op == changeset.OpDelete }) {
		t.Errorf("removing the person changes %+v", cs.Changes)
	}
	if left := modulestest.Leftovers(before, te.e.Footprint(t, "claude-code")); len(left) > 0 {
		t.Errorf("the person's terminal left things behind: %v", left)
	}

	bo := te.person(t, "bo")
	te.e.MustApply(t, setUp(t, bo, TerminalSpec{AcceptTerms: true}))
	kept := te.terminal(t, bo.ID)
	// Gone without a change set of theirs, as when another way removed them.
	if err := te.e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Purge(ctx, bo.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := te.e.Runner.Reconcile(ctx, kept.ID, nil); err != nil {
		t.Fatal(err)
	}
	if obj := te.terminal(t, bo.ID); obj == nil || obj.Status.Phase != store.PhaseDegraded || obj.Status.Version != "" {
		t.Errorf("the terminal of someone who is gone = %+v", obj)
	}
	if left := modulestest.Leftovers(before, te.e.Footprint(t, "claude-code")); len(left) > 0 {
		t.Errorf("the terminal of someone who is gone left things behind: %v", left)
	}
}

// signIns are the panel's sign-ins as a test sets them: who still is
// signed in, and with which grants.
type signIns struct {
	mu      sync.Mutex
	gone    map[string]bool
	grants  map[string][]auth.Grant
	changed chan struct{}
}

func (s *signIns) set(f func(*signIns)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *signIns) Current(_ context.Context, a *auth.Actor) (*auth.Actor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone[a.Name] {
		return nil, nil
	}
	now := a.Clone()
	if g, ok := s.grants[a.Name]; ok {
		now.Grants = g
	}
	return now, nil
}

func (s *signIns) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func (s *signIns) SignedIn(context.Context, *auth.Actor) bool { return false }

// directoryWith is the panel's identity with a test's sign-ins.
type directoryWith struct {
	auth.Directory
	*signIns
}

// What a terminal's program asks is answered with the permissions its
// person has at that moment, never as someone who confirmed who they are,
// and the terminal closes once they may no longer open it, their sign-in
// ended, the terminal was removed or the assistant is kept to local models.
func TestTerminalsFollowTheirPeople(t *testing.T) {
	te := newTerminalEnv(t)
	te.m.terminals.settle, te.m.terminals.check = time.Millisecond, 5*time.Millisecond
	who := &signIns{gone: map[string]bool{}, grants: map[string][]auth.Grant{}, changed: make(chan struct{})}
	te.e.Services.Identity = directoryWith{Directory: te.e.Services.Identity, signIns: who}
	ada := te.person(t, "ada")
	ada.SteppedUpAt = time.Now()
	te.e.MustApply(t, setUp(t, ada, TerminalSpec{AcceptTerms: true}))
	terminal := te.terminal(t, ada.ID)

	svc := te.e.Services
	c, err := te.m.programClient(ctx, svc, ada, terminal.ID)
	if err != nil || c.actor.Type != auth.ActorAssistant || c.actor.Person() != ada.ID || c.actor.ID != terminal.ID || !c.actor.SteppedUpAt.IsZero() || !c.terminal {
		t.Fatalf("the program asks as %+v, %v", c.actor, err)
	}
	ask := func(method string) (rpcResponse, bool) {
		return te.m.answerProgram(ctx, svc, ada, terminal.ID, json.RawMessage(`{"jsonrpc":"2.0","id":7,"method":"`+method+`"}`))
	}
	defer func(n int) { mcpPage = n }(mcpPage)
	mcpPage = 10
	offered := func(res rpcResponse) (tools int, more bool) {
		list, _ := res.Result.(map[string]any)
		page, _ := list["tools"].([]map[string]any)
		_, more = list["nextCursor"]
		return len(page), more
	}
	res, _ := ask("tools/list")
	if n, more := offered(res); more || n <= mcpPage {
		t.Errorf("the program is offered %d tools, more to come %v", n, more)
	}
	app, _ := te.m.mcpMessage(ctx, svc, mcpClient{actor: te.actors["token"]}, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if n, more := offered(app); !more || n != mcpPage {
		t.Errorf("an app is offered %d tools at once, more to come %v", n, more)
	}
	if res, _ := ask("initialize"); !strings.Contains(string(mustJSON(res)), "the person who opened this terminal") {
		t.Errorf("the program is told %s", mustJSON(res))
	}

	closes := func(what, want string, change func()) {
		t.Helper()
		_, s := te.open(t, "ada", system.ProgramContinue)
		s.until(t, "Going on where you left off.")
		change()
		if got := s.closedWith(t); got != want {
			t.Errorf("%s closed the terminal with %q, want %q", what, got, want)
		}
		if res, ok := ask("tools/list"); !ok || res.Error == nil || string(res.ID) != "7" {
			t.Errorf("after %s the program was answered %+v", what, res)
		}
		if _, ok := te.m.answerProgram(ctx, svc, ada, terminal.ID, json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); ok {
			t.Errorf("after %s a notification was answered", what)
		}
	}
	closes("losing the permission", "You may no longer open this terminal.", func() {
		who.set(func(s *signIns) {
			s.grants["ada"] = []auth.Grant{{Role: auth.RoleReadOnly, Scope: store.ServerScope()}}
		})
	})
	who.set(func(s *signIns) { delete(s.grants, "ada") })
	closes("signing out", "The sign-in this terminal was opened with ended.", func() {
		who.set(func(s *signIns) { s.gone["ada"] = true })
	})
	who.set(func(s *signIns) { delete(s.gone, "ada") })
	closes("keeping the assistant to local models", msgLocalOnly, func() { te.settings(map[string]any{"localOnly": true}) })
	if code, body := te.do("ada", http.MethodPost, "/api/v1/ai/terminal-sessions", NewTerminalSession{}); code != http.StatusForbidden && code != http.StatusConflict {
		t.Errorf("opening it while only local models may be used = %d %s", code, body)
	}
	te.settings(map[string]any{"localOnly": false})
	closes("turning the module off", msgModuleOff, func() {
		if err := te.m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		who.set(func(s *signIns) { s.gone["ada"] = true })
	})
}

// otherKey is an OpenPGP key no vendor has.
func otherKey(t *testing.T) []byte {
	t.Helper()
	e, err := openpgp.NewEntity("Someone else", "", "release@vendor.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Serialize(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Tickets are for the session that asked, once, and nobody viewing the
// panel as someone else opens that person's terminal.
func TestTerminalTickets(t *testing.T) {
	te := newTerminalEnv(t)
	ada := te.person(t, "ada")
	te.person(t, "bo")
	te.e.MustApply(t, setUp(t, ada, TerminalSpec{AcceptTerms: true}))
	code, body := te.do("ada", http.MethodPost, "/api/v1/ai/terminal-sessions", NewTerminalSession{Start: system.ProgramContinue})
	var tk TerminalTicket
	if err := json.Unmarshal(body, &tk); code != http.StatusOK || err != nil {
		t.Fatalf("asking for the terminal = %d %s", code, body)
	}
	if code, body := te.do("bo", http.MethodGet, tk.URL, nil); code != http.StatusNotFound || !strings.Contains(string(body), "ai.terminal_ticket") {
		t.Errorf("someone else using the ticket = %d %s", code, body)
	}
	viewing := ada.Clone()
	viewing.Impersonator = "usr_admin"
	te.actors["viewing"] = viewing
	if code, body := te.do("viewing", http.MethodPost, "/api/v1/ai/terminal-sessions", NewTerminalSession{}); code != http.StatusForbidden {
		t.Errorf("opening it while viewing the panel as its person = %d %s", code, body)
	}
	if code, _ := te.do("owner", http.MethodPost, "/api/v1/ai/terminal-sessions", NewTerminalSession{}); code != http.StatusForbidden {
		t.Errorf("an account's owner opening one = %d", code)
	}
}

// The tools programs are let use without asking are those that change
// nothing, whichever modules are on, and those that are only ever previewed.
func TestToolsThatLookChangeNothing(t *testing.T) {
	raw, err := os.ReadFile("../../spec/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	tools, _ := catalogFrom(raw, generatedOperations(t))
	look := 0
	for _, tool := range tools {
		if !strings.HasPrefix(tool.Name, "get") && !strings.HasPrefix(tool.Name, "list") {
			continue
		}
		look++
		if tool.Mutating && !tool.Approval {
			t.Errorf("%s changes something and is named as if it didn't: programs would call it without asking their person", tool.Name)
		}
	}
	if look < 100 {
		t.Errorf("only %d tools look", look)
	}
	args := claudeArgs(shellhost.ProgramSession{Tools: []string{"/usr/bin/racksail", "program", "tools", "--session", "abc"}, Continue: true})
	want := []string{
		"--mcp-config", `{"mcpServers":{"racksail":{"type":"stdio","command":"/usr/bin/racksail","args":["program","tools","--session","abc"]}}}`,
		"--settings", `{"permissions":{"allow":["mcp__racksail__get*","mcp__racksail__list*","mcp__racksail__` + toolSearchDocs + `","mcp__racksail__` + toolDiagnose + `"]}}`,
		"--continue",
	}
	if !slices.Equal(args, want) {
		t.Errorf("the program starts with %q", args)
	}
}

// The service a terminal's program runs in: as its own user, with only its
// own directory to write to, the panel's state and the queues out of sight,
// and no more of the server's memory than its share.
func TestTerminalUnits(t *testing.T) {
	user := terminalUser("aiterm_1")
	if !system.ValidProgramUser(user) {
		t.Fatalf("%s isn't a program's user", user)
	}
	socket, service, err := terminalUnits(user, programClaudeCode, "/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	home := system.ProgramHome(user)
	for _, want := range []string{"ListenStream=" + system.ProgramSocket(user), "SocketMode=0600", "Service=" + user + ".service", "WantedBy=sockets.target"} {
		if !strings.Contains(string(socket), want+"\n") {
			t.Errorf("the socket lacks %s:\n%s", want, socket)
		}
	}
	// The socket is root's: what the program leaves running can't join a
	// later session, nor keep the host from ending.
	if strings.Contains(string(socket), "SocketUser") || strings.Contains(string(socket), "SocketGroup") {
		t.Errorf("the socket isn't root's alone:\n%s", socket)
	}
	for _, want := range []string{
		"ExecStart=/usr/bin/racksail program host --program claude-code --home " + home, "User=" + user, "Group=" + user,
		"BindPaths=" + home, "MemoryMax=4294967296", "NoNewPrivileges=yes", "ProtectSystem=strict",
		"OOMPolicy=continue", "TimeoutStopSec=5s", "StartLimitIntervalSec=60s", "StartLimitBurst=60",
	} {
		if !strings.Contains(string(service), want+"\n") {
			t.Errorf("the service lacks %s:\n%s", want, service)
		}
	}
	for _, hidden := range []string{system.StateDir, system.ProgramHomesDir + ":ro", spoolDir} {
		if !strings.Contains(string(service), hidden+":") && !strings.Contains(string(service), " "+hidden) && !strings.Contains(string(service), "="+hidden) {
			t.Errorf("the service sees %s:\n%s", hidden, service)
		}
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if strings.Contains(string(service), name) {
			t.Errorf("the service sets %s, which would come before the person's own sign-in", name)
		}
	}
}

// A repository is added once, signed by the vendor's own key: a key that
// isn't the pinned one is refused, and one that is there stays.
func TestProgramRepository(t *testing.T) {
	te := newTerminalEnv(t)
	in := ProgramInput{Program: programClaudeCode}
	for _, check := range []bool{true, false} {
		res, err := EnsureProgramRepository.Call(ctx, te.e.Agent, in, agent.CallOptions{Check: check})
		if err != nil || !res.Changed || len(res.Effects) != 1 || res.Effects[0].Source == "" {
			t.Errorf("adding the repository, only checking %v = %+v, %v", check, res, err)
		}
	}
	if res, err := EnsureProgramRepository.Call(ctx, te.e.Agent, in, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("adding it again = %+v, %v", res, err)
	}
	src := terminalPrograms[programClaudeCode].Source
	raw, err := te.e.Machine.Backend().Files.ReadFile(ctx, src.KeyPath(), 1<<20)
	if err != nil || string(raw) != string(vendorkey.Simulated().Armored()) {
		t.Errorf("the key apt checks the repository with = %q, %v", raw, err)
	}

	other := newTerminalEnv(t)
	other.e.Machine.SetDownload(terminalPrograms[programClaudeCode].Key.URL, otherKey(t))
	if _, err := EnsureProgramRepository.Call(ctx, other.e.Agent, in, agent.CallOptions{}); !ErrVendorKey.Is(err) {
		t.Errorf("a repository whose key isn't the vendor's: %v", err)
	}
	if _, err := other.e.Machine.Backend().Files.Stat(ctx, src.KeyPath()); err == nil {
		t.Error("a key that isn't the vendor's was kept")
	}
}

// What programs keep for their people isn't in the snapshots of the system,
// where a sign-in somebody removed would stay for weeks, and a server
// without Btrfs keeps it as well.
func TestTerminalHomesStayOutOfSnapshots(t *testing.T) {
	user := terminalUser("aiterm_1")
	home := system.ProgramHome(user)
	for _, btrfs := range []bool{true, false} {
		te := newTerminalEnv(t)
		sys := te.e.Machine.Backend()
		subvolume := func() bool {
			t.Helper()
			list, err := sys.Btrfs.Subvolumes(ctx, "/")
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(list, func(sv system.Subvolume) bool { return sv.Path == system.ProgramHomesDir })
		}
		if !btrfs {
			te.e.Machine.FailNext("btrfs.create_subvolume", system.ProgramHomesDir, errors.New("not on Btrfs"))
		}
		if _, err := agent.EnsureUser.Call(ctx, te.e.Agent, agent.EnsureUserInput{Name: user, System: true, Locked: true, Home: home}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		in := TerminalHome{User: user}
		if _, err := EnsureTerminalHome.Call(ctx, te.e.Agent, in, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if subvolume() != btrfs {
			t.Errorf("the homes are in a subvolume of their own: %t, want %t", !btrfs, btrfs)
		}
		if fi, err := sys.Files.Stat(ctx, system.ProgramHomesDir); err != nil || fi.Owner != "root" || fi.Perm() != 0o755 {
			t.Errorf("the directory of the homes = %+v, %v", fi, err)
		}
		if err := sys.Files.WriteFile(ctx, home+"/.credentials.json", []byte("{}"), 0o600, system.Owner{User: user, Group: user}); err != nil {
			t.Fatal(err)
		}
		if btrfs {
			res, err := agent.SnapshotPaths.Call(ctx, te.e.Agent, agent.SnapshotPathsInput{Paths: []string{"/usr", "/var/lib"}, Label: "update_1"}, agent.CallOptions{})
			if err != nil || len(res.Snapshots) != 1 {
				t.Fatalf("snapshots before an update = %+v, %v", res, err)
			}
			if _, err := sys.Files.Stat(ctx, res.Snapshots[0].Path+system.ProgramHomesDir); err != nil {
				t.Errorf("the snapshot isn't of the system: %v", err)
			}
			if _, err := sys.Files.Stat(ctx, res.Snapshots[0].Path+home); !errors.Is(err, system.ErrNotFound) {
				t.Errorf("the snapshot has the terminal's directory: %v", err)
			}
		}
		if _, err := RemoveTerminalHome.Call(ctx, te.e.Agent, in, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := sys.Files.Stat(ctx, system.ProgramHomesDir); !errors.Is(err, system.ErrNotFound) || subvolume() {
			t.Errorf("the directory of the homes is left: %v", err)
		}
	}
}

// A directory that is there already, as after installing the server again
// with the data kept, goes to the terminal's user whole, and links in it
// aren't followed.
func TestTerminalHomeChangesHands(t *testing.T) {
	te := newTerminalEnv(t)
	files := te.e.Machine.Backend().Files
	user := terminalUser("aiterm_1")
	home := system.ProgramHome(user)
	if _, err := agent.EnsureUser.Call(ctx, te.e.Agent, agent.EnsureUserInput{Name: user, System: true, Locked: true, Home: home}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{system.ProgramHomesDir, home, home + "/.claude"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, home+"/.claude/.credentials.json", []byte("{}"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, "/etc/outside", []byte("x"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "/etc/outside", home+"/link"); err != nil {
		t.Fatal(err)
	}
	in := TerminalHome{User: user}
	if res, err := EnsureTerminalHome.Call(ctx, te.e.Agent, in, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("taking the directory over = %+v, %v", res, err)
	}
	for _, p := range []string{home, home + "/.claude", home + "/.claude/.credentials.json"} {
		if fi, err := files.Stat(ctx, p); err != nil || fi.Owner != user {
			t.Errorf("%s = %+v, %v", p, fi, err)
		}
	}
	if fi, err := files.Stat(ctx, home); err != nil || fi.Perm() != 0o700 {
		t.Errorf("the directory = %+v, %v", fi, err)
	}
	if fi, err := files.Stat(ctx, "/etc/outside"); err != nil || fi.Owner != "root" {
		t.Errorf("what a link in it points at = %+v, %v", fi, err)
	}
	if res, err := EnsureTerminalHome.Call(ctx, te.e.Agent, in, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("a second time = %+v, %v", res, err)
	}
	if _, err := EnsureTerminalHome.Call(ctx, te.e.Agent, TerminalHome{User: "racksail-llama"}, agent.CallOptions{}); err == nil {
		t.Error("a directory for a user that isn't a terminal's was made")
	}
}
