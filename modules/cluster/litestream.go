package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// On the panel's server Litestream runs as a service of its own, which the
// agent installs and systemd keeps running: as the panel's user, the only
// one that may open the panel's database, in the panel's sandbox and
// without a network. EnsureUnit refuses services that run as a platform
// user, so EnsureLitestream renders this one itself from typed input, as
// the agent renders Racksail's own units, and the agent's policy keeps the
// panel's unit files, drop-ins and limits away from it, so nothing the
// panel supplies reaches what it runs.

// LitestreamUnit is Litestream's service on the panel's server.
const LitestreamUnit = "racksail-litestream.service"

// litestreamMemory is what Litestream takes, for the preview.
const litestreamMemory = 40 << 20

// LitestreamInput is the Litestream that streams the panel's database.
type LitestreamInput struct {
	Version     string `json:"version" doc:"The installed release of Litestream that runs, such as 0.5.17"`
	SyncSeconds int    `json:"syncSeconds" minimum:"1" maximum:"60" doc:"How often Litestream writes what changed in the panel's database to the replica, in seconds"`
}

var litestreamVersionPattern = lazyregexp.New(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)

// Validate implements agent.Input.
func (in LitestreamInput) Validate() error {
	if !litestreamVersionPattern.MatchString(in.Version) {
		return fmt.Errorf("%q isn't a release of Litestream, such as %s", in.Version, litestreamRelease.Version)
	}
	if in.SyncSeconds < 1 || in.SyncSeconds > 60 {
		return fmt.Errorf("the sync interval is 1 to 60 seconds, not %d", in.SyncSeconds)
	}
	return nil
}

// isDir reports whether p is a directory.
func isDir(ctx context.Context, files system.Files, p string) bool {
	info, err := files.Stat(ctx, p)
	return err == nil && info.IsDir()
}

// litestreamBinaryOf is the program of an installed release.
func litestreamBinaryOf(version string) string {
	return modules.RuntimeDir("litestream", version) + "/litestream"
}

// panelDatabasePath is the panel's database on an installed server, the
// only state directory the panel's sandbox lets it write.
func panelDatabasePath() string { return path.Join(system.StateDir, "state.db") }

// litestreamUnitFile renders Litestream's service.
func litestreamUnitFile(version string) ([]byte, error) {
	start, err := system.QuoteExec([]string{litestreamBinaryOf(version), "replicate", "-config", litestreamConfigPath(system.StateDir)})
	if err != nil {
		return nil, err
	}
	var u system.UnitFile
	u.Section("Unit").Add("Description", "Racksail standby panel's Litestream").
		Add("Documentation", "https://github.com/vilanobeachflorida/racksail").
		Add("After", system.PanelUnit)
	u.Section("Service").
		Add("Type", "exec").
		Add("ExecStart", start).
		Add("User", panelUser).Add("Group", panelUser).
		Add("Slice", system.PlatformSlice).
		// Five seconds after it stops, as the health report expects.
		Add("Restart", "always").Add("RestartSec", "5s").
		Add("MemoryMax", "256M").
		Add("ReadWritePaths", system.StateDir).
		// The replica is a directory, so nothing it does needs a network.
		Add("PrivateNetwork", "yes").
		Add("CapabilityBoundingSet", "").
		AddEntries(system.PlatformHardening()...)
	u.Section("Install").Add("WantedBy", "multi-user.target")
	return u.Render()
}

// EnsureLitestream has the standby panel's Litestream run on the panel's
// server: it writes Litestream's configuration and service, and starts
// the service, or starts it again when either changed.
var EnsureLitestream = agent.Register(agent.Def[LitestreamInput, agent.Result]{
	Name:    "cluster.EnsureLitestream",
	Summary: "Run Litestream for the standby panel",
	Description: "Writes the configuration that streams the panel's database into the replica directory in the panel's state directory, and " +
		LitestreamUnit + ", which runs the given installed release of Litestream as the panel's user, in the panel's sandbox and without a network, " +
		"then starts the service, or restarts it when either changed. systemd starts it again five seconds after it stops.",
	Effects: func(in LitestreamInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: litestreamConfigPath(system.StateDir)},
			{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + LitestreamUnit},
			{Type: system.EffectService, Action: "start", Target: LitestreamUnit, MemoryBytes: litestreamMemory},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in LitestreamInput) (agent.Result, error) {
		files, units := env.System.Files, env.System.Units
		// Installing a release makes its directory, which holds the program.
		if dir := modules.RuntimeDir("litestream", in.Version); !isDir(ctx, files, dir) {
			return agent.Result{}, fmt.Errorf("release %s of Litestream isn't installed in %s: %w", in.Version, dir, system.ErrNotFound)
		}
		config := litestreamConfigFile(panelDatabasePath(), panelReplica(system.StateDir), time.Duration(in.SyncSeconds)*time.Second)
		unit, err := litestreamUnitFile(in.Version)
		if err != nil {
			return agent.Result{}, err
		}
		configPath := litestreamConfigPath(system.StateDir)
		cur, err := files.ReadFile(ctx, configPath, 64<<10)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		newConfig := !bytes.Equal(cur, config)
		curUnit, err := units.ReadUnit(ctx, LitestreamUnit)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		newUnit := !bytes.Equal(curUnit, unit)
		// A Litestream that runs when its unit changes, as it does for a new
		// release, runs the one before until it starts again.
		st, err := units.Status(ctx, LitestreamUnit)
		if err != nil {
			return agent.Result{}, err
		}
		var effects []system.Effect
		if newConfig {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: configPath, DiskBytes: int64(len(config))})
		}
		if newUnit {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + LitestreamUnit, DiskBytes: int64(len(unit))})
		}
		restart := st.Active() && (newConfig || newUnit)
		switch {
		case restart:
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: LitestreamUnit})
		case !st.Active():
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "start", Target: LitestreamUnit, MemoryBytes: litestreamMemory})
		}
		if st.UnitFileState != "enabled" {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "enable", Target: LitestreamUnit})
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if newConfig {
			if err := files.WriteFile(ctx, configPath, config, 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		if newUnit {
			if err := units.WriteUnit(ctx, LitestreamUnit, unit); err != nil {
				return agent.Result{}, err
			}
			if err := units.DaemonReload(ctx); err != nil {
				return agent.Result{}, err
			}
		}
		if st.UnitFileState != "enabled" {
			if err := units.Enable(ctx, LitestreamUnit); err != nil {
				return agent.Changed(effects...), err
			}
		}
		if restart {
			return agent.Changed(effects...), units.Restart(ctx, LitestreamUnit)
		}
		if !st.Active() {
			return agent.Changed(effects...), units.Start(ctx, LitestreamUnit)
		}
		return agent.Changed(effects...), nil
	},
})

// litestreamFailure says why Litestream doesn't run on the panel's server
// while the standby panel needs it, and since when the module has seen it
// so: "" while it runs, and while no standby panel needs it. One that keeps
// stopping, which systemd starts again each time, counts as not running
// until it has run for a while.
func (m *Module) litestreamFailure(ctx context.Context) (string, time.Time) {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return "", time.Time{}
	}
	list, _, err := PanelStandby.List(ctx, svc.Store, store.Query{Limit: 1})
	if err != nil {
		return "", time.Time{}
	}
	needed := false
	for _, ps := range list {
		// Litestream runs once the standby panel was set up.
		needed = needed || !ps.Deleted() && ps.Status.Version != "" && !promotedHere(ps.Spec, ps.Status)
	}
	if !needed {
		return m.litestreamSeen("")
	}
	st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: LitestreamUnit}, agent.CallOptions{})
	why := ""
	switch {
	case err != nil:
		why = "its service can't be read: " + i18n.From(err).Message
	case st.LoadState == "not-found":
		why = "its service isn't installed"
	case !st.Active():
		why = "its service is " + st.ActiveState
		if st.SubState != "" && st.SubState != st.ActiveState {
			why += " (" + st.SubState + ")"
		}
	case st.Restarts > 0 && !st.ActiveSince.IsZero() && time.Since(st.ActiveSince) < litestreamGrace:
		why = "it keeps stopping: systemd started it again " + strconv.Itoa(st.Restarts) + " times"
	}
	return m.litestreamSeen(why)
}

// litestreamSeen records what the module saw of Litestream, and returns
// it with since when it hasn't run.
func (m *Module) litestreamSeen(why string) (string, time.Time) {
	m.litestreamMu.Lock()
	defer m.litestreamMu.Unlock()
	if why == "" {
		m.litestreamDown = time.Time{}
		return "", time.Time{}
	}
	if m.litestreamDown.IsZero() {
		m.litestreamDown = time.Now().UTC()
	}
	return why, m.litestreamDown
}
