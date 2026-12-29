package files

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/webterm"
)

// drawingConsole is a shell running a program that keeps drawing, as top
// or tail -f does, which hands on what is typed in it.
type drawingConsole struct {
	closed chan struct{}
	once   sync.Once
	typed  chan string
}

func newDrawingConsole() *drawingConsole {
	return &drawingConsole{closed: make(chan struct{}), typed: make(chan string, 16)}
}

func (c *drawingConsole) Read(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, io.EOF
	case <-time.After(2 * time.Millisecond):
	}
	return copy(p, "\x1b[H\x1b[2Jtop - 12:00:00 up 3 days, load average: 0.08, 0.03, 0.01\r\n"), nil
}

func (c *drawingConsole) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, io.ErrClosedPipe
	case c.typed <- string(p):
	}
	return len(p), nil
}

func (c *drawingConsole) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *drawingConsole) Resize(cols, rows int) error { return nil }

// oneConsole opens the same console for every terminal.
type oneConsole struct{ con system.Console }

func (o oneConsole) Terminal(context.Context, agent.TerminalInput) (system.Console, error) {
	return o.con, nil
}

// handClock is a clock a test moves by hand.
type handClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *handClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *handClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A terminal nobody types in closes after the idle time the settings give,
// whatever it keeps showing: a program that keeps drawing would otherwise
// keep a root terminal someone walked away from open for ever. Resizing it
// and messages that aren't typing don't count; typing does.
func TestIdleTerminalsClose(t *testing.T) {
	m := New()
	clock := &handClock{now: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	m.terminals.now, m.terminals.idleCheck = clock.Now, 5*time.Millisecond
	con := newDrawingConsole()
	actor := &auth.Actor{Type: auth.ActorUser, ID: "user_ada", Name: "ada", UserName: "ada", SessionID: "s1"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.serveTerminal(w, r, &modules.Services{}, oneConsole{con}, ticket{kind: terminalRoot, cols: 80, rows: 24}, actor)
	}))
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	shown := make(chan struct{}, 1)
	closed := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				closed <- err
				return
			}
			select {
			case shown <- struct{}{}:
			default:
			}
		}
	}()
	send := func(msg string) {
		t.Helper()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	stillOpen := func(when string) {
		t.Helper()
		<-shown
		select {
		case err := <-closed:
			t.Fatalf("%s, the terminal closed: %v", when, err)
		case <-time.After(60 * time.Millisecond):
		}
	}
	stillOpen("at first")

	// Ten minutes of drawing, a resize and a message that isn't typing.
	send(`{"type":"resize","cols":120,"rows":40}`)
	send(`not a message`)
	clock.Add(10 * time.Minute)
	stillOpen("ten minutes in")

	// Typing keeps it open for another idle time.
	send(`{"type":"input","data":"q"}`)
	select {
	case got := <-con.typed:
		if got != "q" {
			t.Fatalf("typed %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("what was typed never reached the shell")
	}
	clock.Add(10 * time.Minute)
	stillOpen("ten minutes after typing")
	send(`{"type":"resize","cols":100,"rows":30}`)
	clock.Add(5*time.Minute + time.Second)

	select {
	case err := <-closed:
		var ce *websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.CloseNormalClosure || !strings.Contains(ce.Text, "idle for 15 minutes") {
			t.Errorf("the terminal closed with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal stayed open fifteen minutes after anyone typed")
	}
	var log []TerminalSession
	for deadline := time.Now().Add(5 * time.Second); ; {
		if log, err = m.sessionLog().List(ctx, sessionQuery{All: true}); err != nil {
			t.Fatal(err)
		}
		if len(log) == 1 && !log[0].Ended.IsZero() || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(log) != 1 || log[0].Reason != "idle" || log[0].In != 1 || log[0].Out == 0 || log[0].Ended.Sub(log[0].Started) != 25*time.Minute+time.Second {
		t.Errorf("log = %+v", log)
	}
}

// people is the panel's directory of users as far as open terminals ask
// it: whether the sign-in a terminal was opened with still works, from
// where it was opened, the grants its person has now, and that they worked
// in it. It announces every change a test makes, as the panel's identity
// does.
type people struct {
	mu     sync.Mutex
	ended  map[string]bool
	grants map[store.ID][]auth.Grant
	worked int
	// gone are the people removed, keptOut the addresses an address rule
	// keeps out, and failing what reading anyone fails with, as when the
	// directory is busy for a moment.
	gone    map[store.ID]bool
	keptOut map[string]bool
	failing error
	changed chan struct{}
}

func newPeople(actors ...*auth.Actor) *people {
	p := &people{ended: map[string]bool{}, grants: map[store.ID][]auth.Grant{}, gone: map[store.ID]bool{}, keptOut: map[string]bool{}}
	for _, a := range actors {
		p.grants[a.ID] = a.Grants
	}
	return p
}

func (p *people) User(_ context.Context, id store.ID) (auth.DirectoryUser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.failing != nil:
		return auth.DirectoryUser{}, p.failing
	case p.gone[id]:
		return auth.DirectoryUser{}, store.ErrNotFound.New("what", string(id))
	}
	return auth.DirectoryUser{ID: id, Username: string(id), Grants: p.grants[id]}, nil
}

func (p *people) Members(context.Context, store.ID) ([]auth.DirectoryUser, error) { return nil, nil }

func (p *people) SSHKeys(context.Context, store.ID) ([]auth.SSHKey, error) { return nil, nil }

// SignedIn counts what it can't read as signed out, as the panel's
// directory does.
func (p *people) SignedIn(_ context.Context, actor *auth.Actor) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.failing == nil && !p.ended[actor.SessionID] && !p.gone[actor.Person()]
}

func (p *people) Current(_ context.Context, actor *auth.Actor) (*auth.Actor, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.failing != nil:
		return nil, p.failing
	case p.ended[actor.SessionID], p.gone[actor.Person()], p.keptOut[actor.IP]:
		return nil, nil
	}
	now := actor.Clone()
	now.Grants = p.grants[actor.Person()]
	return now, nil
}

func (p *people) Changed() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.changed == nil {
		p.changed = make(chan struct{})
	}
	return p.changed
}

func (p *people) RecordActivity(context.Context, *auth.Actor) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.worked++
}

// set changes the directory and announces the change.
func (p *people) set(f func(p *people)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
	if p.changed != nil {
		close(p.changed)
		p.changed = nil
	}
}

// watched is an open terminal whose output a test reads as it comes.
type watched struct {
	shown  chan string
	closed chan error
}

// watch reads what a terminal shows until it closes.
func watch(conn *websocket.Conn) *watched {
	w := &watched{shown: make(chan string, 1024), closed: make(chan error, 1)}
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				w.closed <- err
				return
			}
			select {
			case w.shown <- string(data):
			default:
			}
		}
	}()
	return w
}

// until waits for the terminal to show want.
func (w *watched) until(t *testing.T, want string) {
	t.Helper()
	var out strings.Builder
	for !strings.Contains(out.String(), want) {
		select {
		case s := <-w.shown:
			out.WriteString(s)
		case err := <-w.closed:
			t.Fatalf("the terminal closed after showing %q: %v", out.String(), err)
		case <-time.After(5 * time.Second):
			t.Fatalf("the terminal showed %q", out.String())
		}
	}
}

// open fails when the terminal closes within a moment.
func (w *watched) open(t *testing.T, when string) {
	t.Helper()
	select {
	case err := <-w.closed:
		t.Fatalf("%s, the terminal closed: %v", when, err)
	case <-time.After(100 * time.Millisecond):
	}
}

// closedWith waits for the terminal to close and returns what its close
// frame says.
func (w *watched) closedWith(t *testing.T) string {
	t.Helper()
	select {
	case err := <-w.closed:
		var ce *websocket.CloseError
		if !errors.As(err, &ce) {
			t.Fatalf("the terminal closed with %v", err)
		}
		return ce.Text
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal stayed open")
	}
	return ""
}

// openTerminal asks the panel at url for a terminal, the test account's
// shell or the root terminal, and joins it.
func (e *testEnv) openTerminal(t *testing.T, url string, root bool) (*websocket.Conn, *watched) {
	t.Helper()
	var tk TerminalTicket
	path, body := "/api/v1/files/terminals", map[string]any{"account": e.scope.ID}
	if root {
		path, body = "/api/v1/files/terminals/root", map[string]any{}
	}
	if code := call(t, http.MethodPost, url+path, body, &tk); code != http.StatusOK {
		t.Fatalf("ticket = %d", code)
	}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(url, "http")+tk.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, watch(conn)
}

// setFilesSettings changes the module's settings, as an admin would.
func (e *testEnv) setFilesSettings(t *testing.T, values map[string]any) {
	t.Helper()
	id, ok := e.Manager.Resource("files")
	if !ok {
		t.Fatal("the module has no resource")
	}
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	if spec.Settings == nil {
		spec.Settings = map[string]any{}
	}
	maps.Copy(spec.Settings, values)
	e.apply(t, changeset.Change{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)})
}

// An open terminal closes once it couldn't be opened any more: the root
// terminal once it is turned off or its person loses the permission, an
// account's shell once its person loses the permission, signs out or has
// the session ended, an address rule keeps out the address it was opened
// from, or once the account's shell access goes. Each says why, in its
// close frame and in the terminal log. Typing in a terminal counts as
// working in the session it was opened with.
func TestTerminalsCloseOnceTheyCouldntOpen(t *testing.T) {
	e := newEnv(t)
	e.mod.terminals.idleCheck = 5 * time.Millisecond
	owner, admin := e.owner(), e.admin()
	dir := newPeople(owner, admin)
	e.Services.Identity = dir
	e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
	open := func(actor *auth.Actor, root bool) (*websocket.Conn, *watched) {
		t.Helper()
		return e.openTerminal(t, e.apiServer(t, actor).URL, root)
	}

	// The root terminal, turned off in the settings.
	_, w := open(admin, true)
	w.until(t, "login: ")
	e.setFilesSettings(t, map[string]any{"rootTerminal": false})
	if got := w.closedWith(t); got != msgRootOff {
		t.Errorf("turning the root terminal off closed it with %q", got)
	}
	e.setFilesSettings(t, map[string]any{"rootTerminal": true})

	// The root terminal of someone who lost the permission.
	_, w = open(admin, true)
	w.until(t, "login: ")
	dir.set(func(p *people) { p.grants[admin.ID] = nil })
	if got := w.closedWith(t); got != webterm.MsgDenied {
		t.Errorf("taking the permission away closed the root terminal with %q", got)
	}

	// An account's shell, once its person typed in it, then signed out.
	conn, w := open(owner, false)
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"input","data":"pwd\r"}`)); err != nil {
		t.Fatal(err)
	}
	w.until(t, "/srv/racksail/accounts/"+e.slug)
	w.open(t, "after typing")
	dir.set(func(p *people) {
		if p.worked == 0 {
			t.Error("typing in the terminal didn't count as working in its session")
		}
		p.ended[owner.SessionID] = true
	})
	if got := w.closedWith(t); got != webterm.MsgSignedOut {
		t.Errorf("signing out closed the shell with %q", got)
	}
	dir.set(func(p *people) { delete(p.ended, owner.SessionID) })

	// An account's shell opened from an address an address rule then
	// keeps out.
	from := owner.Clone()
	from.IP = "203.0.113.7"
	_, w = open(from, false)
	w.open(t, "at first")
	dir.set(func(p *people) { p.keptOut[from.IP] = true })
	if got := w.closedWith(t); got != webterm.KeptOut(from.IP) {
		t.Errorf("keeping its address out closed the shell with %q", got)
	}
	dir.set(func(p *people) { delete(p.keptOut, from.IP) })

	// An account's shell whose person lost the permission.
	_, w = open(owner, false)
	w.open(t, "at first")
	dir.set(func(p *people) { p.grants[owner.ID] = nil })
	if got := w.closedWith(t); got != webterm.MsgDenied {
		t.Errorf("taking the permission away closed the shell with %q", got)
	}
	dir.set(func(p *people) { p.grants[owner.ID] = owner.Grants })

	// An account's shell once the account's shell access goes.
	_, w = open(owner, false)
	w.open(t, "at first")
	shell, err := e.mod.shellOf(ctx, e.Store, e.scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.apply(t, changeset.Change{Op: changeset.OpDelete, Kind: kindShell, ID: shell.ID})
	if got := w.closedWith(t); got != msgNoShell {
		t.Errorf("turning shell access off closed the shell with %q", got)
	}

	var log []TerminalSession
	for deadline := time.Now().Add(5 * time.Second); ; {
		if log, err = e.mod.sessionLog().List(ctx, sessionQuery{All: true}); err != nil {
			t.Fatal(err)
		}
		ended := 0
		for _, s := range log {
			if !s.Ended.IsZero() {
				ended++
			}
		}
		if ended == 6 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var reasons []string
	for _, s := range log {
		reasons = append(reasons, s.Reason)
	}
	slices.Sort(reasons)
	if want := []string{webterm.ReasonDenied, webterm.ReasonDenied, webterm.ReasonKeptOut, reasonNoShell, reasonRootOff, webterm.ReasonSignedOut}; !slices.Equal(reasons, want) {
		t.Errorf("the log says the terminals closed for %v", reasons)
	}
}

// owners says which reseller the test's account belongs to, and can fail to
// tell for a moment, as when the store is busy.
type owners struct {
	mu       sync.Mutex
	reseller store.ID
	failing  error
}

func (o *owners) ResellerOf(context.Context, store.ID) (store.ID, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.reseller, o.failing
}

func (o *owners) set(reseller store.ID, failing error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reseller, o.failing = reseller, failing
}

// A check that can't read who opened a terminal, as when the directory of
// users is busy for a moment, keeps the terminal open until a check can,
// and takes that for neither the person signing out nor their keeping the
// grants they had: once the directory answers again, the terminal closes
// as denied when they lost the permission meanwhile, and as signed out
// once they are gone. So does a check that can't tell whether a reseller's
// grant still reaches the account.
func TestTerminalsWaitForTheirPersonToBeRead(t *testing.T) {
	e := newEnv(t)
	e.mod.terminals.idleCheck = 5 * time.Millisecond
	owner := e.owner()
	dir := newPeople(owner)
	e.Services.Identity = dir
	e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
	srv := e.apiServer(t, owner)

	_, w := e.openTerminal(t, srv.URL, false)
	w.open(t, "at first")
	dir.set(func(p *people) {
		p.failing = errors.New("the directory is busy")
		p.grants[owner.ID] = nil
	})
	w.open(t, "while the directory couldn't be read")
	dir.set(func(p *people) { p.failing = nil })
	if got := w.closedWith(t); got != webterm.MsgDenied {
		t.Errorf("once the directory answered that the permission went, the shell closed with %q", got)
	}

	dir.set(func(p *people) { p.grants[owner.ID] = owner.Grants })
	_, w = e.openTerminal(t, srv.URL, false)
	w.open(t, "at first")
	dir.set(func(p *people) { p.gone[owner.ID] = true })
	if got := w.closedWith(t); got != webterm.MsgSignedOut {
		t.Errorf("removing the person closed the shell with %q", got)
	}

	// A reseller's shell in their customer's account, while whose the
	// account is can't be read.
	authz, ok := e.Services.Authorizer.(*auth.RoleAuthorizer)
	if !ok {
		t.Fatalf("the panel's authorizer is a %T", e.Services.Authorizer)
	}
	rsl := store.NewID("rsl")
	accounts := &owners{reseller: rsl}
	authz.SetOwnership(accounts)
	reseller := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "reseller", Source: auth.SourceUI, SessionID: "s4",
		Grants: []auth.Grant{{Role: auth.RoleReseller, Scope: store.ResellerScope(rsl)}}}
	dir.set(func(p *people) { p.grants[reseller.ID] = reseller.Grants })
	_, w = e.openTerminal(t, e.apiServer(t, reseller).URL, false)
	w.open(t, "at first")
	accounts.set("", errors.New("the store is busy"))
	w.open(t, "while whose the account is couldn't be read")
	accounts.set(store.NewID("rsl"), nil)
	if got := w.closedWith(t); got != webterm.MsgDenied {
		t.Errorf("once the account turned out to be another reseller's, the shell closed with %q", got)
	}
}

// credentials keeps the panel's sign-ins in memory, as its identity keeps
// them in the panel's database, and fails to read sessions while busy, as
// the database does for a moment now and then.
type credentials struct {
	identity.Store
	busy atomic.Bool
}

func (c *credentials) Session(ctx context.Context, id store.ID) (*identity.Session, error) {
	if c.busy.Load() {
		return nil, errors.New("the panel's database is busy")
	}
	return c.Store.Session(ctx, id)
}

// panelIdentity is the panel's identity with the test's people, whose
// sign-ins open terminals follow.
type panelIdentity struct {
	*identity.Service
	creds *credentials
}

// useIdentity gives the panel its identity, with the people in its store.
func (e *testEnv) useIdentity() *panelIdentity {
	creds := &credentials{Store: identity.NewMemory()}
	svc := identity.New(identity.Options{Store: creds, Resources: e.Store, Authorizer: e.Services.Authorizer, Log: slog.New(slog.DiscardHandler)})
	e.Services.Identity = svc.Directory()
	return &panelIdentity{Service: svc, creds: creds}
}

// signIn adds someone with a grant, at home in scope, and signs them in
// with their password from address, returning them as the panel signs in
// their requests.
func (p *panelIdentity) signIn(t *testing.T, e *testEnv, name, address string, home store.Scope, grant auth.Grant) *auth.Actor {
	t.Helper()
	const password = "tangerine kettle orbit"
	id := store.NewID(identity.UserKind.Info().Prefix)
	spec := identity.UserSpec{Username: name, Grants: []auth.Grant{grant}}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: identity.UserKind.Name(), Scope: home}, Spec: modulestest.JSON(t, spec)})
	}); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword(ctx, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.creds.SetPassword(ctx, id, hash, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	client := auth.Client{IP: address}
	res, err := p.SignIn(ctx, identity.SignInInput{Username: name, Password: password}, "", client)
	if err != nil || res.Issued == nil {
		t.Fatalf("signing in as %s = %+v, %v", name, res, err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
	r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: res.Issued.Secret})
	actor, err := p.Authenticate(auth.WithClient(ctx, client), r)
	if err != nil || actor == nil {
		t.Fatalf("authenticating %s = %+v, %v", name, actor, err)
	}
	return actor
}

// An open terminal follows the sign-in it was opened with as the panel's
// identity has live streams follow theirs: soon after the sign-in policy
// comes to keep out the address it was opened from, or its person signs
// out, it closes without waiting for its next look; and it closes once the
// person's own allowed addresses leave that address out. Each says why.
func TestTerminalsFollowTheirSignIn(t *testing.T) {
	const from = "198.51.100.7"
	keptOut := identity.SignInPolicySpec{AllowFrom: []string{"192.0.2.0/24"}}

	t.Run("announced", func(t *testing.T) {
		e := newEnv(t)
		// Only the identity announcing a change closes a terminal in time.
		e.mod.terminals.idleCheck, e.mod.terminals.settle = time.Hour, 5*time.Millisecond
		ids := e.useIdentity()
		e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
		pat := ids.signIn(t, e, "pat", from, e.scope, auth.Grant{Role: auth.RoleOwner, Scope: e.scope})
		ada := ids.signIn(t, e, "ada", from, store.ServerScope(), auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope()})
		shell, root := e.apiServer(t, pat), e.apiServer(t, ada)
		// A terminal that shows something follows the sign-in already.
		answered := func(conn *websocket.Conn, w *watched) {
			t.Helper()
			if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"input","data":"pwd\r"}`)); err != nil {
				t.Fatal(err)
			}
			w.until(t, "/srv/racksail/accounts/"+e.slug)
		}

		conn, w := e.openTerminal(t, shell.URL, false)
		_, rw := e.openTerminal(t, root.URL, true)
		rw.until(t, "login: ")
		answered(conn, w)
		ids.SetPolicy(keptOut)
		for name, w := range map[string]*watched{"shell": w, "root terminal": rw} {
			if got := w.closedWith(t); got != webterm.KeptOut(from) {
				t.Errorf("a sign-in policy keeping its address out closed the %s with %q", name, got)
			}
		}
		ids.SetPolicy(identity.SignInPolicySpec{})

		conn, w = e.openTerminal(t, shell.URL, false)
		answered(conn, w)
		if err := ids.SignOut(ctx, pat); err != nil {
			t.Fatal(err)
		}
		if got := w.closedWith(t); got != webterm.MsgSignedOut {
			t.Errorf("signing out closed the shell with %q", got)
		}
	})

	t.Run("the person's allowed addresses", func(t *testing.T) {
		e := newEnv(t)
		e.mod.terminals.idleCheck = 5 * time.Millisecond
		ids := e.useIdentity()
		e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
		pat := ids.signIn(t, e, "pat", from, e.scope, auth.Grant{Role: auth.RoleOwner, Scope: e.scope})
		_, w := e.openTerminal(t, e.apiServer(t, pat).URL, false)
		w.open(t, "at first")
		u, err := identity.UserKind.Get(ctx, e.Store, pat.ID)
		if err != nil {
			t.Fatal(err)
		}
		u.Spec.AllowFrom = keptOut.AllowFrom
		r, err := identity.UserKind.Encode(u)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Update(ctx, r) }); err != nil {
			t.Fatal(err)
		}
		if got := w.closedWith(t); got != webterm.KeptOut(from) {
			t.Errorf("leaving its address out of the person's own closed the shell with %q", got)
		}
	})

	t.Run("can't tell", func(t *testing.T) {
		e := newEnv(t)
		e.mod.terminals.idleCheck = 5 * time.Millisecond
		ids := e.useIdentity()
		e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
		pat := ids.signIn(t, e, "pat", from, e.scope, auth.Grant{Role: auth.RoleOwner, Scope: e.scope})
		_, w := e.openTerminal(t, e.apiServer(t, pat).URL, false)
		w.open(t, "at first")
		ids.creds.busy.Store(true)
		w.open(t, "while the panel's database is busy")
		ids.creds.busy.Store(false)
		w.open(t, "once the panel's database answers again")
		if err := ids.SignOut(ctx, pat); err != nil {
			t.Fatal(err)
		}
		if got := w.closedWith(t); got != webterm.MsgSignedOut {
			t.Errorf("signing out closed the shell with %q", got)
		}
	})
}

// An open terminal closes when the panel stops, saying so, and the log
// says it was stopped.
func TestTerminalsCloseWhenThePanelStops(t *testing.T) {
	e := newEnv(t)
	e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
	panel := api.New(api.Options{Auth: auth.DevAuthenticator{}, Log: slog.New(slog.DiscardHandler)})
	e.mod.RegisterAPI(panel.API(), e.Services)
	srv := httptest.NewServer(panel.Handler())
	t.Cleanup(srv.Close)
	_, w := e.openTerminal(t, srv.URL, false)
	w.open(t, "at first")
	panel.Close()
	if got := w.closedWith(t); got != webterm.MsgStopping {
		t.Errorf("the panel stopping closed the shell with %q", got)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		log, err := e.mod.sessionLog().List(ctx, sessionQuery{All: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(log) == 1 && log[0].Reason == webterm.ReasonStopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log says %+v", log)
		}
	}
}

// busySettings is the panel's store, whose reads of the module's settings
// fail while it is busy, as the panel's database's do for a moment now and
// then.
type busySettings struct {
	store.Store
	module store.ID
	busy   atomic.Bool
}

func (b *busySettings) Get(ctx context.Context, id store.ID) (*store.Resource, error) {
	if id == b.module && b.busy.Load() {
		return nil, errors.New("the panel's database is busy")
	}
	return b.Store.Get(ctx, id)
}

// Settings that can't be read say nothing of an open terminal's idle time:
// it waits for them, rather than taking the default for theirs.
func TestTerminalsWaitForTheirIdleTime(t *testing.T) {
	e := newEnv(t)
	clock := &handClock{now: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	e.mod.terminals.now, e.mod.terminals.idleCheck = clock.Now, 5*time.Millisecond
	e.setFilesSettings(t, map[string]any{"terminalIdleMinutes": 60})
	id, ok := e.Manager.Resource("files")
	if !ok {
		t.Fatal("the module has no resource")
	}
	srv := e.apiServer(t, e.admin())
	// The module reads its settings through the services it was given
	// last, which serving its operations gives it too.
	settings := &busySettings{Store: e.Store, module: id}
	svc := *e.Services
	svc.Store = settings
	e.mod.use(&svc)

	_, w := e.openTerminal(t, srv.URL, true)
	w.until(t, "login: ")
	settings.busy.Store(true)
	clock.Add(defaultSettings.idleTimeout() + time.Minute)
	w.open(t, "past the default idle time while the settings couldn't be read")
	settings.busy.Store(false)
	w.open(t, "once the settings could be read again")
	clock.Add(time.Hour)
	if got := w.closedWith(t); !strings.Contains(got, "idle for 60 minutes") {
		t.Errorf("the terminal closed with %q", got)
	}
}

// plainDirectory knows the panel's users but not their sign-ins.
type plainDirectory struct{}

func (plainDirectory) User(_ context.Context, id store.ID) (auth.DirectoryUser, error) {
	return auth.DirectoryUser{}, store.ErrNotFound.New("what", string(id))
}

func (plainDirectory) Members(context.Context, store.ID) ([]auth.DirectoryUser, error) {
	return nil, nil
}

func (plainDirectory) SSHKeys(context.Context, store.ID) ([]auth.SSHKey, error) { return nil, nil }

// The person a terminal was opened for is who the panel's identity says
// signing in again would make them now, as it says for live streams: with
// the grants they have now, and nobody once they signed out, were removed
// or an address rule keeps out where the terminal was opened from. What
// keeps that from being told is told apart from all of those. Without the
// identity to ask, they are as they were.
func TestTerminalsReadTheirPersonAsTheyAreNow(t *testing.T) {
	user := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "pat", SessionID: "s1", IP: "203.0.113.7",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope("acct_1")}}}
	dir := newPeople(user)
	svc := &modules.Services{Identity: dir}
	read := func(actor *auth.Actor) (*auth.Actor, error) {
		t.Helper()
		return webterm.Current(ctx, svc.Identity, actor)
	}

	now, err := read(user)
	if err != nil || now == nil || len(now.Grants) != 1 {
		t.Fatalf("someone signed in = %+v, %v", now, err)
	}
	dir.set(func(p *people) { p.grants[user.ID] = nil })
	if now, err := read(user); err != nil || now == nil || len(now.Grants) != 0 {
		t.Errorf("someone whose grants went = %+v, %v", now, err)
	}
	dir.set(func(p *people) { p.failing = errors.New("the directory is busy") })
	if now, err := read(user); err == nil || now != nil {
		t.Errorf("someone the directory couldn't read = %+v, %v", now, err)
	}
	dir.set(func(p *people) {
		p.failing = nil
		p.gone[user.ID] = true
	})
	if now, err := read(user); err != nil || now != nil {
		t.Errorf("someone removed = %+v, %v", now, err)
	}
	dir.set(func(p *people) {
		delete(p.gone, user.ID)
		p.ended[user.SessionID] = true
	})
	if now, err := read(user); err != nil || now != nil {
		t.Errorf("someone signed out = %+v, %v", now, err)
	}
	dir.set(func(p *people) {
		delete(p.ended, user.SessionID)
		p.keptOut[user.IP] = true
	})
	if now, err := read(user); err != nil || now != nil {
		t.Errorf("someone an address rule keeps out = %+v, %v", now, err)
	}

	for name, svc := range map[string]*modules.Services{"no directory": {}, "a directory that doesn't follow sign-ins": {Identity: plainDirectory{}}} {
		if now, err := webterm.Current(ctx, svc.Identity, user); err != nil || now != user {
			t.Errorf("with %s, someone = %+v, %v", name, now, err)
		}
	}
}

// An open terminal follows the idle time the settings give now, not the
// one they gave when it opened.
func TestTerminalsFollowTheIdleTime(t *testing.T) {
	e := newEnv(t)
	clock := &handClock{now: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	e.mod.terminals.now, e.mod.terminals.idleCheck = clock.Now, 5*time.Millisecond
	admin := e.admin()
	srv := e.apiServer(t, admin)
	var tk TerminalTicket
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/files/terminals/root", map[string]any{}, &tk); code != http.StatusOK {
		t.Fatalf("ticket = %d", code)
	}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+tk.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w := watch(conn)
	w.until(t, "login: ")
	e.setFilesSettings(t, map[string]any{"terminalIdleMinutes": 2})
	clock.Add(2*time.Minute + time.Second)
	if got := w.closedWith(t); !strings.Contains(got, "idle for 2 minutes") {
		t.Errorf("the terminal closed with %q", got)
	}
}
