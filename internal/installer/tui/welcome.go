package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// welcomeScreen is the first screen: the mark, the keyboard layout and
// what to do.
type welcomeScreen struct {
	menu menu
}

func newWelcome(m *Model) *welcomeScreen {
	w := &welcomeScreen{}
	w.menu.items = append(w.menu.items,
		menuItem{key: "install", label: "Install Racksail", note: "erases the disks you choose"},
		menuItem{key: "restore", label: "Restore a server from its backup", note: "installs, then brings a server back"},
	)
	if len(m.machine.Rescuable()) > 0 {
		w.menu.items = append(w.menu.items, menuItem{key: "rescue", label: "Rescue an installed server", note: "shell, password, network"})
	}
	if m.opts.Browser != nil {
		w.menu.items = append(w.menu.items, menuItem{key: "browser", label: "Install from a browser", note: "on another computer"})
	}
	w.menu.items = append(w.menu.items,
		menuItem{key: "keyboard", label: "Keyboard layout", note: m.answers.Keyboard},
		menuItem{key: "reboot", label: "Restart"},
		menuItem{key: "poweroff", label: "Shut down"},
	)
	return w
}

func (*welcomeScreen) title() string { return "Welcome" }
func (*welcomeScreen) help() string {
	return "↑↓ choose · Enter go on · Ctrl+C leave the installer"
}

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
	intro := []string{
		"",
		m.st.bold("Welcome to Racksail."),
		"",
		"This installs Debian 13 and Racksail on this",
		"machine's disks, and gives you the panel's",
		"address to open in a browser once it restarts.",
	}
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

// keyboards are the layouts the keyboard screen offers, as console-setup
// names them, with the languages they are for.
var keyboards = [][2]string{
	{"us", "English (US)"}, {"gb", "English (UK)"}, {"de", "German"}, {"fr", "French"}, {"es", "Spanish"},
	{"it", "Italian"}, {"pt", "Portuguese"}, {"br", "Portuguese (Brazil)"},
	{"nl", "Dutch"}, {"be", "Belgian"}, {"ch", "Swiss"}, {"at", "Austrian"}, {"se", "Swedish"}, {"no", "Norwegian"},
	{"dk", "Danish"}, {"fi", "Finnish"}, {"pl", "Polish"}, {"cz", "Czech"}, {"hu", "Hungarian"}, {"ru", "Russian"},
	{"ua", "Ukrainian"}, {"tr", "Turkish"}, {"jp", "Japanese"}, {"kr", "Korean"},
}

// keyboardScreen picks the keyboard layout, for this console and the
// installed system's.
type keyboardScreen struct {
	menu menu
}

func newKeyboardScreen(m *Model) *keyboardScreen {
	k := &keyboardScreen{}
	for i, kb := range keyboards {
		k.menu.items = append(k.menu.items, menuItem{key: kb[0], label: kb[1], note: kb[0]})
		if kb[0] == m.answers.Keyboard {
			k.menu.cursor = i
		}
	}
	return k
}

func (*keyboardScreen) title() string { return "Keyboard" }
func (*keyboardScreen) help() string  { return "↑↓ choose · Enter use it · Esc back" }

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
			m.status = "This console kept its layout (" + msg.err.Error() + "); the installed server still gets " + msg.layout + "."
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
	// The list scrolls so the chosen layout stays within a console's 25
	// lines.
	const rows = 16
	start := 0
	if k.menu.cursor >= rows {
		start = k.menu.cursor - rows + 1
	}
	window := menu{items: k.menu.items[start:min(start+rows, len(k.menu.items))], cursor: k.menu.cursor - start}
	return "Choose the keyboard you type on. The installed server uses it too.\n\n" + window.view(m.st)
}
