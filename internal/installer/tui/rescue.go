package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// rescueScreen chooses the installed server to rescue and mounts it.
type rescueScreen struct {
	found  []installer.Found
	menu   menu
	status string
	busy   bool
}

func newRescueScreen(m *Model) *rescueScreen {
	s := &rescueScreen{found: m.machine.Rescuable()}
	for i, f := range s.found {
		s.menu.items = append(s.menu.items, menuItem{key: string(rune('0' + i)), label: f.DescribeIn(m.w)})
	}
	return s
}

func (*rescueScreen) title(m *Model) string { return m.say("installer.rescue.title") }
func (*rescueScreen) help(m *Model) string  { return m.say("installer.rescue.help") }

type mountedMsg struct {
	found installer.Found
	err   error
}

func (s *rescueScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case mountedMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap(m.say("installer.rescue.not_mounted", "error", msg.err.Error()), 76))
			return nil, nil
		}
		s.status = ""
		return nil, m.go2(newRescueMenu(m, msg.found))
	case tea.KeyMsg:
		if s.busy {
			return nil, nil
		}
		if msg.String() == "esc" {
			return nil, m.goBack()
		}
	}
	if key := s.menu.update(msg); key != "" {
		f := s.found[int(key[0]-'0')]
		s.busy = true
		s.status = m.say("installer.rescue.mounting")
		return nil, func() tea.Msg { return mountedMsg{f, m.env.MountInstalled(m.ctx, f)} }
	}
	return nil, nil
}

func (s *rescueScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap(m.say("installer.rescue.lead"), 76))
	b.WriteString("\n\n" + s.menu.view(m.st))
	if s.status != "" {
		b.WriteString("\n" + s.status + "\n")
	}
	return b.String()
}

// rescueMenuScreen is what the rescue mode can do with a mounted system.
type rescueMenuScreen struct {
	found  installer.Found
	menu   menu
	status string
	busy   bool
}

func newRescueMenu(m *Model, f installer.Found) *rescueMenuScreen {
	s := &rescueMenuScreen{found: f}
	if m.opts.Shell != nil {
		s.menu.items = append(s.menu.items, menuItem{key: "shell", label: m.say("installer.rescue.shell"), note: m.say("installer.rescue.shell.note")})
	}
	s.menu.items = append(s.menu.items,
		menuItem{key: "password", label: m.say("installer.rescue.password")},
		menuItem{key: "network", label: m.say("installer.rescue.network")},
		menuItem{key: "reboot", label: m.say("installer.rescue.reboot")},
		menuItem{key: "leave", label: m.say("installer.rescue.leave")},
	)
	return s
}

func (*rescueMenuScreen) title(m *Model) string { return m.say("installer.rescue.title") }
func (*rescueMenuScreen) help(m *Model) string  { return m.say("installer.rescue.menu.help") }

type shellDoneMsg struct{ err error }
type releasedMsg struct {
	then string
	err  error
}

func (s *rescueMenuScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case shellDoneMsg:
		if msg.err != nil {
			s.status = m.st.warning(m.say("installer.shell.ended", "error", msg.err.Error()))
		} else {
			s.status = ""
		}
		return nil, nil
	case releasedMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap(m.say("installer.rescue.not_unmounted", "error", msg.err.Error()), 76))
			return nil, nil
		}
		if msg.then == "reboot" {
			return nil, power(m, "reboot")
		}
		m.home()
		return nil, m.survey()
	case poweredMsg:
		if msg.err != nil {
			s.status = m.st.danger(msg.err.Error())
			return nil, nil
		}
		m.outcome = Powered
		return nil, tea.Quit
	case tea.KeyMsg:
		if s.busy {
			return nil, nil
		}
	}
	switch s.menu.update(msg) {
	case "shell":
		return nil, tea.ExecProcess(m.opts.Shell(), func(err error) tea.Msg { return shellDoneMsg{err} })
	case "password":
		return nil, m.go2(newResetScreen(m))
	case "network":
		return nil, m.go2(newNetworkScreen(m, true))
	case "reboot", "leave":
		then := s.menu.items[s.menu.cursor].key
		s.busy = true
		return nil, func() tea.Msg { return releasedMsg{then, m.env.Release(m.ctx)} }
	}
	return nil, nil
}

func (s *rescueMenuScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap(m.say("installer.rescue.mounted", "what", s.found.DescribeIn(m.w)), 76) + "\n\n")
	b.WriteString(s.menu.view(m.st))
	if s.status != "" {
		b.WriteString("\n" + s.status + "\n")
	}
	return b.String()
}

// resetScreen gives an admin of the mounted system a new password.
type resetScreen struct {
	form   form
	admins []string
	status string
	busy   bool
	load   tea.Cmd
}

func newResetScreen(m *Model) *resetScreen {
	return &resetScreen{load: func() tea.Msg {
		admins, err := m.env.Admins(m.ctx)
		return adminsMsg{admins, err}
	}}
}

func (*resetScreen) title(m *Model) string { return m.say("installer.reset.title") }
func (*resetScreen) help(m *Model) string  { return m.say("installer.help.form") }

type adminsMsg struct {
	admins []string
	err    error
}

type resetMsg struct {
	user string
	err  error
}

func (s *resetScreen) focus() tea.Cmd {
	if s.form.fields != nil {
		return s.form.focusField()
	}
	return s.load
}

func (s *resetScreen) build(m *Model, admins []string) tea.Cmd {
	s.admins = admins
	user := choice("user", m.say("installer.reset.admin"), admins, admins)
	pw := secret("password", m.say("installer.reset.password"))
	pw.note = func() string {
		if pw.input.Value() == "" {
			return ""
		}
		score, problem := installer.StrengthIn(m.w, pw.input.Value(), user.value())
		return m.st.meter(m.w, score, problem)
	}
	confirm := secret("confirm", m.say("installer.reset.confirm"))
	s.form = form{fields: []*field{user, pw, confirm}}
	return s.form.move(1)
}

func (s *resetScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case adminsMsg:
		if msg.err != nil {
			s.status = m.st.danger(wrap(msg.err.Error(), 76))
			return nil, nil
		}
		return nil, s.build(m, msg.admins)
	case resetMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap(m.say("installer.reset.failed", "error", msg.err.Error()), 76))
			return nil, nil
		}
		cmd := m.goBack()
		if r, ok := m.cur.(*rescueMenuScreen); ok {
			r.status = m.st.success(m.say("installer.reset.done", "login", msg.user))
		}
		return nil, cmd
	case tea.KeyMsg:
		if s.busy {
			return nil, nil
		}
		if msg.String() == "esc" {
			return nil, m.goBack()
		}
	}
	if s.form.fields == nil {
		return nil, nil
	}
	cmd, submit := s.form.update(msg)
	if !submit {
		return nil, cmd
	}
	f := &s.form
	f.clearErrors()
	user, pw, again := f.value("user"), f.get("password").input.Value(), f.get("confirm").input.Value()
	if score, problem := installer.StrengthIn(m.w, pw, user); score == 0 {
		return nil, f.fail("password", m.say("installer.form.password_weak", "problem", problem))
	}
	if pw != again {
		return nil, f.fail("confirm", m.say("installer.form.passwords_differ"))
	}
	s.busy = true
	s.status = m.say("installer.reset.setting")
	return nil, func() tea.Msg { return resetMsg{user, m.env.ResetPassword(m.ctx, user, pw)} }
}

func (s *resetScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap(m.say("installer.reset.lead"), 76) + "\n\n")
	if s.form.fields == nil && s.status == "" {
		b.WriteString(m.say("installer.reset.looking") + "\n")
	} else {
		b.WriteString(s.form.view(m.st))
	}
	if s.status != "" {
		b.WriteString("\n" + s.status + "\n")
	}
	return b.String()
}
