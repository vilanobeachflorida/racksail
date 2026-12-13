package files

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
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
// it: whether the sign-in a terminal was opened with still works, the
// grants its person has now, and that they worked in it.
type people struct {
	mu     sync.Mutex
	ended  map[string]bool
	grants map[store.ID][]auth.Grant
	worked int
	// gone are the people removed, and failing what reading anyone
	// fails with, as when the directory is busy for a moment.
	gone    map[store.ID]bool
	failing error
}

func newPeople(actors ...*auth.Actor) *people {
	p := &people{ended: map[string]bool{}, grants: map[store.ID][]auth.Grant{}, gone: map[store.ID]bool{}}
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

func (p *people) SignedIn(_ context.Context, actor *auth.Actor) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.ended[actor.SessionID]
}

func (p *people) RecordActivity(context.Context, *auth.Actor) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.worked++
}

func (p *people) set(f func(p *people)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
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
// the session ended, or once the account's shell access goes. Each says
// why, in its close frame and in the terminal log. Typing in a terminal
// counts as working in the session it was opened with.
func TestTerminalsCloseOnceTheyCouldntOpen(t *testing.T) {
	e := newEnv(t)
	e.mod.terminals.idleCheck = 5 * time.Millisecond
	owner, admin := e.owner(), e.admin()
	dir := newPeople(owner, admin)
	e.Services.Identity = dir
	e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
	open := func(actor *auth.Actor, root bool) (*websocket.Conn, *watched) {
		t.Helper()
		srv := e.apiServer(t, actor)
		var tk TerminalTicket
		path, body := "/api/v1/files/terminals", map[string]any{"account": e.scope.ID}
		if root {
			path, body = "/api/v1/files/terminals/root", map[string]any{}
		}
		if code := call(t, http.MethodPost, srv.URL+path, body, &tk); code != http.StatusOK {
			t.Fatalf("ticket = %d", code)
		}
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+tk.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn, watch(conn)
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
	if got := w.closedWith(t); got != msgDenied {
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
	if got := w.closedWith(t); got != msgSignedOut {
		t.Errorf("signing out closed the shell with %q", got)
	}
	dir.set(func(p *people) { delete(p.ended, owner.SessionID) })

	// An account's shell whose person lost the permission.
	_, w = open(owner, false)
	w.open(t, "at first")
	dir.set(func(p *people) { p.grants[owner.ID] = nil })
	if got := w.closedWith(t); got != msgDenied {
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
		if ended == 5 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var reasons []string
	for _, s := range log {
		reasons = append(reasons, s.Reason)
	}
	slices.Sort(reasons)
	if want := []string{reasonDenied, reasonDenied, reasonNoShell, reasonRootOff, reasonSignedOut}; !slices.Equal(reasons, want) {
		t.Errorf("the log says the terminals closed for %v", reasons)
	}
}

// A check that can't read who opened a terminal, as when the directory of
// users is busy for a moment, keeps the terminal open until a check can,
// and takes that for neither the person signing out nor their keeping the
// grants they had: once the directory answers again, the terminal closes
// as denied when they lost the permission meanwhile, and as signed out
// once they are gone.
func TestTerminalsWaitForTheirPersonToBeRead(t *testing.T) {
	e := newEnv(t)
	e.mod.terminals.idleCheck = 5 * time.Millisecond
	owner := e.owner()
	dir := newPeople(owner)
	e.Services.Identity = dir
	e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{})})
	srv := e.apiServer(t, owner)
	open := func() *watched {
		t.Helper()
		var tk TerminalTicket
		if code := call(t, http.MethodPost, srv.URL+"/api/v1/files/terminals", map[string]any{"account": e.scope.ID}, &tk); code != http.StatusOK {
			t.Fatalf("ticket = %d", code)
		}
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+tk.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return watch(conn)
	}

	w := open()
	w.open(t, "at first")
	dir.set(func(p *people) {
		p.failing = errors.New("the directory is busy")
		p.grants[owner.ID] = nil
	})
	w.open(t, "while the directory couldn't be read")
	dir.set(func(p *people) { p.failing = nil })
	if got := w.closedWith(t); got != msgDenied {
		t.Errorf("once the directory answered that the permission went, the shell closed with %q", got)
	}

	dir.set(func(p *people) { p.grants[owner.ID] = owner.Grants })
	w = open()
	w.open(t, "at first")
	dir.set(func(p *people) { p.gone[owner.ID] = true })
	if got := w.closedWith(t); got != msgSignedOut {
		t.Errorf("removing the person closed the shell with %q", got)
	}
}

// grantsFailing is an authorizer that can't tell what an account's grants
// reach, as when the store is busy for a moment.
type grantsFailing struct{ auth.Authorizer }

func (grantsFailing) CanGrant(context.Context, *auth.Actor, auth.Grant) error { return nil }

func (grantsFailing) Covers(context.Context, store.Scope, store.Scope) (bool, error) {
	return false, errors.New("the store is busy")
}

// The person a terminal was opened for is read as they are now, and what
// keeps them from being read, whether the directory or narrowing an API
// token's grants to its accounts, is told apart from their having signed
// out, been turned off or removed, and from their keeping the grants they
// had.
func TestTerminalsReadTheirPersonAsTheyAreNow(t *testing.T) {
	user := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "pat", SessionID: "s1",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope("acct_1")}}}
	token := &auth.Actor{Type: auth.ActorToken, ID: store.NewID("token"), Name: "deploys", User: user.ID,
		Accounts: []store.ID{"acct_1"}, Grants: user.Grants}
	dir := newPeople(user)
	svc := &modules.Services{Identity: dir}
	read := func(actor *auth.Actor) (*auth.Actor, error) {
		t.Helper()
		return current(ctx, svc, actor)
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

	dir.set(func(p *people) { p.grants[user.ID] = user.Grants })
	svc.Authorizer = grantsFailing{}
	if now, err := read(token); err == nil || now != nil {
		t.Errorf("a token whose grants couldn't be narrowed to its accounts = %+v, %v", now, err)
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
