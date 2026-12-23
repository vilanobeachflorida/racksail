package mail

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// What the agent may touch for the mail module: Rspamd's configuration,
// the mail service's state and the directories Postfix hands mail to Cyrus
// and Rspamd through, and the units of the software. Rspamd runs as
// _rspamd from the start, so its configuration can make nothing run as
// root. Postfix's master runs as root, and Cyrus's does until it has bound
// its services, so Postfix's configuration is ConfigurePostfix's alone to
// write and Cyrus's ConfigureCyrus's. Roundcube's package runs Roundcube's
// update script as root when it is upgraded, which loads config.inc.php
// and the plugins it turns on, so those are ConfigureWebmail's alone to
// write.
func init() {
	for _, root := range []string{
		path.Dir(render.RspamdLocal),
		mailauth.StateDir, render.SpoolDir, render.WebmailState,
		render.CyrusSpool + "/domain", render.SieveDir + "/domain", render.ValkeyState,
	} {
		agent.AllowWrite(root)
	}
	agent.AllowRead(path.Dir(render.RoundcubeSQL))
	for _, unit := range []string{"postfix.service", "postfix@-.service", "cyrus-imapd.service", "rspamd.service", "valkey-server.service"} {
		agent.AllowUnit(unit)
	}
}

// Programs the operations run.
const (
	postqueue    = "/usr/sbin/postqueue"
	postsuper    = "/usr/sbin/postsuper"
	postcat      = "/usr/sbin/postcat"
	sendmail     = "/usr/sbin/sendmail"
	rspamc       = "/usr/bin/rspamc"
	rspamadm     = "/usr/bin/rspamadm"
	posttls      = "/usr/sbin/posttls-finger"
	sqlite3      = "/usr/bin/sqlite3"
	toolTimeout  = 10 * time.Minute
	copyTimeout  = 6 * time.Hour
	maxToolBatch = 32 << 20
)

// cyrusWait is how long the mail tool waits for a Cyrus that runs to listen.
const cyrusWait = 2 * time.Minute

// invoke runs another operation from inside one, with its checks, as the
// agent's own operations run each other.
func invoke[Out any](ctx context.Context, env *agent.Env, op agent.Entry, in any) (Out, error) {
	var out Out
	raw, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	res, err := op.Invoke(ctx, env, raw)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(res, &out)
}

// ConfigFile is a file a configuration step writes.
type ConfigFile struct {
	Path    string       `json:"path" doc:"Absolute path of the file"`
	Content []byte       `json:"content,omitempty" doc:"The file's contents"`
	Mode    agent.Mode   `json:"mode" doc:"Permission bits in octal, such as 0640"`
	Owner   system.Owner `json:"owner,omitzero" doc:"Owner; root when empty"`
}

// WriteConfigInput writes configuration files and has the services that
// read them pick them up.
type WriteConfigInput struct {
	Files []ConfigFile `json:"files" doc:"The files to write"`
	// Reload and Restart name units to reload or restart when a file
	// changed and they run.
	Reload  []string `json:"reload,omitempty" doc:"Units to reload when a file changed"`
	Restart []string `json:"restart,omitempty" doc:"Units to restart when a file changed"`
}

// Validate implements agent.Input.
func (in WriteConfigInput) Validate() error {
	if len(in.Files) == 0 || len(in.Files) > 100 {
		return errors.New("give between 1 and 100 files")
	}
	for _, f := range in.Files {
		if err := f.input().Validate(); err != nil {
			return err
		}
	}
	for _, u := range append(slices.Clone(in.Reload), in.Restart...) {
		if !system.ValidUnitName(u) {
			return fmt.Errorf("%q is not a unit name", u)
		}
	}
	return nil
}

func (f ConfigFile) input() agent.WriteFileInput {
	return agent.WriteFileInput{Path: f.Path, Content: f.Content, Mode: f.Mode, Owner: f.Owner}
}

// WriteConfig writes files and reloads or restarts the units that read
// them when any changed.
var WriteConfig = agent.Register(agent.Def[WriteConfigInput, agent.Result]{
	Name:    "mail.WriteConfig",
	Summary: "Write mail configuration",
	Description: "Writes configuration files of the mail services, then reloads or restarts the units named when any file changed " +
		"and the unit runs. Rspamd's own test has to pass first; when it doesn't, the files go back to what they were. " +
		"Nothing happens when every file is as asked.",
	Effects: func(in WriteConfigInput) []system.Effect {
		var out []system.Effect
		for _, f := range in.Files {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: f.Path, DiskBytes: int64(len(f.Content))})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in WriteConfigInput) (agent.Result, error) {
		tested := !env.Check && slices.Contains(in.Reload, rspamdUnit)
		var res agent.Result
		var undo []func() error
		for _, f := range in.Files {
			var back func() error
			if tested {
				var err error
				if back, err = putBack(ctx, env, f.Path); err != nil {
					return res, err
				}
			}
			r, err := invoke[agent.Result](ctx, env, agent.WriteFile, f.input())
			if err != nil {
				return res, err
			}
			if r.Changed {
				undo = append(undo, back)
				res.Changed = true
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		if !res.Changed {
			return res, nil
		}
		if tested {
			if err := testRspamd(ctx, env); err != nil {
				for _, back := range undo {
					err = errors.Join(err, back())
				}
				return agent.Result{}, err
			}
		}
		for _, units := range []struct {
			names []string
			op    agent.Entry
		}{{in.Reload, agent.ReloadUnit}, {in.Restart, agent.RestartUnit}} {
			for _, u := range units.names {
				st, err := env.System.Units.Status(ctx, u)
				if err != nil || !st.Active() {
					continue
				}
				r, err := invoke[agent.Result](ctx, env, units.op, agent.UnitInput{Name: u})
				if err != nil {
					return res, err
				}
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		return res, nil
	},
})

// putBack returns what puts a file back the way it is now, which is gone
// when it isn't there.
func putBack(ctx context.Context, env *agent.Env, p string) (func() error, error) {
	files, err := agent.Beneath(env, p, false)
	if err != nil {
		return nil, err
	}
	info, err := files.Stat(ctx, p)
	if missing(err) {
		return func() error {
			_, err := invoke[agent.Result](ctx, env, agent.RemovePath, agent.RemovePathInput{Path: p})
			return err
		}, nil
	}
	if err != nil {
		return nil, err
	}
	content, err := files.ReadFile(ctx, p, maxConfigRead)
	if err != nil {
		return nil, err
	}
	was := ConfigFile{Path: p, Content: content, Mode: agent.Mode(info.Perm()), Owner: system.Owner{User: info.Owner, Group: info.Group}}
	return func() error {
		_, err := invoke[agent.Result](ctx, env, agent.WriteFile, was.input())
		return err
	}, nil
}

// Rspamd's unit, and the user it and its test run as.
const (
	rspamdUnit = "rspamd.service"
	rspamdUser = "_rspamd"
)

// testRspamd has Rspamd test its configuration. A running Rspamd that is
// reloaded with one it refuses keeps the one it has and says so only in its
// log, so nobody would notice until it next started, and didn't. The test
// runs the configuration's Lua, so it runs as Rspamd does.
func testRspamd(ctx context.Context, env *agent.Env) error {
	out, err := env.System.Exec.Run(ctx, system.Command{Path: rspamadm, Args: []string{"configtest"}, User: rspamdUser, Timeout: time.Minute})
	if err == nil {
		return nil
	}
	reason := oneLine(string(out.Stderr))
	if reason == "" {
		reason = err.Error()
	}
	return fmt.Errorf("these settings don't pass Rspamd's own test: %s: %w", reason, system.ErrInvalid)
}

// quietUnits are the services packages the mail server installs start on
// their own that it doesn't run, by the package that ships each: Rspamd
// keeps its statistics in a Valkey of its own rather than Debian's.
var quietUnits = map[string]string{"valkey-server.service": "valkey-server"}

// InstallQuietlyInput installs packages and keeps the services they start
// that nothing asked for stopped.
type InstallQuietlyInput struct {
	agent.InstallPackagesInput
	// Quiet are services the packages start on their own that the mail
	// server doesn't run.
	Quiet []string `json:"quiet,omitempty" doc:"Services the packages start that the mail server doesn't run, stopped and disabled when this install brought them"`
}

// Validate implements agent.Input.
func (in InstallQuietlyInput) Validate() error {
	if err := in.InstallPackagesInput.Validate(); err != nil {
		return err
	}
	for _, u := range in.Quiet {
		pkg, ok := quietUnits[u]
		if !ok {
			return fmt.Errorf("%s isn't a service the mail server keeps stopped", u)
		}
		if !slices.ContainsFunc(in.Packages, func(p system.PackageRequest) bool { return p.Name == pkg }) {
			return fmt.Errorf("%s comes with %s, which isn't being installed", u, pkg)
		}
	}
	return nil
}

// InstallQuietly installs packages as InstallPackages does, then stops and
// disables the services among them that the install brought and nothing
// asked for. A package that was installed before, as by another module that
// runs its service, keeps it as it is.
var InstallQuietly = agent.Register(agent.Def[InstallQuietlyInput, agent.Result]{
	Name:    "mail.InstallQuietly",
	Summary: "Install packages without the services nobody uses",
	Description: "Installs Debian packages as InstallPackages does, then stops and disables the services named that the " +
		"packages started on their own, unless the package was installed before.",
	Effects: func(in InstallQuietlyInput) []system.Effect {
		var out []system.Effect
		for _, p := range in.Packages {
			out = append(out, system.Effect{Type: system.EffectPackage, Action: "install", Target: p.Name, Detail: p.Version})
		}
		for _, u := range in.Quiet {
			out = append(out, system.Effect{Type: system.EffectService, Action: "stop", Target: u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in InstallQuietlyInput) (agent.Result, error) {
		names := make([]string, len(in.Packages))
		for i, p := range in.Packages {
			names[i] = p.Name
		}
		had, err := env.System.Packages.Installed(ctx, names...)
		if err != nil {
			return agent.Result{}, err
		}
		before := map[string]bool{}
		for _, p := range had {
			before[p.Name] = true
		}
		res, err := invoke[agent.Result](ctx, env, agent.InstallPackages, in.InstallPackagesInput)
		if err != nil {
			return res, err
		}
		for _, u := range in.Quiet {
			if before[quietUnits[u]] {
				continue
			}
			if env.Check {
				res.Effects = append(res.Effects, system.Effect{Type: system.EffectService, Action: "stop", Target: u, Detail: "started by its package; the mail server doesn't use it"})
				continue
			}
			st, err := env.System.Units.Status(ctx, u)
			if err != nil {
				return res, err
			}
			if st.Active() {
				r, err := invoke[agent.Result](ctx, env, agent.StopUnit, agent.UnitInput{Name: u})
				if err != nil {
					return res, err
				}
				res.Changed = res.Changed || r.Changed
				res.Effects = append(res.Effects, r.Effects...)
			}
			if st.UnitFileState == "enabled" {
				r, err := invoke[agent.Result](ctx, env, agent.DisableUnits, agent.UnitsInput{Names: []string{u}})
				if err != nil {
					return res, err
				}
				res.Changed = res.Changed || r.Changed
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		return res, nil
	},
})

// quietly installs software's packages with InstallQuietly, keeping the
// services named stopped.
func quietly(steps []agent.Step, units ...string) []agent.Step {
	out := slices.Clone(steps)
	for i, s := range out {
		if in, ok := s.Input.(agent.InstallPackagesInput); ok && s.Op == agent.InstallPackages.Name() {
			out[i] = InstallQuietly.Titled(s.Title, InstallQuietlyInput{InstallPackagesInput: in, Quiet: units})
		}
	}
	return out
}

// generatedPath reports whether p is in the mail module's generated
// configuration.
func generatedPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && strings.HasPrefix(p, render.Generated+"/")
}

// AssembleMapInput joins the files of a directory into one map.
type AssembleMapInput struct {
	Dir string `json:"dir" doc:"The directory whose files make the map, one or more lines each"`
	Out string `json:"out" doc:"The map file to write"`
}

// Validate implements agent.Input.
func (in AssembleMapInput) Validate() error {
	if !generatedPath(in.Dir) || !generatedPath(in.Out) || strings.HasPrefix(in.Out, in.Dir+"/") {
		return fmt.Errorf("maps are assembled within %s, from a directory beside the map", render.Generated)
	}
	return nil
}

// AssembleMap writes a map from the files each resource keeps in a
// directory, so a change to one resource never rewrites another's line.
var AssembleMap = agent.Register(agent.Def[AssembleMapInput, agent.Result]{
	Name:    "mail.AssembleMap",
	Summary: "Assemble a mail map",
	Description: "Writes a map Rspamd reads, such as the domains' DKIM selectors, from the files in a directory, in the order " +
		"of their names. Rspamd notices the new map by itself.",
	Effects: func(in AssembleMapInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Out}}
	},
	Run: func(ctx context.Context, env *agent.Env, in AssembleMapInput) (agent.Result, error) {
		var b bytes.Buffer
		b.WriteString("# Generated by Racksail's mail module from " + in.Dir + "; changes here are replaced.\n")
		info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: in.Dir})
		if err != nil {
			return agent.Result{}, err
		}
		if info.Exists {
			list, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: in.Dir})
			if err != nil {
				return agent.Result{}, err
			}
			slices.SortFunc(list.Entries, func(a, b system.FileInfo) int { return strings.Compare(a.Path, b.Path) })
			for _, e := range list.Entries {
				if !e.Mode.IsRegular() {
					continue
				}
				f, err := invoke[agent.FileContent](ctx, env, agent.ReadFile, agent.ReadFileInput{Path: e.Path, MaxBytes: 64 << 10})
				if err != nil {
					return agent.Result{}, err
				}
				b.Write(f.Content)
				if len(f.Content) > 0 && f.Content[len(f.Content)-1] != '\n' {
					b.WriteByte('\n')
				}
			}
		}
		return invoke[agent.Result](ctx, env, agent.WriteFile, agent.WriteFileInput{Path: in.Out, Content: b.Bytes(), Mode: 0o644})
	},
})

// PruneFilesInput removes files of a directory that are no longer wanted.
type PruneFilesInput struct {
	Dir    string   `json:"dir" doc:"The directory"`
	Prefix string   `json:"prefix" doc:"Only names starting with this are removed"`
	Suffix string   `json:"suffix,omitempty" doc:"Only names ending with this are removed"`
	Keep   []string `json:"keep,omitempty" doc:"Names that stay"`
}

// pruned reports whether a file is one of those to remove: the prefix,
// then a single label without dots, such as a DKIM selector, then the
// suffix. A prefix of example.co. thus leaves example.co.uk's files alone.
func (in PruneFilesInput) pruned(name string) bool {
	rest, ok := strings.CutPrefix(name, in.Prefix)
	if !ok {
		return false
	}
	label, ok := strings.CutSuffix(rest, in.Suffix)
	return ok && label != "" && !strings.Contains(label, ".") && !slices.Contains(in.Keep, name)
}

var pruneNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9._@+-]{0,250}$`)

// Validate implements agent.Input.
func (in PruneFilesInput) Validate() error {
	if !generatedPath(in.Dir) {
		return fmt.Errorf("files are pruned within %s", render.Generated)
	}
	if !pruneNamePattern.MatchString(in.Prefix) {
		return fmt.Errorf("prefix %q", in.Prefix)
	}
	return nil
}

// PruneFiles removes what a resource kept before and no longer needs, such
// as the key of a retired DKIM selector.
var PruneFiles = agent.Register(agent.Def[PruneFilesInput, agent.Result]{
	Name:        "mail.PruneFiles",
	Summary:     "Remove mail files no longer wanted",
	Description: "Removes the files of a directory of the mail module's configuration named by a prefix, one label without dots and a suffix, apart from those to keep.",
	Run: func(ctx context.Context, env *agent.Env, in PruneFilesInput) (agent.Result, error) {
		var res agent.Result
		info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: in.Dir})
		if err != nil || !info.Exists {
			return res, err
		}
		list, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: in.Dir})
		if err != nil {
			return res, err
		}
		for _, e := range list.Entries {
			if !in.pruned(path.Base(e.Path)) {
				continue
			}
			r, err := invoke[agent.Result](ctx, env, agent.RemovePath, agent.RemovePathInput{Path: e.Path})
			if err != nil {
				return res, err
			}
			if r.Changed {
				res.Changed = true
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		return res, nil
	},
})

// racksailBinary finds the racksail executable on the machine.
func racksailBinary(ctx context.Context, env *agent.Env) (string, error) {
	for _, b := range []string{"/usr/bin/racksail", "/usr/local/bin/racksail"} {
		if info, err := env.System.Files.Stat(ctx, b); err == nil && info.Mode.IsRegular() {
			return b, nil
		}
	}
	return "", fmt.Errorf("the racksail binary isn't at /usr/bin/racksail or /usr/local/bin/racksail: %w", system.ErrNotFound)
}

// Unit sets the mail module installs.
const (
	UnitsAuth    = "auth"
	UnitsWebmail = "webmail"
)

// EnsureUnitsInput installs or removes a set of the mail module's units.
type EnsureUnitsInput struct {
	Set    string `json:"set" enum:"auth,webmail" doc:"auth for the mail service and its sockets, webmail for webmail's socket, wake proxy and PHP"`
	Remove bool   `json:"remove,omitempty" doc:"Remove the units instead"`
}

// Validate implements agent.Input.
func (in EnsureUnitsInput) Validate() error {
	if in.Set != UnitsAuth && in.Set != UnitsWebmail {
		return fmt.Errorf("unit set %q", in.Set)
	}
	return nil
}

func unitNames(set string) []string {
	if set == UnitsWebmail {
		return render.WebmailUnitNames()
	}
	return render.AuthUnitNames(true)
}

// EnsureUnits installs the units of the mail service or of webmail, which
// run the racksail binary wherever it is installed. The mail service gets
// Cyrus's sockets once Cyrus's user exists; until then their units go, as
// systemd would fail to open them at every boot.
var EnsureUnits = agent.Register(agent.Def[EnsureUnitsInput, agent.Result]{
	Name:    "mail.EnsureUnits",
	Summary: "Install the mail service's or webmail's units",
	Description: "Renders the units of the mail service and its sockets, or of webmail, with the path of the racksail binary on " +
		"this server, and installs them as EnsureUnit does, with its checks; or removes them. The mail service has no sockets " +
		"for Cyrus until Cyrus is installed.",
	Effects: func(in EnsureUnitsInput) []system.Effect {
		var out []system.Effect
		for _, u := range unitNames(in.Set) {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in EnsureUnitsInput) (agent.Result, error) {
		var res agent.Result
		add := func(r agent.Result) {
			if r.Changed {
				res.Changed = true
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		if in.Remove {
			for _, u := range unitNames(in.Set) {
				r, err := invoke[agent.Result](ctx, env, agent.RemoveUnit, agent.UnitInput{Name: u})
				if err != nil {
					return res, err
				}
				add(r)
			}
			return res, nil
		}
		bin, err := racksailBinary(ctx, env)
		if err != nil {
			return res, err
		}
		var units map[string][]byte
		if in.Set == UnitsWebmail {
			units, err = render.WebmailUnits(bin)
		} else {
			var cyrus bool
			if cyrus, err = hasCyrus(ctx, env); err == nil {
				units, err = render.AuthUnits(bin, cyrus)
			}
		}
		if err != nil {
			return res, err
		}
		for _, n := range sortedNames(units) {
			r, err := invoke[agent.Result](ctx, env, agent.EnsureUnit, agent.EnsureUnitInput{Name: n, Content: units[n]})
			if err != nil {
				return res, err
			}
			add(r)
		}
		for _, n := range unitNames(in.Set) {
			if _, ok := units[n]; ok {
				continue
			}
			r, err := invoke[agent.Result](ctx, env, agent.RemoveUnit, agent.UnitInput{Name: n})
			if err != nil {
				return res, err
			}
			add(r)
		}
		return res, nil
	},
})

// hasCyrus reports whether Cyrus's user exists, which its package adds.
func hasCyrus(ctx context.Context, env *agent.Env) (bool, error) {
	_, err := env.System.Users.LookupUser(ctx, render.CyrusUser)
	if errors.Is(err, system.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// StartService starts the mail service with the sockets installed for it.
// systemd starts those the service names before it, but opens none while
// it runs, so a service that runs without one is restarted: Cyrus's come
// with the first mailbox, and an update can bring others.
var StartService = agent.Register(agent.Def[NoInput, agent.Result]{
	Name:    "mail.StartService",
	Summary: "Start the mail service",
	Description: "Starts the mail service with the sockets installed for it. One that runs without all of them is restarted, as " +
		"systemd opens no socket of a service that runs.",
	Effects: func(NoInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "start", Target: render.AuthService}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (agent.Result, error) {
		closed, err := closedSockets(ctx, env)
		if err != nil {
			return agent.Result{}, err
		}
		st, err := env.System.Units.Status(ctx, render.AuthService)
		if err != nil {
			return agent.Result{}, err
		}
		op := agent.StartUnit
		if st.Active() && len(closed) > 0 {
			op = agent.RestartUnit
		}
		res, err := invoke[agent.Result](ctx, env, op, agent.UnitInput{Name: render.AuthService})
		if err != nil || env.Check {
			return res, err
		}
		// The service starts all the same without a socket that fails to.
		if closed, err = closedSockets(ctx, env); err != nil {
			return res, err
		}
		if len(closed) > 0 {
			return res, fmt.Errorf("systemd couldn't start %s", strings.Join(closed, ", "))
		}
		return res, nil
	},
})

// closedSockets lists the mail service's sockets that are installed but
// not open.
func closedSockets(ctx context.Context, env *agent.Env) ([]string, error) {
	var out []string
	for _, s := range mailauth.Sockets {
		unit := render.AuthSocketUnit(s)
		st, err := env.System.Units.Status(ctx, unit)
		if err != nil {
			return nil, err
		}
		if st.LoadState != "not-found" && !st.Active() {
			out = append(out, unit)
		}
	}
	return out, nil
}

// runTool runs the mail tool as the mail service's user. systemd has Cyrus
// running as soon as its master is, which recovers Cyrus's databases before
// it listens, so the tool waits for one that runs. One that doesn't is
// reported at once.
func runTool(ctx context.Context, env *agent.Env, verb string, req mailauth.ToolRequest, timeout time.Duration) (mailauth.ToolResponse, error) {
	var resp mailauth.ToolResponse
	bin, err := racksailBinary(ctx, env)
	if err != nil {
		return resp, err
	}
	if st, err := env.System.Units.Status(ctx, cyrusUnit); err == nil && st.Active() {
		req.WaitSeconds = int(cyrusWait / time.Second)
	}
	data, err := json.Marshal(req)
	if err != nil {
		return resp, err
	}
	out, err := env.System.Exec.Run(ctx, system.Command{
		Path: bin, Args: []string{"mail-tool", verb}, Stdin: data, User: mailauth.ServiceUser, Timeout: timeout, MaxOutput: 64 << 20,
	})
	if err != nil {
		reason := err.Error()
		var exit *system.ExitError
		if errors.As(err, &exit) {
			reason = strings.TrimPrefix(strings.TrimSpace(exit.Stderr), "Error: ")
		}
		return resp, ErrToolFailed.Wrap(err, "reason", oneLine(reason))
	}
	if err := json.Unmarshal(out.Stdout, &resp); err != nil {
		return resp, fmt.Errorf("reading the mail tool's answer: %w", err)
	}
	return resp, nil
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// MailboxInput names a mailbox.
type MailboxInput struct {
	Address string `json:"address" doc:"The mailbox's address"`
}

// Validate implements agent.Input.
func (in MailboxInput) Validate() error {
	if !mailauth.ValidAddress(in.Address) {
		return fmt.Errorf("%q isn't a mailbox's address", in.Address)
	}
	return nil
}

// EnsureMailboxInput makes a mailbox in Cyrus.
type EnsureMailboxInput struct {
	Address string `json:"address" doc:"The mailbox's address"`
	QuotaKB int64  `json:"quotaKB,omitempty" doc:"Its quota in KB; none when zero"`
	// RenameFrom is the address Cyrus keeps the mailbox under now, when
	// it changed.
	RenameFrom string `json:"renameFrom,omitempty" doc:"The address Cyrus has the mailbox under, when the mailbox's address changed"`
}

// Validate implements agent.Input.
func (in EnsureMailboxInput) Validate() error {
	if !mailauth.ValidAddress(in.Address) || in.RenameFrom != "" && !mailauth.ValidAddress(in.RenameFrom) {
		return errors.New("give mailboxes' addresses")
	}
	if in.QuotaKB < 0 || in.QuotaKB >= mailauth.UnlimitedKB {
		return errors.New("quota out of range")
	}
	return nil
}

func wantQuota(kb int64) int64 {
	if kb <= 0 {
		return 0
	}
	return kb
}

// EnsureMailbox makes a mailbox in Cyrus IMAP with its folders and quota,
// renaming it first when its address changed.
var EnsureMailbox = agent.Register(agent.Def[EnsureMailboxInput, agent.Result]{
	Name:    "mail.EnsureMailbox",
	Summary: "Make a mailbox in Cyrus IMAP",
	Description: "Makes a mailbox with its Drafts, Sent, Junk, Trash and Archive folders and sets its quota, through the mail tool " +
		"as Cyrus's administrator, renaming the mailbox it had under its previous address first. Nothing happens when it is there with its quota.",
	Effects: func(in EnsureMailboxInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "configure", Target: "cyrus-imapd.service", Detail: "mailbox " + in.Address}}
	},
	Run: func(ctx context.Context, env *agent.Env, in EnsureMailboxInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectService, Action: "configure", Target: "cyrus-imapd.service", Detail: "mailbox " + in.Address}
		addrs := []string{in.Address}
		if in.RenameFrom != "" {
			addrs = append(addrs, in.RenameFrom)
		}
		usage, err := runTool(ctx, env, mailauth.VerbUsage, mailauth.ToolRequest{Addresses: addrs}, toolTimeout)
		if err != nil {
			return agent.Result{}, err
		}
		have, exists := usage.Usage[in.Address]
		if exists && have.LimitKB == wantQuota(in.QuotaKB) {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, old := usage.Usage[in.RenameFrom]; in.RenameFrom != "" && old && !exists {
			if _, err := runTool(ctx, env, mailauth.VerbRenameMailbox, mailauth.ToolRequest{Address: in.RenameFrom, To: in.Address}, toolTimeout); err != nil {
				return agent.Result{}, err
			}
		}
		if _, err := runTool(ctx, env, mailauth.VerbEnsureMailbox, mailauth.ToolRequest{Address: in.Address, QuotaKB: in.QuotaKB}, toolTimeout); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// DeleteMailbox removes a mailbox with its mail from Cyrus IMAP.
var DeleteMailbox = agent.Register(agent.Def[MailboxInput, agent.Result]{
	Name:        "mail.DeleteMailbox",
	Summary:     "Remove a mailbox from Cyrus IMAP",
	Description: "Removes a mailbox and every message in it, through the mail tool as Cyrus's administrator. Nothing happens when it isn't there.",
	Effects: func(in MailboxInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: "cyrus-imapd.service", Detail: "mailbox " + in.Address}}
	},
	Run: func(ctx context.Context, env *agent.Env, in MailboxInput) (agent.Result, error) {
		if st, err := env.System.Units.Status(ctx, "cyrus-imapd.service"); err != nil || !st.Active() {
			// With Cyrus stopped, as while the module is off, or never
			// installed, its files are removed where Cyrus keeps them.
			var res agent.Result
			for _, p := range cyrusPaths(in.Address) {
				r, err := invoke[agent.Result](ctx, env, agent.RemovePath, agent.RemovePathInput{Path: p, Recursive: true})
				if err != nil {
					return res, err
				}
				res.Changed = res.Changed || r.Changed
				res.Effects = append(res.Effects, r.Effects...)
			}
			return res, nil
		}
		usage, err := runTool(ctx, env, mailauth.VerbUsage, mailauth.ToolRequest{Addresses: []string{in.Address}}, toolTimeout)
		if err != nil {
			return agent.Result{}, err
		}
		if _, ok := usage.Usage[in.Address]; !ok {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: "cyrus-imapd.service", Detail: "mailbox " + in.Address}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := runTool(ctx, env, mailauth.VerbDeleteMailbox, mailauth.ToolRequest{Address: in.Address}, toolTimeout); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// cyrusPaths are where Cyrus keeps a mailbox's mail and its Sieve
// scripts on disk. Mail has domains split out and no hashing, as imapd.conf
// has it, and dots of the address's local part are carets there. Sieve
// scripts have the local part as it is, and are hashed all the same: the
// domain's and the local part's first letters are directories too.
func cyrusPaths(address string) []string {
	local, domain, _ := mailauth.SplitAddress(address)
	return []string{
		render.CyrusSpool + "/domain/" + domain + "/user/" + strings.ReplaceAll(local, ".", "^"),
		path.Join(render.SieveDir, "domain", cyrusHash(domain), domain, cyrusHash(local), local),
	}
}

// cyrusHash is the directory Cyrus files a name in when it hashes names:
// its first letter, or q for a name that starts with anything else.
func cyrusHash(name string) string {
	if first := strings.ToLower(name[:min(1, len(name))]); first >= "a" && first <= "z" {
		return first
	}
	return "q"
}

// UsageInput names mailboxes whose usage to read.
type UsageInput struct {
	Addresses []string `json:"addresses" doc:"The mailboxes' addresses"`
}

// Validate implements agent.Input.
func (in UsageInput) Validate() error {
	if len(in.Addresses) > 5000 {
		return errors.New("ask about 5000 mailboxes at most")
	}
	for _, a := range in.Addresses {
		if !mailauth.ValidAddress(a) {
			return fmt.Errorf("%q isn't a mailbox's address", a)
		}
	}
	return nil
}

// Usage is what mailboxes use, and when they last signed in.
type Usage struct {
	Mailboxes map[string]mailauth.MailboxUsage `json:"mailboxes" doc:"How much each mailbox keeps and may keep, by address"`
	Stats     mailauth.Stats                   `json:"stats" doc:"What the mail service counted: messages sent in the last hour and sign-ins"`
}

// MailboxUsage reads mailboxes' quotas and usage from Cyrus, and the mail
// service's counters.
var MailboxUsage = agent.Register(agent.Def[UsageInput, Usage]{
	Name:        "mail.MailboxUsage",
	Summary:     "Read mailboxes' usage",
	Description: "Asks Cyrus IMAP how much mail each mailbox keeps and may keep, and reads what the mail service counted.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in UsageInput) (Usage, error) {
		out := Usage{Mailboxes: map[string]mailauth.MailboxUsage{}}
		if len(in.Addresses) > 0 {
			resp, err := runTool(ctx, env, mailauth.VerbUsage, mailauth.ToolRequest{Addresses: in.Addresses}, toolTimeout)
			if err != nil {
				return out, err
			}
			for k, v := range resp.Usage {
				out.Mailboxes[k] = v
			}
		}
		stats, err := readStats(ctx, env)
		out.Stats = stats
		return out, err
	},
})

func readStats(ctx context.Context, env *agent.Env) (mailauth.Stats, error) {
	var s mailauth.Stats
	file := mailauth.StatsFile(mailauth.StateDir)
	info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: file})
	if err != nil || !info.Exists {
		return s, err
	}
	f, err := invoke[agent.FileContent](ctx, env, agent.ReadFile, agent.ReadFileInput{Path: file, MaxBytes: 16 << 20})
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(f.Content, &s); err != nil {
		return mailauth.Stats{}, nil
	}
	return s, nil
}

// SyncSieveInput keeps a mailbox's Sieve scripts.
type SyncSieveInput struct {
	Address string                   `json:"address" doc:"The mailbox"`
	Scripts []mailauth.ScriptRequest `json:"scripts,omitempty" doc:"The scripts to keep"`
	Active  string                   `json:"active,omitempty" doc:"The script that runs"`
	Remove  []string                 `json:"remove,omitempty" doc:"Scripts to remove"`
}

var scriptNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Validate implements agent.Input.
func (in SyncSieveInput) Validate() error {
	if !mailauth.ValidAddress(in.Address) {
		return fmt.Errorf("%q isn't a mailbox's address", in.Address)
	}
	size := 0
	for _, s := range in.Scripts {
		size += len(s.Content)
		if !scriptNamePattern.MatchString(s.Name) {
			return fmt.Errorf("script name %q", s.Name)
		}
	}
	for _, n := range in.Remove {
		if !scriptNamePattern.MatchString(n) {
			return fmt.Errorf("script name %q", n)
		}
	}
	if in.Active != "" && !scriptNamePattern.MatchString(in.Active) {
		return fmt.Errorf("script name %q", in.Active)
	}
	if size > 1<<20 {
		return errors.New("the scripts are larger than 1 MiB")
	}
	return nil
}

// SyncSieve makes a mailbox's Sieve scripts what the panel keeps, through
// ManageSieve.
var SyncSieve = agent.Register(agent.Def[SyncSieveInput, agent.Result]{
	Name:    "mail.SyncSieve",
	Summary: "Keep a mailbox's Sieve scripts",
	Description: "Puts a mailbox's Sieve scripts where they differ from what Cyrus has, makes the panel's the active one and removes " +
		"those no longer wanted, through ManageSieve as Cyrus's administrator acting for the mailbox.",
	Effects: func(in SyncSieveInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "configure", Target: "cyrus-imapd.service", Detail: "Sieve scripts of " + in.Address}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SyncSieveInput) (agent.Result, error) {
		resp, err := runTool(ctx, env, mailauth.VerbSieveSync, mailauth.ToolRequest{Address: in.Address, Sieve: &mailauth.SieveSync{
			Scripts: in.Scripts, Active: in.Active, Remove: in.Remove, DryRun: env.Check,
		}}, toolTimeout)
		if err != nil || !resp.Changed {
			return agent.Unchanged(), err
		}
		return agent.Changed(system.Effect{Type: system.EffectService, Action: "configure", Target: "cyrus-imapd.service", Detail: "Sieve scripts of " + in.Address}), nil
	},
})

// GetSieveInput names a mailbox's script.
type GetSieveInput struct {
	Address string `json:"address" doc:"The mailbox"`
	Name    string `json:"name,omitempty" doc:"The script; the list of scripts when empty"`
}

// Validate implements agent.Input.
func (in GetSieveInput) Validate() error {
	if !mailauth.ValidAddress(in.Address) || in.Name != "" && !scriptNamePattern.MatchString(in.Name) {
		return errors.New("give a mailbox's address and a script's name")
	}
	return nil
}

// SieveScripts is a mailbox's scripts, or one of them.
type SieveScripts struct {
	Scripts []mailauth.SieveScript `json:"scripts,omitempty" doc:"The mailbox's scripts"`
	Script  string                 `json:"script,omitempty" doc:"The script asked for"`
}

// GetSieve reads a mailbox's Sieve scripts, such as the rules its owner
// keeps in webmail.
var GetSieve = agent.Register(agent.Def[GetSieveInput, SieveScripts]{
	Name:        "mail.GetSieve",
	Summary:     "Read a mailbox's Sieve scripts",
	Description: "Lists a mailbox's Sieve scripts, or returns one of them, through ManageSieve.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in GetSieveInput) (SieveScripts, error) {
		if in.Name == "" {
			resp, err := runTool(ctx, env, mailauth.VerbSieveList, mailauth.ToolRequest{Address: in.Address}, toolTimeout)
			return SieveScripts{Scripts: resp.Scripts}, err
		}
		resp, err := runTool(ctx, env, mailauth.VerbSieveGet, mailauth.ToolRequest{Address: in.Address, ScriptName: in.Name}, toolTimeout)
		return SieveScripts{Script: resp.Script}, err
	},
})

// CopyIMAPInput copies mail from another server.
type CopyIMAPInput struct {
	Address string              `json:"address" doc:"The mailbox mail is copied into"`
	Source  mailauth.IMAPSource `json:"source" doc:"The other server's mailbox"`
	Folders []string            `json:"folders,omitempty" doc:"Only these folders; all of them when empty"`
}

// Validate implements agent.Input.
func (in CopyIMAPInput) Validate() error {
	if in.Address != "" && !mailauth.ValidAddress(in.Address) {
		return fmt.Errorf("%q isn't a mailbox's address", in.Address)
	}
	if err := checkSourceHost(in.Source.Host, in.Source.Private); err != nil {
		return err
	}
	if in.Source.Port <= 0 || in.Source.Port > 65535 || in.Source.Username == "" || len(in.Folders) > 1000 {
		return errors.New("give the server's port, a user name and at most 1000 folders")
	}
	if !slices.Contains([]string{mailauth.SecurityTLS, mailauth.SecuritySTARTTLS}, in.Source.Security) {
		return errors.New("copy over tls or starttls")
	}
	return nil
}

// Copy is what a copy did.
type Copy struct {
	Copied  int                   `json:"copied" doc:"Messages copied"`
	Skipped int                   `json:"skipped" doc:"Messages the mailbox had already"`
	Folders []mailauth.FolderCopy `json:"folders" doc:"What happened to each folder"`
}

// CopyIMAP copies the mail of a mailbox elsewhere into one here.
var CopyIMAP = agent.Register(agent.Def[CopyIMAPInput, Copy]{
	Name:    "mail.CopyIMAP",
	Summary: "Copy mail from another server",
	Description: "Signs in to another server's IMAP and copies what its mailbox has that the mailbox here doesn't, folder by folder, " +
		"keeping flags and dates, through the mail tool.",
	Sensitive: true,
	Effects: func(in CopyIMAPInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "configure", Target: "cyrus-imapd.service", Detail: "mail copied into " + in.Address}}
	},
	Run: func(ctx context.Context, env *agent.Env, in CopyIMAPInput) (Copy, error) {
		if env.Check {
			return Copy{}, nil
		}
		resp, err := runTool(ctx, env, mailauth.VerbCopyIMAP, mailauth.ToolRequest{Address: in.Address, Source: &in.Source, Folders: in.Folders}, copyTimeout)
		return Copy{Copied: resp.Appended, Skipped: resp.Skipped, Folders: resp.Folders}, err
	},
})

// ListIMAP lists the folders of a mailbox elsewhere.
var ListIMAP = agent.Register(agent.Def[CopyIMAPInput, Copy]{
	Name:        "mail.ListIMAP",
	Summary:     "List another server's folders",
	Description: "Signs in to another server's IMAP and lists the mailbox's folders with how many messages each has.",
	Sensitive:   true,
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in CopyIMAPInput) (Copy, error) {
		resp, err := runTool(ctx, env, mailauth.VerbListIMAP, mailauth.ToolRequest{Source: &in.Source}, toolTimeout)
		return Copy{Folders: resp.Folders}, err
	},
})

// ImportMaildirInput copies Maildir folders into a mailbox.
type ImportMaildirInput struct {
	Address string   `json:"address" doc:"The mailbox mail is copied into"`
	Path    string   `json:"path" doc:"The Maildir's directory: the inbox's cur and new, and its other folders beside them"`
	Folders []string `json:"folders,omitempty" doc:"Only these folders; all of them when empty"`
}

// Validate implements agent.Input.
func (in ImportMaildirInput) Validate() error {
	if !mailauth.ValidAddress(in.Address) {
		return fmt.Errorf("%q isn't a mailbox's address", in.Address)
	}
	clean := path.Clean(in.Path)
	if !path.IsAbs(in.Path) || clean != in.Path || !slices.ContainsFunc(importRoots, func(r string) bool { return strings.HasPrefix(clean+"/", r) && clean+"/" != r }) {
		return fmt.Errorf("the Maildir %q must be under /srv/racksail or a data disk", in.Path)
	}
	return nil
}

// maxMessage bounds one message an import copies; larger ones are counted
// as skipped.
const maxMessage = 50 << 20

// ImportMaildir copies Maildir folders into a mailbox: the agent reads
// the files, without following links, and the mail tool adds what the
// mailbox lacks, in batches.
var ImportMaildir = agent.Register(agent.Def[ImportMaildirInput, Copy]{
	Name:    "mail.ImportMaildir",
	Summary: "Import Maildir folders",
	Description: "Reads a Maildir, as Dovecot, Courier and most control panels keep mail, and copies its messages into a mailbox with " +
		"their folders, flags and dates, leaving out messages marked deleted and those the mailbox has already.",
	Effects: func(in ImportMaildirInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "configure", Target: "cyrus-imapd.service", Detail: "mail imported into " + in.Address}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ImportMaildirInput) (Copy, error) {
		var out Copy
		if env.Check {
			return out, nil
		}
		top, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: in.Path})
		if err != nil {
			return out, err
		}
		dirs := []string{in.Path}
		for _, e := range top.Entries {
			if e.IsDir() && strings.HasPrefix(path.Base(e.Path), ".") {
				dirs = append(dirs, e.Path)
			}
		}
		folders := map[string]*mailauth.FolderCopy{}
		var batch []mailauth.AppendMessage
		size := 0
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			resp, err := runTool(ctx, env, mailauth.VerbAppend, mailauth.ToolRequest{Address: in.Address, Messages: batch}, toolTimeout)
			if err != nil {
				return err
			}
			out.Copied += resp.Appended
			out.Skipped += resp.Skipped
			batch, size = nil, 0
			return nil
		}
		for _, dir := range dirs {
			rel := strings.TrimPrefix(strings.TrimPrefix(dir, in.Path), "/")
			folder, ok := mailauth.MaildirFolder(rel)
			if !ok || len(in.Folders) > 0 && !slices.Contains(in.Folders, folder) {
				continue
			}
			fc := folders[folder]
			if fc == nil {
				fc = &mailauth.FolderCopy{Name: folder}
				folders[folder] = fc
			}
			for _, sub := range []string{"cur", "new"} {
				p := dir + "/" + sub
				info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: p})
				if err != nil {
					return out, err
				}
				if !info.Exists || !info.Info.IsDir() {
					continue
				}
				list, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: p})
				if err != nil {
					return out, err
				}
				slices.SortFunc(list.Entries, func(a, b system.FileInfo) int { return strings.Compare(a.Path, b.Path) })
				for _, e := range list.Entries {
					if !e.Mode.IsRegular() {
						continue
					}
					name := path.Base(e.Path)
					flags, deleted := mailauth.MaildirFlags(name)
					fc.Messages++
					if deleted || e.Size > maxMessage {
						fc.Skipped++
						out.Skipped++
						continue
					}
					f, err := invoke[agent.FileContent](ctx, env, agent.ReadFile, agent.ReadFileInput{Path: e.Path, MaxBytes: maxMessage})
					if err != nil {
						return out, err
					}
					date := mailauth.MaildirDate(name, e.ModTime).Format(mailauth.IMAPDate)
					batch = append(batch, mailauth.AppendMessage{Folder: folder, Flags: flags, Date: date, Data: f.Content})
					size += len(f.Content)
					if size >= maxToolBatch {
						if err := flush(); err != nil {
							return out, err
						}
					}
				}
			}
		}
		if err := flush(); err != nil {
			return out, err
		}
		for _, name := range slices.Sorted(func(yield func(string) bool) {
			for k := range folders {
				if !yield(k) {
					return
				}
			}
		}) {
			out.Folders = append(out.Folders, *folders[name])
		}
		return out, nil
	},
})

// QueuedMessage is a message in Postfix's queue.
type QueuedMessage struct {
	ID         string            `json:"id" doc:"The message's queue ID"`
	Queue      string            `json:"queue" doc:"The queue it is in: active, deferred, hold, incoming or maildrop"`
	Arrived    time.Time         `json:"arrived" doc:"When it arrived"`
	Size       int64             `json:"size" doc:"Its size in bytes"`
	Sender     string            `json:"sender" doc:"Its envelope sender"`
	Recipients []QueuedRecipient `json:"recipients" doc:"Who it is for, with why it waits"`
}

// QueuedRecipient is a recipient of a queued message.
type QueuedRecipient struct {
	Address string `json:"address" doc:"The recipient's address"`
	Reason  string `json:"reason,omitempty" doc:"Why delivery to it waits"`
}

// Queue is the mail queue.
type Queue struct {
	Messages []QueuedMessage `json:"messages" doc:"The messages, oldest first"`
}

// ParseQueue reads postqueue -j, one JSON object per message.
func ParseQueue(data []byte) ([]QueuedMessage, error) {
	var out []QueuedMessage
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var raw *struct {
			Queue      string `json:"queue_name"`
			ID         string `json:"queue_id"`
			Arrival    int64  `json:"arrival_time"`
			Size       int64  `json:"message_size"`
			Sender     string `json:"sender"`
			Recipients []struct {
				Address string `json:"address"`
				Reason  string `json:"delay_reason"`
			} `json:"recipients"`
		}
		if err := json.Unmarshal(line, &raw); err != nil {
			return nil, fmt.Errorf("reading the queue: %w", err)
		}
		if raw == nil {
			// null, which is no message.
			continue
		}
		m := QueuedMessage{ID: raw.ID, Queue: raw.Queue, Arrived: time.Unix(raw.Arrival, 0).UTC(), Size: raw.Size, Sender: raw.Sender}
		for _, r := range raw.Recipients {
			m.Recipients = append(m.Recipients, QueuedRecipient{Address: r.Address, Reason: r.Reason})
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b QueuedMessage) int { return a.Arrived.Compare(b.Arrived) })
	return out, sc.Err()
}

// ListQueue reads Postfix's queue.
var ListQueue = agent.Register(agent.Def[agent.Empty, Queue]{
	Name:        "mail.ListQueue",
	Summary:     "Read the mail queue",
	Description: "Lists the messages waiting in Postfix's queue, held ones included, with their senders, recipients and why they wait.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (Queue, error) {
		out, err := env.System.Exec.Run(ctx, system.Command{Path: postqueue, Args: []string{"-j"}, MaxOutput: 64 << 20})
		if err != nil {
			return Queue{Messages: []QueuedMessage{}}, err
		}
		msgs, err := ParseQueue(out.Stdout)
		if msgs == nil {
			msgs = []QueuedMessage{}
		}
		return Queue{Messages: msgs}, err
	},
})

var queueIDPattern = lazyregexp.New(`^[0-9A-Za-z]{5,24}$`)

// QueueActionInput acts on messages of the queue.
type QueueActionInput struct {
	Action string   `json:"action" enum:"flush,hold,release,delete,requeue" doc:"What to do"`
	IDs    []string `json:"ids,omitempty" doc:"The messages; every message when empty"`
}

// Validate implements agent.Input.
func (in QueueActionInput) Validate() error {
	if !slices.Contains([]string{"flush", "hold", "release", "delete", "requeue"}, in.Action) {
		return fmt.Errorf("queue action %q", in.Action)
	}
	if len(in.IDs) > 10000 {
		return errors.New("name 10000 messages at most")
	}
	for _, id := range in.IDs {
		if !queueIDPattern.MatchString(id) {
			return fmt.Errorf("%q isn't a queue ID", id)
		}
	}
	return nil
}

var postsuperCount = lazyregexp.New(`(?i)(deleted|placed on hold|released from hold|requeued):\s*(\d+)`)

// QueueAction holds, releases, deletes or requeues messages, or retries
// the whole queue.
var QueueAction = agent.Register(agent.Def[QueueActionInput, QueueResult]{
	Name:        "mail.QueueAction",
	Summary:     "Act on the mail queue",
	Description: "Retries the queue now, or holds, releases, deletes or requeues messages, with postqueue and postsuper.",
	Effects: func(in QueueActionInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: in.Action, Target: "postfix.service", Detail: "the mail queue"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in QueueActionInput) (QueueResult, error) {
		effect := system.Effect{Type: system.EffectService, Action: in.Action, Target: "postfix.service", Detail: "the mail queue"}
		if env.Check {
			return QueueResult{Result: agent.Changed(effect)}, nil
		}
		if in.Action == "flush" {
			if _, err := env.System.Exec.Run(ctx, system.Command{Path: postqueue, Args: []string{"-f"}}); err != nil {
				return QueueResult{}, err
			}
			return QueueResult{Result: agent.Changed(effect)}, nil
		}
		flag := map[string]string{"hold": "-h", "release": "-H", "delete": "-d", "requeue": "-r"}[in.Action]
		ids := in.IDs
		if len(ids) == 0 {
			ids = []string{"ALL"}
		}
		out, err := env.System.Exec.Run(ctx, system.Command{Path: postsuper, Args: []string{flag, "-"}, Stdin: []byte(strings.Join(ids, "\n") + "\n")})
		if err != nil {
			return QueueResult{}, err
		}
		n := 0
		for _, m := range postsuperCount.FindAllSubmatch(append(out.Stdout, out.Stderr...), -1) {
			c, _ := strconv.Atoi(string(m[2]))
			n += c
		}
		if n == 0 {
			return QueueResult{}, nil
		}
		return QueueResult{Result: agent.Changed(effect), Messages: n}, nil
	},
})

// QueueResult is what an action on the queue did.
type QueueResult struct {
	agent.Result
	Messages int `json:"messages" doc:"How many messages it reached"`
}

// MessageInput names a queued message.
type MessageInput struct {
	ID string `json:"id" doc:"The message's queue ID"`
}

// Validate implements agent.Input.
func (in MessageInput) Validate() error {
	if !queueIDPattern.MatchString(in.ID) {
		return fmt.Errorf("%q isn't a queue ID", in.ID)
	}
	return nil
}

// QueuedContent is a queued message as it was received.
type QueuedContent struct {
	Message []byte `json:"message" doc:"The message, headers and body"`
}

// maxQueuedRead bounds what reading a queued message returns.
const maxQueuedRead = 25 << 20

// cleanPostcat drops the markers postcat puts between a message's parts.
func cleanPostcat(out []byte) []byte {
	var b bytes.Buffer
	for _, line := range bytes.SplitAfter(out, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("*** ")) && bytes.HasSuffix(bytes.TrimSpace(line), []byte("***")) {
			continue
		}
		b.Write(line)
	}
	return b.Bytes()
}

// ReadMessage reads a queued message, as the quarantine shows it.
var ReadMessage = agent.Register(agent.Def[MessageInput, QueuedContent]{
	Name:        "mail.ReadMessage",
	Summary:     "Read a queued message",
	Description: "Returns a message waiting in Postfix's queue, held ones included, as postcat reads it.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in MessageInput) (QueuedContent, error) {
		out, err := env.System.Exec.Run(ctx, system.Command{Path: postcat, Args: []string{"-bh", "-q", in.ID}, MaxOutput: maxQueuedRead})
		if err != nil {
			return QueuedContent{}, err
		}
		return QueuedContent{Message: cleanPostcat(out.Stdout)}, nil
	},
})

// LearnFromInput trains the spam filter from held messages.
type LearnFromInput struct {
	IDs []string `json:"ids" doc:"The held messages"`
	As  string   `json:"as" enum:"spam,ham" doc:"spam deletes them after learning; ham releases them"`
}

// Validate implements agent.Input.
func (in LearnFromInput) Validate() error {
	if in.As != "spam" && in.As != "ham" {
		return fmt.Errorf("learn %q", in.As)
	}
	if len(in.IDs) == 0 || len(in.IDs) > 500 {
		return errors.New("name between 1 and 500 messages")
	}
	for _, id := range in.IDs {
		if !queueIDPattern.MatchString(id) {
			return fmt.Errorf("%q isn't a queue ID", id)
		}
	}
	return nil
}

// Learn teaches Rspamd from held messages, then deletes them as spam or
// releases them as ham.
var Learn = agent.Register(agent.Def[LearnFromInput, QueueResult]{
	Name:        "mail.Learn",
	Summary:     "Train the spam filter",
	Description: "Teaches Rspamd's statistics that held messages are spam or ham through its controller, then deletes the spam and releases the ham.",
	Effects: func(in LearnFromInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "learn", Target: "rspamd.service", Detail: in.As}}
	},
	Run: func(ctx context.Context, env *agent.Env, in LearnFromInput) (QueueResult, error) {
		effect := system.Effect{Type: system.EffectService, Action: "learn", Target: "rspamd.service", Detail: in.As}
		if env.Check {
			return QueueResult{Result: agent.Changed(effect)}, nil
		}
		verb := "learn_" + in.As
		n := 0
		for _, id := range in.IDs {
			msg, err := env.System.Exec.Run(ctx, system.Command{Path: postcat, Args: []string{"-bh", "-q", id}, MaxOutput: maxQueuedRead})
			if err != nil {
				continue
			}
			if _, err := env.System.Exec.Run(ctx, system.Command{Path: rspamc, Args: []string{"-h", render.RspamdController, verb}, Stdin: cleanPostcat(msg.Stdout)}); err != nil {
				return QueueResult{}, err
			}
			n++
		}
		action := map[string]string{"spam": "delete", "ham": "release"}[in.As]
		if _, err := invoke[QueueResult](ctx, env, QueueAction, QueueActionInput{Action: action, IDs: in.IDs}); err != nil {
			return QueueResult{}, err
		}
		return QueueResult{Result: agent.Changed(effect), Messages: n}, nil
	},
})

// SendMessageInput sends a test message.
type SendMessageInput struct {
	From      string `json:"from" doc:"The envelope sender"`
	To        string `json:"to" doc:"The recipient"`
	MessageID string `json:"messageId" doc:"The Message-ID, which the trace finds the message by"`
	Hostname  string `json:"hostname" doc:"The mail hostname, for the text"`
}

var messageIDPattern = lazyregexp.New(`^[A-Za-z0-9._-]{8,64}@[a-z0-9.-]{1,253}$`)

// Validate implements agent.Input.
func (in SendMessageInput) Validate() error {
	if !mailauth.ValidAddress(in.From) || !mailauth.ValidAddress(in.To) || !messageIDPattern.MatchString(in.MessageID) || !mailauth.ValidDomain(in.Hostname) {
		return errors.New("give the sender's and recipient's addresses, a Message-ID and the hostname")
	}
	return nil
}

// TestMessage is the test message SendTest hands Postfix.
func TestMessage(in SendMessageInput, now time.Time) []byte {
	return []byte("From: " + in.From + "\r\nTo: " + in.To + "\r\nSubject: Test message from " + in.Hostname +
		"\r\nDate: " + now.UTC().Format(time.RFC1123Z) + "\r\nMessage-ID: <" + in.MessageID + ">\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\nThis message was sent from the mail server " + in.Hostname +
		" to check that mail is delivered.\r\n")
}

// SendTest hands Postfix a test message.
var SendTest = agent.Register(agent.Def[SendMessageInput, agent.Result]{
	Name:        "mail.SendTest",
	Summary:     "Send a test message",
	Description: "Hands Postfix's sendmail a short test message, which is checked, signed and delivered as any other.",
	Effects: func(in SendMessageInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "send", Target: "postfix.service", Detail: in.To}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SendMessageInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectService, Action: "send", Target: "postfix.service", Detail: in.To}
		if env.Check {
			return agent.Changed(effect), nil
		}
		_, err := env.System.Exec.Run(ctx, system.Command{Path: sendmail, Args: []string{"-i", "-f", in.From, "--", in.To}, Stdin: TestMessage(in, time.Now())})
		return agent.Changed(effect), err
	},
})

// ReportFile is a report message the mail service received.
type ReportFile struct {
	Name string `json:"name" doc:"The file's name"`
	Data []byte `json:"data" doc:"The message"`
}

// Reports are received report messages.
type Reports struct {
	Files []ReportFile `json:"files" doc:"The messages, oldest first"`
}

// ReportsInput bounds how many reports are read.
type ReportsInput struct {
	Max int `json:"max,omitempty" doc:"Read at most this many; 50 when zero"`
}

// Validate implements agent.Input.
func (in ReportsInput) Validate() error {
	if in.Max < 0 || in.Max > 500 {
		return errors.New("read 500 reports at most")
	}
	return nil
}

var reportNamePattern = lazyregexp.New(`^[0-9]{1,20}-[0-9a-f]{16}\.eml$`)

// ReadReports reads the DMARC and TLS reports the mail service received.
var ReadReports = agent.Register(agent.Def[ReportsInput, Reports]{
	Name:        "mail.ReadReports",
	Summary:     "Read received reports",
	Description: "Returns the DMARC and TLS report messages the mail service received and keeps for the panel, oldest first.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ReportsInput) (Reports, error) {
		out := Reports{Files: []ReportFile{}}
		limit := in.Max
		if limit == 0 {
			limit = 50
		}
		info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: mailauth.ReportsDir})
		if err != nil || !info.Exists {
			return out, err
		}
		list, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: mailauth.ReportsDir})
		if err != nil {
			return out, err
		}
		slices.SortFunc(list.Entries, func(a, b system.FileInfo) int { return strings.Compare(a.Path, b.Path) })
		total := 0
		for _, e := range list.Entries {
			name := path.Base(e.Path)
			if !e.Mode.IsRegular() || !reportNamePattern.MatchString(name) {
				continue
			}
			if len(out.Files) >= limit || total+int(e.Size) > 48<<20 {
				break
			}
			f, err := invoke[agent.FileContent](ctx, env, agent.ReadFile, agent.ReadFileInput{Path: e.Path, MaxBytes: mailauth.MaxReport})
			if err != nil {
				continue
			}
			total += len(f.Content)
			out.Files = append(out.Files, ReportFile{Name: name, Data: f.Content})
		}
		return out, nil
	},
})

// RemoveReportsInput names reports the panel kept.
type RemoveReportsInput struct {
	Names []string `json:"names" doc:"The files' names"`
}

// Validate implements agent.Input.
func (in RemoveReportsInput) Validate() error {
	for _, n := range in.Names {
		if !reportNamePattern.MatchString(n) {
			return fmt.Errorf("%q isn't a report's file", n)
		}
	}
	return nil
}

// RemoveReports removes reports the panel kept.
var RemoveReports = agent.Register(agent.Def[RemoveReportsInput, agent.Result]{
	Name:        "mail.RemoveReports",
	Summary:     "Remove collected reports",
	Description: "Removes report messages the panel has read and kept.",
	Run: func(ctx context.Context, env *agent.Env, in RemoveReportsInput) (agent.Result, error) {
		var res agent.Result
		for _, n := range in.Names {
			r, err := invoke[agent.Result](ctx, env, agent.RemovePath, agent.RemovePathInput{Path: mailauth.ReportsDir + "/" + n})
			if err != nil {
				return res, err
			}
			res.Changed = res.Changed || r.Changed
			res.Effects = append(res.Effects, r.Effects...)
		}
		return res, nil
	},
})

// ProbeInput names a server to reach on port 25.
type ProbeInput struct {
	Host string `json:"host" doc:"A mail server on the internet"`
}

// Validate implements agent.Input.
func (in ProbeInput) Validate() error {
	if !mailauth.ValidDomain(in.Host) {
		return fmt.Errorf("%q isn't a host name", in.Host)
	}
	return nil
}

// Probe says whether the server reaches another's port 25.
type Probe struct {
	Reachable bool   `json:"reachable" doc:"Whether the connection and TLS worked"`
	Detail    string `json:"detail,omitempty" doc:"What went wrong"`
}

// ProbeSMTP checks whether this server can send mail out on port 25,
// which many cloud providers block.
var ProbeSMTP = agent.Register(agent.Def[ProbeInput, Probe]{
	Name:        "mail.ProbeSMTP",
	Summary:     "Check outgoing port 25",
	Description: "Connects to a well-known mail server's port 25 with Postfix's posttls-finger and reports whether it answered.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ProbeInput) (Probe, error) {
		out, err := env.System.Exec.Run(ctx, system.Command{Path: posttls, Args: []string{"-c", "-l", "may", "-t", "10", "-T", "20", "[" + in.Host + "]:25"}, Timeout: 40 * time.Second})
		if err != nil {
			return Probe{Detail: oneLine(string(out.Stderr) + " " + err.Error())}, nil
		}
		return Probe{Reachable: true}, nil
	},
})

// InitWebmailDB makes webmail's database the first time, and brings its
// tables up to date when Roundcube's package brought newer ones.
var InitWebmailDB = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:    "mail.InitWebmailDB",
	Summary: "Set up webmail's database",
	Description: "Creates Roundcube's SQLite database from the schema its package ships, as webmail's user, and applies the " +
		"updates of newer versions to an existing one.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: render.WebmailDB}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: render.WebmailDB}
		info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: render.WebmailDB})
		if err != nil {
			return agent.Result{}, err
		}
		run := func(sql []byte) ([]byte, error) {
			out, err := env.System.Exec.Run(ctx, system.Command{Path: sqlite3, Args: []string{render.WebmailDB}, Stdin: sql, User: render.WebmailUser})
			return out.Stdout, err
		}
		if !info.Exists {
			if env.Check {
				return agent.Changed(effect), nil
			}
			schema, err := invoke[agent.FileContent](ctx, env, agent.ReadFile, agent.ReadFileInput{Path: render.RoundcubeSQL, MaxBytes: 1 << 20})
			if err != nil {
				return agent.Result{}, err
			}
			if _, err := run(schema.Content); err != nil {
				return agent.Result{}, err
			}
			return agent.Changed(effect), nil
		}
		updates := path.Dir(render.RoundcubeSQL) + "/sqlite"
		if dir, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: updates}); err != nil || !dir.Exists {
			return agent.Unchanged(), err
		}
		current, err := run([]byte("SELECT value FROM system WHERE name = 'roundcube-version';\n"))
		if err != nil {
			return agent.Result{}, err
		}
		have := strings.TrimSpace(string(current))
		list, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: updates})
		if err != nil {
			return agent.Result{}, err
		}
		var pending []string
		for _, e := range list.Entries {
			v, ok := strings.CutSuffix(path.Base(e.Path), ".sql")
			if ok && e.Mode.IsRegular() && regexp.MustCompile(`^[0-9]{10}$`).MatchString(v) && v > have {
				pending = append(pending, e.Path)
			}
		}
		if len(pending) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		slices.Sort(pending)
		for _, p := range pending {
			sql, err := invoke[agent.FileContent](ctx, env, agent.ReadFile, agent.ReadFileInput{Path: p, MaxBytes: 1 << 20})
			if err != nil {
				return agent.Result{}, err
			}
			version := strings.TrimSuffix(path.Base(p), ".sql")
			stamp := fmt.Sprintf("\nUPDATE system SET value = '%s' WHERE name = 'roundcube-version';\n", version)
			if _, err := run(append(sql.Content, stamp...)); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), nil
	},
})

// OnlyInstalledInput carries steps that remove a resource's part of the
// mail server.
type OnlyInstalledInput struct {
	Steps []agent.Step `json:"steps" doc:"The steps, run in order"`
}

// nestable are the operations OnlyInstalled may run.
var nestable = []string{"RemovePath", "RemoveUnit", "DeleteUser", "DeleteGroup", "mail.AssembleMap", "mail.PruneFiles", "mail.DeleteMailbox", "mail.SyncSieve"}

// Validate implements agent.Input.
func (in OnlyInstalledInput) Validate() error {
	if len(in.Steps) > 50 {
		return errors.New("give 50 steps at most")
	}
	for _, s := range in.Steps {
		if !slices.Contains(nestable, s.Op) {
			return fmt.Errorf("%s can't run here", s.Op)
		}
		e, ok := agent.Lookup(s.Op)
		if !ok {
			return fmt.Errorf("no operation %s", s.Op)
		}
		raw, err := json.Marshal(s.Input)
		if err != nil {
			return err
		}
		if _, err := e.Effects(raw); err != nil {
			return err
		}
	}
	return nil
}

// OnlyInstalled runs the steps that remove a resource's part of the mail
// server, only where the mail server was set up: on a server it never was,
// or was removed from first, there's nothing to remove.
var OnlyInstalled = agent.Register(agent.Def[OnlyInstalledInput, agent.Result]{
	Name:    "mail.OnlyInstalled",
	Summary: "Remove a resource's part of the mail server",
	Description: "Runs steps that remove what the mail server kept for a resource, such as its file for the mail service, " +
		"when the mail server is set up on this server, and does nothing otherwise.",
	Run: func(ctx context.Context, env *agent.Env, in OnlyInstalledInput) (agent.Result, error) {
		var res agent.Result
		info, err := invoke[agent.PathInfo](ctx, env, agent.StatPath, agent.PathInput{Path: mailauth.DataDir})
		if err != nil || !info.Exists {
			return res, err
		}
		for _, s := range in.Steps {
			e, _ := agent.Lookup(s.Op)
			raw, err := json.Marshal(s.Input)
			if err != nil {
				return res, err
			}
			out, err := e.Invoke(ctx, env, raw)
			if err != nil {
				return res, err
			}
			var r agent.Result
			if json.Unmarshal(out, &r) == nil && r.Changed {
				res.Changed = true
				res.Effects = append(res.Effects, r.Effects...)
			}
		}
		return res, nil
	},
})
