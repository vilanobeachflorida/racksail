// Package tui is Racksail's terminal installer: the screens the installer
// image shows on its console, from the welcome screen through the network,
// the disks, the admin's account and a review of what installing erases to
// the install's progress, and the rescue and restore modes beside them. It
// drives an installer.Session, the same engine unattended installs and the
// browser mode use, and is drawn in the theme's console palette within the
// 80 by 25 characters of a Linux console.
package tui

import (
	"context"
	"os"
	"os/exec"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// Env is what the installer's screens work through; *installer.Session is
// one.
type Env interface {
	Survey(ctx context.Context) (installer.Machine, error)
	Install(ctx context.Context, a *installer.Answers, progress func(i, total int, title string)) error
	ExportLog(ctx context.Context) (string, error)
	Power(ctx context.Context, action string) error
	GitHubKeys(ctx context.Context, user string) ([]string, error)
	SetKeyboard(ctx context.Context, layout string) error
	MountInstalled(ctx context.Context, f installer.Found) error
	Admins(ctx context.Context) ([]string, error)
	ResetPassword(ctx context.Context, username, password string) error
	RepairNetwork(ctx context.Context, n installer.Network) error
	Release(ctx context.Context) error
}

// Browser starts the browser mode and says how to reach it, or is nil
// where the installer doesn't offer it. locale is the installer's
// language, which what the console says of the browser speaks, and which
// the page offers the installed system first.
type Browser func(ctx context.Context, locale string) (BrowserMode, error)

// BrowserMode is a running browser mode as the console shows it.
type BrowserMode struct {
	URLs        []string
	Code        string
	Fingerprint string
	// Updates says what the browser is doing, and closes when the browser
	// mode stops.
	Updates <-chan string
	Stop    func()
}

// Options shape the installer.
type Options struct {
	Version string
	Palette theme.Console
	Depth   theme.ColorDepth
	// Shell opens a shell in the system the rescue mode mounted, or is nil
	// where there is none.
	Shell func() *exec.Cmd
	// Browser starts the browser mode, or is nil.
	Browser Browser
	// Screen is the terminal the screens are on. The font of a Linux
	// console gets the characters they draw with that it lacks.
	Screen *os.File
}

// Outcome is how the installer ended.
type Outcome int

// Outcomes.
const (
	// Quit is leaving without installing.
	Quit Outcome = iota
	// Installed is a finished install, after which the machine restarts or
	// shuts down.
	Installed
	// Powered is a restart or shutdown asked for from a menu.
	Powered
)

// screen is one of the installer's screens.
type screen interface {
	title(m *Model) string
	update(m *Model, msg tea.Msg) (screen, tea.Cmd)
	view(m *Model) string
	// help is the keys line at the foot of the screen.
	help(m *Model) string
}

// Model is the installer's state.
type Model struct {
	ctx     context.Context
	env     Env
	opts    Options
	st      styles
	width   int
	height  int
	machine installer.Machine
	answers installer.Answers
	cur     screen
	back    []screen
	outcome Outcome
	// status is a line the welcome screen shows, such as a mistake.
	status string
	// con is the console's state when the model is the server's console
	// rather than the installer.
	con *consoleState
	// screen is the terminal whose font is looked after, and blocks whether
	// it draws half blocks.
	screen *os.File
	blocks bool
}

// New returns the installer's model. The machine is surveyed before the
// first screen shows.
func New(ctx context.Context, env Env, opts Options) *Model {
	m := &Model{ctx: ctx, env: env, opts: opts, st: styles{pal: opts.Palette.Effective(), depth: opts.Depth}, screen: opts.Screen, blocks: opts.Screen == nil}
	m.answers = installer.Answers{Format: 1, Mode: installer.ModeInstall, Keyboard: "us", Locale: "en-US"}
	m.answers.Network.Mode = "dhcp"
	m.answers.Account.Username = "admin"
	m.cur = &surveyScreen{}
	return m
}

// words are the screens' words: in the language the answers give the
// installed system, which the language screen chooses, or on the server's
// console in the installed system's.
func (m *Model) words() installer.Words {
	if m.con != nil {
		return installer.WordsFor(m.con.opts.Locale)
	}
	return installer.WordsFor(m.answers.Locale)
}

// t is a message of the installer's catalog in the screens' language.
func (m *Model) t(key string, pairs ...any) string { return m.words().T(key, pairs...) }

// Outcome is how the installer ended.
func (m *Model) Outcome() Outcome { return m.outcome }

// Answers are the answers the installer gathered.
func (m *Model) Answers() installer.Answers { return m.answers }

// Run shows the installer on the terminal until it ends.
func Run(ctx context.Context, env Env, opts Options, teaOpts ...tea.ProgramOption) (Outcome, error) {
	final, err := run(ctx, New(ctx, env, opts), teaOpts...)
	if err != nil {
		return Quit, err
	}
	return final.(*Model).outcome, nil
}

// run shows a model on the terminal until it ends, or ctx does, which
// gives ctx's error. The end of ctx quits the program as leaving it would:
// one that is killed closes its input while it may still be reading it.
func run(ctx context.Context, m tea.Model, teaOpts ...tea.ProgramOption) (tea.Model, error) {
	p := tea.NewProgram(m, append([]tea.ProgramOption{tea.WithAltScreen()}, teaOpts...)...)
	stop := context.AfterFunc(ctx, p.Quit)
	defer stop()
	final, err := p.Run()
	if err == nil {
		err = ctx.Err()
	}
	return final, err
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	if m.con != nil {
		return tea.Batch(m.watchFont(0), m.refreshStatus(), m.consoleTick())
	}
	return tea.Batch(m.watchFont(0), m.survey())
}

type surveyedMsg struct {
	machine installer.Machine
	err     error
}

func (m *Model) survey() tea.Cmd {
	return func() tea.Msg {
		machine, err := m.env.Survey(m.ctx)
		return surveyedMsg{machine, err}
	}
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case fontMsg:
		return m, m.fontUpdate(msg)
	}
	if m.con != nil {
		if handled, cmd := m.consoleUpdate(msg); handled {
			return m, cmd
		}
		next, cmd := m.cur.update(m, msg)
		if next != nil && next != m.cur {
			m.cur = next
		}
		return m, cmd
	}
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			if _, busy := m.cur.(*progressScreen); !busy {
				return m, tea.Quit
			}
		}
	case surveyedMsg:
		if msg.err != nil {
			m.cur = &failedSurveyScreen{err: msg.err}
			return m, nil
		}
		m.machine = msg.machine
		if _, ok := m.cur.(*surveyScreen); ok {
			m.cur = newWelcome(m)
		}
		return m, nil
	}
	next, cmd := m.cur.update(m, msg)
	if next != nil && next != m.cur {
		m.cur = next
	}
	return m, cmd
}

// go2 moves to another screen, which Esc leaves for this one.
func (m *Model) go2(next screen) tea.Cmd {
	m.back = append(m.back, m.cur)
	m.cur = next
	if f, ok := next.(interface{ focus() tea.Cmd }); ok {
		return f.focus()
	}
	return nil
}

// goBack returns to the screen before.
func (m *Model) goBack() tea.Cmd {
	if len(m.back) == 0 {
		return nil
	}
	m.cur = m.back[len(m.back)-1]
	m.back = m.back[:len(m.back)-1]
	if f, ok := m.cur.(interface{ focus() tea.Cmd }); ok {
		return f.focus()
	}
	return nil
}

// home returns to the welcome screen, forgetting the way there.
func (m *Model) home() {
	m.back = nil
	m.cur = newWelcome(m)
}

// View implements tea.Model.
func (m *Model) View() string {
	width := m.width
	if width <= 0 || width > 80 {
		width = 80
	}
	var b strings.Builder
	if m.con != nil {
		title := m.cur.title(m)
		if title == "" {
			title = m.con.status.Hostname
		}
		b.WriteString(m.st.header(m.t("installer.header.console"), title, m.opts.Version, width))
	} else {
		b.WriteString(m.st.header(m.t("installer.header.installer"), m.cur.title(m), m.opts.Version, width))
	}
	b.WriteString("\n\n")
	body := m.cur.view(m)
	b.WriteString(body)
	lines := 2 + strings.Count(body, "\n")
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
		lines++
	}
	if m.height > 0 {
		for ; lines < m.height-1; lines++ {
			b.WriteString("\n")
		}
	}
	b.WriteString(m.st.dim(m.cur.help(m)))
	if m.con != nil {
		return b.String()
	}
	// The installer's screens are on the palette's background, navy by
	// default, across the whole screen.
	full := m.width
	if full <= 0 {
		full = width
	}
	return m.st.canvas(b.String(), full)
}

// surveyScreen waits for the survey of the machine.
type surveyScreen struct{}

func (*surveyScreen) title(m *Model) string                    { return m.t("installer.survey.title") }
func (*surveyScreen) update(*Model, tea.Msg) (screen, tea.Cmd) { return nil, nil }
func (*surveyScreen) view(m *Model) string {
	return m.t("installer.survey.looking")
}
func (*surveyScreen) help(*Model) string            { return "" }
func (s *failedSurveyScreen) title(m *Model) string { return m.t("installer.survey.failed_title") }
func (s *failedSurveyScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		switch k.String() {
		case "enter", "r":
			m.cur = &surveyScreen{}
			return m.cur, m.survey()
		case "q", "esc":
			return nil, tea.Quit
		}
	}
	return nil, nil
}

func (s *failedSurveyScreen) view(m *Model) string {
	return m.st.danger(m.t("installer.survey.failed")) + "\n\n" + wrap(s.err.Error(), 76) + "\n"
}
func (s *failedSurveyScreen) help(m *Model) string { return m.t("installer.survey.failed_help") }

type failedSurveyScreen struct{ err error }
