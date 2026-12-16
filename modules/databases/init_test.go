package databases

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// agentOn serves a simulated machine's agent over HTTP, as the panel
// reaches it on its socket, and returns a client of it and a call that
// fails the test when an operation does.
func agentOn(t *testing.T, m *sim.Machine) (agent.Client, func(op string, in any)) {
	t.Helper()
	ts := httptest.NewServer(agent.NewServer(m.Backend(), "test", nil).Handler())
	t.Cleanup(ts.Close)
	client := agent.NewHTTPClient(ts.URL, ts.Client())
	return client, func(op string, in any) {
		t.Helper()
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Call(context.Background(), op, raw, agent.CallOptions{}); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
}

// What the initializers of the MySQL family run is up to their option
// files and base directory, so whatever decides it must be out of the
// panel's reach. A panel can write a server's my.cnf with the agent's file
// operations, as on the socket, and plant a server of its own where a base
// directory there would lead; the initializer runs as the server's own
// user, reads no option file, takes its base and data directories from the
// server's reference, and a MySQL or Percona Server one reads the
// statements it runs from where no file operation writes.
func TestInitializersReadNothingThePanelWrites(t *testing.T) {
	ctx := context.Background()
	for _, e := range engines {
		if !e.mysqlFamily() {
			continue
		}
		for _, v := range e.Versions {
			t.Run(e.ID+" "+v.Version, func(t *testing.T) {
				m := sim.New(sim.Options{})
				client, call := agentOn(t, m)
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
				if cmd.User != s.OSUser() {
					t.Errorf("the initializer runs as %q, not as the server's user", cmd.User)
				}
				if len(cmd.Args) == 0 || cmd.Args[0] != "--no-defaults" {
					t.Errorf("the initializer runs with %v, reading the option files it finds", cmd.Args)
				}
				for _, a := range cmd.Args {
					if strings.HasPrefix(a, "--defaults-") || strings.Contains(a, s.ConfigDir()) || strings.Contains(a, "/srv/racksail") {
						t.Errorf("the initializer is given %s", a)
					}
					// Started as root, the initializer would give the data
					// directory to the user --user names.
					if strings.HasPrefix(a, "--user=") {
						t.Errorf("the initializer is given %s", a)
					}
				}
				for _, want := range []string{"--basedir=" + bin.Basedir, "--datadir=" + s.DataDir()} {
					if !slices.Contains(cmd.Args, want) {
						t.Errorf("the initializer isn't given %s: %v", want, cmd.Args)
					}
				}
				if e.ID == engineMariaDB {
					if want := "--auth-root-socket-user=" + s.OSUser(); !slices.Contains(cmd.Args, want) {
						t.Errorf("the initializer isn't given %s: %v", want, cmd.Args)
					}
					return
				}
				init := option(cmd.Args, "init-file")
				if init != s.initSQL() || agent.CheckWrite(init) == nil {
					t.Errorf("the statements the initializer runs are in %s, which the agent's file operations may write", init)
				}
				if st, err := loadState(ctx, m, s.DataDir()); err != nil || !st.rootBySocket() {
					t.Errorf("root doesn't sign in by who runs the client: %v", err)
				}
				if _, err := m.Backend().Files.Stat(ctx, init); err == nil {
					t.Errorf("%s was left behind", init)
				}
			})
		}
	}
}

// A MySQL server reads its --init-file as the user it runs as, so
// statements left where only root reads stop it from initializing, as
// they would on a server.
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
	if err := files.Mkdir(ctx, s.DataDir(), 0o700, system.Owner{User: s.OSUser(), Group: s.OSUser()}); err != nil {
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

// An initializer that breaks off, as when the machine stops meanwhile,
// leaves a data directory the next one refuses or takes for a whole one, so
// that one starts from an empty directory. Files the panel didn't see being
// made stay where they are, and so does the data of a server that is whole.
func TestABrokenOffSetupIsDoneAgain(t *testing.T) {
	ctx := context.Background()
	for _, e := range engines {
		if !e.sql() {
			continue
		}
		for _, v := range e.Versions {
			t.Run(e.ID+" "+v.Version, func(t *testing.T) {
				s := ServerRef{Name: "db1", Engine: e.ID, Version: v.Version}
				owner := system.Owner{User: s.OSUser(), Group: s.OSUser()}
				setUp := func() (*sim.Machine, agent.Client) {
					m := sim.New(sim.Options{})
					client, call := agentOn(t, m)
					call(agent.EnsureUser.Name(), agent.EnsureUserInput{Name: s.OSUser(), System: true, Home: "/nonexistent", Locked: true})
					call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.Root(), Mode: 0o755, Parents: true})
					call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.DataDir() + "/mysql", Mode: 0o700, Owner: owner, Parents: true})
					return m, client
				}
				leave := func(m *sim.Machine) {
					t.Helper()
					if err := m.Backend().Files.Mkdir(ctx, s.DataDir()+"/mysql", 0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
						t.Fatal(err)
					}
					if err := m.Backend().Files.WriteFile(ctx, s.DataDir()+"/mysql/user.frm", nil, 0o600, owner); err != nil {
						t.Fatal(err)
					}
				}

				m, client := setUp()
				if err := m.Backend().Files.RemoveAll(ctx, s.DataDir()); err != nil {
					t.Fatal(err)
				}
				real := simMySQLInit
				if e.ID == enginePostgreSQL {
					real = simInitdb
				}
				breaks := true
				m.SetProgram(binariesOf(s.Engine, s.Version).Init, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
					if breaks {
						leave(m)
						return system.Output{ExitCode: 1, Stderr: []byte("no space left on device\n")}, nil
					}
					return real(ctx, m, cmd)
				})
				if _, err := InitServer.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{}); err == nil {
					t.Fatal("an initializer that failed set the server up")
				}
				breaks = false
				if _, err := InitServer.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{}); err != nil {
					t.Fatalf("initializing again: %v", err)
				}
				if _, err := loadState(ctx, m, s.DataDir()); err != nil {
					t.Errorf("the server has no data: %v", err)
				}
				if _, err := m.Backend().Files.Stat(ctx, s.DataDir()+"/mysql/user.frm"); err == nil {
					t.Error("what the first initializer left is still there")
				}
				if _, err := m.Backend().Files.Stat(ctx, initializingFile(s)); err == nil {
					t.Error("a server that is set up is marked as being made")
				}

				// A mark that outlived the setup, as when the machine
				// stopped right after it, doesn't cost the server its data.
				if err := m.Backend().Files.WriteFile(ctx, initializingFile(s), nil, 0o600, system.Owner{}); err != nil {
					t.Fatal(err)
				}
				if _, err := InitServer.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{}); err != nil {
					t.Errorf("a server that is set up already: %v", err)
				}
				if _, err := loadState(ctx, m, s.DataDir()); err != nil {
					t.Errorf("the server lost its data: %v", err)
				}
				if _, err := m.Backend().Files.Stat(ctx, initializingFile(s)); err == nil {
					t.Error("the mark is still there")
				}

				m, client = setUp()
				leave(m)
				if _, err := InitServer.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{}); err == nil && e.ID != engineMariaDB {
					t.Error("a server was set up over someone's files")
				}
				if _, err := m.Backend().Files.Stat(ctx, s.DataDir()+"/mysql/user.frm"); err != nil {
					t.Errorf("files the panel didn't make went: %v", err)
				}
			})
		}
	}
}

// A MySQL or Percona Server whose initializer left root with a password,
// or without one, has root sign in by who runs the client before anything
// else uses it.
func TestPrepareServerClosesRootsAccount(t *testing.T) {
	for _, engineID := range []string{engineMySQL, enginePercona} {
		t.Run(engineID, func(t *testing.T) {
			f := newFixture(t, engineID, "8.4")
			st := f.state(t, f.name)
			st.Users["root@localhost"].Password = ""
			if err := saveState(f.ctx, f.Machine, dataDirOf(f.name), st); err != nil {
				t.Fatal(err)
			}
			_, ref, err := serverOf(f.ctx, f.Store, f.srv)
			if err != nil {
				t.Fatal(err)
			}
			in := ServerInput{Server: ref}
			if out, err := PrepareServer.Call(f.ctx, f.Agent, in, agent.CallOptions{}); err != nil || !out.Changed {
				t.Errorf("preparing the server changed %+v, %v", out, err)
			}
			if !f.state(t, f.name).rootBySocket() {
				t.Error("anyone on the server may still sign in as root")
			}
			if out, err := PrepareServer.Call(f.ctx, f.Agent, in, agent.CallOptions{}); err != nil || out.Changed {
				t.Errorf("preparing it again changed %+v, %v", out, err)
			}
		})
	}
}

// The panel can link a server's data directory, or its whole root, to a
// directory of root's with the agent's file operations. Initializing the
// server then refuses the link before anything runs or is written where
// it leads.
func TestInitServerRefusesALinkedDataDirectory(t *testing.T) {
	ctx := context.Background()
	for _, e := range engines {
		if !e.sql() {
			continue
		}
		for _, linked := range []string{"data", "root"} {
			t.Run(e.ID+" "+linked, func(t *testing.T) {
				m := sim.New(sim.Options{})
				files := m.Backend().Files
				client, call := agentOn(t, m)
				s := ServerRef{Name: "db1", Engine: e.ID, Version: e.Versions[0].Version}
				call(agent.EnsureUser.Name(), agent.EnsureUserInput{Name: s.OSUser(), System: true, Home: "/nonexistent", Locked: true})
				const target = "/opt/racksail/runtimes"
				if err := ensureDirs(ctx, files, "/", target, 0o755); err != nil {
					t.Fatal(err)
				}
				if linked == "data" {
					call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.Root(), Mode: 0o755, Parents: true})
					call(agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: s.DataDir(), Target: target})
				} else {
					call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: dataRoot, Mode: 0o755, Parents: true})
					call(agent.EnsureSymlink.Name(), agent.EnsureSymlinkInput{Path: s.Root(), Target: target})
				}
				ran := 0
				m.SetProgram(binariesOf(s.Engine, s.Version).Init, func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
					ran++
					return system.Output{}, nil
				})
				_, err := InitServer.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{})
				if err == nil || !strings.Contains(err.Error(), "symbolic link") {
					t.Errorf("initializing through a link = %v", err)
				}
				if ran != 0 {
					t.Errorf("the initializer ran %d times", ran)
				}
				info, err := files.Stat(ctx, target)
				if err != nil || info.Owner != "root" || info.Perm() != 0o755 {
					t.Errorf("%s became %s's with %v: %v", target, info.Owner, info.Perm(), err)
				}
				entries, err := files.ReadDir(ctx, target)
				if err != nil || len(entries) != 0 {
					t.Errorf("%s holds %v: %v", target, entries, err)
				}
			})
		}
	}
}

// A dedicated server runs as its account's user, and is given its data:
// never a user of the system's or Racksail's own that an account's name
// would name. The reference refuses the names no account has, and the
// agent a user that isn't an account's.
func TestServersRunOnlyAsAccountsUsers(t *testing.T) {
	mariadb, _ := engineByID(engineMariaDB)
	for _, name := range []string{"root", "racksail", "mysql", "postgres", "daemon", "sshd", "nobody", "backup"} {
		s := ServerRef{Name: "db1", Engine: engineMariaDB, Version: mariadb.Versions[0].Version, Account: name}
		if err := s.Validate(); err == nil {
			t.Errorf("a server of the account %q is valid", name)
		}
		s.Replica = true
		if err := s.Validate(); err == nil {
			t.Errorf("a replica of a server of the account %q is valid", name)
		}
	}
	if err := (ServerRef{Name: "db1", Engine: engineMariaDB, Version: mariadb.Versions[0].Version, Account: "acme"}).Validate(); err != nil {
		t.Errorf("a server of the account acme: %v", err)
	}

	ctx := context.Background()
	m := sim.New(sim.Options{})
	client, call := agentOn(t, m)
	// tcpdump is a user Debian's package makes, whose name no list of the
	// system's names has.
	if err := m.Backend().Users.CreateGroup(ctx, system.Group{Name: "tcpdump", GID: 108}); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Users.CreateUser(ctx, system.User{Name: "tcpdump", UID: 108, GID: 108, Home: "/nonexistent", System: true}); err != nil {
		t.Fatal(err)
	}
	for _, e := range engines {
		if !e.sql() {
			continue
		}
		s := ServerRef{Name: "db1", Engine: e.ID, Version: e.Versions[0].Version, Account: "tcpdump"}
		call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: s.Root(), Mode: 0o755, Parents: true})
		ran := 0
		m.SetProgram(binariesOf(s.Engine, s.Version).Init, func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
			ran++
			return system.Output{}, nil
		})
		_, err := InitServer.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{})
		if err == nil || !strings.Contains(err.Error(), "isn't an account's user") {
			t.Errorf("%s: initializing a server of tcpdump = %v", e.ID, err)
		}
		if ran != 0 {
			t.Errorf("%s: the initializer ran %d times", e.ID, ran)
		}
		if _, err := m.Backend().Files.Stat(ctx, s.DataDir()); err == nil {
			t.Errorf("%s: %s was made for tcpdump", e.ID, s.DataDir())
		}
		// Data a replica left, as a server that took over has, isn't
		// handed to tcpdump either.
		if err := m.Backend().Files.Mkdir(ctx, s.DataDir(), 0o700, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		_, err = HandOver.Call(ctx, client, ServerInput{Server: s}, agent.CallOptions{})
		if err == nil || !strings.Contains(err.Error(), "isn't an account's user") {
			t.Errorf("%s: handing a server's data to tcpdump = %v", e.ID, err)
		}
		if info, err := m.Backend().Files.Stat(ctx, s.DataDir()); err != nil || info.Owner != "root" {
			t.Errorf("%s: %s became %s's: %v", e.ID, s.DataDir(), info.Owner, err)
		}
		if err := m.Backend().Files.RemoveAll(ctx, s.Root()); err != nil {
			t.Fatal(err)
		}
		if !e.replicates() {
			continue
		}
		// Nor is a replica seeded as tcpdump's server: a replica runs as a
		// user of its own.
		r := s
		r.Port = 3306
		src := ReplicaSource{Host: "198.51.100.20", Port: 3306, Password: strings.Repeat("r", 24)}
		if e.ID == enginePostgreSQL {
			r.Port, src.Port, src.Slot = 5432, 5432, "db1"
		}
		call(agent.EnsureDir.Name(), agent.EnsureDirInput{Path: r.Root(), Mode: 0o755, Parents: true})
		m.SetProgram(binariesOf(r.Engine, r.Version).BaseBackup, func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
			ran++
			return system.Output{}, nil
		})
		_, err = SeedReplica.Call(ctx, client, SeedInput{Server: r, Source: src}, agent.CallOptions{})
		if err == nil || !strings.Contains(err.Error(), "a user of its own") {
			t.Errorf("%s: seeding tcpdump's server as a replica = %v", e.ID, err)
		}
		r.Replica = true
		if err := (SeedInput{Server: r, Source: src}).Validate(); err != nil {
			t.Errorf("%s: seeding a replica of tcpdump's server: %v", e.ID, err)
		}
		if ran != 0 {
			t.Errorf("%s: the replica's initializer ran %d times", e.ID, ran)
		}
		if _, err := m.Backend().Files.Stat(ctx, r.DataDir()); err == nil {
			t.Errorf("%s: %s was made for tcpdump", e.ID, r.DataDir())
		}
		if err := m.Backend().Files.RemoveAll(ctx, r.Root()); err != nil {
			t.Fatal(err)
		}
	}
}
