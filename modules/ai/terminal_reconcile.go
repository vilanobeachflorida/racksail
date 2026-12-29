package ai

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What a terminal's program may take of the server. It grows with the
// conversation and with what it runs, so its caps only keep one that got
// out of hand from taking the server along.
const (
	terminalMemoryHigh = 3 << 30
	terminalMemoryMax  = 4 << 30
	terminalTasks      = 1024
)

// terminalStarts is how often a terminal's host may start in a minute: once
// for each time its person opens the terminal.
const terminalStarts = 60

// spoolDir is the system's spool, which holds queues of mail and jobs.
const spoolDir = "/var/spool"

// terminalUnits renders the units of a terminal's program host, which the
// server's racksail executable is: the socket the agent joins the panel's
// terminal to, which starts the host, and the host in the person's sandbox.
// The socket is root's, so nothing the program runs can hold the host open
// or start it by itself.
func terminalUnits(user, program, binary string) (socket, service []byte, err error) {
	title := terminalPrograms[program].Title
	socket, err = system.SocketSpec{
		Description: title + " in the panel's terminal", ListenStream: []string{system.ProgramSocket(user)},
		SocketMode: 0o600, Service: system.ProgramServiceUnit(user), RemoveOnStop: true, WantedBy: []string{"sockets.target"},
	}.Render()
	if err != nil {
		return nil, nil, err
	}
	home := system.ProgramHome(user)
	service, err = system.ServiceSpec{
		Description: title + " in the panel's terminal",
		Type:        "exec",
		ExecStart:   []string{binary, "program", "host", "--program", program, "--home", home},
		Environment: map[string]string{"HOME": home, "LANG": "C.UTF-8"},
		// The host stops as its last session ends, and all that is left of
		// what the program ran ends with it.
		WorkingDirectory: home,
		SyslogIdentifier: "racksail-term",
		StopTimeout:      5 * time.Second,
		StartsPerMinute:  terminalStarts,
		// What it runs may take more memory than there is, which mustn't
		// end the conversation.
		OOMPolicy: "continue",
		Limits: system.ResourceLimits{
			MemoryHighBytes: terminalMemoryHigh, MemoryMaxBytes: terminalMemoryMax, CPUWeight: 50, IOWeight: 50, TasksMax: terminalTasks,
		},
		Sandbox: &system.Sandbox{
			User: user, Group: user, BindPaths: []string{home},
			// The home is bound in where the others' would be.
			Hidden: []string{system.StateDir, system.ProgramHomesDir, spoolDir},
			// It compiles as it runs, and listens on a port of its own while
			// its person signs in.
			AllowWriteExecute: true, AnyFreePort: true,
		},
	}.Render()
	return socket, service, err
}

// terminalReconciler installs the program of assistant terminals and keeps
// each terminal's service, or removes them.
type terminalReconciler struct{ m *Module }

// Concurrency implements reconcile.Limiter: one at a time, so the last
// terminal's removal takes the program along only when no other terminal
// is being set up meanwhile.
func (r *terminalReconciler) Concurrency() int { return 1 }

func (r *terminalReconciler) Plan(ctx context.Context, obj *store.Object[TerminalSpec, TerminalStatus], req reconcile.Request) (reconcile.Plan, error) {
	program, ok := terminalPrograms[obj.Spec.Program]
	if !ok {
		return reconcile.Plan{}, ErrTerminalProgram.New("program", obj.Spec.Program)
	}
	gone, err := personGone(ctx, req.Read, obj.Spec.User)
	if err != nil {
		return reconcile.Plan{}, err
	}
	user := terminalUser(obj.ID)
	socket, service := system.ProgramSocketUnit(user), system.ProgramServiceUnit(user)
	if obj.Deleted() || gone {
		steps := []agent.Step{
			agent.DisableUnits.Titled("Stop listening for the terminal", agent.UnitsInput{Names: []string{socket}, IfPresent: true, Now: true}),
			agent.RemoveUnit.Step(agent.UnitInput{Name: socket}),
			agent.RemoveUnit.Titled("Stop "+program.Title, agent.UnitInput{Name: service}),
			RemoveTerminalHome.Titled("Remove what "+program.Title+" kept, the sign-in included", TerminalHome{User: user}),
			agent.DeleteUser.Titled("Remove the terminal's user", agent.DeleteUserInput{Name: user}),
			agent.DeleteGroup.Step(agent.NameInput{Name: user}),
		}
		last, err := r.last(ctx, req.Read, obj)
		if err != nil {
			return reconcile.Plan{}, err
		}
		if last {
			// The repository goes first, as apt does nothing at all while
			// one keeps it from reading its sources; and people run the
			// program on their servers by themselves too, whose own stays.
			steps = append(steps,
				agent.RemoveAptSource.Titled("Remove "+program.Vendor+"'s package repository", agent.SourceInput{Name: program.Source.Name}),
				agent.RemovePackages.Titled("Uninstall "+program.Title, agent.RemovePackagesInput{Names: []string{program.Package}, Purge: true, Noted: true}),
			)
		}
		return reconcile.Plan{Steps: steps}, nil
	}
	binary := req.Facts.Racksail()
	if !slices.Contains(system.RacksailBinaries, binary) {
		return reconcile.Plan{}, fmt.Errorf("terminals run with the racksail executable, not %q: %w", binary, system.ErrInvalid)
	}
	socketUnit, serviceUnit, err := terminalUnits(user, obj.Spec.Program, binary)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{
		Steps: []agent.Step{
			EnsureProgramRepository.Titled("Add "+program.Vendor+"'s package repository", ProgramInput{Program: obj.Spec.Program}),
			agent.InstallPackages.Titled("Install "+program.Title, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: program.Package}}, Note: true}),
			agent.EnsureUser.Titled("Make the terminal's user", agent.EnsureUserInput{
				Name: user, System: true, Locked: true, Home: system.ProgramHome(user), Comment: "Racksail assistant terminal",
			}),
			EnsureTerminalHome.Titled("Make the terminal's directory", TerminalHome{User: user}),
			EnsureService.Titled("Write the terminal's service", ServiceInput{
				Units: []ServiceUnit{{Name: service, Content: serviceUnit}, {Name: socket, Content: socketUnit}}, Stop: []string{service},
			}),
			agent.EnableUnits.Titled("Listen for the terminal", agent.UnitsInput{Names: []string{socket}, Now: true}),
		},
		Checks: []reconcile.HealthCheck{{Name: "terminal", Type: reconcile.CheckUnit, Target: socket}},
	}, nil
}

// last reports whether no other terminal runs the terminal's program.
func (r *terminalReconciler) last(ctx context.Context, rd store.Reader, obj *store.Object[TerminalSpec, TerminalStatus]) (bool, error) {
	q := store.Query{Kind: Terminal.Name(), Limit: store.MaxLimit}
	for {
		list, next, err := Terminal.List(ctx, rd, q)
		if err != nil {
			return false, err
		}
		for _, other := range list {
			if other.ID == obj.ID || other.Deleted() || other.Spec.Program != obj.Spec.Program {
				continue
			}
			gone, err := personGone(ctx, rd, other.Spec.User)
			if err != nil {
				return false, err
			}
			if !gone {
				return false, nil
			}
		}
		if next == "" {
			return true, nil
		}
		q.Cursor = next
	}
}

// personGone reports whether a terminal's person is no longer one of the
// panel's users.
func personGone(ctx context.Context, rd store.Reader, person store.ID) (bool, error) {
	u, err := identity.UserKind.Get(ctx, rd, person)
	if store.ErrNotFound.Is(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return u.Deleted(), nil
}

func (r *terminalReconciler) Apply(ctx context.Context, obj *store.Object[TerminalSpec, TerminalStatus], plan reconcile.Plan, ex reconcile.Executor) (TerminalStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock()); err != nil || obj.Deleted() {
		return st, err
	}
	st.Version = ""
	svc := r.m.services()
	if svc == nil || svc.Store == nil {
		return st, nil
	}
	program := terminalPrograms[obj.Spec.Program]
	if gone, err := personGone(ctx, svc.Store, obj.Spec.User); err != nil {
		return st, err
	} else if gone {
		e := ErrTerminalPerson.New()
		st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "Degraded", Message: e.Message, Code: e.Code, ObservedGeneration: obj.Generation}, r.m.clock())
		return st, nil
	}
	if svc.Agent != nil {
		found, err := agent.QueryPackages.Call(ctx, svc.Agent, agent.QueryPackagesInput{Names: []string{program.Package}, InstalledOnly: true}, agent.CallOptions{})
		if err != nil {
			return st, err
		}
		if len(found.Installed) > 0 {
			st.Version = found.Installed[0].Version
		}
	}
	st.Message = i18n.Format("Runs {program} when its person opens it.", map[string]any{"program": program.Title})
	return st, nil
}
