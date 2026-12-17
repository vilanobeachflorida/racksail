package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
	// ApplyUplink changes the uplink on probation: the agent puts the old
	// one back at the change's deadline unless KeepUplink is called, so
	// leaving a screen never leaves an unkept change behind.
	ApplyUplink(ctx context.Context, by string, n installer.Network, confirm time.Duration) (agent.UplinkChange, error)
	KeepUplink(ctx context.Context, by, token string) error
	RevertUplink(ctx context.Context, by, token string) error
	PendingUplink(ctx context.Context) (agent.UplinkStatus, error)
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
	// Confirm is how long a network change waits to be kept before the
	// agent puts the old network back; a minute when zero.
	Confirm time.Duration
	// Locale is the installed system's, such as de-DE, which the console
	// speaks; English when empty.
	Locale string
	// Screen is the terminal the console is on, as the installer's.
	Screen *os.File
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
	// uplink is a network change made at the console that waits to be
	// kept, which the status screen points out.
	uplink *agent.UplinkChange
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
	m := &Model{ctx: ctx, opts: Options{Version: opts.Version}, st: styles{pal: opts.Palette.Effective(), depth: opts.Depth}, screen: opts.Screen, blocks: opts.Screen == nil}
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
	uplink *agent.UplinkChange
}

type consoleTickMsg struct{}

func (m *Model) refreshStatus() tea.Cmd {
	return func() tea.Msg {
		s, code := m.con.env.Status(m.ctx)
		msg := consoleStatusMsg{status: s, code: code}
		if st, err := m.con.env.PendingUplink(m.ctx); err == nil {
			msg.uplink = st.Pending
		}
		return msg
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
		m.con.status, m.con.code, m.con.loaded, m.con.uplink = msg.status, msg.code, true, msg.uplink
		return true, nil
	case consoleTickMsg:
		// The kernel and systemd print what goes wrong on this screen, too,
		// over what it shows. Only lines that change are written again, so
		// that would stay there, and the lines it pushed off the top would
		// stay away. Asking for the screen's size has all of it written.
		cmds := []tea.Cmd{m.refreshStatus(), m.consoleTick(), tea.WindowSize()}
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
			// leaves a screen rather than the console. It leaves neither a
			// network change on its way nor the countdown to keep one,
			// which the agent ends at its deadline either way.
			switch cur := m.cur.(type) {
			case *statusScreen, *keepUplinkScreen:
			case *networkScreen:
				if !cur.busy {
					m.signOut()
				}
			default:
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
// phone, the panel's setup code while it has no admin, and the services. On
// a server that waits for its data, the page about that takes the panel's
// place.
type statusScreen struct{}

func (*statusScreen) title(m *Model) string { return "" }
func (*statusScreen) help(m *Model) string {
	return m.t("installer.console.status_help")
}

func (s *statusScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok && (k.String() == "enter" || k.String() == "m") {
		return nil, m.go2(newSignInScreen(m))
	}
	return nil, nil
}

func (s *statusScreen) view(m *Model) string {
	if !m.con.loaded {
		return m.t("installer.console.reading") + "\n"
	}
	st := m.con.status
	// On a screen that can't draw the code or the mark, the text has all of
	// its width.
	var left []string
	leftWidth, scan := 0, false
	if m.blocks && len(st.PanelURLs) > 0 {
		if code, err := installer.QRCode(st.PanelURLs[0]); err == nil {
			left, scan = strings.Split(strings.TrimRight(code, "\n"), "\n"), true
			leftWidth = utf8.RuneCountInString(left[0]) + 3
			for i, l := range left {
				left[i] = m.st.code(l)
			}
		}
	}
	if m.blocks && !scan {
		left = strings.Split(strings.TrimRight(m.st.pal.Mark(theme.MarkSmall, m.st.depth), "\n"), "\n")
		leftWidth = theme.MarkWidth(theme.MarkSmall) + 3
	}
	textWidth := 80 - leftWidth
	// Sentences are broken into lines before they are painted, so a color
	// never runs into the code beside them, whatever the language.
	lines := func(paint func(string) string, text string) []string {
		var out []string
		for _, l := range strings.Split(wrap(text, textWidth), "\n") {
			out = append(out, paint(l))
		}
		return out
	}
	plain := func(s string) string { return s }
	var right []string
	w := m.words()
	services := st.Services
	open, code := m.t("installer.console.open"), m.t("installer.console.setup_code")
	if st.Waiting != nil {
		// What is missing takes the services' room; one that should run
		// and doesn't is still named below.
		right = append(lines(m.st.warning, st.Waiting.Text(w)), "")
		services = nil
		open, code = m.t("installer.console.open_waiting"), m.t("installer.console.waiting_code")
	}
	if len(st.PanelURLs) > 0 {
		right = append(right, lines(m.st.bold, open)...)
		right = append(right, m.st.accent(st.PanelURLs[0]))
		for _, u := range st.PanelURLs[1:min(len(st.PanelURLs), 3)] {
			right = append(right, m.st.dim(u))
		}
		if scan {
			right = append(right, "")
			right = append(right, lines(plain, m.t("installer.console.scan"))...)
		}
	} else {
		right = append(right, lines(m.st.warning, m.t("installer.console.no_address"))...)
	}
	if m.con.code != "" {
		right = append(right, "")
		right = append(right, lines(plain, code)...)
		right = append(right, "", "    "+m.st.bold(m.con.code))
	}
	if len(services) > 0 {
		right = append(right, "")
	}
	nameWidth := 6
	for _, svc := range services {
		nameWidth = max(nameWidth, utf8.RuneCountInString(svc.Title(w)))
	}
	for _, svc := range services {
		state := m.st.success(m.t("installer.status.running"))
		switch {
		case svc.State == "listening":
			state = m.st.success(m.t("installer.console.ready"))
		case !svc.Running():
			state = m.st.danger(m.t("installer.status.stopped", "state", svc.State))
		}
		name := svc.Title(w)
		right = append(right, name+strings.Repeat(" ", nameWidth-utf8.RuneCountInString(name))+" "+state)
	}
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
			// The mark's lines end where its shapes do, so the text beside
			// them starts in one column only once they are filled out.
			l = left[i] + strings.Repeat(" ", max(0, leftWidth-visibleLen(left[i])))
		}
		r := ""
		if i < len(wrapped) {
			r = wrapped[i]
		}
		b.WriteString(l + r + "\n")
	}
	if u := m.con.uplink; u != nil {
		b.WriteString("\n" + m.st.warning(wrap("! "+uplinkWaiting(w, u), 78)) + "\n")
	}
	if att := st.Attention(w); len(att) > 0 {
		b.WriteString("\n")
		for _, a := range att[:min(len(att), 3)] {
			b.WriteString(m.st.warning(wrap("! "+a, 78)) + "\n")
		}
	}
	return b.String()
}

// uplinkWaiting says what becomes of a network change nobody kept yet.
func uplinkWaiting(w installer.Words, u *agent.UplinkChange) string {
	at := u.Deadline.Local().Format("15:04:05")
	if u.By != "" {
		return w.T("installer.console.uplink_waiting_by", "login", u.By, "time", at)
	}
	return w.T("installer.console.uplink_waiting", "time", at)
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

func newSignInScreen(m *Model) *signInScreen {
	s := &signInScreen{}
	s.form.fields = []*field{text("login", m.t("installer.console.login"), m.t("installer.console.login_placeholder"), 32), secret("password", m.t("installer.console.password"))}
	return s
}

func (*signInScreen) title(m *Model) string { return m.t("installer.console.sign_in") }
func (*signInScreen) help(m *Model) string  { return m.t("installer.console.sign_in_help") }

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
			s.status = m.st.danger(wrap(consoleError(m, msg.err), 76))
			return nil, s.form.fail("password", "")
		}
		m.con.by = msg.login
		m.back = []screen{&statusScreen{}}
		m.cur = newConsoleMenu(m)
		// A network change waiting to be kept comes first, so an admin
		// who signs in after leaving its countdown can still keep it.
		if u := m.con.uplink; u != nil {
			m.back = append(m.back, m.cur)
			m.cur = newKeepUplinkScreen(*u)
			return nil, tea.Batch(keepTick(), m.pollUplink())
		}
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
	s.busy, s.status = true, m.t("installer.console.checking")
	return nil, func() tea.Msg { return signedInMsg{login, m.con.env.SignIn(m.ctx, login, pw)} }
}

func (s *signInScreen) view(m *Model) string {
	out := wrap(m.t("installer.console.sign_in_intro"), 76) + "\n\n" + s.form.view(m.st)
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
		{key: "network", label: m.t("installer.console.menu_network"), note: m.t("installer.console.menu_network_note")},
		{key: "reset", label: m.t("installer.console.menu_reset"), note: m.t("installer.console.menu_reset_note")},
		{key: "shell", label: m.t("installer.console.menu_shell"), note: m.t("installer.console.menu_shell_note")},
	}
	if m.con.env.SafeModeOn() {
		s.menu.items = append(s.menu.items, menuItem{key: "safe-on", label: m.t("installer.console.menu_safe"), note: m.t("installer.console.menu_safe_on_note")})
	} else {
		s.menu.items = append(s.menu.items, menuItem{key: "safe", label: m.t("installer.console.menu_safe"), note: m.t("installer.console.menu_safe_note")})
	}
	s.menu.items = append(s.menu.items,
		menuItem{key: "reboot", label: m.t("installer.console.menu_restart")},
		menuItem{key: "poweroff", label: m.t("installer.console.menu_shutdown")},
		menuItem{key: "leave", label: m.t("installer.console.menu_sign_out")},
	)
	return s
}

func (*consoleMenuScreen) title(m *Model) string { return m.t("installer.console.menu") }
func (*consoleMenuScreen) help(m *Model) string  { return m.t("installer.console.menu_help") }

type consoleShellMsg struct{ err error }

func (s *consoleMenuScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case consoleShellMsg:
		if msg.err != nil {
			s.status = m.st.warning(m.t("installer.console.shell_ended", "error", msg.err.Error()))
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
		return nil, m.go2(newPanelResetScreen(m))
	case "shell":
		return nil, tea.ExecProcess(m.con.env.Shell(m.ctx, by), func(err error) tea.Msg { return consoleShellMsg{err} })
	case "safe":
		return nil, m.go2(&confirmScreen{
			heading: m.t("installer.console.menu_safe"),
			text:    m.t("installer.console.safe_text"),
			button:  m.t("installer.console.safe_button"),
			run:     func() error { return m.con.env.SafeMode(m.ctx, by) },
			done:    m.t("installer.console.safe_done"),
		})
	case "safe-on":
		s.status = m.t("installer.console.safe_already")
	case "reboot", "poweroff":
		action := s.menu.items[s.menu.cursor].key
		c := &confirmScreen{
			heading: m.t("installer.console.menu_restart"),
			text:    m.t("installer.console.restart_text"),
			button:  m.t("installer.console.restart_button"),
			run:     func() error { return m.con.env.Power(m.ctx, by, action) },
			done:    m.t("installer.console.restart_done"),
		}
		if action == "poweroff" {
			c.heading, c.text = m.t("installer.console.menu_shutdown"), m.t("installer.console.shutdown_text")
			c.button, c.done = m.t("installer.console.shutdown_button"), m.t("installer.console.shutdown_done")
		}
		return nil, m.go2(c)
	case "leave":
		m.signOut()
	}
	return nil, nil
}

func (s *consoleMenuScreen) view(m *Model) string {
	out := m.t("installer.console.signed_in", "login", m.st.bold(m.con.by)) + "\n\n" + s.menu.view(m.st)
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

func (c *confirmScreen) title(m *Model) string { return c.heading }
func (c *confirmScreen) help(m *Model) string {
	if c.result != "" {
		return m.t("installer.console.back_to_menu")
	}
	return c.button + " · " + m.t("installer.console.dont")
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
		out += "\n" + m.t("installer.console.working") + "\n"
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
// reached after a network change. The agent holds the change's deadline and
// puts the old network back by itself when it passes, so the screen only
// counts down, keeps the change or undoes it at once, and shows how it
// ended.
type keepUplinkScreen struct {
	change agent.UplinkChange
	done   string
	busy   bool
}

func newKeepUplinkScreen(c agent.UplinkChange) *keepUplinkScreen {
	return &keepUplinkScreen{change: c}
}

type keepTickMsg struct{}

// uplinkStatusMsg is what the agent says of the change waiting.
type uplinkStatusMsg struct {
	status agent.UplinkStatus
	err    error
}

// uplinkEndedMsg is the answer to keeping the change or putting the old
// network back.
type uplinkEndedMsg struct {
	kept bool
	err  error
}

func (k *keepUplinkScreen) title(m *Model) string { return m.t("installer.console.keep_title") }
func (k *keepUplinkScreen) help(m *Model) string {
	if k.done != "" {
		return m.t("installer.console.back_to_menu")
	}
	return m.t("installer.console.keep_help")
}

func keepTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return keepTickMsg{} })
}

func (m *Model) pollUplink() tea.Cmd {
	return func() tea.Msg {
		st, err := m.con.env.PendingUplink(m.ctx)
		return uplinkStatusMsg{st, err}
	}
}

// left is how long until the agent puts the old network back.
func (k *keepUplinkScreen) left() time.Duration {
	return time.Until(k.change.Deadline).Round(time.Second)
}

func (k *keepUplinkScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case keepTickMsg:
		if k.done != "" {
			return nil, nil
		}
		return nil, tea.Batch(keepTick(), m.pollUplink())
	case uplinkStatusMsg:
		if k.done != "" || k.busy || msg.err != nil {
			return nil, nil
		}
		if p := msg.status.Pending; p != nil && p.Token == k.change.Token {
			return nil, nil
		}
		// The change ended without this screen: its time ran out, so the
		// agent put the old network back.
		if l := msg.status.Last; l != nil && l.Token == k.change.Token && l.Outcome == "confirmed" {
			k.done = m.st.success(m.t("installer.console.kept"))
		} else {
			k.done = m.t("installer.console.timed_out")
		}
		return nil, nil
	case uplinkEndedMsg:
		k.busy = false
		switch {
		case msg.err != nil && msg.kept:
			k.done = m.st.danger(wrap(m.t("installer.console.keep_failed", "error", msg.err.Error()), 76))
		case msg.err != nil:
			k.done = m.st.danger(wrap(m.t("installer.console.revert_failed", "error", msg.err.Error()), 76))
		case msg.kept:
			k.done = m.st.success(m.t("installer.console.kept"))
		default:
			k.done = m.t("installer.console.reverted")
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
				m.con.uplink = nil
			}
			return nil, nil
		}
		by, token := m.con.by, k.change.Token
		switch msg.String() {
		case "enter":
			k.busy = true
			return nil, func() tea.Msg { return uplinkEndedMsg{true, m.con.env.KeepUplink(m.ctx, by, token)} }
		case "esc":
			k.busy = true
			return nil, func() tea.Msg { return uplinkEndedMsg{false, m.con.env.RevertUplink(m.ctx, by, token)} }
		}
	}
	return nil, nil
}

func (k *keepUplinkScreen) view(m *Model) string {
	if k.done != "" {
		return wrap(k.done, 76) + "\n"
	}
	if k.busy {
		return m.t("installer.console.asking_agent") + "\n"
	}
	out := wrap(m.t("installer.console.keep_intro"), 76) + "\n"
	if k.change.Summary != "" {
		out += "\n" + m.st.dim(wrap(m.t("installer.console.change", "summary", k.change.Summary), 76)) + "\n"
	}
	left := k.left()
	if left <= 0 {
		return out + "\n" + m.st.warning(m.t("installer.console.time_ran_out")) + "\n"
	}
	return out + "\n" + m.st.warning(m.t("installer.console.countdown", "seconds", int(left.Seconds()))) + "\n"
}

// panelResetScreen gets a panel user a sign-in link to choose a new
// password with.
type panelResetScreen struct {
	form   form
	status string
	busy   bool
	link   string
}

func newPanelResetScreen(m *Model) *panelResetScreen {
	s := &panelResetScreen{}
	user := text("username", m.t("installer.console.panel_user"), "admin", 64)
	user.set("admin")
	twofa := choice("twofa", m.t("installer.console.second_steps"), []string{m.t("installer.console.keep_them"), m.t("installer.console.remove_them")}, []string{"keep", "remove"})
	s.form.fields = []*field{user, twofa}
	return s
}

func (*panelResetScreen) title(m *Model) string { return m.t("installer.console.menu_reset") }
func (s *panelResetScreen) help(m *Model) string {
	if s.link != "" {
		return m.t("installer.console.back_to_menu")
	}
	return m.t("installer.console.reset_help")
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
			s.status = m.st.danger(wrap(consoleError(m, msg.err), 76))
			return nil, nil
		}
		s.link = msg.resp.Link
		s.status = m.t("installer.console.link_expires", "expires", msg.resp.ExpiresAt.Local())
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
		return nil, s.form.fail("username", m.t("installer.console.reset_no_user"))
	}
	s.busy, s.status = true, m.t("installer.console.asking_panel")
	by := m.con.by
	return nil, func() tea.Msg {
		resp, err := m.con.env.ResetPanelPassword(m.ctx, by, user, remove)
		return panelResetMsg{resp, err}
	}
}

func (s *panelResetScreen) view(m *Model) string {
	if s.link != "" {
		// A long link takes a second line rather than losing its end.
		var link string
		for rest := s.link; rest != ""; {
			n := min(len(rest), 76)
			link += "  " + m.st.accent(rest[:n]) + "\n"
			rest = rest[n:]
		}
		text := m.t("installer.console.reset_link") + "\n\n" + link + "\n" + s.status + "\n"
		if !m.blocks {
			return text
		}
		code, err := installer.QRCode(s.link)
		// The header takes two lines, and the keys and the space above them
		// two more.
		if err != nil || strings.Count(text, "\n")+strings.Count(code, "\n")+5 > m.height {
			return text
		}
		out := m.t("installer.console.reset_link_scan") + "\n\n" + link + "\n"
		for l := range strings.Lines(code) {
			out += m.st.code(strings.TrimSuffix(l, "\n")) + "\n"
		}
		return out + "\n" + s.status + "\n"
	}
	out := wrap(m.t("installer.console.reset_intro"), 76) + "\n\n" + s.form.view(m.st)
	if s.status != "" {
		out += "\n" + s.status + "\n"
	}
	return out
}

// consoleError says what went wrong in the console's language, for the
// errors the console's menu knows; others are in the words of what failed.
func consoleError(m *Model, err error) string {
	var locked *installer.LockedOutError
	switch {
	case errors.Is(err, installer.ErrSignIn):
		return m.t("installer.console.sign_in_refused")
	case errors.As(err, &locked):
		return m.t("installer.console.locked_out", "wait", humanDuration(m.words(), locked.Wait))
	case errors.Is(err, installer.ErrUplinkUnchanged):
		return m.t("installer.console.uplink_unchanged")
	case errors.Is(err, installer.ErrPanelSilent):
		return m.t("installer.console.panel_silent")
	}
	return err.Error()
}

// humanDuration says how long a wait is in words, such as "a minute" or
// "90 seconds".
func humanDuration(w installer.Words, d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return w.T("installer.console.minutes", "count", int(d/time.Minute))
	}
	return w.T("installer.console.seconds", "count", int(d.Round(time.Second)/time.Second))
}
