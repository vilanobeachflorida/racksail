package tui

import (
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

// browserScreen runs the browser mode: the console shows the address to
// open on another computer, the one-time code to sign in with and the
// fingerprint of the certificate the browser warns about, then follows
// what the browser does.
type browserScreen struct {
	mode    *BrowserMode
	err     string
	updates []string
	start   tea.Cmd
}

func newBrowserScreen(m *Model) *browserScreen {
	locale := m.answers.Locale
	return &browserScreen{start: func() tea.Msg {
		mode, err := m.opts.Browser(m.ctx, locale)
		return browserStartedMsg{mode, err}
	}}
}

func (*browserScreen) title(m *Model) string { return m.t("installer.browser.title") }
func (*browserScreen) help(m *Model) string  { return m.t("installer.browser.help") }

type browserStartedMsg struct {
	mode BrowserMode
	err  error
}

type browserUpdateMsg struct {
	text string
	open bool
}

func (s *browserScreen) focus() tea.Cmd {
	start := s.start
	s.start = nil
	return start
}

func (s *browserScreen) next() tea.Cmd {
	ch := s.mode.Updates
	return func() tea.Msg {
		text, open := <-ch
		return browserUpdateMsg{text, open}
	}
}

func (s *browserScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case browserStartedMsg:
		if msg.err != nil {
			s.err = m.t("installer.browser.failed", "error", msg.err.Error())
			return nil, nil
		}
		s.mode = &msg.mode
		return nil, s.next()
	case browserUpdateMsg:
		if !msg.open {
			return nil, nil
		}
		s.updates = append(s.updates, msg.text)
		if len(s.updates) > 6 {
			s.updates = s.updates[len(s.updates)-6:]
		}
		return nil, s.next()
	case tea.KeyMsg:
		if msg.String() == "esc" {
			if s.mode != nil && s.mode.Stop != nil {
				s.mode.Stop()
			}
			return nil, m.goBack()
		}
	}
	return nil, nil
}

func (s *browserScreen) view(m *Model) string {
	var b strings.Builder
	switch {
	case s.err != "":
		b.WriteString(m.st.danger(wrap(s.err, 76)) + "\n")
		return b.String()
	case s.mode == nil:
		return m.t("installer.browser.starting") + "\n"
	}
	b.WriteString(wrap(m.t("installer.browser.intro"), 76) + "\n\n")
	for _, u := range s.mode.URLs {
		b.WriteString("  " + m.st.accent(m.st.bold(u)) + "\n")
	}
	if len(s.mode.URLs) == 0 {
		b.WriteString(m.st.warning("  "+m.t("installer.browser.no_address")) + "\n")
	}
	// The values line up beside their labels, however long a language's
	// are.
	code, fingerprint := m.t("installer.browser.code"), m.t("installer.browser.fingerprint")
	width := max(utf8.RuneCountInString(code), utf8.RuneCountInString(fingerprint)) + 2
	pad := func(label string) string { return label + strings.Repeat(" ", width-utf8.RuneCountInString(label)) }
	b.WriteString("\n  " + pad(code) + m.st.bold(s.mode.Code) + "\n")
	b.WriteString("  " + pad(fingerprint) + wrapFingerprint(s.mode.Fingerprint, 2+width) + "\n\n")
	for _, u := range s.updates {
		b.WriteString("  " + u + "\n")
	}
	return b.String()
}

// wrapFingerprint breaks a SHA-256 fingerprint across two lines so it fits
// beside its label, indenting the second line by indent.
func wrapFingerprint(fp string, indent int) string {
	if len(fp) <= 60 {
		return fp
	}
	cut := strings.LastIndex(fp[:60], ":") + 1
	if cut <= 0 {
		cut = 60
	}
	return fp[:cut] + "\n" + strings.Repeat(" ", indent) + fp[cut:]
}
