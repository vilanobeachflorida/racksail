package databases

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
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
