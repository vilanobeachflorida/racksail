package installer

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Step is one step of an installation, with the agent operations that carry
// it out.
type Step struct {
	Title string       `json:"title"`
	Ops   []agent.Step `json:"ops"`
}

// stepTitles are the messages of the steps' titles, which the plans and
// the install's log write in English, by that English.
var stepTitles = map[string]string{
	"Tune the kernel and the network":                         "installer.step.tune",
	"Keep the clock on UTC and synchronized":                  "installer.step.clock",
	"Create the Racksail system users":                        "installer.step.users",
	"Create Racksail's directories":                           "installer.step.directories",
	"Set the hostname":                                        "installer.step.hostname",
	"Hand the admin's account to the panel":                   "installer.step.handover",
	"Install Racksail's services":                             "installer.step.services",
	"Show Racksail's status on the console and at SSH logins": "installer.step.status",
	"Start the agent, the panel and their sockets":            "installer.step.start",
	"Partition the disks":                                     "installer.step.partition",
	"Create the filesystems":                                  "installer.step.filesystems",
	"Lay out the system's subvolumes":                         "installer.step.subvolumes",
	"Install Debian 13":                                       "installer.step.debian",
	"Configure the system":                                    "installer.step.configure",
	"Set up Racksail and the admin's account":                 "installer.step.setup",
	"Install the bootloader":                                  "installer.step.bootloader",
	"Unmount the new system":                                  "installer.step.unmount",
}

// StepTitle is a step's title in the language of w; one it doesn't know
// stays as it is.
func StepTitle(w i18n.Words, title string) string {
	if key, ok := stepTitles[title]; ok {
		return w.Say(key)
	}
	return title
}

// Engine installs Racksail. The installer image provides one that also
// partitions disks, bootstraps Debian and installs the bootloader.
type Engine interface {
	Plan(ctx context.Context, a *Answers) ([]Step, error)
	Run(ctx context.Context, steps []Step, progress func(i int, s Step)) error
}

// directories are created on every Racksail server.
var directories = []agent.EnsureDirInput{
	{Path: system.ConfigDir, Mode: 0o755},
	{Path: system.GeneratedDir, Mode: 0o755},
	{Path: system.CertsDir, Mode: 0o755},
	{Path: system.StateDir, Mode: 0o750, Owner: system.Owner{User: "racksail", Group: "racksail"}},
	{Path: "/srv/racksail", Mode: 0o755},
	{Path: system.AccountsDir, Mode: 0o755},
	{Path: "/opt/racksail", Mode: 0o755},
	{Path: system.RuntimesDir, Mode: 0o755},
	{Path: system.ModulesDir, Mode: 0o755},
	{Path: "/var/log/racksail", Mode: 0o750},
	{Path: system.DataDisksDir, Mode: 0o755},
}

// DefaultSteps apply Racksail's kernel and network defaults to a running
// system and keep its clock on UTC and synchronized, as the installer image
// writes them into the system it installs. Converting a server applies
// them, and so does the Debian package when it is first installed, with
// racksail install --defaults.
func DefaultSteps() []Step {
	return []Step{
		{Title: "Tune the kernel and the network", Ops: []agent.Step{
			agent.ApplyKernelDefaults.Step(agent.KernelDefaultsInput{Zram: true}),
		}},
		{Title: "Keep the clock on UTC and synchronized", Ops: []agent.Step{
			agent.ConfigureTimeSync.Step(agent.TimeSyncInput{}),
		}},
	}
}

// ConvertSteps plans turning a running Debian 13 system into a Racksail
// server: system users, directories, Racksail's defaults, its own units,
// and starting the agent, the panel and the sockets the edge and the panel
// reach each other through. The edge itself starts later, when the panel
// first sends it routes.
func ConvertSteps(a *Answers, binary string) ([]Step, error) {
	if a.Mode != ModeConvert {
		return nil, fmt.Errorf("ConvertSteps plans the convert mode, not %s", a.Mode)
	}
	// The agent renders the units itself; this only checks the path early.
	if _, err := Units(binary); err != nil {
		return nil, err
	}
	var steps []Step
	steps = append(steps, Step{Title: "Create the Racksail system users", Ops: []agent.Step{
		agent.EnsureUser.Step(agent.EnsureUserInput{Name: "racksail", System: true, Home: system.StateDir, Comment: "Racksail panel", Locked: true}),
		agent.EnsureUser.Step(agent.EnsureUserInput{Name: "racksail-edge", System: true, Home: "/nonexistent", Comment: "Racksail edge", Locked: true}),
	}})
	var dirs []agent.Step
	for _, d := range directories {
		dirs = append(dirs, agent.EnsureDir.Step(d))
	}
	steps = append(steps, Step{Title: "Create Racksail's directories", Ops: dirs})
	if a.Hostname != "" {
		// A name with a domain is set in /etc/hosts too, as on a server the
		// installer image installed, so the server's fully qualified name,
		// and with it the network settings' domain, is the one asked for.
		short, _, dotted := strings.Cut(a.Hostname, ".")
		names := agent.HostnameInput{Name: short}
		if dotted {
			names.FQDN = a.Hostname
		}
		steps = append(steps, Step{Title: "Set the hostname", Ops: []agent.Step{agent.SetHostname.Step(names)}})
	}
	steps = append(steps, DefaultSteps()...)
	if handover, ok, err := AdminHandover(a); err != nil {
		return nil, err
	} else if ok {
		steps = append(steps, Step{Title: "Hand the admin's account to the panel", Ops: []agent.Step{handover}})
	}
	steps = append(steps, Step{Title: "Install Racksail's services", Ops: []agent.Step{
		agent.InstallPlatformUnits.Step(agent.PlatformUnitsInput{Binary: binary}),
	}})
	// The server's screen and SSH logins show Racksail's status, as on a
	// server the installer image installed.
	steps = append(steps, Step{Title: "Show Racksail's status on the console and at SSH logins", Ops: []agent.Step{
		agent.InstallConsoleScreen.Step(agent.ConsoleScreenInput{Binary: binary}),
	}})
	steps = append(steps, Step{Title: "Start the agent, the panel and their sockets", Ops: []agent.Step{
		agent.EnableUnits.Step(agent.UnitsInput{Names: []string{AgentUnit, PanelSocket, AddonsSocket, PanelUnit, EdgeSocket}}),
		agent.StartUnit.Step(agent.UnitInput{Name: AgentUnit}),
		agent.StartUnit.Step(agent.UnitInput{Name: PanelSocket}),
		agent.StartUnit.Step(agent.UnitInput{Name: AddonsSocket}),
		agent.StartUnit.Step(agent.UnitInput{Name: PanelUnit}),
		agent.StartUnit.Step(agent.UnitInput{Name: EdgeSocket}),
	}})
	return steps, nil
}

// ErrNotDebian13 is returned when converting anything but Debian 13.
var ErrNotDebian13 = errors.New("this machine doesn't run Debian 13 (trixie), which Racksail needs")

// Convert checks that the machine runs Debian 13 and then runs the steps
// through the agent client, which must be backed by the local machine.
func Convert(ctx context.Context, c agent.Client, steps []Step, progress func(i int, s Step)) error {
	facts, err := agent.GetFacts.Call(ctx, c, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	if !facts.OS.IsDebian13() {
		return fmt.Errorf("%w (%s %s)", ErrNotDebian13, facts.OS.ID, facts.OS.VersionID)
	}
	for i, s := range steps {
		if progress != nil {
			progress(i, s)
		}
		if _, err := agent.Execute(ctx, c, s.Ops, agent.CallOptions{}, nil); err != nil {
			return fmt.Errorf("%s: %w", s.Title, err)
		}
	}
	return nil
}
