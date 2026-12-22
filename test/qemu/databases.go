package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// trialDatabase is the database a trial makes on a server an item brings,
// and the user of it: names on a shared server start with the account's.
const trialDatabase = "acme_trial"

// trialSQL is the file a trial imports, by the family of the server's engine:
// a table and all else a site's database holds. The views and functions are
// someone else's, as in a file from another server.
var trialSQL = map[string]string{
	"mysql": "CREATE TABLE posts (id int NOT NULL PRIMARY KEY, title varchar(200) NOT NULL, stamped datetime);\n" +
		"CREATE TRIGGER stamp BEFORE INSERT ON posts FOR EACH ROW SET NEW.stamped = now();\n" +
		"INSERT INTO posts (id, title) VALUES (1, 'Grüße'), (2, '🚀');\n" +
		"CREATE DEFINER=`someone`@`%` FUNCTION twice(n int) RETURNS int DETERMINISTIC RETURN n * 2;\n" +
		"CREATE DEFINER=`someone`@`%` VIEW titles AS SELECT title FROM posts;\n" +
		"CREATE EVENT tidy ON SCHEDULE EVERY 1 DAY DO DELETE FROM posts WHERE id < 0;\n",
	"postgresql": `CREATE TABLE posts (id int NOT NULL PRIMARY KEY, title varchar(200) NOT NULL, stamped timestamp);
CREATE FUNCTION stamp() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.stamped := now(); RETURN NEW; END $$;
CREATE TRIGGER stamp BEFORE INSERT ON posts FOR EACH ROW EXECUTE FUNCTION stamp();
INSERT INTO posts (id, title) VALUES (1, 'Grüße'), (2, '🚀');
CREATE FUNCTION twice(n int) RETURNS int LANGUAGE sql IMMUTABLE AS $$ SELECT n * 2 $$;
CREATE VIEW titles AS SELECT title FROM posts;
`,
}

// The question asks the view, the table, the function and the trigger, in
// words every engine understands, and gets the answer while the database
// holds what the trial imported.
const (
	trialQuestion = `SELECT concat_ws(' ', (SELECT count(*) FROM titles), (SELECT title FROM posts WHERE id = 2), twice(21), (SELECT count(stamped) FROM posts));`
	trialAnswer   = "2 🚀 42 2"
)

// clientScript runs the statements that follow it with the client of a
// database server's engine: as the trial's user over the server's socket or
// its port, or over the socket as the server's administrator, though from a
// system user who isn't them. Asked for a file, it writes what follows to one
// of the account's instead.
const clientScript = `how=$1 engine=$2 version=$3 name=$4 port=$5 user=$6
export MYSQL_PWD="$7" PGPASSWORD="$7"
run=/run/racksail-db/$name
if [ "$how" = file ]; then
	set -- install -o acme -g acme -m 600 /dev/stdin "/srv/racksail/accounts/acme/$user.sql"
elif [ "$engine" = postgresql ]; then
	client=/usr/lib/postgresql/$version/bin/psql as=--username= admin=racksail-db-$name
	set -- --no-psqlrc --no-align --tuples-only --quiet --set=ON_ERROR_STOP=1 --no-password "--port=$port" "--dbname=$user"
	if [ "$how" = port ]; then set -- "$@" --host=127.0.0.1; else set -- "$@" "--host=$run"; fi
else
	client=/usr/bin/mariadb as=--user= admin=root
	set -- --no-defaults --batch --raw --skip-column-names --default-character-set=utf8mb4 "--database=$user"
	if [ "$how" = port ]; then
		set -- "$@" --protocol=tcp --host=127.0.0.1 "--port=$port"
	else
		set -- "$@" --protocol=socket "--socket=$run/mysqld.sock"
	fi
	# A site on the same machine connects without TLS. MariaDB's client
	# insists on it unless told otherwise, and MySQL's needs the server's key
	# to send a password without it.
	if [ "$engine" = mariadb ]; then
		set -- "$@" --skip-ssl
	else
		[ "$engine" != percona ] || engine=percona-server
		client=/opt/racksail/runtimes/$engine/$version/bin/mysql
		export LD_LIBRARY_PATH="/opt/racksail/runtimes/$engine/lib"
		set -- "$@" --get-server-public-key
	fi
fi
case $how in
file) ;;
stranger) set -- runuser -u nobody -- "$client" "$@" "$as$admin" ;;
*) set -- "$client" "$@" "$as$user" ;;
esac
exec "$@" `

// dbServer is a database server as the panel describes it.
type dbServer struct {
	ID     string
	Spec   struct{ Name, Engine, Version string }
	Status struct {
		Version string
		Port    int
	}
}

// dbEngine is an engine as the panel describes it, its versions the newest
// first.
type dbEngine struct {
	ID, Family string
	Versions   []struct{ Version string }
}

// after is the version of the engine that came after another, empty for the
// newest.
func (e dbEngine) after(version string) string {
	i := slices.IndexFunc(e.Versions, func(v struct{ Version string }) bool { return v.Version == version })
	if i < 1 {
		return ""
	}
	return e.Versions[i-1].Version
}

// useDatabases uses the database servers an item brought, those that keep
// databases: a cache has nothing a trial could import.
func (a *appServer) useDatabases(ctx context.Context) error {
	var servers struct{ Items []dbServer }
	if err := a.call(ctx, http.MethodGet, "/databases/servers", nil, &servers); err != nil {
		return fmt.Errorf("listing the database servers: %w", err)
	}
	var known struct{ Engines []dbEngine }
	if err := a.call(ctx, http.MethodGet, "/databases/engines", nil, &known); err != nil {
		return fmt.Errorf("listing the database engines: %w", err)
	}
	for _, srv := range servers.Items {
		i := slices.IndexFunc(known.Engines, func(e dbEngine) bool { return e.ID == srv.Spec.Engine })
		if i < 0 {
			return fmt.Errorf("the panel doesn't know the engine of %s, %s", srv.Spec.Name, srv.Spec.Engine)
		}
		if trialSQL[known.Engines[i].Family] == "" {
			continue
		}
		if err := a.useDatabase(ctx, srv, known.Engines[i]); err != nil {
			return err
		}
	}
	return nil
}

// useDatabase uses a database server the way a site and its owner do: it
// makes a database with its user, imports a file, reads and changes the data
// as the user, dumps, restores, exports and imports it, restarts the server
// and moves it to its engine's next version, when there is one. All along,
// nobody else may sign in as the server's administrator.
func (a *appServer) useDatabase(ctx context.Context, srv dbServer, engine dbEngine) error {
	server := "/databases/servers/" + srv.ID
	password := rand.Text()
	// client runs statements with the engine's client, or writes a file.
	client := func(how, text string) (string, error) {
		if err := a.call(ctx, http.MethodGet, server, nil, &srv); err != nil {
			return "", err
		}
		if srv.Status.Version == "" || srv.Status.Port == 0 {
			return "", fmt.Errorf("the panel doesn't say which version of %s it runs, and on which port: %+v", engine.ID, srv)
		}
		out, err := a.ssh.Script(ctx, clientScript+"<<'END'\n"+strings.TrimSpace(text)+"\nEND\n",
			how, srv.Spec.Engine, srv.Status.Version, srv.Spec.Name, strconv.Itoa(srv.Status.Port), trialDatabase, password)
		return string(bytes.TrimSpace(out)), err
	}
	// holds checks that the user finds in the database what was imported.
	holds := func() error {
		for _, how := range []string{"socket", "port"} {
			if got, err := client(how, trialQuestion); err != nil {
				return fmt.Errorf("the database's user can't read it over the server's %s: %w: %s", how, err, got)
			} else if got != trialAnswer {
				return fmt.Errorf("the database answers %q over the server's %s, not %q", got, how, trialAnswer)
			}
		}
		return nil
	}
	// closed checks that a system user can't pass for the administrator.
	closed := func() error {
		got, err := client("stranger", "SELECT 1;")
		switch {
		case err == nil:
			return errors.New("any user of the system can sign in as the server's administrator")
		case !strings.Contains(got, "Access denied") && !strings.Contains(got, "authentication failed"):
			return fmt.Errorf("the server didn't say whether it lets another user in as its administrator: %w: %s", err, got)
		}
		return nil
	}
	database, err := a.create(ctx, "/databases/databases", map[string]any{"scope": a.account, "spec": map[string]any{"server": srv.ID, "name": trialDatabase}})
	if err != nil {
		return fmt.Errorf("making a database: %w", err)
	}
	user, err := a.create(ctx, "/databases/users", map[string]any{
		"scope": a.account, "secrets": map[string]string{"password": password},
		"spec": map[string]any{"server": srv.ID, "username": trialDatabase, "grants": []map[string]string{{"database": database, "access": "all"}}},
	})
	if err != nil {
		return fmt.Errorf("making the database's user: %w", err)
	}
	at := "/databases/databases/" + database
	action := func(name string, in any) func() error {
		return func() error { return a.change(ctx, at+"/actions/"+name, in, a.every) }
	}
	var dump struct{ Name string }
	var size struct{ SizeBytes int64 }
	none := struct{}{}
	// A step is something done to the database or its server, with what must
	// hold after it.
	type step struct {
		doing string
		do    func() error
		holds []func() error
	}
	steps := []step{
		{"writing a file to import", said(func() (string, error) { return client("file", trialSQL[engine.Family]) }), nil},
		{"importing a file", action("import", map[string]string{"path": trialDatabase + ".sql"}), []func() error{holds, closed}},
		{"dumping the database", func() error { return a.act(ctx, at+"/actions/dump", map[string]string{"label": "trial"}, &dump) }, nil},
		{"changing the data as the database's user", said(func() (string, error) {
			return client("socket", "DELETE FROM posts WHERE id = 1; INSERT INTO posts (id, title) VALUES (3, 'x'), (4, 'y'); DROP VIEW titles;")
		}), nil},
		{"restoring the dump", func() error { return action("restore", map[string]string{"dump": dump.Name})() }, []func() error{holds}},
		{"exporting the database", action("export", map[string]string{"path": trialDatabase + ".sql.gz"}), nil},
		{"importing what was exported", action("import", map[string]any{"path": trialDatabase + ".sql.gz", "replace": true}), []func() error{holds}},
		{"optimizing the database", action("optimize", none), []func() error{holds}},
		{"measuring the database", func() error {
			if err := a.act(ctx, at+"/actions/measure", none, &size); err != nil || size.SizeBytes > 0 {
				return err
			}
			return fmt.Errorf("it takes %d bytes", size.SizeBytes)
		}, nil},
		{"restarting the server", func() error { return a.change(ctx, server+"/actions/restart", none, a.every) }, []func() error{holds, closed}},
	}
	if next := engine.after(srv.Spec.Version); next != "" {
		steps = append(steps, step{"moving the server to version " + next, func() error {
			return a.change(ctx, server+"/actions/switch_engine", map[string]any{"engine": engine.ID, "version": next, "acceptWarnings": true}, a.every)
		}, []func() error{holds, closed}})
	}
	steps = append(steps,
		step{"deleting the database's user", func() error { return a.apply(ctx, http.MethodDelete, "/databases/users/"+user, nil, a.every) }, nil},
		step{"deleting the database", func() error { return a.apply(ctx, http.MethodDelete, at, nil, a.every) }, nil})
	for _, s := range steps {
		if err := s.do(); err != nil {
			return fmt.Errorf("%s: %w", s.doing, err)
		}
		for _, holds := range s.holds {
			if err := holds(); err != nil {
				return fmt.Errorf("after %s: %w", s.doing, err)
			}
		}
	}
	return nil
}

// said is a command whose output its error says.
func said(command func() (string, error)) func() error {
	return func() error {
		out, err := command()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
}

// create makes a resource and returns its ID.
func (a *appServer) create(ctx context.Context, path string, in any) (string, error) {
	var set changeSet
	if err := a.call(ctx, http.MethodPost, path, in, &set); err != nil {
		return "", err
	}
	if err := a.applied(ctx, set, a.every); err != nil {
		return "", err
	}
	for _, ch := range set.Changes {
		if ch.Op == "create" {
			return ch.ID, nil
		}
	}
	return "", fmt.Errorf("the panel didn't say what it made: %+v", set)
}

// act has a resource do something, and reads what that returned into out.
func (a *appServer) act(ctx context.Context, path string, in, out any) error {
	return a.session.act(ctx, path, in, out, a.every)
}

// act has a resource do something, and reads what that returned into out.
func (p *session) act(ctx context.Context, path string, in, out any, every time.Duration) error {
	var set changeSet
	if err := p.call(ctx, http.MethodPost, path, in, &set); err != nil {
		return err
	}
	if err := p.applied(ctx, set, every); err != nil {
		return err
	}
	if err := p.call(ctx, http.MethodGet, "/changesets/"+set.ID, nil, &set); err != nil {
		return err
	}
	for _, ch := range set.Changes {
		if ch.Op == "action" && len(ch.Output) > 0 && string(ch.Output) != "null" {
			return json.Unmarshal(ch.Output, out)
		}
	}
	return fmt.Errorf("the panel didn't say what came of it: %+v", set)
}
