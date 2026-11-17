package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// ConsoleEnv is what the server's console works through; *installer.Console
// is one.
type ConsoleEnv interface {
	Status(ctx context.Context) (installer.ConsoleStatus, string)
	Ports(ctx context.Context) ([]system.Interface, error)
	SignIn(ctx context.Context, login, password string) error
	ApplyUplink(ctx context.Context, by string, n installer.Network) (map[string]string, error)
	RevertUplink(ctx context.Context, by string, previous map[string]string) error
	ResetPanelPassword(ctx context.Context, by, username string, removeTwoFactor bool) (installer.ConsoleResponse, error)
	SafeModeOn() bool
	SafeMode(ctx context.Context, by string) error
	Power(ctx context.Context, by, action string) error
	Shell(ctx context.Context, by string) *exec.Cmd
}

// ConsoleOptions shape the console.
type ConsoleOptions struct {
	Version string
	Palette theme.Console
	Depth   theme.ColorDepth
	// Every is how often the status screen updates; five seconds when
	// zero.
	Every time.Duration
	// Idle is how long the menu stays open without a key pressed before
	// it closes; five minutes when zero.
	Idle time.Duration
	// Confirm is how long a network change waits to be kept before it is
	// put back; a minute when zero.
	Confirm time.Duration
}

// consoleState is the console's part of the model.
type consoleState struct {
	env     ConsoleEnv
	opts    ConsoleOptions
	status  installer.ConsoleStatus
	code    string
	loaded  bool
	by      string
	lastKey time.Time
}

// NewConsole returns the model of the server's console: its status screen
// and, behind an admin's password, its menu.
func NewConsole(ctx context.Context, env ConsoleEnv, opts ConsoleOptions) *Model {
	if opts.Every <= 0 {
		opts.Every = 5 * time.Second
	}
	if opts.Idle <= 0 {
		opts.Idle = 5 * time.Minute
	}
	if opts.Confirm <= 0 {
		opts.Confirm = time.Minute
	}
	m := &Model{ctx: ctx, opts: Options{Version: opts.Version}, st: styles{pal: opts.Palette.Effective(), depth: opts.Depth}}
	m.con = &consoleState{env: env, opts: opts}
	m.cur = &statusScreen{}
	return m
}

// RunConsole shows the console until ctx ends.
func RunConsole(ctx context.Context, env ConsoleEnv, opts ConsoleOptions, teaOpts ...tea.ProgramOption) error {
	_, err := tea.NewProgram(NewConsole(ctx, env, opts), append([]tea.ProgramOption{tea.WithAltScreen(), tea.WithContext(ctx)}, teaOpts...)...).Run()
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}

type consoleStatusMsg struct {
	status installer.ConsoleStatus
	code   string
}

type consoleTickMsg struct{}

func (m *Model) refreshStatus() tea.Cmd {
	return func() tea.Msg {
		s, code := m.con.env.Status(m.ctx)
		return consoleStatusMsg{s, code}
	}
}

func (m *Model) consoleTick() tea.Cmd {
	return tea.Tick(m.con.opts.Every, func(time.Time) tea.Msg { return consoleTickMsg{} })
}

// consoleUpdate handles what every console screen shares: the status
// updates, and closing the menu when it is left open.
func (m *Model) consoleUpdate(msg tea.Msg) (handled bool, cmd tea.Cmd) {
	switch msg := msg.(type) {
	case consoleStatusMsg:
		m.con.status, m.con.code, m.con.loaded = msg.status, msg.code, true
		return true, nil
	case consoleTickMsg:
		cmds := []tea.Cmd{m.refreshStatus(), m.consoleTick()}
		if m.con.by != "" && time.Since(m.con.lastKey) > m.con.opts.Idle {
			if _, busy := m.cur.(*keepUplinkScreen); !busy {
				m.signOut()
			}
		}
		return true, tea.Batch(cmds...)
	case tea.KeyMsg:
		m.con.lastKey = time.Now()
		if msg.String() == "ctrl+c" {
			// The console takes the place of a login prompt; Ctrl+C
			// leaves a screen rather than the console.
			if _, ok := m.cur.(*statusScreen); !ok {
				m.signOut()
			}
			return true, nil
		}
	}
	return false, nil
}

// signOut closes the menu and shows the status screen.
func (m *Model) signOut() {
	m.con.by = ""
	m.back = nil
	m.cur = &statusScreen{}
}

// statusScreen shows where the panel is, with a QR code to open it with a
// phone, the panel's setup code while it has no admin, and the services.
type statusScreen struct{}

func (*statusScreen) title() string { return "" }
func (*statusScreen) help() string {
	return "Enter menu for admins · Alt+F2 login prompt · updates on its own"
}

func (s *statusScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok && (k.String() == "enter" || k.String() == "m") {
		return nil, m.go2(newSignInScreen())
	}
	return nil, nil
}

func (s *statusScreen) view(m *Model) string {
	if !m.con.loaded {
		return "Reading the server's status…\n"
	}
	st := m.con.status
	var right []string
	if len(st.PanelURLs) > 0 {
		right = append(right, m.st.bold("Open the panel in a browser:"), m.st.accent(st.PanelURLs[0]))
		for _, u := range st.PanelURLs[1:min(len(st.PanelURLs), 3)] {
			right = append(right, m.st.dim(u))
		}
		right = append(right, "", "or scan the code with your phone.")
	} else {
		right = append(right, m.st.warning("The server has no network address,"), m.st.warning("so the panel can't be reached."))
	}
	if m.con.code != "" {
		right = append(right, "", "The panel has no admin yet. Create", "the first one with this setup code:", "", "    "+m.st.bold(m.con.code))
	}
	right = append(right, "")
	for _, svc := range st.Services {
		state := m.st.success("running")
		switch {
		case svc.State == "listening":
			state = m.st.success("ready")
		case !svc.Running():
			state = m.st.danger("not running (" + svc.State + ")")
		}
		right = append(right, fmt.Sprintf("%-6s %s", svc.Name, state))
	}
	var left []string
	leftWidth := 16
	if len(st.PanelURLs) > 0 {
		if code, err := installer.QRCode(st.PanelURLs[0]); err == nil {
			left = strings.Split(strings.TrimRight(code, "\n"), "\n")
			leftWidth = utf8.RuneCountInString(left[0])
		}
	}
	if left == nil {
		left = strings.Split(strings.TrimRight(m.st.pal.Mark(theme.MarkSmall, m.st.depth), "\n"), "\n")
	}
	textWidth := 80 - leftWidth - 3
	var wrapped []string
	for _, line := range right {
		if visibleLen(line) <= textWidth {
			wrapped = append(wrapped, line)
			continue
		}
		wrapped = append(wrapped, strings.Split(wrap(line, textWidth), "\n")...)
	}
	var b strings.Builder
	for i := 0; i < len(left) || i < len(wrapped); i++ {
		l := strings.Repeat(" ", leftWidth)
		if i < len(left) {
			l = left[i]
		}
		r := ""
		if i < len(wrapped) {
			r = wrapped[i]
		}
		b.WriteString(l + "   " + r + "\n")
	}
	if att := st.Attention(); len(att) > 0 {
		b.WriteString("\n")
		for _, a := range att[:min(len(att), 3)] {
			b.WriteString(m.st.warning(wrap("! "+a, 78)) + "\n")
		}
	}
	return b.String()
}

// visibleLen counts the characters of a line without its escape codes.
func visibleLen(s string) int {
	n, esc := 0, false
	for _, r := range s {
		switch {
		case esc:
			esc = r != 'm'
		case r == '\x1b':
			esc = true
		default:
			n++
		}
	}
	return n
}

// signInScreen asks an admin for their Linux login and password.
type signInScreen struct {
	form   form
	status string
	busy   bool
}

func newSignInScreen() *signInScreen {
	s := &signInScreen{}
	s.form.fields = []*field{text("login", "Login", "your login on this server", 32), secret("password", "Password")}
	return s
}

func (*signInScreen) title() string { return "Sign in" }
func (*signInScreen) help() string  { return "Enter sign in · Esc back to the status" }

func (s *signInScreen) focus() tea.Cmd { return s.form.focusField() }

type signedInMsg struct {
	login string
	err   error
}

func (s *signInScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case signedInMsg:
		s.busy = false
		if msg.err != nil {
			s.form.get("password").input.SetValue("")
			s.status = m.st.danger(wrap(msg.err.Error(), 76))
			return nil, s.form.fail("password", "")
		}
		m.con.by = msg.login
		m.back = []screen{&statusScreen{}}
		m.cur = newConsoleMenu(m)
		return nil, nil
	case tea.KeyMsg:
		if s.busy {
			return nil, nil
		}
		if msg.String() == "esc" {
			return nil, m.goBack()
		}
	}
	cmd, submit := s.form.update(msg)
	if !submit {
		return nil, cmd
	}
	login, pw := s.form.value("login"), s.form.get("password").input.Value()
	s.busy, s.status = true, "Checking…"
	return nil, func() tea.Msg { return signedInMsg{login, m.con.env.SignIn(m.ctx, login, pw)} }
}

func (s *signInScreen) view(m *Model) string {
	out := wrap("The menu is for the server's admins: sign in with your login and password on this server, as at its login prompt. What you do is recorded in the panel's audit log.", 76) + "\n\n" + s.form.view(m.st)
	if s.status != "" {
		out += "\n" + s.status + "\n"
	}
	return out
}

// consoleMenuScreen is what an admin can do at the console.
type consoleMenuScreen struct {
	menu   menu
	status string
}

func newConsoleMenu(m *Model) *consoleMenuScreen {
	s := &consoleMenuScreen{}
	s.menu.items = []menuItem{
		{key: "network", label: "Network", note: "change the uplink, with a way back"},
		{key: "reset", label: "Reset a panel password", note: "a sign-in link to choose a new one"},
		{key: "shell", label: "Shell", note: "your own login; sudo for root"},
	}
	if m.con.env.SafeModeOn() {
		s.menu.items = append(s.menu.items, menuItem{key: "safe-on", label: "Safe mode", note: "on: add-ons are stopped"})
	} else {
		s.menu.items = append(s.menu.items, menuItem{key: "safe", label: "Safe mode", note: "stop every add-on"})
	}
	s.menu.items = append(s.menu.items,
		menuItem{key: "reboot", label: "Restart"},
		menuItem{key: "poweroff", label: "Shut down"},
		menuItem{key: "leave", label: "Sign out"},
	)
	return s
}

func (*consoleMenuScreen) title() string { return "Menu" }
func (*consoleMenuScreen) help() string  { return "↑↓ choose · Enter go on · Esc sign out" }

type consoleShellMsg struct{ err error }

func (s *consoleMenuScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case consoleShellMsg:
		if msg.err != nil {
			s.status = m.st.warning("The shell ended: " + msg.err.Error())
		}
		return nil, nil
	case tea.KeyMsg:
		if msg.String() == "esc" {
			m.signOut()
			return nil, nil
		}
	}
	by := m.con.by
	switch s.menu.update(msg) {
	case "network":
		return nil, m.go2(newConsoleNetworkScreen(m))
	case "reset":
		return nil, m.go2(newPanelResetScreen())
	case "shell":
		return nil, tea.ExecProcess(m.con.env.Shell(m.ctx, by), func(err error) tea.Msg { return consoleShellMsg{err} })
	case "safe":
		return nil, m.go2(&confirmScreen{
			heading: "Safe mode",
			text:    "Safe mode stops every add-on within seconds and keeps them out of every change, so one that misbehaves can't keep the panel from working. Turn it off in the panel, or with racksail safe-mode off.",
			button:  "Enter turn safe mode on",
			run:     func() error { return m.con.env.SafeMode(m.ctx, by) },
			done:    "Safe mode is on. Add-ons stop within a few seconds.",
		})
	case "safe-on":
		s.status = "Safe mode is already on. Turn it off in the panel, or with racksail safe-mode off."
	case "reboot", "poweroff":
		action := s.menu.items[s.menu.cursor].key
		verb := map[string]string{"reboot": "restart", "poweroff": "shut down"}[action]
		return nil, m.go2(&confirmScreen{
			heading: map[string]string{"reboot": "Restart", "poweroff": "Shut down"}[action],
			text:    "The server " + map[string]string{"reboot": "restarts now; its sites and apps are away until it is back.", "poweroff": "shuts down now and stays off until someone starts it."}[action],
			button:  "Enter " + verb + " now",
			run:     func() error { return m.con.env.Power(m.ctx, by, action) },
			done:    "The server is going to " + verb + ".",
		})
	case "leave":
		m.signOut()
	}
	return nil, nil
}

func (s *consoleMenuScreen) view(m *Model) string {
	out := "Signed in as " + m.st.bold(m.con.by) + ".\n\n" + s.menu.view(m.st)
	if s.status != "" {
		out += "\n" + wrap(s.status, 76) + "\n"
	}
	return out
}

// confirmScreen asks before doing something that can't wait to be undone.
type confirmScreen struct {
	heading, text, button, done string
	run                         func() error
	busy                        bool
	result                      string
}

type confirmedMsg struct{ err error }

func (c *confirmScreen) title() string { return c.heading }
func (c *confirmScreen) help() string {
	if c.result != "" {
		return "Esc back to the menu"
	}
	return c.button + " · Esc don't"
}

func (c *confirmScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case confirmedMsg:
		c.busy = false
		if msg.err != nil {
			c.result = m.st.danger(wrap(msg.err.Error(), 76))
		} else {
			c.result = m.st.success(wrap(c.done, 76))
		}
		return nil, nil
	case tea.KeyMsg:
		if c.busy {
			return nil, nil
		}
		switch msg.String() {
		case "esc":
			return nil, m.goBack()
		case "enter":
			if c.result != "" {
				return nil, m.goBack()
			}
			c.busy = true
			run := c.run
			return nil, func() tea.Msg { return confirmedMsg{run()} }
		}
	}
	return nil, nil
}

func (c *confirmScreen) view(m *Model) string {
	out := wrap(c.text, 76) + "\n"
	if c.busy {
		out += "\nWorking…\n"
	}
	if c.result != "" {
		out += "\n" + c.result + "\n"
	}
	return out
}

// newConsoleNetworkScreen is the network screen of the console, which
// changes the running server's uplink.
func newConsoleNetworkScreen(m *Model) *networkScreen {
	if ports, err := m.con.env.Ports(m.ctx); err == nil {
		m.machine.Interfaces = ports
	}
	s := newNetworkScreen(m, false)
	s.console = true
	return s
}

// keepUplinkScreen waits for the admin to say the server can still be
// reached after a network change, and puts the old configuration back when
// nobody does in time.
type keepUplinkScreen struct {
	previous map[string]string
	left     time.Duration
	done     string
	busy     bool
}

type keepTickMsg struct{}
type revertedMsg struct{ err error }

func (k *keepUplinkScreen) title() string { return "Keep the network?" }
func (k *keepUplinkScreen) help() string {
	if k.done != "" {
		return "Esc back to the menu"
	}
	return "Enter keep it · Esc put the old one back now"
}

func keepTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return keepTickMsg{} })
}

func (k *keepUplinkScreen) revert(m *Model) tea.Cmd {
	k.busy = true
	by, previous := m.con.by, k.previous
	return func() tea.Msg { return revertedMsg{m.con.env.RevertUplink(m.ctx, by, previous)} }
}

func (k *keepUplinkScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case keepTickMsg:
		if k.done != "" || k.busy {
			return nil, nil
		}
		k.left -= time.Second
		if k.left <= 0 {
			return nil, k.revert(m)
		}
		return nil, keepTick()
	case revertedMsg:
		k.busy = false
		if msg.err != nil {
			k.done = m.st.danger(wrap("The old configuration couldn't be put back: "+msg.err.Error(), 76))
		} else {
			k.done = "The network is back as it was."
		}
		return nil, nil
	case tea.KeyMsg:
		if k.busy {
			return nil, nil
		}
		if k.done != "" {
			if msg.String() == "esc" || msg.String() == "enter" {
				m.back = m.back[:1]
				m.cur = newConsoleMenu(m)
			}
			return nil, nil
		}
		switch msg.String() {
		case "enter":
			k.done = m.st.success("The new network stays.")
		case "esc":
			return nil, k.revert(m)
		}
	}
	return nil, nil
}

func (k *keepUplinkScreen) view(m *Model) string {
	if k.done != "" {
		return k.done + "\n"
	}
	if k.busy {
		return "Putting the old network back…\n"
	}
	return wrap("The server's network changed. Check that you can still reach it, such as by opening the panel from another computer, then press Enter to keep the change.", 76) +
		"\n\n" + m.st.warning(fmt.Sprintf("Without Enter, the old network comes back in %d seconds.", int(k.left.Seconds()))) + "\n"
}

// panelResetScreen gets a panel user a sign-in link to choose a new
// password with.
type panelResetScreen struct {
	form   form
	status string
	busy   bool
	link   string
	qr     string
}

func newPanelResetScreen() *panelResetScreen {
	s := &panelResetScreen{}
	user := text("username", "Panel user", "admin", 64)
	user.set("admin")
	twofa := choice("twofa", "Second steps", []string{"Keep them", "Remove them too"}, []string{"keep", "remove"})
	s.form.fields = []*field{user, twofa}
	return s
}

func (*panelResetScreen) title() string { return "Reset a panel password" }
func (s *panelResetScreen) help() string {
	if s.link != "" {
		return "Esc back to the menu"
	}
	return "↑↓ move · ←→ change · Enter make the link · Esc back"
}

func (s *panelResetScreen) focus() tea.Cmd { return s.form.focusField() }

type panelResetMsg struct {
	resp installer.ConsoleResponse
	err  error
}

func (s *panelResetScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case panelResetMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap(msg.err.Error(), 76))
			return nil, nil
		}
		s.link = msg.resp.Link
		if code, err := installer.QRCode(s.link); err == nil && strings.Count(code, "\n") <= 14 {
			s.qr = code
		}
		s.status = "It works once, until " + msg.resp.ExpiresAt.Local().Format("15:04 on Jan 2") + "."
		return nil, nil
	case tea.KeyMsg:
		if s.busy {
			return nil, nil
		}
		if msg.String() == "esc" {
			return nil, m.goBack()
		}
		if s.link != "" {
			return nil, nil
		}
	}
	cmd, submit := s.form.update(msg)
	if !submit {
		return nil, cmd
	}
	user, remove := s.form.value("username"), s.form.value("twofa") == "remove"
	if user == "" {
		return nil, s.form.fail("username", "Give the panel user's name.")
	}
	s.busy, s.status = true, "Asking the panel…"
	by := m.con.by
	return nil, func() tea.Msg {
		resp, err := m.con.env.ResetPanelPassword(m.ctx, by, user, remove)
		return panelResetMsg{resp, err}
	}
}

func (s *panelResetScreen) view(m *Model) string {
	if s.link != "" {
		out := "Open this link to choose a new password, or scan the code:\n\n  " + m.st.accent(s.link) + "\n\n"
		if s.qr != "" {
			out += s.qr
		}
		return out + s.status + "\n"
	}
	out := wrap("The panel makes a sign-in link with which the user chooses a new password. It also lifts a lockout after wrong passwords, and can remove their second sign-in steps, such as a lost authenticator app.", 76) + "\n\n" + s.form.view(m.st)
	if s.status != "" {
		out += "\n" + s.status + "\n"
	}
	return out
}
