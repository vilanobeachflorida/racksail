package installer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Log is what an install did, kept for the log file a failed install
// exports to a USB stick. The agent's logger and the installer's own
// progress write to it at once.
type Log struct {
	mu  sync.Mutex
	buf bytes.Buffer
	now func() time.Time
}

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// Printf adds a line to the log with the time.
func (l *Log) Printf(format string, args ...any) {
	now := time.Now
	if l.now != nil {
		now = l.now
	}
	line := now().UTC().Format(time.TimeOnly) + " " + strings.TrimRight(fmt.Sprintf(format, args...), "\n") + "\n"
	_, _ = l.Write([]byte(line))
}

// Bytes returns a copy of the log so far.
func (l *Log) Bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.buf.Bytes())
}

// Session is the installer at work on one machine: what the terminal
// installer, the browser mode and an unattended install share.
type Session struct {
	Backend *system.Backend
	// Client runs the install's operations in this process; they are
	// local, so no other caller may.
	Client  agent.Client
	Options Options
	Log     *Log
	// Console is the console the installer runs on, such as tty1 or
	// ttyS0, from RACKSAIL_CONSOLE.
	Console string
	// Shell opens a shell in the system mounted at the target for the
	// rescue mode, or is nil where there is none to open, as on the
	// simulated image.
	Shell func() *exec.Cmd
}

// NewSession prepares to install on the machine b controls. The agent's
// log goes to the session's log rather than the screen, which the
// installer draws on.
func NewSession(ctx context.Context, b *system.Backend, source string) (*Session, error) {
	log := &Log{}
	s := &Session{
		Backend: b,
		Log:     log,
		Client:  agent.NewLocal(b, slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelInfo}))),
	}
	_, efi := b.Files.Stat(ctx, "/sys/firmware/efi")
	s.Options = Options{Arch: runtime.GOARCH, UEFI: efi == nil, Source: source}
	if cmdline, err := b.Files.ReadFile(ctx, "/proc/cmdline", 64<<10); err == nil {
		s.Options.Consoles = KernelConsoles(string(cmdline))
		s.Options.BasicGraphics = KernelBasicGraphics(string(cmdline))
		s.Options.AbsentPorts = AbsentSerialPorts(ctx, b.Files, s.Options.Consoles)
	}
	facts, err := b.Facts.Facts(ctx)
	if ImageVariant(ctx, b.Files) == "firmware" {
		if err != nil {
			return nil, err
		}
		s.Options.Firmware = FirmwarePackages(facts)
	}
	// Without the facts the connection tracking table gets its smallest
	// size rather than the install failing.
	s.Options.MemoryBytes = facts.MemoryBytes
	return s, nil
}

// Machine is what the installer found on the machine.
type Machine struct {
	Disks      []system.Disk      `json:"disks"`
	Interfaces []system.Interface `json:"interfaces"`
	Found      []Found            `json:"found"`
}

// Survey looks at the machine's disks and network ports.
func (s *Session) Survey(ctx context.Context) (Machine, error) {
	disks, err := s.Backend.Disks.List(ctx)
	if err != nil {
		return Machine{}, err
	}
	ifaces, err := s.Backend.Network.Interfaces(ctx)
	if err != nil {
		return Machine{}, err
	}
	return Machine{Disks: disks, Interfaces: ifaces, Found: Existing(disks)}, nil
}

// Candidates are the disks an install may use: not the running system's,
// such as the installer's own USB stick, and large enough.
func (m Machine) Candidates() []system.Disk {
	var out []system.Disk
	for _, d := range m.Disks {
		if d.System || d.SizeBytes < MinDiskBytes || len(d.MountPoints) > 0 {
			continue
		}
		out = append(out, d)
	}
	return out
}

// Ports are the machine's Ethernet ports, those with a link first.
func (m Machine) Ports() []system.Interface {
	var out []system.Interface
	for _, ifc := range m.Interfaces {
		if ifc.Type == "ether" && ifc.Master == "" {
			out = append(out, ifc)
		}
	}
	slices.SortStableFunc(out, func(a, b system.Interface) int { return boolOrder(!a.Carrier, !b.Carrier) })
	return out
}

// Erases lists what installing on the chosen disks erases, in sentences,
// so the review screen and an unattended install can say so before they
// start.
func (m Machine) Erases(a *Answers) []string { return m.ErasesIn(English(), a) }

// ErasesIn says what installing with the answers erases, as Erases does,
// in the language of w.
func (m Machine) ErasesIn(w i18n.Words, a *Answers) []string {
	if a.Mode == ModeConvert || a.Disks.KeepData {
		return nil
	}
	var out []string
	for _, f := range m.Found {
		if slices.ContainsFunc(f.Disks, func(d string) bool { return chosen(a.Disks.Devices, d, m.Disks) }) {
			out = append(out, f.DescribeIn(w))
		}
	}
	return out
}

// chosen reports whether the disk at p is one of the chosen devices, which
// may name it by a /dev/disk/by-id path.
func chosen(devices []string, p string, inv []system.Disk) bool {
	for _, d := range inv {
		if d.Path != p {
			continue
		}
		return slices.ContainsFunc(devices, func(dev string) bool { return dev == d.Path || (d.ByID != "" && dev == d.ByID) })
	}
	return slices.Contains(devices, p)
}

// Install carries out the answers: it settles the uplink's port, fetches
// GitHub keys, plans against the disks as they are now and runs the plan,
// reporting each step as it starts. When a step fails, whatever it left
// mounted is unmounted so that trying again starts from the top.
func (s *Session) Install(ctx context.Context, a *Answers, progress func(i, total int, title string)) error {
	err := s.install(ctx, a, progress)
	if err != nil {
		s.Log.Printf("error: %v", err)
	}
	return err
}

func (s *Session) install(ctx context.Context, a *Answers, progress func(i, total int, title string)) error {
	ifaces, err := s.Backend.Network.Interfaces(ctx)
	if err != nil {
		return err
	}
	if err := PinUplink(a, ifaces); err != nil {
		return err
	}
	if err := ImportGitHubKeys(ctx, s.Backend.Packages, a); err != nil {
		return err
	}
	disks, err := s.Backend.Disks.List(ctx)
	if err != nil {
		return err
	}
	steps, err := InstallSteps(a, disks, s.Options)
	if err != nil {
		return err
	}
	name := a.Hostname
	if name == "" {
		name = "racksail"
	}
	verb := "Installing Racksail on"
	if a.Disks.KeepData {
		verb = "Reinstalling Racksail, keeping its data, on"
	}
	s.Log.Printf("%s %s as %s", verb, strings.Join(a.Disks.Devices, " and "), name)
	err = RunSteps(ctx, s.Client, steps, func(i int, st Step) {
		s.Log.Printf("[%d/%d] %s", i+1, len(steps), st.Title)
		if progress != nil {
			progress(i, len(steps), st.Title)
		}
	})
	if err != nil {
		if releaseErr := ReleaseTarget(ctx, s.Client); releaseErr != nil {
			s.Log.Printf("unmounting the new system didn't work either: %v", releaseErr)
		}
		return err
	}
	s.Log.Printf("installed")
	return MarkInstalled(ctx, s.Backend.Files)
}

// ExportLog writes the log to a USB stick and says which one.
func (s *Session) ExportLog(ctx context.Context) (string, error) {
	return ExportLog(ctx, s.Backend, s.Log.Bytes())
}

// Power restarts the machine with "reboot" or shuts it down with
// "poweroff".
func (s *Session) Power(ctx context.Context, action string) error {
	s.Log.Printf("%s", action)
	_, err := agent.PowerMachine.Call(ctx, s.Client, agent.PowerInput{Action: action}, agent.CallOptions{})
	return err
}

// GitHubKeys fetches the public keys of a GitHub account, so the account
// screen can say how many it found before anything is installed.
func (s *Session) GitHubKeys(ctx context.Context, user string) ([]string, error) {
	return FetchGitHubKeys(ctx, s.Backend.Packages, user)
}

// SetKeyboard switches the console the installer runs on to a keyboard
// layout, such as de or fr-latin9, through the agent. A serial console's
// keyboard is the terminal's at the other end, so it is left alone.
func (s *Session) SetKeyboard(ctx context.Context, layout string) error {
	if !strings.HasPrefix(s.Console, "tty") || strings.HasPrefix(s.Console, "ttyS") || strings.HasPrefix(s.Console, "ttyAMA") {
		return nil
	}
	_, err := agent.SetConsoleKeymap.Call(ctx, s.Client, agent.ConsoleKeymapInput{Layout: layout}, agent.CallOptions{})
	return err
}

// Rescuable lists the Racksail systems on the machine's disks, which the
// rescue mode can mount and repair.
func (m Machine) Rescuable() []Found {
	var out []Found
	for _, f := range m.Found {
		if f.Racksail {
			out = append(out, f)
		}
	}
	return out
}

// MountInstalled mounts an installed system at the target for the rescue
// mode, with its EFI system partition when one of its disks has one.
func (s *Session) MountInstalled(ctx context.Context, f Found) error {
	disks, err := s.Backend.Disks.List(ctx)
	if err != nil {
		return err
	}
	in := agent.MountInstalledInput{Devices: f.Devices, Subvolumes: system.SystemSubvolumes}
	for _, d := range disks {
		if !slices.Contains(f.Disks, d.Path) {
			continue
		}
		for _, p := range d.Partitions {
			if p.FSType == "vfat" && p.Label == system.ESPLabel && in.ESP == "" {
				in.ESP = p.Path
			}
		}
	}
	s.Log.Printf("mounting the system on %s", strings.Join(f.Devices, ", "))
	_, err = agent.MountInstalledSystem.Call(ctx, s.Client, in, agent.CallOptions{})
	return err
}

// Admins lists the admins of the system mounted at the target: the members
// of its sudo group, as the installer made them.
func (s *Session) Admins(ctx context.Context) ([]string, error) {
	data, err := s.Backend.Files.Beneath(system.InstallTarget).ReadFile(ctx, system.InstallTarget+"/etc/group", 1<<20)
	if err != nil {
		return nil, fmt.Errorf("reading the installed system's groups: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) == 4 && fields[0] == "sudo" && fields[3] != "" {
			return strings.Split(fields[3], ","), nil
		}
	}
	return nil, errors.New("the installed system has no admins in its sudo group")
}

// ResetPassword gives an admin of the system mounted at the target a new
// password, which also unlocks their login.
func (s *Session) ResetPassword(ctx context.Context, username, password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	s.Log.Printf("setting a new password for %s", username)
	_, err = agent.SetTargetPassword.Call(ctx, s.Client, agent.TargetPasswordInput{Username: username, PasswordHash: hash}, agent.CallOptions{})
	return err
}

// RepairNetwork replaces the uplink configuration of the system mounted at
// the target with n, removing the installer's old uplink files there.
func (s *Session) RepairNetwork(ctx context.Context, n Network) error {
	files, err := n.Render()
	if err != nil {
		return err
	}
	in := agent.TargetFilesInput{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		in.Files = append(in.Files, agent.TargetFile{Path: system.NetworkdDir + "/" + name, Content: files[name], Mode: 0o644})
	}
	entries, err := s.Backend.Files.Beneath(system.InstallTarget).ReadDir(ctx, system.InstallTarget+system.NetworkdDir)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	for _, e := range entries {
		name := e.Path[strings.LastIndexByte(e.Path, '/')+1:]
		if !strings.HasPrefix(name, agent.UplinkPrefix) {
			continue
		}
		if _, keep := files[name]; !keep {
			in.Remove = append(in.Remove, system.NetworkdDir+"/"+name)
		}
	}
	s.Log.Printf("repairing the network of the installed system")
	_, err = agent.WriteTargetFiles.Call(ctx, s.Client, in, agent.CallOptions{})
	return err
}

// Release unmounts the system the rescue mode mounted.
func (s *Session) Release(ctx context.Context) error {
	return ReleaseTarget(ctx, s.Client)
}
