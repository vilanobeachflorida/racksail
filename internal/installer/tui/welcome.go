package tui

import (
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

// view draws the large mark above the name and the tagline where the
// screen has room for it below the header and above the menu, as a
// framebuffer console has, and the small mark beside them where it
// hasn't, as on the 25 lines of a VGA console or a serial one's 24.
func (w *welcomeScreen) view(m *Model) string {
	var b strings.Builder
	large := w.large(m)
	if m.height > 0 && 2+strings.Count(large, "\n")+1 <= m.height {
		b.WriteString(large)
	} else {
		mark := strings.Split(strings.TrimRight(m.st.pal.Mark(theme.MarkSmall, m.st.depth), "\n"), "\n")
		width := theme.MarkWidth(theme.MarkSmall)
		text := append([]string{m.st.bold("Racksail"), m.t("installer.welcome.tagline"), ""}, strings.Split(wrap(m.t("installer.welcome.intro"), 76-width-3), "\n")...)
		for i := 0; i < len(mark) || i < len(text); i++ {
			left := strings.Repeat(" ", width)
			if i < len(mark) {
				left = mark[i] + strings.Repeat(" ", max(0, width-visibleLen(mark[i])))
			}
			right := ""
			if i < len(text) {
				right = text[i]
			}
			b.WriteString(strings.TrimRight("  "+left+"   "+right, " ") + "\n")
		}
		b.WriteString("\n")
		b.WriteString(w.foot(m))
	}
	return b.String()
}

// large is the welcome with the large mark above the name, the tagline and
// what installing does.
func (w *welcomeScreen) large(m *Model) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(m.st.pal.Mark(theme.MarkLarge, m.st.depth), "\n"), "\n") {
		b.WriteString("  " + line + "\n")
	}
	b.WriteString("\n  " + m.st.bold("Racksail") + "\n  " + m.t("installer.welcome.tagline") + "\n\n")
	for _, line := range strings.Split(wrap(m.t("installer.welcome.intro"), 76), "\n") {
		b.WriteString("  " + line + "\n")
	}
	b.WriteString("\n")
	b.WriteString(w.foot(m))
	return b.String()
}

// foot is the menu, and what went wrong when something did.
func (w *welcomeScreen) foot(m *Model) string {
	s := w.menu.view(m.st)
	if m.status != "" {
		s += "\n" + m.st.danger(wrap(m.status, 76)) + "\n"
	}
	return s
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
// installed system's, from those the browser mode offers too.
type keyboardScreen struct {
	menu menu
}

func newKeyboardScreen(m *Model) *keyboardScreen {
	k := &keyboardScreen{}
	for i, kb := range m.words().Keyboards() {
		k.menu.items = append(k.menu.items, menuItem{key: kb.Layout, label: kb.Name, note: kb.Layout})
		if kb.Layout == m.answers.Keyboard {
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
