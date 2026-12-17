package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/installer/browser"
	"github.com/vilanobeachflorida/racksail/internal/installer/tui"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// errNoAnswers explains how to give the installer its answers when it found
// none and there is no terminal to ask on.
var errNoAnswers error = noAnswersError{}

// unattendedDocs is the documentation of the answers file.
const unattendedDocs = "https://vilanobeachflorida.github.io/racksail/install/unattended/"

// noAnswersError says where the answers go, in the terminal's language.
type noAnswersError struct{}

func (noAnswersError) Error() string {
	return installer.TerminalWords().T("installer.image.no_answers", "label", installer.AnswersLabel, "param", installer.AnswersParam, "docs", unattendedDocs)
}

// lookForAnswers looks for the answers of an unattended install where the
// installer image's documentation says to leave them.
func lookForAnswers(cmd *cobra.Command, b *system.Backend) ([]byte, error) {
	ctx := cmd.Context()
	cmdline, err := b.Files.ReadFile(ctx, "/proc/cmdline", 64<<10)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	data, source, err := installer.FindAnswersAtBoot(ctx, b, string(cmdline), installer.BootWait{
		Every:   time.Second,
		Network: installer.AnswersNetworkWait,
		Retrying: func(err error, left time.Duration) {
			fmt.Fprintln(cmd.OutOrStdout(), installer.RetryingAnswers(installer.TerminalWords(), err, left))
		},
	})
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, errNoAnswers
	}
	fmt.Fprintln(cmd.OutOrStdout(), installer.TerminalWords().T("installer.image.using", "source", source))
	return data, nil
}

// interactive reports whether someone can answer the terminal installer:
// standard input and output are a terminal. Tests stand in for one here.
var interactive = func(cmd *cobra.Command) bool {
	in, ok := cmd.InOrStdin().(*os.File)
	out, ok2 := cmd.OutOrStdout().(*os.File)
	return ok && ok2 && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd()))
}

// thisConsole is the console the image runs this installer on, such as
// tty1 or ttyS0.
func thisConsole() string { return os.Getenv("RACKSAIL_CONSOLE") }

// installerLock is held by the installer that changes the disks, and names
// the console it runs on. The image runs the installer on its screen and on
// every serial console, and only one of them may install or rescue at a
// time.
const installerLock = "/run/racksail/installer.lock"

// installerOutput is a copy of what the console that installs from answers
// says. The consoles waiting for the lock show it as it grows, so a serial
// console, such as a server's remote console or the end-to-end harness's,
// follows an install that runs on the screen, a failure and its reason
// included, and the other way round.
const installerOutput = "/run/racksail/installer.out"

// consoleLock is a lock the image's consoles take turns with, and the copy
// of what the console that has it says.
type consoleLock struct {
	lock, output string
	// every is how often a console waiting for the lock looks for more of
	// what the one that has it says.
	every time.Duration
}

// lockInstaller takes the installer image's lock for console.
func lockInstaller(out io.Writer, wait bool, console string) (unlock func(), err error) {
	return consoleLock{lock: installerLock, output: installerOutput, every: time.Second}.take(out, wait, console)
}

// take takes the lock for console, waiting for another console's installer
// to finish when wait is true, and showing what it says meanwhile, and
// failing at once otherwise. Either way it says which console has it: that
// one alone takes the keys its installer asks for.
func (l consoleLock) take(out io.Writer, wait bool, console string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(l.lock), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(l.lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder := lockHolder(f)
		if !wait {
			f.Close()
			return nil, lockBusy(installer.TerminalWords(), holder)
		}
		fmt.Fprintln(out, lockFollowing(installer.TerminalWords(), holder))
		stop, followed := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(followed)
			followOutput(l.output, out, l.every, stop)
		}()
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		close(stop)
		<-followed
		if err != nil {
			f.Close()
			return nil, err
		}
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(console), 0)
	}
	return func() { f.Close() }, nil
}

// consoleName is a console as the image names it, such as tty1 or ttyS0.
var consoleName = lazyregexp.New(`^[a-zA-Z0-9]{1,16}$`)

// lockHolder names the console that has the lock, or is empty before it
// has written its name, or where it has none.
func lockHolder(f *os.File) string {
	buf := make([]byte, 32)
	n, _ := f.ReadAt(buf, 0)
	if name := string(buf[:n]); consoleName.MatchString(name) {
		return name
	}
	return ""
}

// lockBusy refuses the lock that holder, when it is known, has.
func lockBusy(w installer.Words, holder string) error {
	if holder == "" {
		return errors.New(w.T("installer.image.busy_elsewhere"))
	}
	return errors.New(w.T("installer.image.busy", "console", holder))
}

// lockFollowing says that this console follows holder's installer.
func lockFollowing(w installer.Words, holder string) string {
	if holder == "" {
		return w.T("installer.image.following_elsewhere")
	}
	return w.T("installer.image.following", "console", holder)
}

// mirrored is what an install from answers says: on its console, and in
// the copy the other consoles follow.
type mirrored struct {
	console, copy io.Writer
	// name is the console it runs on, which alone takes the keys it asks
	// for.
	name string
	// words are the language of the install's prompts, which the line
	// pointing at that console speaks too.
	words installer.Words
}

func (m *mirrored) Write(p []byte) (int, error) {
	n, err := m.console.Write(p)
	// What the copy can't take, the other consoles only miss.
	_, _ = m.copy.Write(p)
	return n, err
}

// keyElsewhere tells the consoles following this one, which show its
// prompts too, where the key a prompt asks for is pressed.
func (m *mirrored) keyElsewhere() {
	if consoleName.MatchString(m.name) {
		fmt.Fprintln(m.copy, m.words.T("installer.image.key_elsewhere", "console", m.name))
		return
	}
	fmt.Fprintln(m.copy, m.words.T("installer.image.key_elsewhere_unknown"))
}

// mirrorOutput starts the copy of what console says at file, and returns
// where to write it: out and the copy. The copy is made anew, so a console
// that followed an earlier install shows this one from its start. w is the
// language of the install's prompts.
func mirrorOutput(out io.Writer, file, console string, w installer.Words) (io.Writer, func(), error) {
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return out, func() {}, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return out, func() {}, err
	}
	return &mirrored{console: out, copy: f, name: console, words: w}, func() { f.Close() }, nil
}

// followOutput shows what file holds, and what is added to it, on out, until
// stop is closed. A file made anew, or one that shrank, was started again by
// a new install, and is shown from its start. The copy it shows stays open
// between looks, as Linux gives a new file the inode number of a removed one
// that nothing holds open, and the copy made anew would pass for it.
func followOutput(file string, out io.Writer, every time.Duration, stop <-chan struct{}) {
	var f *os.File
	var shown int64
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	showNew := func() {
		info, err := os.Stat(file)
		if err != nil {
			return
		}
		if f != nil {
			held, err := f.Stat()
			if err != nil || !os.SameFile(held, info) || info.Size() < shown {
				f.Close()
				f = nil
			}
		}
		if f == nil {
			if f, err = os.Open(file); err != nil {
				return
			}
			shown = 0
		}
		if _, err := f.Seek(shown, io.SeekStart); err != nil {
			return
		}
		n, _ := io.Copy(out, f)
		shown += n
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		showNew()
		select {
		case <-stop:
			showNew()
			return
		case <-tick.C:
		}
	}
}

// waitForEnter asks the person at the console to press Enter, and reports
// whether they did: false when nobody can, as when the installer runs
// without a terminal. Keys pressed before it asks don't answer it, such as
// those pressed while this console followed another one's install, whose
// prompts it showed but couldn't take.
func waitForEnter(cmd *cobra.Command, out io.Writer, prompt string) bool {
	fmt.Fprintln(out, prompt)
	if m, ok := out.(*mirrored); ok {
		m.keyElsewhere()
	}
	in := cmd.InOrStdin()
	discardTyped(in)
	_, err := bufio.NewReader(in).ReadString('\n')
	return err == nil
}

// newSession starts an installer session on the image, or on the simulated
// one, whose restarts and shutdowns are only reported.
func newSession(cmd *cobra.Command, b *system.Backend, source string, simulated bool) (*installer.Session, error) {
	s, err := installer.NewSession(cmd.Context(), b, source)
	if err != nil {
		return nil, err
	}
	s.Console = thisConsole()
	if !simulated {
		s.Shell = func() *exec.Cmd {
			c := exec.Command("/usr/sbin/chroot", system.InstallTarget, "/bin/bash", "--login")
			c.Env = append(os.Environ(), "PS1=(rescue) \\u@\\h:\\w\\$ ")
			return c
		}
	}
	return s, nil
}

// installed says the install is done and restarts the machine, at once when
// the answers say to, or when the person at the console presses Enter.
func installed(cmd *cobra.Command, out io.Writer, s *installer.Session, a *installer.Answers, simulated bool) error {
	w := installer.WordsFor(a.Locale)
	fmt.Fprintln(out, w.T("installer.unattended.installed"))
	if a.Mode == installer.ModeRestore {
		fmt.Fprintln(out, w.T("installer.progress.restore_next"))
	}
	switch {
	case simulated && a.Reboot:
		fmt.Fprintln(out, w.T("installer.unattended.would_reboot"))
		return nil
	case simulated:
		return nil
	case !a.Reboot && !waitForEnter(cmd, out, w.T("installer.unattended.press_enter_restart")):
		return nil
	}
	return s.Power(cmd.Context(), "reboot")
}

// imageInstall carries out the install an answers file describes, on the
// installer image or on the simulated one, or shows its plan with dryRun.
// It says what installing erases before it starts. When a step fails it
// explains what that means, writes the log to a USB stick if one is
// plugged in, and waits for the person at the console to try again.
func imageInstall(cmd *cobra.Command, b *system.Backend, a *installer.Answers, source string, simulated, dryRun bool) error {
	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	if !simulated && !dryRun {
		unlock, err := lockInstaller(out, true, thisConsole())
		if err != nil {
			return err
		}
		defer unlock()
	}
	s, err := newSession(cmd, b, source, simulated)
	if err != nil {
		return err
	}
	if !dryRun && installer.Installed(ctx, b.Files) {
		return installed(cmd, out, s, a, simulated)
	}
	if dryRun {
		return showInstallPlan(cmd, s, a)
	}
	// What an unattended install writes is in the language its answers
	// give the installed system.
	w := installer.WordsFor(a.Locale)
	if !simulated {
		// Without the copy, the other consoles only miss what this one says.
		if copied, done, err := mirrorOutput(out, installerOutput, s.Console, w); err == nil {
			defer done()
			out = copied
		}
	}
	machine, err := s.Survey(ctx)
	if err != nil {
		return err
	}
	name := a.Hostname
	if name == "" {
		name = "racksail"
	}
	key := "installer.unattended.installing"
	if a.Disks.KeepData {
		key = "installer.unattended.reinstalling"
	}
	fmt.Fprintln(out, w.T(key, "disks", w.List(a.Disks.Devices), "name", name))
	for _, e := range machine.Erases(w, a) {
		fmt.Fprintln(out, w.T("installer.unattended.erases", "what", e))
	}
	for {
		err := s.Install(ctx, a, func(i, total int, title string) {
			fmt.Fprintln(out, w.T("installer.unattended.step", "step", i+1, "total", total, "title", title))
		})
		if err == nil {
			break
		}
		fmt.Fprintln(out, installer.Explain(w, err))
		fmt.Fprintln(out, w.T("installer.unattended.what_failed", "error", err.Error()))
		if dev, exportErr := s.ExportLog(ctx); exportErr == nil {
			fmt.Fprintln(out, w.T("installer.progress.exported", "device", dev, "file", installer.LogFile))
		}
		if !waitForEnter(cmd, out, w.T("installer.unattended.press_enter")) {
			return err
		}
	}
	return installed(cmd, out, s, a, simulated)
}

// showInstallPlan prints what installing would do, step by step, without
// changing anything, the USB stick included.
func showInstallPlan(cmd *cobra.Command, s *installer.Session, a *installer.Answers) error {
	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	ifaces, err := s.Backend.Network.Interfaces(ctx)
	if err != nil {
		return err
	}
	if err := installer.PinUplink(a, ifaces); err != nil {
		return err
	}
	if err := installer.ImportGitHubKeys(ctx, s.Backend.Packages, a); err != nil {
		return err
	}
	machine, err := s.Survey(ctx)
	if err != nil {
		return err
	}
	steps, err := installer.InstallSteps(a, machine.Disks, s.Options)
	if err != nil {
		return err
	}
	w := installer.WordsFor(a.Locale)
	for _, e := range machine.Erases(w, a) {
		fmt.Fprintln(out, w.T("installer.unattended.would_erase", "what", e))
	}
	fmt.Fprintln(out, w.T("installer.unattended.would"))
	for i, st := range steps {
		fmt.Fprintf(out, "%d. %s\n", i+1, st.Title)
		effects, err := agent.PlannedEffects(st.Ops)
		if err != nil {
			return err
		}
		for _, e := range effects {
			fmt.Fprintf(out, "   %s %s %s\n", e.Type, e.Action, e.Target)
		}
	}
	return nil
}

// consoleEnv is the terminal installer's session on the image. What
// changes the disks takes the installer's lock first, so two consoles
// can't install at once; the simulated image only says what a restart or
// shutdown would do.
type consoleEnv struct {
	*installer.Session
	simulated bool
	out       io.Writer
	mu        sync.Mutex
	unlock    func()
}

func (e *consoleEnv) lock() error {
	if e.simulated {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.unlock != nil {
		return nil
	}
	unlock, err := lockInstaller(io.Discard, false, e.Console)
	if err != nil {
		return err
	}
	e.unlock = unlock
	return nil
}

func (e *consoleEnv) release() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.unlock != nil {
		e.unlock()
		e.unlock = nil
	}
}

func (e *consoleEnv) Install(ctx context.Context, a *installer.Answers, progress func(i, total int, title string)) error {
	if err := e.lock(); err != nil {
		return err
	}
	return e.Session.Install(ctx, a, progress)
}

func (e *consoleEnv) MountInstalled(ctx context.Context, f installer.Found) error {
	if err := e.lock(); err != nil {
		return err
	}
	return e.Session.MountInstalled(ctx, f)
}

func (e *consoleEnv) Release(ctx context.Context) error {
	err := e.Session.Release(ctx)
	if err == nil {
		e.release()
	}
	return err
}

func (e *consoleEnv) Power(ctx context.Context, action string) error {
	if e.simulated {
		key := "installer.image.would_restart"
		if action == "poweroff" {
			key = "installer.image.would_shut_down"
		}
		fmt.Fprintln(e.out, installer.TerminalWords().T(key))
		return nil
	}
	return e.Session.Power(ctx, action)
}

// consolePalette returns what loads the console palette into the Linux
// console's colors while the installer runs, and what puts the console's
// own back after, or nothing on another terminal. The Linux console has
// 16 colors and none of them navy, so the installer's screens are navy
// behind only once its palette is the theme's; a serial console, as
// vt220, keeps its own.
func consolePalette(getenv func(string) string, pal theme.Console, depth theme.ColorDepth) (load, reset string) {
	if getenv("TERM") != "linux" || depth != theme.Color16 {
		return "", ""
	}
	return pal.Effective().LinuxPalette(), theme.LinuxPaletteReset
}

// terminalInstall runs the terminal installer on the image's console, or on
// the simulated image with --sim, when the image found no answers. It says
// so first, on a line of its own: the log of a serial console holds it as it
// is, where what the installer draws after it is hard to read.
func terminalInstall(cmd *cobra.Command, b *system.Backend, source string, simulated bool) error {
	fmt.Fprintln(cmd.OutOrStdout(), installer.TerminalWords().T("installer.image.asking"))
	s, err := newSession(cmd, b, source, simulated)
	if err != nil {
		return err
	}
	env := &consoleEnv{Session: s, simulated: simulated, out: cmd.OutOrStdout()}
	defer env.release()
	opts := tui.Options{
		Version: updates.Build().Version,
		Palette: theme.Default().Console,
		Depth:   theme.DetectColorDepth(os.Getenv),
		Shell:   s.Shell,
		Browser: browserMode(env, simulated),
		Screen:  terminalOf(cmd.OutOrStdout()),
	}
	if load, reset := consolePalette(os.Getenv, opts.Palette, opts.Depth); load != "" {
		_, _ = io.WriteString(cmd.OutOrStdout(), load)
		defer func() { _, _ = io.WriteString(cmd.OutOrStdout(), reset) }()
	}
	outcome, err := tui.Run(cmd.Context(), env, opts, tea.WithInput(cmd.InOrStdin()), tea.WithOutput(cmd.OutOrStdout()))
	if err != nil {
		return err
	}
	if outcome == tui.Quit && !simulated {
		// The image starts the installer again when it exits, so leaving
		// it shows the welcome screen afresh.
		fmt.Fprintln(cmd.OutOrStdout(), installer.TerminalWords().T("installer.image.leaving"))
	}
	return nil
}

// browserMode starts the installer's browser mode from the terminal
// installer: on port 443 of every address on the image, and on a free port
// of the loopback address on the simulated image.
func browserMode(env *consoleEnv, simulated bool) tui.Browser {
	return func(ctx context.Context, locale string) (tui.BrowserMode, error) {
		listen := ":443"
		if simulated {
			listen = "127.0.0.1:0"
		}
		srv, urls, err := browser.Launch(ctx, env, updates.Build().Version, listen, locale)
		if err != nil {
			return tui.BrowserMode{}, err
		}
		return tui.BrowserMode{URLs: urls, Code: srv.Code(), Fingerprint: srv.Fingerprint, Updates: srv.Updates(), Stop: srv.Stop}, nil
	}
}
