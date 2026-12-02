package databases

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A switch from one engine or version to another dumps every database with
// the old engine into a directory of the switch, keeps the old data aside,
// initializes the data directory with the new engine and loads the dumps
// back. Each step marks what it did there, so a switch that stopped part
// way carries on where it was when it runs again.

// switchDir is where a switch keeps its dumps, by the generation of the
// server's settings it switches to.
func switchDir(s ServerRef, generation int64) string {
	return s.Root() + "/switch-" + strconv.FormatInt(generation, 10)
}

// SwitchInput is a switch of a server, by the generation of its settings.
type SwitchInput struct {
	Server     ServerRef `json:"server" doc:"The server as it runs: before the switch for the dumps, after it for the loads"`
	Generation int64     `json:"generation" minimum:"1" doc:"The generation of the server's settings the switch goes to"`
}

// Validate implements agent.Input.
func (in SwitchInput) Validate() error {
	if in.Generation < 1 {
		return fmt.Errorf("generation %d", in.Generation)
	}
	if err := in.Server.Validate(); err != nil {
		return err
	}
	if !in.Server.engine().sql() {
		return fmt.Errorf("%s servers don't switch engines", in.Server.engine().Title)
	}
	return nil
}

// CheckSwitchInput asks whether a server can switch.
type CheckSwitchInput struct {
	Server  ServerRef `json:"server" doc:"The server as it runs"`
	Engine  string    `json:"engine" doc:"The engine it would switch to"`
	Version string    `json:"version" doc:"The version it would switch to"`
	// AcceptWarnings lets the switch go on in spite of warnings.
	AcceptWarnings bool `json:"acceptWarnings,omitempty" doc:"Whether warnings let the switch go on"`
	// Generation is the switch's, whose dumps, once made, mean the check
	// passed for it already.
	Generation int64 `json:"generation" minimum:"1" doc:"The generation of the server's settings the switch goes to"`
}

// Validate implements agent.Input.
func (in CheckSwitchInput) Validate() error {
	if err := in.Server.Validate(); err != nil {
		return err
	}
	if in.Generation < 1 {
		return fmt.Errorf("generation %d", in.Generation)
	}
	_, _, err := checkEngine(in.Engine, in.Version)
	return err
}

// CheckSwitch stops a switch that the server's databases can't make, before
// anything of it is done; in a preview, it says why.
var CheckSwitch = agent.Register(agent.Def[CheckSwitchInput, Compatibility]{
	Name:    "databases.CheckSwitch",
	Summary: "Check that a database server can switch engines",
	Description: "Inspects what a server's databases use and refuses a switch to another engine or version when something can't move, " +
		"or when there are warnings that weren't accepted.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in CheckSwitchInput) (Compatibility, error) {
		s := in.Server
		// A switch that dumped its databases passed this check before, as
		// warnings someone accepted did; carrying it on doesn't ask again.
		if _, err := env.System.Files.Beneath(s.Root()).Stat(ctx, switchDir(s, in.Generation)+"/dumped"); err == nil {
			return Compatibility{From: engineTitle(s.Engine, s.Version), To: engineTitle(in.Engine, in.Version), Problems: []Problem{}}, nil
		}
		up, err := running(ctx, env, s)
		if err != nil {
			return Compatibility{}, err
		}
		var facts ServerFacts
		if up {
			query := mysqlInspect
			if s.Engine == enginePostgreSQL {
				query = postgresInspect
			}
			out, err := runSQL(ctx, env, s, "", query)
			if err != nil {
				return Compatibility{}, err
			}
			if facts, err = parseFacts(out); err != nil {
				return Compatibility{}, err
			}
		} else if mark, err := initializedBy(ctx, env, s); err != nil || mark == engineMark(s) {
			// A server whose data is there can only be checked while it runs.
			if err == nil {
				err = ErrNotRunning.New("server", s.Name)
			}
			return Compatibility{}, err
		}
		machine, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return Compatibility{}, err
		}
		c := compatibility(s.Engine, s.Version, in.Engine, in.Version, facts, machine.Arch)
		switch {
		case c.Blocked():
			return c, ErrSwitchBlocked.New("target", c.To, "problems", c.Summary(true))
		case len(c.Problems) > 0 && !in.AcceptWarnings:
			return c, ErrSwitchBlocked.New("target", c.To, "problems", c.Summary(false))
		}
		return c, nil
	},
})

// databasesOf lists a server's databases.
func databasesOf(ctx context.Context, env *agent.Env, s ServerRef) ([]string, error) {
	query := "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys');\n"
	if s.Engine == enginePostgreSQL {
		query = "SELECT datname FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres';\n"
	}
	out, err := runSQL(ctx, env, s, "", query)
	if err != nil {
		return nil, err
	}
	var dbs []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); databaseNamePattern.MatchString(line) {
			dbs = append(dbs, line)
		}
	}
	slices.Sort(dbs)
	return dbs, nil
}

// DumpAll dumps every database of a server with the engine it runs, into
// the switch's directory.
var DumpAll = agent.Register(agent.Def[SwitchInput, agent.Result]{
	Name:    "databases.DumpAll",
	Summary: "Dump every database of a server for a switch",
	Description: "Dumps every database of a server with the engine it runs into the switch's own directory, which only root reaches, " +
		"skipping those dumped already when the switch runs again.",
	Effects: func(in SwitchInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "dump", Target: switchDir(in.Server, in.Generation)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SwitchInput) (agent.Result, error) {
		s := in.Server
		dir := switchDir(s, in.Generation)
		files := env.System.Files.Beneath(s.Root())
		if _, err := files.Stat(ctx, dir+"/dumped"); err == nil {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "dump", Target: dir}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if up, err := reachable(ctx, env, s); err != nil || !up {
			if err == nil {
				err = ErrNotRunning.New("server", s.Name)
			}
			return agent.Result{}, err
		}
		if err := ensureDirs(ctx, env.System.Files, dataRoot, dir, 0o700); err != nil {
			return agent.Result{}, err
		}
		dbs, err := databasesOf(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		for _, db := range dbs {
			file := dir + "/" + db + ".sql"
			if _, err := files.Stat(ctx, file); err == nil {
				continue
			}
			partial := file + ".partial"
			if _, err := env.System.Exec.Run(ctx, dumpCommand(s, db, partial)); err != nil {
				_ = files.Remove(ctx, partial)
				return agent.Result{}, fmt.Errorf("dumping %s: %w", db, sqlError(s, err))
			}
			if err := files.Rename(ctx, partial, file); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), files.WriteFile(ctx, dir+"/dumped", []byte(strings.Join(dbs, "\n")+"\n"), 0o600, system.Owner{})
	},
})

// RetireData stops a server and keeps its data aside, so the new engine
// starts from an empty data directory.
var RetireData = agent.Register(agent.Def[SwitchInput, agent.Result]{
	Name:    "databases.RetireData",
	Summary: "Keep a server's old data aside for a switch",
	Description: "Stops a server that switches engines and moves its data directory aside, where it stays until the server is deleted, " +
		"so the new engine starts from an empty one. A server whose data was moved already is left alone.",
	Effects: func(in SwitchInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "move", Target: in.Server.DataDir(), Detail: "kept aside for the switch"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SwitchInput) (agent.Result, error) {
		s := in.Server
		mark, err := initializedBy(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		if mark != engineMark(s) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "move", Target: s.DataDir(), Detail: "kept aside for the switch"}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := env.System.Files.Beneath(s.Root()).Stat(ctx, switchDir(s, in.Generation)+"/dumped"); err != nil {
			return agent.Result{}, fmt.Errorf("the databases of %s weren't dumped for the switch: %w", s.Name, err)
		}
		if up, err := running(ctx, env, s); err != nil {
			return agent.Result{}, err
		} else if up {
			if err := env.System.Units.Stop(ctx, s.Unit()); err != nil {
				return agent.Result{}, err
			}
		}
		files := env.System.Files.Beneath(s.Root())
		aside := s.Root() + "/data-" + s.Engine + "-" + s.Version + "-" + strconv.FormatInt(in.Generation, 10)
		if err := files.Rename(ctx, s.DataDir(), aside); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.Remove(ctx, initializedFile(s))
	},
})

// LoadAll loads a switch's dumps into the server's new engine, each into
// the database of its name, which the plan made before.
var LoadAll = agent.Register(agent.Def[SwitchInput, agent.Result]{
	Name:    "databases.LoadAll",
	Summary: "Load a switch's dumps into the new engine",
	Description: "Loads every dump of a switch into the database of its name on the server's new engine, skipping those loaded already " +
		"when the switch runs again.",
	Effects: func(in SwitchInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "load", Target: "databases of " + in.Server.Name, Detail: switchDir(in.Server, in.Generation)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SwitchInput) (agent.Result, error) {
		s := in.Server
		dir := switchDir(s, in.Generation)
		files := env.System.Files.Beneath(s.Root())
		list, err := files.ReadFile(ctx, dir+"/dumped", 1<<20)
		if errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		}
		if err != nil {
			return agent.Result{}, err
		}
		if _, err := files.Stat(ctx, dir+"/loaded"); err == nil {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "load", Target: "databases of " + s.Name, Detail: dir}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if up, err := reachable(ctx, env, s); err != nil || !up {
			if err == nil {
				err = ErrNotRunning.New("server", s.Name)
			}
			return agent.Result{}, err
		}
		for _, db := range strings.Fields(string(list)) {
			if !databaseNamePattern.MatchString(db) {
				continue
			}
			done := dir + "/" + db + ".loaded"
			if _, err := files.Stat(ctx, done); err == nil {
				continue
			}
			if err := loadFile(ctx, env, s, db, dir+"/"+db+".sql", nil); err != nil {
				return agent.Result{}, err
			}
			if err := files.WriteFile(ctx, done, nil, 0o600, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), files.WriteFile(ctx, dir+"/loaded", nil, 0o600, system.Owner{})
	},
})
