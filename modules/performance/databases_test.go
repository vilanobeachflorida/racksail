package performance

import (
	"context"
	"errors"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/databases"
)

// programsRun keeps the programs operations run, and runs none of them.
type programsRun struct {
	mu   sync.Mutex
	cmds []system.Command
}

func (p *programsRun) Run(_ context.Context, cmd system.Command) (system.Output, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cmds = append(p.cmds, cmd)
	return system.Output{}, errors.New("not run")
}

// option is what a program is given as --name=value.
func option(cmd system.Command, name string) (string, bool) {
	for _, a := range cmd.Args {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v, true
		}
	}
	return "", false
}

// ReadDatabase finds each database server where the databases module runs
// it, which nothing but this test ties it to: a socket, port or role it got
// wrong would read as the server not running rather than fail. Its client
// connects as the client the databases module administers the same server
// with does, from the same version's programs, and to the server's socket.
func TestReadDatabaseFindsServersWhereTheDatabasesModuleRunsThem(t *testing.T) {
	ctx := context.Background()
	for _, ref := range []databases.ServerRef{
		{Name: "main", Engine: engineMariaDB, Version: "11.8"},
		{Name: "old-maria", Engine: engineMariaDB, Version: "10.11", Account: "acme"},
		{Name: "legacy", Engine: engineMySQL, Version: "8.4", Port: 3307},
		{Name: "older", Engine: engineMySQL, Version: "8.0"},
		{Name: "shop-db", Engine: enginePercona, Version: "8.0", Account: "acme"},
		{Name: "percona", Engine: enginePercona, Version: "8.4"},
		{Name: "reports", Engine: enginePostgreSQL, Version: "17", Port: 5433},
		{Name: "own-pg", Engine: enginePostgreSQL, Version: "16", Account: "acme"},
		{Name: "pg-shared", Engine: enginePostgreSQL, Version: "18"},
		{Name: "cache-1a2b", Engine: engineValkey, Version: "8.1", Account: "acme"},
		{Name: "valkey", Engine: engineValkey, Version: "8.1"},
		{Name: "sessions", Engine: engineMemcached, Version: "1.6"},
	} {
		if err := ref.Validate(); err != nil {
			t.Fatalf("%+v: %v", ref, err)
		}
		in := DatabaseInput{Engine: ref.Engine, Version: ref.Version, Server: ref.Name, Account: ref.Account, Port: ref.Port}
		if err := in.Validate(); err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		if in.runDir() != ref.RunDir() {
			t.Errorf("%s: ReadDatabase looks in %s, but the server runs in %s", ref.Name, in.runDir(), ref.RunDir())
		}
		ours := databaseCommand(in)
		var socket string
		switch ref.Engine {
		case engineValkey:
			if i := slices.Index(ours.Args, "-s"); i >= 0 && i+1 < len(ours.Args) {
				socket = ours.Args[i+1]
			}
		case engineMemcached:
			if len(ours.Args) > 0 {
				socket = ours.Args[0]
			}
		case enginePostgreSQL:
			socket, _ = option(ours, "--host")
		default:
			socket, _ = option(ours, "--socket")
		}
		if socket != ref.Socket() {
			t.Errorf("%s: ReadDatabase connects to %q, but the server listens on %q", ref.Name, socket, ref.Socket())
		}
		if ref.Engine == engineValkey || ref.Engine == engineMemcached {
			continue
		}

		// The databases module measures its SQL servers with its own client,
		// as its superuser over the socket.
		backend := *sim.New(sim.Options{}).Backend()
		run := &programsRun{}
		backend.Exec = run
		if _, err := databases.MeasureServer.Call(ctx, agent.NewLocal(&backend, slog.New(slog.DiscardHandler)), databases.ServerInput{Server: ref}, agent.CallOptions{}); err == nil {
			t.Fatalf("%s: the databases module measured it without running its client", ref.Name)
		}
		if len(run.cmds) != 1 {
			t.Fatalf("%s: the databases module ran %+v", ref.Name, run.cmds)
		}
		theirs := run.cmds[0]
		names := []string{"--protocol", "--socket", "--user"}
		if ref.Engine == enginePostgreSQL {
			names = []string{"--host", "--port", "--username"}
		}
		for _, name := range names {
			want, ok := option(theirs, name)
			if got, _ := option(ours, name); !ok || got != want {
				t.Errorf("%s: ReadDatabase's client has %s=%q, the databases module's %q", ref.Name, name, got, want)
			}
		}
		if ref.Engine == enginePostgreSQL {
			continue
		}
		// The MySQL family's administration client is the version's own
		// beside its client, with the same libraries, or Debian's for
		// MariaDB, whose every version the module administers with Debian's.
		if path.Dir(ours.Path) != path.Dir(theirs.Path) {
			t.Errorf("%s: ReadDatabase runs %s, but the version's client is %s", ref.Name, ours.Path, theirs.Path)
		}
		if _, vendor := vendorUpstream[ref.Engine]; vendor && !slices.Equal(ours.Env, theirs.Env) {
			t.Errorf("%s: ReadDatabase's client runs with %q, the databases module's with %q", ref.Name, ours.Env, theirs.Env)
		}
	}
}
