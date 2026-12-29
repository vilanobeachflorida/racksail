package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A server loses the disk its system is on, and with it the panel, what its
// apps keep and the sites with their databases. It is restored on a new
// machine from the backup it made of itself on another one. The disk of its
// pool goes into the new machine, with what was written there since.

const (
	// noteItem is the catalog's item whose image the server's app runs: a
	// small one with a shell in it.
	noteItem = "catalog/apps/ntfy"
	// noteApp is the app, which has a folder of its own for its data and reads
	// the share.
	noteApp = "notes"
	// noteScript has the app say what it finds as it starts, and then wait: it
	// may start only once its data is there, since it would take what is
	// missing for deleted.
	noteScript = `if [ -e /data/journal ]; then echo "found its data and $(ls /media/Filme | wc -l) films"; else echo "found nothing"; fi
exec sleep infinity
`
	// lostFolder is where the app's data is.
	lostFolder = "/srv/racksail/apps/" + noteApp + "/data"
	// sharer signs in to the share, and has a file there.
	sharer = "anna"
)

// ownScript has a file in a folder belong to a user of the shares, and
// ownerScript says whose it is. The disk only knows them by number.
const (
	ownScript = `# Gives someone a file on a share.
set -e
echo "Mein Film" >"$1/$2.txt"
chown "racksail-share-$2:racksail-shares" "$1/$2.txt"
`
	ownerScript = `# Says whose a file on a share is.
stat --format=%U:%G "$1/$2.txt"
`
)

// namesScript lists what a folder has, by name.
const namesScript = `# Lists the names in a folder.
set -e
ls -A "$1" | LC_ALL=C sort
`

// lostServer is a run in which a server is lost and restored.
type lostServer struct {
	c     Config
	m     Machine
	key   string
	pub   string
	files string
	// away is where its backups go, and secret the key they are encrypted
	// with.
	away   *backupHost
	secret string
	// was is the session of its admin, whose password is the panel's.
	was *session
	// share and site are the folders with their files. pool is what the share
	// held at last, with so many films, and data and pages what the app's
	// folder and the site's held when they were backed up.
	share, site       string
	pool, data, pages string
	films             int
	// policy backs the server up, and password is that of the database's user.
	policy, password string
	// since is when it was asked to be restored.
	since time.Time
}

// runLost has a server back itself up to another machine, loses it, and
// restores it on a new one.
func runLost(ctx context.Context, c Config, m Machine, key, pub string) error {
	if err := cloudDisks(ctx, c, m); err != nil {
		return err
	}
	files, stopServer, err := serveFiles(c)
	if err != nil {
		return err
	}
	defer stopServer()
	away, err := startBackupHost(ctx, filepath.Join(c.Work, "backups"), filepath.Join(c.Work, "logs", "sshd.txt"))
	if err != nil {
		return fmt.Errorf("starting the server the backups go to: %w", err)
	}
	defer away.stop()
	l := &lostServer{c: c, m: m, key: key, pub: pub, files: files, away: away}
	if err := l.boots(ctx, "old", func(ctx context.Context, h *host) error {
		if err := l.fill(ctx, h); err != nil {
			return fmt.Errorf("setting up what the server has: %w", err)
		}
		if err := l.backUp(ctx, h); err != nil {
			return fmt.Errorf("backing the whole server up: %w", err)
		}
		return l.goOn(ctx, h)
	}); err != nil {
		return err
	}
	log.Print("the power goes, and with it the disk the system is on")
	if err := Disk(ctx, m.Disks[0], c.CloudImage, c.DiskSizeGB); err != nil {
		return err
	}
	return l.boots(ctx, "new", func(ctx context.Context, h *host) error {
		if err := l.restore(ctx, h); err != nil {
			return fmt.Errorf("restoring the whole server: %w", err)
		}
		if err := l.cameBack(ctx, h); err != nil {
			return fmt.Errorf("after restoring the whole server: %w", err)
		}
		log.Print("the server came back on another machine")
		return nil
	})
}

// boots starts the machine with a new system on its first disk, does
// something once that has set itself up, and turns it off as a power cut does.
func (l *lostServer) boots(ctx context.Context, name string, do func(context.Context, *host) error) error {
	p, err := newPlace(l.c, name)
	if err != nil {
		return err
	}
	m, err := newMachine(l.c, p.work)
	if err != nil {
		return err
	}
	m.Disks = l.m.Disks
	s, err := p.boot(ctx, l.c, m, "the "+name+" server", l.files, l.key, l.pub)
	if err != nil {
		return err
	}
	defer s.stop(ctx)
	ctx, over := s.vm.while(ctx)
	defer over()
	wait, cancel := context.WithTimeout(ctx, l.c.BootTimeout)
	defer cancel()
	if err := s.ready(wait); err != nil {
		return err
	}
	return do(ctx, &s.host)
}

// app is what the harness asks the panel of a server with.
func (l *lostServer) app(h *host, p *session) *appServer {
	return &appServer{
		session: p, trialServers: trialServers{host: h}, scope: map[string]string{"level": "server"},
		trialTimes: trialTimes{settle: 10 * time.Second, every: 2 * time.Second, patience: 5 * time.Minute, engine: "/run/docker.sock"},
	}
}

// fill gives the server what one has at home and at a small business: a pool
// with a share, an app that reads the share and keeps something of its own, and
// an account with a site and a database.
func (l *lostServer) fill(ctx context.Context, h *host) error {
	ctx, cancel := context.WithTimeout(ctx, l.c.BootTimeout)
	defer cancel()
	log.Print("setting up a pool, a share, an app, a site and a database")
	password := rand.Text()
	if err := os.WriteFile(filepath.Join(l.c.Work, "panel-password"), []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	var err error
	if l.was, err = signIn(ctx, h.ssh, h.url, password); err != nil {
		return err
	}
	a := l.app(h, l.was)
	if err := a.makePool(ctx, DiskSerial(len(l.m.Disks)-1), "btrfs", a.every); err != nil {
		return err
	}
	if err := a.turnOnAll(ctx, []string{"shares", "containers", "web", "databases", "backups"}, a.every); err != nil {
		return err
	}
	share, err := a.create(ctx, "/shares/shares", map[string]any{"spec": map[string]any{"name": "Media", "openFiles": true, "protocols": map[string]bool{"smb": true}}})
	if err != nil {
		return fmt.Errorf("making a share: %w", err)
	}
	var made struct {
		Status struct{ Path, Dir string }
	}
	if err := a.call(ctx, http.MethodGet, "/shares/shares/"+share, nil, &made); err != nil {
		return err
	}
	if l.share = made.Status.Path; !strings.HasPrefix(l.share, "/mnt/racksail/"+poolName+"/") {
		return fmt.Errorf("the panel says that the share is in %q", l.share)
	}
	if _, err := a.script(ctx, fillScript, "1", l.share); err != nil {
		return fmt.Errorf("filling the share: %w", err)
	}
	// Which number a user gets depends on who was there before, so that a new
	// server would give this one another.
	var users []string
	for _, name := range []string{"earlier", sharer} {
		id, err := a.create(ctx, "/shares/users", map[string]any{"spec": map[string]string{"name": name}, "secrets": map[string]string{"password": rand.Text()}})
		if err != nil {
			return fmt.Errorf("adding %s to the shares' users: %w", name, err)
		}
		users = append(users, id)
	}
	if err := a.apply(ctx, http.MethodDelete, "/shares/users/"+users[0], nil, a.every); err != nil {
		return fmt.Errorf("deleting a user of the shares: %w", err)
	}
	if _, err := a.script(ctx, ownScript, l.share, sharer); err != nil {
		return fmt.Errorf("giving %s a file: %w", sharer, err)
	}

	it, err := readItem(filepath.Join(l.c.Repo, noteItem))
	if err != nil {
		return err
	}
	from := it.recipe.Resources[0].Spec
	app, err := a.create(ctx, "/containers/apps", map[string]any{"scope": a.scope, "spec": map[string]any{
		"name": noteApp, "image": from["image"], "digest": from["digest"], "entrypoint": []string{"/bin/sh", "-c"}, "command": []string{noteScript},
		"healthCheck": map[string]bool{"disabled": true}, "network": map[string]string{"mode": "none"},
		"volumes": []map[string]any{{"name": "data", "path": "/data"}, {"type": "share", "share": share, "path": "/media", "readOnly": true}},
	}})
	if err != nil {
		return fmt.Errorf("making an app: %w", err)
	}
	if _, err := a.script(ctx, fillScript, "1", lostFolder); err != nil {
		return fmt.Errorf("filling the app's data: %w", err)
	}
	if err := a.change(ctx, "/containers/apps/"+app+"/actions/restart", struct{}{}, a.every); err != nil {
		return fmt.Errorf("restarting the app: %w", err)
	}
	if said, err := l.appSays(ctx, a); err != nil || said[len(said)-1] != "found its data and 1 films" {
		return errors.Join(err, fmt.Errorf("the app says %q", said))
	}

	var opened struct{ ChangeSet changeSet }
	if err := a.call(ctx, http.MethodPost, "/core/accounts/open", map[string]string{"slug": trialAccount, "name": "Acme"}, &opened); err != nil {
		return fmt.Errorf("opening an account: %w", err)
	}
	if err := a.applied(ctx, opened.ChangeSet, a.every); err != nil {
		return fmt.Errorf("opening an account: %w", err)
	}
	a.account = map[string]string{"level": "account", "id": opened.ChangeSet.made("core.account")}
	site, err := a.create(ctx, "/web/sites", map[string]any{"scope": a.account, "spec": map[string]any{"name": trialSite, "stack": "static"}})
	if err != nil {
		return fmt.Errorf("making its site: %w", err)
	}
	if err := a.call(ctx, http.MethodGet, "/web/sites/"+site, nil, &made); err != nil {
		return err
	}
	l.site = made.Status.Dir + "/files"
	if _, err := a.script(ctx, pageScript, trialAccount, l.site, "Willkommen"); err != nil {
		return fmt.Errorf("writing its site: %w", err)
	}
	return l.fillDatabase(ctx, a)
}

// fillDatabase makes a database with its user in the account, and imports what
// a site's holds.
func (l *lostServer) fillDatabase(ctx context.Context, a *appServer) error {
	server, err := a.create(ctx, "/databases/servers", map[string]any{"spec": map[string]any{"name": "main", "engine": "mariadb"}})
	if err != nil {
		return fmt.Errorf("making a database server: %w", err)
	}
	database, err := a.create(ctx, "/databases/databases", map[string]any{"scope": a.account, "spec": map[string]any{"server": server, "name": trialDatabase}})
	if err != nil {
		return fmt.Errorf("making a database: %w", err)
	}
	l.password = rand.Text()
	if _, err := a.create(ctx, "/databases/users", map[string]any{
		"scope": a.account, "secrets": map[string]string{"password": l.password},
		"spec": map[string]any{"server": server, "username": trialDatabase, "grants": []map[string]string{{"database": database, "access": "all"}}},
	}); err != nil {
		return fmt.Errorf("making the database's user: %w", err)
	}
	if said, err := a.sql(ctx, "file", l.password, trialSQL["mysql"]); err != nil {
		return fmt.Errorf("writing a file to import: %w: %s", err, said)
	}
	if err := a.change(ctx, "/databases/databases/"+database+"/actions/import", map[string]string{"path": trialDatabase + ".sql"}, a.every); err != nil {
		return fmt.Errorf("importing a file: %w", err)
	}
	return l.answers(ctx, a)
}

// sql runs statements in the account's database as its user, with the client
// of the only database server there is, or writes them to one of the account's
// files.
func (a *appServer) sql(ctx context.Context, how, password, text string) (string, error) {
	srv, err := only[dbServer](ctx, a, "/databases/servers")
	if err != nil {
		return "", err
	}
	out, err := a.ssh.Script(ctx, clientScript+"<<'END'\n"+strings.TrimSpace(text)+"\nEND\n",
		how, srv.Spec.Engine, srv.Status.Version, srv.Spec.Name, fmt.Sprint(srv.Status.Port), trialDatabase, password)
	return string(bytes.TrimSpace(out)), err
}

// answers checks that the database holds what was imported, for its user with
// their password.
func (l *lostServer) answers(ctx context.Context, a *appServer) error {
	if got, err := a.sql(ctx, "socket", l.password, trialQuestion); err != nil {
		return fmt.Errorf("the database's user can't read it: %w: %s", err, got)
	} else if got != trialAnswer {
		return fmt.Errorf("the database answers %q, not %q", got, trialAnswer)
	}
	return nil
}

// appSays is what the app's container has said, a line for each time it
// started.
func (l *lostServer) appSays(ctx context.Context, a *appServer) ([]string, error) {
	if err := a.settles(ctx); err != nil {
		return nil, err
	}
	all, err := a.containers(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(c container) bool { return strings.Contains(c.name(), noteApp) })
	if i < 0 {
		return nil, fmt.Errorf("%s has no container among %d", noteApp, len(all))
	}
	out, err := a.ssh.Run(ctx, "sudo -n cat "+all[i].LogPath)
	if err != nil {
		return nil, fmt.Errorf("reading what the app says: %w: %s", err, bytes.TrimSpace(out))
	}
	var said []string
	for line := range bytes.Lines(out) {
		var one struct{ Log string }
		if err := json.Unmarshal(line, &one); err != nil {
			return nil, fmt.Errorf("reading what the app says: %w: %s", err, line)
		}
		said = append(said, strings.TrimSpace(one.Log))
	}
	if len(said) == 0 {
		return nil, errors.New("the app says nothing")
	}
	return said, nil
}

// backUp has the panel back the whole server up to the other machine, whose
// host key it is asked for first.
func (l *lostServer) backUp(ctx context.Context, h *host) error {
	ctx, cancel := context.WithTimeout(ctx, l.c.BootTimeout)
	defer cancel()
	log.Print("backing the whole server up to another machine")
	a := l.app(h, l.was)
	var err error
	if l.secret, err = a.makeBackupKey(ctx); err != nil {
		return fmt.Errorf("making the key backups are encrypted with: %w", err)
	}
	var there struct{ Keys []struct{ Key string } }
	if err := a.call(ctx, http.MethodGet, fmt.Sprintf("/backups/hostkeys?host=%s&port=%d", hostAddress, l.away.port), nil, &there); err != nil {
		return fmt.Errorf("asking for the other machine's host key: %w", err)
	}
	if !slices.ContainsFunc(there.Keys, func(k struct{ Key string }) bool { return k.Key == l.away.hostKey }) {
		return fmt.Errorf("the other machine's host key is %q, and the panel finds %+v", l.away.hostKey, there.Keys)
	}
	destination, err := a.create(ctx, "/backups/destinations", map[string]any{"spec": l.away.spec(), "secrets": l.away.secrets()})
	if err != nil {
		return fmt.Errorf("adding a place for backups: %w", err)
	}
	if l.policy, err = a.create(ctx, "/backups/policies", map[string]any{"scope": a.scope, "spec": map[string]any{
		"name": "everything", "target": map[string]bool{"server": true, "allAccounts": true}, "frequency": "weekly", "destinations": []string{destination},
	}}); err != nil {
		return fmt.Errorf("adding a backup policy: %w", err)
	}
	if l.data, err = a.script(ctx, holdsScript, lostFolder); err != nil {
		return fmt.Errorf("listing the app's data: %w", err)
	}
	if l.pages, err = a.script(ctx, holdsScript, l.site); err != nil {
		return fmt.Errorf("listing the site: %w", err)
	}
	return l.runPolicy(ctx, a)
}

// inBackup checks that the last backup has what is in the folders now. One
// that was looked for in the wrong place is in it as well, but empty, and what
// outlives the server on its pool wouldn't show that.
func (l *lostServer) inBackup(ctx context.Context, a *appServer) error {
	var list struct {
		Points []struct {
			ID        string
			Paths     []string
			Resources []struct{ Paths []string }
		}
	}
	if err := a.call(ctx, http.MethodGet, "/backups/points?source=backup", nil, &list); err != nil {
		return err
	}
	for _, f := range []struct{ what, folder string }{{"the share", l.share}, {"the app's data", lostFolder}, {"the site", l.site}} {
		is, err := a.script(ctx, namesScript, f.folder)
		if err != nil {
			return fmt.Errorf("listing %s: %w", f.what, err)
		}
		// The newest comes first.
		point := ""
		for _, p := range list.Points {
			paths := p.Paths
			for _, r := range p.Resources {
				paths = append(paths, r.Paths...)
			}
			if slices.ContainsFunc(paths, func(at string) bool { return strings.HasPrefix(f.folder+"/", at+"/") }) {
				point = p.ID
				break
			}
		}
		if point == "" {
			return fmt.Errorf("no backup has %s", f.what)
		}
		var held struct{ Entries []struct{ Name string } }
		if err := a.call(ctx, http.MethodGet, "/backups/points/"+url.PathEscape(point)+"/files?"+url.Values{"dir": {f.folder}}.Encode(), nil, &held); err != nil {
			return fmt.Errorf("looking for %s in the backup: %w", f.what, err)
		}
		var names []string
		for _, e := range held.Entries {
			names = append(names, e.Name)
		}
		slices.Sort(names)
		if want := strings.Split(is, "\n"); !slices.Equal(names, want) {
			return fmt.Errorf("%s has %q, and the backup %q of it", f.what, want, names)
		}
	}
	return nil
}

// runPolicy has the policy take a backup, all of which has to work.
func (l *lostServer) runPolicy(ctx context.Context, a *appServer) error {
	at := "/backups/policies/" + l.policy
	if err := a.finish(ctx, at+"/actions/run"); err != nil {
		return err
	}
	var ran struct {
		Status struct {
			Last struct{ Outcome, Message string }
		}
	}
	if err := a.call(ctx, http.MethodGet, at, nil, &ran); err != nil {
		return err
	}
	if last := ran.Status.Last; last.Outcome != "succeeded" {
		return fmt.Errorf("the run was %s: %s", last.Outcome, last.Message)
	}
	return l.inBackup(ctx, a)
}

// goOn changes what the server has after its last backup: what is on the pool
// outlives the system, and what isn't is lost.
func (l *lostServer) goOn(ctx context.Context, h *host) error {
	for what, script := range map[string][]string{
		"the share": {fillScript, "2", l.share}, "the app's data": {fillScript, "2", lostFolder}, "the site": {pageScript, trialAccount, l.site, "Verloren"},
	} {
		if _, err := h.script(ctx, script[0], script[1:]...); err != nil {
			return fmt.Errorf("changing %s after the backup: %w", what, err)
		}
	}
	var err error
	if l.pool, err = h.script(ctx, holdsScript, l.share); err != nil {
		return fmt.Errorf("listing the share: %w", err)
	}
	films, err := h.script(ctx, `ls "$1/Filme" | wc -l`, l.share)
	if err != nil {
		return err
	}
	if _, err := fmt.Sscan(films, &l.films); err != nil {
		return fmt.Errorf("counting the films: %w", err)
	}
	// The power goes a moment later: what a program has written by then, and
	// didn't ask the kernel to keep, may be lost with it.
	if out, err := h.ssh.Run(ctx, "sync"); err != nil {
		return fmt.Errorf("writing it all to the disks: %w: %s", err, out)
	}
	return nil
}

// restore has a new server become the lost one, as its first admin does with
// what the old one's kept: where the backups are, how to get in there, and the
// key they are encrypted with.
func (l *lostServer) restore(ctx context.Context, h *host) error {
	ctx, cancel := context.WithTimeout(ctx, l.c.BootTimeout)
	defer cancel()
	log.Print("restoring the whole server")
	p, err := signIn(ctx, h.ssh, h.url, rand.Text())
	if err != nil {
		return err
	}
	a := l.app(h, p)
	if err := a.turnOnAll(ctx, []string{"backups"}, a.every); err != nil {
		return err
	}
	source := map[string]any{"destination": l.away.spec(), "secrets": l.away.secrets(), "key": l.secret}
	var there struct {
		Backups []struct{ Snapshot, Host, Policy string }
	}
	if err := a.call(ctx, http.MethodPost, "/backups/server/backups", source, &there); err != nil {
		return fmt.Errorf("listing the backups: %w", err)
	}
	if len(there.Backups) == 0 {
		return errors.New("the panel finds no backup of a whole server on the other machine")
	}
	l.since = time.Now().UTC()
	if err := a.call(ctx, http.MethodPost, "/backups/server/restore", map[string]any{"source": source, "snapshot": there.Backups[0].Snapshot}, nil); err != nil {
		return err
	}

	// The panel restarts as the old one, in which its admin is signed in still.
	was := &session{panel: h.url, client: l.was.client, username: l.was.username, password: l.was.password}
	if err := until(ctx, "the panel doesn't restart as the old one", func() (bool, error) {
		err := was.call(ctx, http.MethodGet, "/session", nil, nil)
		return err == nil, err
	}); err != nil {
		return err
	}
	log.Print("  the panel is the old one again")
	if err := was.call(ctx, http.MethodPost, "/auth/sign-in", map[string]string{"username": h.ssh.User, "password": was.password}, nil); err != nil {
		return fmt.Errorf("signing in with the old password: %w", err)
	}
	l.was = was
	return l.dataBack(ctx, l.app(h, was))
}

// dataBack waits until the panel says that all of the server's data is back.
func (l *lostServer) dataBack(ctx context.Context, a *appServer) error {
	done := map[string]bool{}
	return a.wait(ctx, func(ctx context.Context) (string, error) {
		var restores struct {
			Items []struct {
				ID     string
				Spec   struct{ Paths []string }
				Status struct {
					State, Error string
					Files        int
					Bytes        int64
				}
			}
		}
		if err := a.call(ctx, http.MethodGet, "/backups/restores", nil, &restores); err != nil {
			return "", err
		}
		waits := 0
		for _, r := range restores.Items {
			switch r.Status.State {
			case "failed":
				return "", fmt.Errorf("the restore %s failed: %s", r.ID, r.Status.Error)
			case "done":
				if !done[r.ID] {
					done[r.ID] = true
					log.Printf("  %d files with %d KB are back", r.Status.Files, r.Status.Bytes>>10)
				}
			default:
				waits++
			}
		}
		switch said, err := a.events(ctx, url.Values{"type": {"backups.server.completed", "backups.server.unfinished"}, "since": {l.since.Format(time.RFC3339)}}); {
		case err != nil:
			return "", err
		case len(said) > 0 && said[0].Type != "backups.server.completed":
			return "", errors.New(said[0].Message)
		case len(said) > 0:
			log.Printf("  %s", said[0].Message)
			return "", nil
		}
		return fmt.Sprintf("the panel doesn't say that the server is back; %d of its %d restores are done", len(done), len(done)+waits), nil
	})
}

// event is something the panel noted.
type event struct{ Type, Severity, Message string }

// events lists what the panel noted that a query asks for, the newest first.
func (a *appServer) events(ctx context.Context, query url.Values) ([]event, error) {
	var list struct{ Events []event }
	err := a.call(ctx, http.MethodGet, "/events?"+query.Encode(), nil, &list)
	return list.Events, err
}

// cameBack checks that the server is what it was: everything it had is there
// and ready, with the data of the backup, and on the pool with what was
// written there after it. It says all that isn't as it was, not only the first
// of it, since another try takes a while.
func (l *lostServer) cameBack(ctx context.Context, h *host) error {
	ctx, cancel := context.WithTimeout(ctx, l.c.BootTimeout)
	defer cancel()
	a := l.app(h, l.was)
	if err := a.ready(ctx, map[string]int{
		"/storage/pools": 1, "/shares/shares": 1, "/shares/users": 1, "/containers/apps": 1, "/web/sites": 1, "/databases/servers": 1, "/databases/databases": 1,
		"/databases/users": 1, "/backups/destinations": 1, "/backups/policies": 1,
	}); err != nil {
		return err
	}
	var wrong []error
	out, err := h.ssh.Run(ctx, poolScript)
	if got := strings.Join(strings.Fields(string(out)), " "); err != nil || got != DiskSerial(len(l.m.Disks)-1)+" btrfs" {
		wrong = append(wrong, err, fmt.Errorf("the pool is mounted from %q", got))
	}
	for _, f := range []struct{ what, folder, held string }{
		{"the share, which was on the pool all along", l.share, l.pool}, {"the app's data", lostFolder, l.data}, {"the site", l.site, l.pages},
	} {
		if holds, err := a.script(ctx, holdsScript, f.folder); err != nil {
			wrong = append(wrong, fmt.Errorf("listing %s: %w", f.what, err))
		} else if holds != f.held {
			wrong = append(wrong, fmt.Errorf("%s: it holds something else than before: %s", f.what, differ(f.held, holds)))
		}
	}
	if owner, err := a.script(ctx, ownerScript, l.share, sharer); err != nil || strings.TrimSpace(owner) != "racksail-share-"+sharer+":racksail-shares" {
		wrong = append(wrong, err, fmt.Errorf("%s's file on the share is %q's now", sharer, strings.TrimSpace(owner)))
	}
	wrong = append(wrong, l.answers(ctx, a))
	want := fmt.Sprintf("found its data and %d films", l.films)
	if said, err := l.appSays(ctx, a); err != nil || slices.ContainsFunc(said, func(s string) bool { return s != want }) {
		wrong = append(wrong, err, fmt.Errorf("the app has to find its data each time it starts, and says %q", said))
	}
	if left, err := a.script(ctx, leftScript); err != nil || left != "" {
		wrong = append(wrong, err, fmt.Errorf("the restores left behind%s", quote(strings.Split(left, "\n"))))
	}
	if err := l.runPolicy(ctx, a); err != nil {
		wrong = append(wrong, fmt.Errorf("backing it up again: %w", err))
	}
	// Nothing went wrong on the way, and nothing that was set up again counts
	// as changed by hand.
	said, err := a.events(ctx, url.Values{"minSeverity": {"warning"}, "since": {l.since.Format(time.RFC3339)}, "limit": {"100"}})
	if said = slices.DeleteFunc(said, func(e event) bool { return e.Type == "backups.server.restored" }); err != nil || len(said) > 0 {
		wrong = append(wrong, err, fmt.Errorf("the panel warned of %+v", said))
	}
	return errors.Join(wrong...)
}

// ready waits until the panel lists so many of each at the paths, all of them
// ready.
func (a *appServer) ready(ctx context.Context, paths map[string]int) error {
	return a.wait(ctx, func(ctx context.Context) (string, error) {
		for path, want := range paths {
			var list struct {
				Items []struct {
					ID     string
					Status struct {
						Phase      string
						Conditions json.RawMessage
					}
				}
			}
			if err := a.call(ctx, http.MethodGet, path, nil, &list); err != nil {
				return "", err
			}
			if len(list.Items) != want {
				return "", fmt.Errorf("the panel lists %d at %s, not %d", len(list.Items), path, want)
			}
			for _, it := range list.Items {
				if it.Status.Phase != "ready" {
					return fmt.Sprintf("%s/%s is %s: %s", path, it.ID, it.Status.Phase, it.Status.Conditions), nil
				}
			}
		}
		return "", nil
	})
}

// hostAddress is where QEMU's user network shows the host's loopback interface
// to a server.
const hostAddress = "10.0.2.2"

// backupHost is another machine, which keeps the server's backups: the one the
// harness runs on, where an SSH server of the run's lets one key in, to files
// alone.
type backupHost struct {
	cmd        *exec.Cmd
	dir, user  string
	port       int
	hostKey    string
	privateKey string
}

// sshdConfig has OpenSSH's server take files from whoever has the run's key,
// and nothing else. It runs as whoever runs the harness, so it can let in
// nobody else.
const sshdConfig = `ListenAddress 127.0.0.1:%d
HostKey %[2]s/host_key
AuthorizedKeysFile %[2]s/id.pub
PidFile none
StrictModes no
UsePAM no
PasswordAuthentication no
KbdInteractiveAuthentication no
AllowTcpForwarding no
PermitTTY no
Subsystem sftp internal-sftp
ForceCommand internal-sftp
LogLevel VERBOSE
`

// startBackupHost starts it, with its keys and what it is sent in dir.
func startBackupHost(ctx context.Context, dir, logFile string) (*backupHost, error) {
	// It goes to the top directory once it listens, and every connection opens
	// the log again.
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if logFile, err = filepath.Abs(logFile); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	me, err := user.Current()
	if err != nil {
		return nil, err
	}
	b := &backupHost{dir: dir, user: me.Username}
	for _, name := range []string{"host_key", "id"} {
		if _, err := SSHKey(ctx, filepath.Join(dir, name)); err != nil {
			return nil, err
		}
	}
	hostKey, err := os.ReadFile(filepath.Join(dir, "host_key.pub"))
	if err != nil {
		return nil, err
	}
	// Without the comment, as an SSH server says it.
	b.hostKey = strings.Join(strings.Fields(string(hostKey))[:2], " ")
	private, err := os.ReadFile(filepath.Join(dir, "id"))
	if err != nil {
		return nil, err
	}
	b.privateKey = string(private)
	// It takes no port of its own choosing, and says none.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b.port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	config := filepath.Join(dir, "sshd_config")
	if err := os.WriteFile(config, fmt.Appendf(nil, sshdConfig, b.port, dir), 0o600); err != nil {
		return nil, err
	}
	// It starts itself again for every connection, by its whole path.
	b.cmd = exec.CommandContext(ctx, "/usr/sbin/sshd", "-D", "-f", config, "-E", logFile)
	if err := b.cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w; it takes OpenSSH's server", err)
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := until(wait, "OpenSSH's server doesn't answer", func() (bool, error) {
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", b.port))
		if err != nil {
			return false, fmt.Errorf("%w\n%s", err, tail(logFile, 5))
		}
		return true, conn.Close()
	}); err != nil {
		b.stop()
		return nil, err
	}
	return b, nil
}

func (b *backupHost) stop() {
	b.cmd.Process.Kill()
	b.cmd.Wait()
}

// spec is what the panel is told about it as a place for backups, and secrets
// what comes beside that.
func (b *backupHost) spec() map[string]any {
	return map[string]any{"name": "offsite", "type": "sftp", "sftp": map[string]any{
		"host": hostAddress, "port": b.port, "user": b.user, "path": b.dir + "/repository", "hostKey": b.hostKey,
	}}
}

func (b *backupHost) secrets() map[string]string {
	return map[string]string{"sftp.privateKey": b.privateKey}
}
