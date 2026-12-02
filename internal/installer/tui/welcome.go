package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// welcomeScreen is the first screen: the mark, the language and keyboard
// layout, and what to do.
type welcomeScreen struct {
	menu menu
}

func newWelcome(m *Model) *welcomeScreen {
	w := &welcomeScreen{}
	w.menu.items = append(w.menu.items,
		menuItem{key: "install", label: m.t("installer.welcome.install"), note: m.t("installer.welcome.install_note")},
		menuItem{key: "restore", label: m.t("installer.welcome.restore"), note: m.t("installer.welcome.restore_note")},
	)
	if len(m.machine.Rescuable()) > 0 {
		w.menu.items = append(w.menu.items, menuItem{key: "rescue", label: m.t("installer.welcome.rescue"), note: m.t("installer.welcome.rescue_note")})
	}
	if m.opts.Browser != nil {
		w.menu.items = append(w.menu.items, menuItem{key: "browser", label: m.t("installer.welcome.browser"), note: m.t("installer.welcome.browser_note")})
	}
	w.menu.items = append(w.menu.items,
		menuItem{key: "language", label: m.t("installer.welcome.language"), note: installer.LanguageName(m.answers.Locale)},
		menuItem{key: "keyboard", label: m.t("installer.welcome.keyboard"), note: m.words().KeyboardName(m.answers.Keyboard)},
		menuItem{key: "reboot", label: m.t("installer.welcome.restart")},
		menuItem{key: "poweroff", label: m.t("installer.welcome.shutdown")},
	)
	return w
}

func (*welcomeScreen) title(m *Model) string { return m.t("installer.welcome.title") }
func (*welcomeScreen) help(m *Model) string  { return m.t("installer.welcome.help") }

func (w *welcomeScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case poweredMsg:
		if msg.err != nil {
			m.status = msg.err.Error()
			return nil, nil
		}
		m.outcome = Powered
		return nil, tea.Quit
	}
	switch w.menu.update(msg) {
	case "install":
		m.status = ""
		m.answers.Mode, m.answers.Restore = installer.ModeInstall, nil
		return nil, m.go2(newNetworkScreen(m, false))
	case "restore":
		m.status = ""
		return nil, m.go2(newRestoreScreen(m))
	case "rescue":
		m.status = ""
		return nil, m.go2(newRescueScreen(m))
	case "browser":
		m.status = ""
		return nil, m.go2(newBrowserScreen(m))
	case "language":
		return nil, m.go2(newLanguageScreen(m))
	case "keyboard":
		return nil, m.go2(newKeyboardScreen(m))
	case "reboot", "poweroff":
		action := w.menu.items[w.menu.cursor].key
		return nil, power(m, action)
	}
	return nil, nil
}

func (w *welcomeScreen) view(m *Model) string {
	var b strings.Builder
	mark := m.opts.Palette.Mark(theme.MarkSmall, m.st.depth)
	lines := strings.Split(strings.TrimRight(mark, "\n"), "\n")
	intro := append([]string{"", m.st.bold(m.t("installer.welcome.heading")), ""}, strings.Split(wrap(m.t("installer.welcome.intro"), 46), "\n")...)
	for i := 0; i < len(lines) || i < len(intro); i++ {
		left := strings.Repeat(" ", 16)
		if i < len(lines) {
			left = lines[i]
		}
		right := ""
		if i < len(intro) {
			right = intro[i]
		}
		fmt.Fprintf(&b, "  %s   %s\n", left, right)
	}
	b.WriteString("\n")
	b.WriteString(w.menu.view(m.st))
	if m.status != "" {
		b.WriteString("\n" + m.st.danger(wrap(m.status, 76)) + "\n")
	}
	return b.String()
}

type poweredMsg struct{ err error }

// power restarts or shuts down the machine.
func power(m *Model, action string) tea.Cmd {
	return func() tea.Msg {
		return poweredMsg{m.env.Power(m.ctx, action)}
	}
}

// scrolled draws a long menu around its cursor, so the list stays within a
// console's 25 lines.
func scrolled(mn menu, rows int, st styles) string {
	start := 0
	if mn.cursor >= rows {
		start = mn.cursor - rows + 1
	}
	window := menu{items: mn.items[start:min(start+rows, len(mn.items))], cursor: mn.cursor - start}
	return window.view(st)
}

// languageScreen picks the language of the installer's screens, which the
// installed system takes too. The languages are named in their own words,
// so anyone finds theirs whatever the screen is in.
type languageScreen struct {
	menu menu
}

func newLanguageScreen(m *Model) *languageScreen {
	l := &languageScreen{}
	for i, lang := range installer.Languages {
		l.menu.items = append(l.menu.items, menuItem{key: lang.Tag, label: lang.Name, note: lang.Tag})
		if strings.EqualFold(lang.Tag, m.answers.Locale) {
			l.menu.cursor = i
		}
	}
	return l
}

func (*languageScreen) title(m *Model) string { return m.t("installer.language.title") }
func (*languageScreen) help(m *Model) string  { return m.t("installer.language.help") }

func (l *languageScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok && k.String() == "esc" {
		return nil, m.goBack()
	}
	if tag := l.menu.update(msg); tag != "" {
		m.answers.Locale = tag
		m.home()
	}
	return nil, nil
}

func (l *languageScreen) view(m *Model) string {
	return wrap(m.t("installer.language.intro"), 76) + "\n\n" + scrolled(l.menu, 16, m.st)
}

// keyboardScreen picks the keyboard layout, for this console and the
// installed system's.
type keyboardScreen struct {
	menu menu
}

func newKeyboardScreen(m *Model) *keyboardScreen {
	k := &keyboardScreen{}
	w := m.words()
	for i, layout := range installer.Keyboards {
		k.menu.items = append(k.menu.items, menuItem{key: layout, label: w.KeyboardName(layout), note: layout})
		if layout == m.answers.Keyboard {
			k.menu.cursor = i
		}
	}
	return k
}

func (*keyboardScreen) title(m *Model) string { return m.t("installer.keyboard.title") }
func (*keyboardScreen) help(m *Model) string  { return m.t("installer.keyboard.help") }

type keyboardSetMsg struct {
	layout string
	err    error
}

func (k *keyboardScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case keyboardSetMsg:
		m.answers.Keyboard = msg.layout
		m.home()
		if msg.err != nil {
			m.status = m.t("installer.keyboard.kept", "error", msg.err.Error(), "layout", m.words().KeyboardName(msg.layout))
		}
		return nil, nil
	case tea.KeyMsg:
		if msg.String() == "esc" {
			return nil, m.goBack()
		}
	}
	if layout := k.menu.update(msg); layout != "" {
		return nil, func() tea.Msg { return keyboardSetMsg{layout, m.env.SetKeyboard(m.ctx, layout)} }
	}
	return nil, nil
}

func (k *keyboardScreen) view(m *Model) string {
	return m.t("installer.keyboard.intro") + "\n\n" + scrolled(k.menu, 16, m.st)
}
