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
		s.menu.items = append(s.menu.items, menuItem{key: string(rune('0' + i)), label: f.Describe()})
	}
	return s
}

func (*rescueScreen) title() string { return "Rescue" }
func (*rescueScreen) help() string  { return "↑↓ choose · Enter mount it · Esc back" }

type mountedMsg struct {
	found installer.Found
	err   error
}

func (s *rescueScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case mountedMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap("It couldn't be mounted: "+msg.err.Error(), 76))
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
		s.status = "Mounting…"
		return nil, func() tea.Msg { return mountedMsg{f, m.env.MountInstalled(m.ctx, f)} }
	}
	return nil, nil
}

func (s *rescueScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap("The rescue mode mounts an installed Racksail server's system so you can open a shell in it, give an admin a new password or repair its network. Its data stays as it is.", 76))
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
		s.menu.items = append(s.menu.items, menuItem{key: "shell", label: "Open a shell in it", note: "exit to come back"})
	}
	s.menu.items = append(s.menu.items,
		menuItem{key: "password", label: "Give an admin a new password"},
		menuItem{key: "network", label: "Repair its network"},
		menuItem{key: "reboot", label: "Unmount it and restart"},
		menuItem{key: "leave", label: "Unmount it and go back"},
	)
	return s
}

func (*rescueMenuScreen) title() string { return "Rescue" }
func (*rescueMenuScreen) help() string  { return "↑↓ choose · Enter go on" }

type shellDoneMsg struct{ err error }
type releasedMsg struct {
	then string
	err  error
}

func (s *rescueMenuScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case shellDoneMsg:
		if msg.err != nil {
			s.status = m.st.warning("The shell ended: " + msg.err.Error())
		} else {
			s.status = ""
		}
		return nil, nil
	case releasedMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap("It couldn't be unmounted: "+msg.err.Error(), 76))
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
	b.WriteString(wrap("Mounted "+s.found.Describe()+" at /target.", 76) + "\n\n")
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

func (*resetScreen) title() string { return "New password" }
func (*resetScreen) help() string  { return "↑↓ move · ←→ change · Enter next · Esc back" }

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
	user := choice("user", "Admin", admins, admins)
	pw := secret("password", "New password")
	pw.note = func() string {
		if pw.input.Value() == "" {
			return ""
		}
		return m.st.meter(installer.Strength(pw.input.Value(), user.value()))
	}
	confirm := secret("confirm", "Again")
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
			s.status = m.st.danger(wrap("The password wasn't changed: "+msg.err.Error(), 76))
			return nil, nil
		}
		cmd := m.goBack()
		if r, ok := m.cur.(*rescueMenuScreen); ok {
			r.status = m.st.success(msg.user + " has a new password, and their login is unlocked.")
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
	if score, problem := installer.Strength(pw, user); score == 0 {
		return nil, f.fail("password", "Choose a stronger password: "+problem+".")
	}
	if pw != again {
		return nil, f.fail("confirm", "The two passwords differ.")
	}
	s.busy = true
	s.status = "Setting the password…"
	return nil, func() tea.Msg { return resetMsg{user, m.env.ResetPassword(m.ctx, user, pw)} }
}

func (s *resetScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap("The admin signs in to the server with this password over SSH and at its console. Their panel password stays as it was: reset it from the server's console menu once it runs.", 76) + "\n\n")
	if s.form.fields == nil && s.status == "" {
		b.WriteString("Looking for the server's admins…\n")
	} else {
		b.WriteString(s.form.view(m.st))
	}
	if s.status != "" {
		b.WriteString("\n" + s.status + "\n")
	}
	return b.String()
}
