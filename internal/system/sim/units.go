package sim

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

type unitRuntime struct {
	active   string
	sub      string
	pid      int
	since    time.Time
	finished time.Time
	exit     int
	restarts int
	// frozen says the unit's processes, and those of the units below it,
	// are frozen.
	frozen bool
}

type simUnits struct{ m *Machine }

func unitPath(name string) string { return path.Join(system.UnitDir, name) }

// unitFile returns the unit's own file, or the template file for an
// instance such as site@blog.service. The caller holds m.mu.
func (m *Machine) unitFile(name string) ([]byte, bool) {
	if n, ok := m.files[unitPath(name)]; ok && !n.mode.IsDir() {
		return n.data, true
	}
	if t := templateOf(name); t != "" {
		if n, ok := m.files[unitPath(t)]; ok {
			return n.data, true
		}
	}
	return nil, false
}

// templateOf names the template an instance such as site@blog.service is
// made from, or is empty for any other unit.
func templateOf(name string) string {
	at, dot := strings.IndexByte(name, '@'), strings.LastIndexByte(name, '.')
	if at <= 0 || dot < at {
		return ""
	}
	return name[:at+1] + name[dot:]
}

// unitExists reports whether systemd would find the unit. The caller holds
// m.mu.
func (m *Machine) unitExists(name string) bool {
	if _, ok := m.unitFile(name); ok || m.builtin[name] {
		return true
	}
	template := templateOf(name)
	for pkg := range m.packages {
		for _, u := range catalogEntry(pkg).units {
			if u == name || u == template {
				return true
			}
		}
	}
	return false
}

// unitDirective returns the first value of key in a unit file.
func unitDirective(content []byte, key string) string {
	sc := bufio.NewScanner(bytes.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func hasInstallSection(content []byte) bool {
	return bytes.Contains(content, []byte("[Install]"))
}

func (m *Machine) unitState(name string) system.UnitState {
	if u, ok := m.transient[name]; ok {
		return u.state()
	}
	if at, ok := m.timers[name]; ok && m.now().Before(at) {
		return system.UnitState{Name: name, LoadState: "loaded", ActiveState: "active", SubState: "waiting"}
	}
	st := system.UnitState{Name: name, LoadState: "not-found", ActiveState: "inactive", SubState: "dead"}
	if !m.unitExists(name) {
		return st
	}
	st.LoadState = "loaded"
	content, own := m.unitFile(name)
	if own {
		st.Description = unitDirective(content, "Description")
	}
	// As systemd does, services, sockets and scopes run in system.slice
	// unless their unit names another.
	switch path.Ext(name) {
	case ".service", ".socket", ".scope":
		st.Slice = "system.slice"
		if s := unitDirective(content, "Slice"); own && s != "" {
			st.Slice = s
		}
	}
	switch {
	case m.enabled[name]:
		st.UnitFileState = "enabled"
	case own && !hasInstallSection(content):
		st.UnitFileState = "static"
	default:
		st.UnitFileState = "disabled"
	}
	if rt, ok := m.units[name]; ok {
		st.ActiveState, st.SubState, st.MainPID = rt.active, rt.sub, rt.pid
		st.Restarts, st.FinishedAt, st.ExitStatus = rt.restarts, rt.finished, rt.exit
		if rt.active == "active" {
			st.ActiveSince = rt.since
			st.FreezerState = "running"
			if m.frozenUnit(name) {
				st.FreezerState = "frozen"
			}
			if p, ok := m.procs[rt.pid]; ok {
				st.MemoryBytes = p.RSSBytes
				st.CPUTime = p.CPUTime
				st.Tasks = 1
			}
		}
	}
	return st
}

func (u simUnits) WriteUnit(ctx context.Context, name string, content []byte) error {
	m := u.m
	if !system.ValidUnitName(name) {
		return invalid("unit name %q", name)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "write", name); err != nil {
		return err
	}
	return m.writeFile(unitPath(name), content, 0o644, system.Owner{})
}

func (u simUnits) ReadUnit(ctx context.Context, name string) ([]byte, error) {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	n, ok := m.files[unitPath(name)]
	if !ok {
		return nil, notFound("unit file " + name)
	}
	return bytes.Clone(n.data), nil
}

func (u simUnits) RemoveUnit(ctx context.Context, name string) error {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "remove", name); err != nil {
		return err
	}
	if _, ok := m.files[unitPath(name)]; !ok {
		return notFound("unit file " + name)
	}
	delete(m.files, unitPath(name))
	for _, dir := range []string{system.UnitDir, system.ControlDir, system.RuntimeControlDir} {
		m.removeTree(path.Join(dir, name+".d"))
	}
	delete(m.enabled, name)
	return nil
}

func (u simUnits) WriteDropIn(ctx context.Context, unit, name string, content []byte) error {
	m := u.m
	if !system.ValidUnitName(unit) || strings.ContainsAny(name, "/\x00") || name == "" {
		return invalid("drop-in %s for %s", name, unit)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "write_dropin", unit+"/"+name); err != nil {
		return err
	}
	dir := unitPath(unit) + ".d"
	if _, ok := m.files[dir]; !ok {
		if err := m.mkdir(dir, 0o755, system.Owner{}); err != nil {
			return err
		}
	}
	return m.writeFile(path.Join(dir, name+".conf"), content, 0o644, system.Owner{})
}

func (u simUnits) RemoveDropIn(ctx context.Context, unit, name string) error {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "remove_dropin", unit+"/"+name); err != nil {
		return err
	}
	p := path.Join(unitPath(unit)+".d", name+".conf")
	if _, ok := m.files[p]; !ok {
		return notFound("drop-in " + p)
	}
	delete(m.files, p)
	for f := range m.files {
		if path.Dir(f) == path.Dir(p) {
			return nil
		}
	}
	delete(m.files, path.Dir(p))
	return nil
}

func (u simUnits) DaemonReload(ctx context.Context) error {
	m := u.m
	m.delay(ctx, opDaemon, 0)
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "daemon_reload", ""); err != nil {
		return err
	}
	m.reloads++
	return nil
}

func (u simUnits) Start(ctx context.Context, name string) error {
	m := u.m
	m.delay(ctx, opStart, 0)
	if err := m.lock(ctx); err != nil {
		return err
	}
	if err := m.record("units", "start", name); err != nil {
		m.mu.Unlock()
		return err
	}
	wasActive := m.unitState(name).Active()
	err := m.startUnit(name)
	var run []system.Command
	if err == nil && !wasActive {
		run = m.oneshotProgram(name)
	}
	m.mu.Unlock()
	if run != nil {
		m.runUnitProgram(ctx, name, run)
	}
	return err
}

// unitDirectives returns every value a directive has in a unit, in order,
// as for a service's ExecStart= lines.
func unitDirectives(content []byte, key string) []string {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(content))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), key+"="); ok {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// oneshotProgram returns the commands of a oneshot service whose programs
// the simulator knows, which starting the service runs in order: those of
// ExecStartPre=, ExecStart= and ExecStartPost=. The caller holds m.mu.
func (m *Machine) oneshotProgram(name string) []system.Command {
	content, ok := m.unitFile(name)
	if !ok || path.Ext(name) != ".service" || unitDirective(content, "Type") != "oneshot" {
		return nil
	}
	var cmds []system.Command
	for _, key := range []string{"ExecStartPre", "ExecStart", "ExecStartPost"} {
		for _, line := range unitDirectives(content, key) {
			args := strings.Fields(strings.TrimLeft(line, "-@:+!"))
			if len(args) == 0 {
				continue
			}
			if _, ok := m.programs[args[0]]; !ok {
				programsMu.RLock()
				_, ok = programs[args[0]]
				programsMu.RUnlock()
				if !ok {
					return nil
				}
			}
			cmds = append(cmds, system.Command{Path: args[0], Args: args[1:]})
		}
	}
	return cmds
}

// runUnitProgram runs what a oneshot service runs, outside the machine's
// lock, one command after another, logging what they print under the unit
// and marking the unit failed when one fails, which stops the rest, as
// systemd does.
func (m *Machine) runUnitProgram(ctx context.Context, unit string, cmds []system.Command) {
	for _, cmd := range cmds {
		out, err := simExec{m}.Run(ctx, cmd)
		m.mu.Lock()
		for _, stream := range [][]byte{out.Stdout, out.Stderr} {
			for _, line := range strings.Split(strings.TrimSpace(string(stream)), "\n") {
				if line != "" {
					m.logLocked(unit, path.Base(cmd.Path), 0, system.PriorityInfo, line)
				}
			}
		}
		var exit *system.ExitError
		if content, _ := m.unitFile(unit); errors.As(err, &exit) && slices.Contains(strings.Fields(unitDirective(content, "SuccessExitStatus")), strconv.Itoa(exit.ExitCode)) {
			if rt := m.units[unit]; rt != nil {
				rt.exit = exit.ExitCode
			}
			err = nil
		}
		if err != nil {
			if rt := m.units[unit]; rt != nil {
				rt.active, rt.sub = "failed", "failed"
				if errors.As(err, &exit) {
					rt.exit = exit.ExitCode
				}
			}
			m.logSystemd(unit, system.PriorityError, "%s failed: %v", unit, err)
			m.changed()
			m.mu.Unlock()
			return
		}
		m.changed()
		m.mu.Unlock()
	}
}

// startUnit starts a unit that isn't running. The caller holds m.mu.
func (m *Machine) startUnit(name string) error {
	if !m.unitExists(name) {
		return notFound("unit " + name)
	}
	rt := m.units[name]
	if rt == nil {
		rt = &unitRuntime{active: "inactive", sub: "dead"}
		m.units[name] = rt
	}
	if rt.active == "active" {
		return nil
	}
	desc := m.describe(name)
	switch path.Ext(name) {
	case ".service":
		// systemd starts the sockets a service names first, and starts the
		// service without those that fail.
		content, _ := m.unitFile(name)
		for _, sockets := range unitDirectives(content, "Sockets") {
			for _, s := range strings.Fields(sockets) {
				_ = m.startUnit(s)
			}
		}
	case ".socket":
		if err := m.checkSocket(name, rt); err != nil {
			m.logSystemd(name, system.PriorityError, "Failed to listen on %s.", desc)
			return err
		}
	}
	rt.active, rt.since = "active", m.now()
	switch path.Ext(name) {
	case ".service":
		content, _ := m.unitFile(name)
		m.logSystemd(name, system.PriorityInfo, "Starting %s...", desc)
		if program := m.missingProgram(content); program != "" {
			rt.active, rt.sub = "failed", "failed"
			m.logSystemd(name, system.PriorityError, "%s: Unable to locate executable '%s': No such file or directory", name, program)
			m.logSystemd(name, system.PriorityError, "%s: Failed with result 'exit-code'.", name)
			return fmt.Errorf("starting %s: %s: %w", name, program, system.ErrNotInstalled)
		}
		if err := m.checkService(name, content); err != nil {
			rt.active, rt.sub = "failed", "failed"
			m.logSystemd(name, system.PriorityError, "%s: Failed with result 'exit-code'.", name)
			return err
		}
		if unitDirective(content, "Type") == "oneshot" {
			rt.sub, rt.pid = "exited", 0
			if unitDirective(content, "RemainAfterExit") != "yes" {
				rt.active, rt.sub = "inactive", "dead"
			}
			rt.finished, rt.exit = m.now(), 0
			m.logSystemd(name, system.PriorityInfo, "Finished %s.", desc)
			return nil
		}
		rt.sub = "running"
		rt.pid = m.spawn(name, content)
		m.logSystemd(name, system.PriorityInfo, "Started %s.", desc)
	case ".socket":
		rt.sub = "listening"
		m.logSystemd(name, system.PriorityInfo, "Listening on %s.", desc)
	case ".timer", ".path":
		rt.sub = "waiting"
		m.logSystemd(name, system.PriorityInfo, "Started %s.", desc)
	case ".mount":
		if err := m.mountFromUnit(name); err != nil {
			rt.active, rt.sub = "failed", "failed"
			m.logSystemd(name, system.PriorityError, "Failed to mount %s: %v", desc, err)
			return err
		}
		rt.sub = "mounted"
		m.logSystemd(name, system.PriorityInfo, "Mounted %s.", desc)
	default:
		rt.sub = "active"
		m.logSystemd(name, system.PriorityInfo, "Reached %s.", desc)
	}
	return nil
}

// checkSocket refuses to start a socket when systemd would: while the
// service it hands its connections to runs, and when the user or group its
// file goes to doesn't exist. The caller holds m.mu.
func (m *Machine) checkSocket(name string, rt *unitRuntime) error {
	content, ok := m.unitFile(name)
	if !ok {
		return nil
	}
	service := unitDirective(content, "Service")
	if service == "" {
		service = strings.TrimSuffix(name, ".socket") + ".service"
	}
	if m.unitState(service).Active() {
		m.logSystemd(name, system.PriorityError, "%s: Socket service %s already active, refusing.", name, service)
		return fmt.Errorf("starting %s: job failed", name)
	}
	user, group := unitDirective(content, "SocketUser"), unitDirective(content, "SocketGroup")
	_, hasUser := m.users[user]
	_, hasGroup := m.groups[group]
	var missing, status string
	switch {
	case user != "" && !hasUser:
		missing, status = "user "+user, "217/USER"
	case group != "" && !hasGroup:
		missing, status = "group "+group, "216/GROUP"
	default:
		return nil
	}
	rt.active, rt.sub = "failed", "failed"
	m.logLocked(name, "(sd-chown)", 0, system.PriorityError, fmt.Sprintf("%s: Failed to resolve %s: No such process", name, missing))
	m.logSystemd(name, system.PriorityError, "%s: Control process exited, code=exited, status=%s", name, status)
	m.logSystemd(name, system.PriorityWarning, "%s: Failed with result 'exit-code'.", name)
	return fmt.Errorf("starting %s: job failed", name)
}

// missingProgram returns the program a service runs when no installed
// package brings it, so the service can't start. One that may fail, as a
// dash in front of it says, may be missing too. The caller holds m.mu.
func (m *Machine) missingProgram(content []byte) string {
	for _, key := range []string{"ExecStartPre", "ExecStart"} {
		for _, line := range unitDirectives(content, key) {
			command := strings.TrimLeft(line, "-@:+!")
			args := strings.Fields(command)
			if len(args) == 0 || strings.Contains(strings.TrimSuffix(line, command), "-") {
				continue
			}
			if _, scripted := m.programs[args[0]]; !scripted && !m.hasProgram(args[0]) {
				return args[0]
			}
		}
	}
	return ""
}

// spawn creates the main process of a service. The caller holds m.mu.
func (m *Machine) spawn(unit string, content []byte) int {
	user := unitDirective(content, "User")
	if user == "" {
		user = "root"
	}
	uid := 0
	if u, ok := m.users[user]; ok {
		uid = u.UID
	}
	command := strings.TrimSuffix(unit, ".service")
	var args []string
	if exec := strings.Fields(strings.TrimLeft(unitDirective(content, "ExecStart"), "-@:+!")); len(exec) > 0 {
		command = path.Base(exec[0])
		args = exec
	}
	m.nextPID++
	pid := m.nextPID
	m.procs[pid] = &system.Process{
		PID: pid, PPID: 1, User: user, UID: uid, Command: command, Args: args, State: "S",
		RSSBytes: int64(16<<20) + int64(hash(unit)%(48<<20)),
		Started:  m.now(), Unit: unit,
	}
	return pid
}

// stopUnit stops a unit and its process. The caller holds m.mu.
func (m *Machine) stopUnit(name string) {
	rt, ok := m.units[name]
	if !ok {
		return
	}
	wasActive := rt.active == "active"
	if wasActive {
		m.logSystemd(name, system.PriorityInfo, "Stopping %s...", m.describe(name))
	}
	if rt.pid != 0 {
		delete(m.procs, rt.pid)
	}
	if wasActive && path.Ext(name) == ".mount" {
		m.unmountUnit(name)
	}
	rt.active, rt.sub, rt.pid, rt.frozen = "inactive", "dead", 0, false
	m.open = slices.DeleteFunc(m.open, func(o *simOpen) bool { return o.Unit == name })
	if wasActive {
		m.logSystemd(name, system.PriorityInfo, "Stopped %s.", m.describe(name))
		m.engineUnitStopped(name)
	}
}

func (u simUnits) Stop(ctx context.Context, name string) error {
	m := u.m
	m.delay(ctx, opStop, 0)
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "stop", name); err != nil {
		return err
	}
	if _, ok := m.transient[name]; ok {
		delete(m.transient, name)
		return nil
	}
	if at, ok := m.timers[name]; ok && m.now().Before(at) {
		delete(m.timers, name)
		return nil
	}
	if !m.unitExists(name) {
		return notFound("unit " + name)
	}
	if rt, ok := m.units[name]; ok && rt.active == "active" && path.Ext(name) == ".mount" {
		if content, _ := m.unitFile(name); len(m.openBelow(unitDirective(content, "Where"))) > 0 {
			return fmt.Errorf("stopping %s: job failed", name)
		}
	}
	m.stopUnit(name)
	return nil
}

func (u simUnits) Restart(ctx context.Context, name string) error {
	m := u.m
	m.delay(ctx, opRestart, 0)
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "restart", name); err != nil {
		return err
	}
	if !m.unitExists(name) {
		return notFound("unit " + name)
	}
	m.stopUnit(name)
	return m.startUnit(name)
}

// unreloadable are the services Debian ships without an ExecReload=,
// among those Racksail runs.
var unreloadable = map[string]bool{"cyrus-imapd.service": true}

// reloadable reports whether systemd would reload a unit, which it does
// for mounts and for services that say how. The caller holds m.mu.
func (m *Machine) reloadable(name string) bool {
	content, own := m.unitFile(name)
	switch {
	case path.Ext(name) == ".mount":
		return true
	case path.Ext(name) != ".service":
		return false
	case own:
		return unitDirective(content, "ExecReload") != "" || unitDirective(content, "Type") == "notify-reload"
	}
	return !unreloadable[name]
}

func (u simUnits) Reload(ctx context.Context, name string) error {
	m := u.m
	m.delay(ctx, opReload, 0)
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "reload", name); err != nil {
		return err
	}
	rt, ok := m.units[name]
	if !ok || rt.active != "active" {
		return invalid("unit %s is not active, so it can't be reloaded", name)
	}
	if !m.reloadable(name) {
		return invalid("Job type reload is not applicable for unit %s.", name)
	}
	m.logSystemd(name, system.PriorityInfo, "Reloading %s...", m.describe(name))
	m.logSystemd(name, system.PriorityInfo, "Reloaded %s.", m.describe(name))
	return nil
}

func (u simUnits) Enable(ctx context.Context, names ...string) error {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	for _, name := range names {
		if err := m.record("units", "enable", name); err != nil {
			return err
		}
		if !m.unitExists(name) {
			return notFound("unit " + name)
		}
		m.enabled[name] = true
	}
	return nil
}

func (u simUnits) Disable(ctx context.Context, names ...string) error {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	for _, name := range names {
		if err := m.record("units", "disable", name); err != nil {
			return err
		}
		delete(m.enabled, name)
	}
	return nil
}

func (u simUnits) Status(ctx context.Context, name string) (system.UnitState, error) {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return system.UnitState{}, err
	}
	defer m.mu.Unlock()
	return m.unitState(name), nil
}

func (u simUnits) List(ctx context.Context, patterns ...string) ([]system.UnitState, error) {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	names := map[string]bool{}
	for n := range m.builtin {
		names[n] = true
	}
	for n := range m.units {
		names[n] = true
	}
	for n := range m.transient {
		names[n] = true
	}
	for n, at := range m.timers {
		if m.now().Before(at) {
			names[n] = true
		}
	}
	for p, n := range m.files {
		if path.Dir(p) == system.UnitDir && !n.mode.IsDir() && !strings.Contains(path.Base(p), "@.") {
			names[path.Base(p)] = true
		}
	}
	for pkg := range m.packages {
		for _, u := range catalogEntry(pkg).units {
			names[u] = true
		}
	}
	var out []system.UnitState
	for n := range names {
		if matchesAny(n, patterns) {
			out = append(out, m.unitState(n))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func matchesAny(name string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

func (u simUnits) Kill(ctx context.Context, name string, signal system.Signal) error {
	m := u.m
	if !signal.Valid() {
		return invalid("signal %q", signal)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "kill", name); err != nil {
		return err
	}
	rt, ok := m.units[name]
	if !ok || rt.pid == 0 {
		return invalid("unit %s has no running process", name)
	}
	m.signal(rt.pid, signal)
	return nil
}

// Freeze does what systemctl freeze does: a unit that runs, and every unit
// below it, keeps its processes frozen until Thaw.
func (u simUnits) Freeze(ctx context.Context, name string) error {
	return u.freeze(ctx, name, true)
}

// Thaw lets the processes of a frozen unit run again.
func (u simUnits) Thaw(ctx context.Context, name string) error {
	return u.freeze(ctx, name, false)
}

func (u simUnits) freeze(ctx context.Context, name string, frozen bool) error {
	m := u.m
	verb := "thaw"
	if frozen {
		verb = "freeze"
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", verb, name); err != nil {
		return err
	}
	if !m.unitExists(name) {
		return notFound("unit " + name)
	}
	rt, ok := m.units[name]
	if !ok || rt.active != "active" {
		return invalid("unit %s isn't active, so there is nothing to %s", name, verb)
	}
	if rt.frozen != frozen {
		rt.frozen = frozen
		state := "thawed"
		if frozen {
			state = "frozen"
		}
		m.logSystemd(name, system.PriorityInfo, "%s: Unit now %s.", name, state)
	}
	return nil
}

// frozenUnit reports whether a unit is frozen, itself or through the
// slices it runs in. The caller holds m.mu.
func (m *Machine) frozenUnit(name string) bool {
	for range 16 {
		if rt, ok := m.units[name]; ok && rt.frozen {
			return true
		}
		content, ok := m.unitFile(name)
		if !ok {
			return false
		}
		slice := unitDirective(content, "Slice")
		if slice == "" || slice == name {
			return false
		}
		name = slice
	}
	return false
}

func (u simUnits) ResetFailed(ctx context.Context, name string) error {
	m := u.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("units", "reset_failed", name); err != nil {
		return err
	}
	if rt, ok := m.units[name]; ok && rt.active == "failed" {
		rt.active, rt.sub = "inactive", "dead"
	}
	return nil
}

// signal delivers a signal to a simulated process. The caller holds m.mu.
func (m *Machine) signal(pid int, sig system.Signal) {
	p, ok := m.procs[pid]
	if !ok {
		return
	}
	switch sig {
	case system.SIGTERM, system.SIGINT, system.SIGKILL:
		delete(m.procs, pid)
		if rt, ok := m.units[p.Unit]; ok && rt.pid == pid {
			rt.pid = 0
			if sig == system.SIGKILL {
				rt.active, rt.sub = "failed", "failed"
				m.logSystemd(p.Unit, system.PriorityNotice, "%s: Main process exited, code=killed, status=9/KILL", p.Unit)
				m.logSystemd(p.Unit, system.PriorityWarning, "%s: Failed with result 'signal'.", p.Unit)
			} else {
				rt.active, rt.sub = "inactive", "dead"
				m.logSystemd(p.Unit, system.PriorityInfo, "Stopped %s.", m.describe(p.Unit))
			}
		}
	}
}

// CrashUnit makes a running service fail, as if its process died, so tests
// can exercise restart and drift handling.
func (m *Machine) CrashUnit(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rt, ok := m.units[name]; ok && rt.pid != 0 {
		m.signal(rt.pid, system.SIGKILL)
		m.changed()
	}
}

// RestartAfterFailure makes a running service fail and systemd start it
// again, as Restart=on-failure does, the given number of times, each
// counting towards its restarts (NRestarts), so tests can watch a service
// that keeps failing.
func (m *Machine) RestartAfterFailure(name string, times int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for range times {
		rt, ok := m.units[name]
		if !ok || rt.pid == 0 {
			break
		}
		m.signal(rt.pid, system.SIGKILL)
		rt.restarts++
		m.logSystemd(name, system.PriorityInfo, "%s: Scheduled restart job, restart counter is at %d.", name, rt.restarts)
		if err := m.startUnit(name); err != nil {
			break
		}
	}
	m.changed()
}

func (m *Machine) seedUnitsAndPackages(now time.Time) {
	for _, name := range []string{"base-files", "systemd", "systemd-sysv", "systemd-resolved", "systemd-timesyncd", "openssh-server", "openssh-client",
		"btrfs-progs", "ca-certificates", "sudo", "cron", kernelPackage[m.facts.Arch]} {
		e := catalogEntry(name)
		m.packages[name] = e.pkg(name, m.facts.Arch)
	}
	release := kernelRelease(catalogEntry(kernelPackage[m.facts.Arch]).version, m.facts.Arch)
	m.files["/boot/vmlinuz-"+release] = &node{mode: 0o644, modTime: now.Add(-72 * time.Hour), data: []byte("simulated kernel " + release)}
	for _, name := range []string{
		"racksail.slice", "racksail-accounts.slice", "racksail-panel.service", "racksail-panel.socket", "racksail-addons.socket",
		"racksail-agent.service", "racksail-edge.service", "racksail-edge.socket", "systemd-networkd.service",
		"systemd-journald.service", resolvedUnit, "systemd-timesyncd.service", "ssh.service", "cron.service", "multi-user.target",
	} {
		m.builtin[name] = true
	}
	for _, name := range []string{
		"racksail.slice", "racksail-accounts.slice", "racksail-panel.socket", "racksail-addons.socket", "racksail-panel.service",
		"racksail-agent.service", "racksail-edge.socket", "systemd-networkd.service", "systemd-journald.service",
		resolvedUnit, "systemd-timesyncd.service", "ssh.service", "cron.service",
	} {
		if err := m.startUnit(name); err == nil && path.Ext(name) != ".slice" {
			m.enabled[name] = true
		}
	}
	if p, ok := m.procs[m.units["racksail-panel.service"].pid]; ok {
		p.User, p.UID = "racksail", 990
		p.Command, p.Args = "racksail", []string{"/usr/bin/racksail", "panel"}
	}
	if p, ok := m.procs[m.units["racksail-agent.service"].pid]; ok {
		p.Command, p.Args = "racksail", []string{"/usr/bin/racksail", "agent"}
	}
	m.procs[1] = &system.Process{PID: 1, User: "root", Command: "systemd", Args: []string{"/sbin/init"}, State: "S", RSSBytes: 12 << 20, Started: now.Add(-72 * time.Hour)}
}
