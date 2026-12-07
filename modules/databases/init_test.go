package databases

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The initializers of the MySQL family start as root, so whatever decides
// what they run must be out of the panel's reach. A panel can write a
// server's my.cnf with the agent's file operations, as on the socket, and
// plant a server of its own where a base directory there would lead; the
// initializer reads no option file, takes its base and data directories
// from the server's reference, and a MySQL or Percona Server one reads the
// statements it runs from where no file operation writes, as the user it
// runs as by then.
func TestInitializersReadNothingThePanelWrites(t *testing.T) {
	ctx := context.Background()
	for _, e := range engines {
		if !e.mysqlFamily() {
			continue
		}
		for _, v := range e.Versions {
			t.Run(e.ID+" "+v.Version, func(t *testing.T) {
				m := sim.New(sim.Options{})
				ts := httptest.NewServer(agent.NewServer(m.Backend(), "test", nil).Handler())
				defer ts.Close()
				client := agent.NewHTTPClient(ts.URL, ts.Client())
				call := func(op string, in any) {
					t.Helper()
					raw, err := json.Marshal(in)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := client.Call(ctx, op, raw, agent.CallOptions{}); err != nil {
						t.Fatalf("%s: %v", op, err)
					}
				}
				s := ServerRef{Name: "db1", Engine: e.ID, Version: v.Version}
				owner := system.Owner{User: s.OSUser(), Group: s.OSUser()}
				call(agent.EnsureUser.Name(), agent.EnsureUserInput{Name: s.OSUser(), System: true, Home: "/nonexistent", Locked: true})
				call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.Root(), Mode: 0o755, Parents: true})
				call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.DataDir(), Mode: 0o700, Owner: owner})
				call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.StagingDir(), Mode: 0o700})
				// What a panel that was broken into can do with the
				// generic file operations.
				call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.ConfigDir(), Mode: 0o755, Parents: true})
				call(agent.WriteFile.Name(), agent.WriteFileInput{Path: s.ConfigDir() + "/my.cnf", Mode: 0o644,
					Content: []byte("[mysqld]\nbasedir=/srv/racksail/x\ndatadir=/srv/racksail/x/data\nplugin_load_add=/srv/racksail/x/evil.so\n")})
				call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: "/srv/racksail/x/bin", Mode: 0o755, Parents: true})
				call(agent.WriteFile.Name(), agent.WriteFileInput{Path: "/srv/racksail/x/bin/mariadbd", Mode: 0o755, Content: []byte("#!/bin/sh\n")})

				bin := binariesOf(s.Engine, s.Version)
				var ran []system.Command
				m.SetProgram(bin.Init, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
					ran = append(ran, cmd)
					return simMySQLInit(ctx, m, cmd)
				})
				if _, err := InitServer.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{}); err != nil {
					t.Fatalf("initializing: %v", err)
				}
				if len(ran) != 1 {
					t.Fatalf("the initializer ran %d times", len(ran))
				}
				cmd := ran[0]
				if cmd.User != "" || len(cmd.Args) == 0 || cmd.Args[0] != "--no-defaults" {
					t.Errorf("the initializer runs as %q with %v, reading the option files it finds", cmd.User, cmd.Args)
				}
				for _, a := range cmd.Args {
					if strings.HasPrefix(a, "--defaults-") || strings.Contains(a, s.ConfigDir()) || strings.Contains(a, "/srv/racksail") {
						t.Errorf("the initializer is given %s", a)
					}
				}
				for _, want := range []string{"--basedir=" + bin.Basedir, "--datadir=" + s.DataDir(), "--user=" + s.OSUser()} {
					if !slices.Contains(cmd.Args, want) {
						t.Errorf("the initializer isn't given %s: %v", want, cmd.Args)
					}
				}
				if e.ID == engineMariaDB {
					return
				}
				init := option(cmd.Args, "init-file")
				if init != s.initSQL() || agent.CheckWrite(init) == nil {
					t.Errorf("the statements the initializer runs are in %s, which the agent's file operations may write", init)
				}
				if !slices.Contains(cmd.Args, "--plugin-load-add=auth_socket.so") {
					t.Errorf("the plugin root signs in with isn't loaded: %v", cmd.Args)
				}
				if _, err := m.Backend().Files.Stat(ctx, init); err == nil {
					t.Errorf("%s was left behind", init)
				}
			})
		}
	}
}

// A MySQL server reads its --init-file once it has become the user it
// runs as, so statements left where only root reads stop it from
// initializing, as they would on a server.
func TestTheInitFileIsReadAsTheServersUser(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	files := m.Backend().Files
	s := ServerRef{Name: "db1", Engine: engineMySQL, Version: "8.4"}
	if err := m.Backend().Users.CreateGroup(ctx, system.Group{Name: s.OSUser(), GID: 61190}); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Users.CreateUser(ctx, system.User{Name: s.OSUser(), UID: 61190, GID: 61190, Home: "/nonexistent"}); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirs(ctx, files, "/var", s.Root(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := files.Mkdir(ctx, s.StagingDir(), 0o700, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	hidden := s.StagingDir() + "/init.sql"
	if err := files.WriteFile(ctx, hidden, []byte(initStatements), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	cmd := mysqlInit(s)
	for i, a := range cmd.Args {
		if strings.HasPrefix(a, "--init-file=") {
			cmd.Args[i] = "--init-file=" + hidden
		}
	}
	out, err := simMySQLInit(ctx, m, cmd)
	if err != nil || out.ExitCode == 0 || !strings.Contains(string(out.Stderr), "bootstrap file") {
		t.Errorf("initializing with statements only root reads = %d %s, %v", out.ExitCode, out.Stderr, err)
	}
}
