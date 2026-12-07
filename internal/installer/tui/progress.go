package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// progressScreen runs the install and shows how far it got. When a step
// fails it says what that means and waits: the person at the console can
// try again, export the log to a USB stick, or go back and change the
// answers.
type progressScreen struct {
	events  chan tea.Msg
	running bool
	step    int
	total   int
	current string
	done    []string
	err     error
	// exported says where the log of this failure went, so it is written
	// once rather than at every key press.
	exported  string
	exporting bool
}

type stepMsg struct {
	i, total int
	title    string
}

type installedMsg struct{ err error }

type exportedMsg struct {
	dev string
	err error
}

func (*progressScreen) title(m *Model) string { return m.say("installer.progress.title") }
func (p *progressScreen) help(m *Model) string {
	switch {
	case p.running:
		return m.say("installer.progress.help.running")
	case p.err != nil:
		return m.say("installer.progress.help.failed")
	}
	return ""
}

// focus starts the install when the screen first shows.
func (p *progressScreen) focus() tea.Cmd {
	if p.events != nil {
		return nil
	}
	return func() tea.Msg { return startMsg{} }
}

func (p *progressScreen) start(m *Model) tea.Cmd {
	p.events = make(chan tea.Msg, 64)
	p.running, p.err, p.exported, p.step, p.total, p.current, p.done = true, nil, "", 0, 0, "", nil
	a := m.answers
	events := p.events
	go func() {
		err := m.env.Install(m.ctx, &a, func(i, total int, title string) { events <- stepMsg{i, total, title} })
		events <- installedMsg{err}
	}()
	return p.wait()
}

func (p *progressScreen) wait() tea.Cmd {
	ch := p.events
	return func() tea.Msg { return <-ch }
}

func (p *progressScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case startMsg:
		return nil, p.start(m)
	case stepMsg:
		if p.current != "" {
			p.done = append(p.done, p.current)
		}
		p.step, p.total, p.current = msg.i, msg.total, msg.title
		return nil, p.wait()
	case installedMsg:
		p.running = false
		if msg.err != nil {
			p.err = msg.err
			return nil, nil
		}
		m.back = nil
		m.cur = &doneScreen{}
		return nil, nil
	case exportedMsg:
		p.exporting = false
		if msg.err != nil {
			p.exported = m.say("installer.progress.export_failed", "error", msg.err.Error())
		} else {
			p.exported = m.say("installer.progress.exported", "device", msg.dev, "file", installer.LogFile)
		}
		return nil, nil
	case tea.KeyMsg:
		if p.running || p.err == nil {
			return nil, nil
		}
		switch msg.String() {
		case "r", "enter":
			// The disks may have changed, so they are looked at again
			// before the plan is made afresh.
			return nil, tea.Batch(m.survey(), p.start(m))
		case "e":
			if p.exported != "" || p.exporting {
				return nil, nil
			}
			p.exporting = true
			return nil, func() tea.Msg {
				dev, err := m.env.ExportLog(m.ctx)
				return exportedMsg{dev, err}
			}
		case "esc":
			return nil, tea.Batch(m.survey(), m.goBack())
		case "ctrl+c", "q":
			return nil, tea.Quit
		}
	}
	return nil, nil
}

func (p *progressScreen) view(m *Model) string {
	var b strings.Builder
	name := m.answers.Hostname
	if name == "" {
		name = "racksail"
	}
	b.WriteString(m.say("installer.progress.lead", "disks", installer.AndList(m.w, m.answers.Disks.Devices), "name", name) + "\n\n")
	shown := p.step
	if !p.running && p.err == nil && p.total > 0 {
		shown = p.total
	}
	b.WriteString("  " + m.st.bar(shown, p.total, 50) + "\n\n")
	// The last few steps, so the list fits the screen however long the
	// plan is.
	from := max(0, len(p.done)-8)
	for _, d := range p.done[from:] {
		b.WriteString(m.st.success("  ✓ ") + installer.StepTitle(m.w, d) + "\n")
	}
	if p.current != "" {
		switch {
		case p.err != nil:
			b.WriteString(m.st.danger("  ✗ ") + installer.StepTitle(m.w, p.current) + "\n")
		default:
			b.WriteString(m.st.accent("  › ") + installer.StepTitle(m.w, p.current) + "\n")
		}
	}
	if p.err != nil {
		b.WriteString("\n" + m.st.danger(wrap(installer.ExplainIn(m.w, p.err), 76)) + "\n\n")
		b.WriteString(m.st.dim(wrap(p.err.Error(), 76)) + "\n")
		if p.exporting {
			b.WriteString("\n" + m.say("installer.progress.exporting") + "\n")
		}
		if p.exported != "" {
			b.WriteString("\n" + wrap(p.exported, 76) + "\n")
		}
	}
	return b.String()
}

// startMsg starts the install once the progress screen shows.
type startMsg struct{}

// doneScreen says the install is done and restarts the machine.
type doneScreen struct {
	err  string
	busy bool
}

func (*doneScreen) title(m *Model) string { return m.say("installer.done.title") }
func (*doneScreen) help(m *Model) string  { return m.say("installer.done.help") }

func (d *doneScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case poweredMsg:
		d.busy = false
		if msg.err != nil {
			d.err = msg.err.Error()
			return nil, nil
		}
		m.outcome = Installed
		return nil, tea.Quit
	case tea.KeyMsg:
		if d.busy {
			return nil, nil
		}
		switch msg.String() {
		case "enter":
			d.busy = true
			return nil, power(m, "reboot")
		case "s":
			d.busy = true
			return nil, power(m, "poweroff")
		}
	}
	return nil, nil
}

func (d *doneScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(m.st.success(m.st.bold(m.say("installer.done.heading"))) + "\n\n")
	b.WriteString(wrap(m.say("installer.done.lead"), 76) + "\n")
	if m.answers.Mode == installer.ModeRestore {
		b.WriteString("\n" + wrap(m.say("installer.done.restore"), 76) + "\n")
	}
	if d.err != "" {
		b.WriteString("\n" + m.st.danger(wrap(d.err, 76)) + "\n")
	}
	return b.String()
}
