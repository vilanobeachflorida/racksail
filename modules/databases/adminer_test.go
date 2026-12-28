package databases

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// TestAdminer sets Adminer up, publishes it through the edge and opens a
// database in it with a one-time ticket.
func TestAdminer(t *testing.T) {
	f := newFixture(t, engineMariaDB, "11.8")
	ctx := auth.WithAuthorizer(auth.WithActor(context.Background(), f.Admin), f.Services.Authorizer)

	// Without the edge, which the panel always provides but a panel
	// without its publishing service doesn't, Adminer can't be reached.
	noEdge := *f.Services
	noEdge.Capabilities = capabilities.NewRegistry(capabilities.Options{})
	if _, err := f.m.openAdminer(ctx, &noEdge, f.db, "", false); !ErrAdminerNoEdge.Is(err) {
		t.Fatalf("opening Adminer without the edge: %v", err)
	}
	if _, err := f.m.openAdminer(ctx, f.Services, f.db, "", false); !ErrAdminerNotReady.Is(err) {
		t.Fatalf("opening Adminer before it is set up: %v", err)
	}

	id := store.NewID(Adminer.Info().Prefix)
	f.apply(t, "Set up Adminer", create(t, Adminer.Name(), id, store.ServerScope(), AdminerSpec{}, nil))
	f.RequireUnit(t, adminerUnit, "active")
	unit := f.readFile(t, "/etc/systemd/system/"+adminerUnit)
	for _, want := range []string{"User=racksail-adminer", "-S 127.0.0.1:8732", "ReadWritePaths=" + adminerSession + " " + adminerTickets} {
		if !strings.Contains(unit, want) {
			t.Errorf("Adminer's unit lacks %s:\n%s", want, unit)
		}
	}
	if page := f.readFile(t, adminerWWW+"/index.php"); !strings.Contains(page, "const RACKSAIL_TICKETS = '"+adminerTickets+"';") {
		t.Errorf("Adminer's front page:\n%s", page)
	}
	pubs, err := f.edge.Publications(ctx, f.Store, id)
	if err != nil || len(pubs) != 1 || pubs[0].Access != capabilities.EdgePanel || pubs[0].Permission != string(PermAdminer) || pubs[0].Upstream.Address != "127.0.0.1:8732" {
		t.Fatalf("Adminer's publication: %+v %v", pubs, err)
	}
	a, err := Adminer.Get(ctx, f.Store, id)
	if err != nil || a.Status.URL == "" || a.Status.Access != string(capabilities.EdgePanel) {
		t.Fatalf("Adminer's status: %+v %v", a.Status, err)
	}

	link, err := f.m.openAdminer(ctx, f.Services, f.db, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link.URL, a.Status.URL+"?racksail-ticket=") || link.Username != f.userName() || time.Until(link.ExpiresAt) > ticketLifetime {
		t.Fatalf("the link: %+v", link)
	}
	ticket := strings.TrimPrefix(link.URL, a.Status.URL+"?racksail-ticket=")
	info, err := f.Machine.Backend().Files.Stat(ctx, adminerTickets+"/"+ticket+".json")
	if err != nil || info.Owner != adminerOSUser || info.Mode.Perm() != 0o600 {
		t.Fatalf("the ticket: %+v %v", info, err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(f.readFile(t, adminerTickets+"/"+ticket+".json")), &got); err != nil {
		t.Fatal(err)
	}
	if got["driver"] != "server" || got["server"] != "localhost:/run/racksail-db/srv/mysqld.sock" || got["password"] != "first-password-1" || got["db"] != f.dbName() {
		t.Errorf("the ticket says %v", got)
	}
	records, _, err := f.Events.QueryAudit(ctx, eventsQuery(string(PermAdminer)))
	if err != nil || len(records) != 1 {
		t.Errorf("opening Adminer isn't in the audit log: %+v %v", records, err)
	}
	if !published(t, f.testEnv, EventAdminerOpened, f.db) {
		t.Error("opening Adminer wasn't published")
	}

	// A dry run checks everything and leaves no ticket.
	if link, err := f.m.openAdminer(ctx, f.Services, f.db, "", true); err != nil || link.URL != "" || link.Username == "" {
		t.Errorf("a dry run: %+v %v", link, err)
	}

	// On a server without a full name Adminer has a port in place of a
	// host name, and the link says which and what to open there.
	f.edge.Unpublish(ctx, f.Store, id)
	f.edge.Nameless = true
	f.apply(t, "Publish Adminer again", changeset.Change{Op: changeset.OpUpdate, Kind: Adminer.Name(), ID: id, Spec: mustJSON(AdminerSpec{})})
	if a, err = Adminer.Get(ctx, f.Store, id); err != nil || a.Status.URL != "" || a.Status.Port != 62000 || a.Status.Access != string(capabilities.EdgePanel) {
		t.Fatalf("Adminer's status at a port: %+v %v", a.Status, err)
	}
	link, err = f.m.openAdminer(ctx, f.Services, f.db, "", false)
	if err != nil || link.URL != "" || link.Port != 62000 || !strings.HasPrefix(link.Path, "/?racksail-ticket=") {
		t.Errorf("the link at a port: %+v %v", link, err)
	}
	if _, err := f.Machine.Backend().Files.Stat(ctx, adminerTickets+"/"+strings.TrimPrefix(link.Path, "/?racksail-ticket=")+".json"); err != nil {
		t.Errorf("the ticket of the link at a port: %v", err)
	}
	if link, err := f.m.openAdminer(ctx, f.Services, f.db, "", true); err != nil || link.Port != 0 || link.Path != "" {
		t.Errorf("a dry run at a port: %+v %v", link, err)
	}

	// A database nobody may change has no one to sign in as.
	u := f.userObj(t, f.user)
	spec := u.Spec
	spec.Grants = []Grant{{Database: f.db, Access: accessReadOnly}}
	f.apply(t, "Read only", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: f.user, Spec: mustJSON(spec)})
	if _, err := f.m.openAdminer(ctx, f.Services, f.db, "", false); !ErrNoUserForAdminer.Is(err) {
		t.Errorf("opening a database without a user who may change it: %v", err)
	}
	// Asking for that user by name still works.
	if link, err := f.m.openAdminer(ctx, f.Services, f.db, f.user, false); err != nil || link.Username != f.userName() {
		t.Errorf("opening as a named user: %+v %v", link, err)
	}

	f.apply(t, "Remove Adminer", changeset.Change{Op: changeset.OpDelete, Kind: Adminer.Name(), ID: id})
	f.Settle(t)
	if f.exists(adminerRoot) || f.exists("/etc/systemd/system/"+adminerUnit) {
		t.Error("Adminer's files are left")
	}
	if pubs, _ := f.edge.Publications(ctx, f.Store, id); len(pubs) != 0 {
		t.Errorf("Adminer is still published: %+v", pubs)
	}
}

// eventsQuery selects the audit records of an action.
func eventsQuery(action string) events.Query {
	return events.Query{Types: []string{action}, Limit: 10}
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

// The simulated server's Adminer signs in with a ticket once, keeps the
// session to the database the ticket named and shows it, and refuses every
// other way in, as the front page and Adminer behind it do on a server.
func TestSimulatedAdminer(t *testing.T) {
	for _, tc := range []struct{ engine, version, driver string }{{engineMariaDB, "11.8", "server"}, {enginePostgreSQL, "17", "pgsql"}} {
		t.Run(tc.engine, func(t *testing.T) {
			f := newFixture(t, tc.engine, tc.version)
			ctx := auth.WithAuthorizer(auth.WithActor(context.Background(), f.Admin), f.Services.Authorizer)
			id := store.NewID(Adminer.Info().Prefix)
			f.apply(t, "Set up Adminer", create(t, Adminer.Name(), id, store.ServerScope(), AdminerSpec{}, nil))
			link, err := f.m.openAdminer(ctx, f.Services, f.db, "", false)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(link.URL)
			if err != nil {
				t.Fatal(err)
			}
			ticket := u.Query().Get("racksail-ticket")
			visit := func(method, target, cookie string, form url.Values) (*http.Response, string) {
				t.Helper()
				var body io.Reader
				if form != nil {
					body = strings.NewReader(form.Encode())
				}
				req, _ := http.NewRequest(method, "http://"+u.Host+target, body)
				if form != nil {
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				}
				if cookie != "" {
					req.AddCookie(&http.Cookie{Name: "adminer_sid", Value: cookie})
				}
				client := &http.Client{
					Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
						return f.Machine.Connect(ctx, "tcp", "127.0.0.1:8732")
					}},
					CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatalf("%s %s: %v", method, target, err)
				}
				defer res.Body.Close()
				page, _ := io.ReadAll(res.Body)
				return res, string(page)
			}
			if res, body := visit("GET", "/racksail-health", "", nil); res.StatusCode != http.StatusOK || body != "ok\n" {
				t.Errorf("Adminer's health check = %d %q", res.StatusCode, body)
			}

			res, _ := visit("GET", "/?racksail-ticket="+ticket, "", nil)
			socket := "localhost:/run/racksail-db/srv/mysqld.sock"
			if tc.driver == "pgsql" {
				socket = "/run/racksail-db/srv:5432"
			}
			where := "/?" + tc.driver + "=" + url.QueryEscape(socket) + "&username=" + f.userName() + "&db=" + f.dbName()
			if res.StatusCode != http.StatusFound || res.Header.Get("Location") != where {
				t.Fatalf("signing in with the ticket = %d %v", res.StatusCode, res.Header)
			}
			var sid string
			for _, c := range res.Cookies() {
				if c.Name == "adminer_sid" && c.Secure && c.HttpOnly && c.SameSite == http.SameSiteStrictMode && c.Path == "/" {
					sid = c.Value
				}
			}
			if sid == "" {
				t.Fatalf("no session cookie: %v", res.Header)
			}
			if f.exists(adminerTickets + "/" + ticket + ".json") {
				t.Error("the ticket is left")
			}
			if info, err := f.Machine.Backend().Files.Stat(context.Background(), adminerSession+"/sess_"+sid); err != nil || info.Owner != adminerOSUser || info.Mode.Perm() != 0o600 {
				t.Errorf("the session: %+v %v", info, err)
			}
			res, body := visit("GET", where, sid, nil)
			if res.StatusCode != http.StatusOK || !strings.Contains(body, "<title>Database: "+f.dbName()+" - Adminer</title>") ||
				!strings.Contains(body, "Logged as: "+f.userName()) || !strings.Contains(body, "No tables.") || res.Header.Get("X-Frame-Options") != "deny" {
				t.Errorf("the database in Adminer = %d %v\n%s", res.StatusCode, res.Header, body)
			}

			// A ticket signs in once.
			if res, body := visit("GET", "/?racksail-ticket="+ticket, "", nil); res.StatusCode != http.StatusForbidden || !strings.Contains(body, "This link was used already or has expired.") {
				t.Errorf("the ticket again = %d %q", res.StatusCode, body)
			}
			// The session goes back to its database, and only there.
			if res, _ := visit("GET", "/", sid, nil); res.StatusCode != http.StatusFound || res.Header.Get("Location") != where[1:] {
				t.Errorf("the front page with the session = %d %v", res.StatusCode, res.Header)
			}
			if res, body := visit("GET", "/?"+tc.driver+"=127.0.0.1%3A3306&username="+f.userName(), sid, nil); res.StatusCode != http.StatusForbidden || !strings.Contains(body, "This session is for another server or user.") {
				t.Errorf("another server with the session = %d %q", res.StatusCode, body)
			}
			if res, body := visit("GET", where, "", nil); res.StatusCode != http.StatusForbidden || !strings.Contains(body, "Open databases in Adminer from the Racksail panel.") {
				t.Errorf("the database without a session = %d %q", res.StatusCode, body)
			}
			if res, body := visit("POST", where, sid, url.Values{"auth[username]": {"root"}, "auth[password]": {"guess"}}); res.StatusCode != http.StatusForbidden || !strings.Contains(body, "Adminer signs in through the Racksail panel only.") {
				t.Errorf("Adminer's own sign-in = %d %q", res.StatusCode, body)
			}
			// Signing out keeps the session, which no longer connects.
			if res, _ := visit("POST", where, sid, url.Values{"logout": {"Logout"}}); res.StatusCode != http.StatusFound {
				t.Errorf("signing out = %d %v", res.StatusCode, res.Header)
			}
			if res, body := visit("GET", where, sid, nil); res.StatusCode != http.StatusForbidden || !strings.Contains(body, "Session expired, please login again.") {
				t.Errorf("the database once signed out = %d %q", res.StatusCode, body)
			}

			// A ticket with a password the server doesn't take signs in to
			// nothing.
			wrong := strings.Repeat("w", 43)
			data, _ := json.Marshal(map[string]any{"driver": tc.driver, "server": socket, "username": f.userName(), "password": "not-it", "db": f.dbName(), "expires": time.Now().Add(time.Minute).Unix()})
			if err := f.Machine.Backend().Files.WriteFile(context.Background(), adminerTickets+"/"+wrong+".json", data, 0o600, system.Owner{}); err != nil {
				t.Fatal(err)
			}
			refused := "Access denied for user"
			if tc.driver == "pgsql" {
				refused = "password authentication failed"
			}
			if res, body := visit("GET", "/?racksail-ticket="+wrong, "", nil); res.StatusCode != http.StatusForbidden || !strings.Contains(body, refused) {
				t.Errorf("a ticket with the wrong password = %d %q", res.StatusCode, body)
			}

			f.Machine.Backend().Units.Stop(context.Background(), adminerUnit)
			if _, err := f.Machine.Connect(context.Background(), "tcp", "127.0.0.1:8732"); !errors.Is(err, system.ErrNotFound) {
				t.Errorf("Adminer once stopped: %v", err)
			}
		})
	}
}

// The front page as PHP runs it, where PHP is installed: a ticket signs in
// once, and the address Adminer sends the browser on with doesn't name it.
func TestAdminerFrontPageUnderPHP(t *testing.T) {
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("php isn't on the PATH")
	}
	dir := t.TempDir()
	tickets, sessions := filepath.Join(dir, "tickets"), filepath.Join(dir, "sessions")
	for _, d := range []string{tickets, sessions} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	page := filepath.Join(dir, "index.php")
	if err := os.WriteFile(page, []byte(strings.ReplaceAll(adminerEntry, "@TICKETS@", tickets)), 0o644); err != nil {
		t.Fatal(err)
	}
	ticket := strings.Repeat("t", 43)
	data, _ := json.Marshal(map[string]any{"driver": "server", "server": "localhost:/run/racksail-db/main/mysqld.sock", "username": "acme_shop", "password": "pw", "db": "acme_shop", "expires": time.Now().Add(time.Minute).Unix()})
	if err := os.WriteFile(filepath.Join(tickets, ticket+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// What PHP's web server would set for the request, and what the page
	// leaves for Adminer, which isn't installed here.
	prepend := filepath.Join(dir, "request.php")
	if err := os.WriteFile(prepend, []byte(`<?php
$_GET = ['racksail-ticket' => '`+ticket+`'];
$_SERVER['REQUEST_URI'] = '/?racksail-ticket=`+ticket+`';
register_shutdown_function(function () {
    fwrite(STDERR, json_encode(['uri' => $_SERVER['REQUEST_URI'], 'method' => $_SERVER['REQUEST_METHOD'], 'post' => $_POST, 'session' => $_SESSION]));
});
`), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func() (string, map[string]any) {
		t.Helper()
		cmd := exec.Command(php, "-n", "-d", "auto_prepend_file="+prepend, "-d", "session.save_path="+sessions, "-d", "display_errors=0", page)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("php: %v\n%s%s", err, out, stderr.String())
		}
		var left map[string]any
		if err := json.Unmarshal([]byte(stderr.String()), &left); err != nil {
			t.Fatalf("what the page left: %v\n%s", err, stderr.String())
		}
		return string(out), left
	}
	_, left := run()
	form, _ := left["post"].(map[string]any)["auth"].(map[string]any)
	signed, _ := left["session"].(map[string]any)["racksail"].(map[string]any)
	if left["uri"] != "/" || left["method"] != "POST" || form["password"] != "pw" || form["db"] != "acme_shop" || signed["username"] != "acme_shop" {
		t.Errorf("what the page left for Adminer: %v", left)
	}
	if _, err := os.Stat(filepath.Join(tickets, ticket+".json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the ticket is left: %v", err)
	}
	if out, _ := run(); !strings.Contains(out, "This link was used already or has expired.") {
		t.Errorf("the ticket again: %s", out)
	}
}
