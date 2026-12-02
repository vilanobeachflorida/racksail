package tui

import (
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// reviewScreen shows the answers and what installing erases, and starts
// the install once the person at the console confirms.
type reviewScreen struct {
	confirming bool
	err        string
}

func newReviewScreen(*Model) *reviewScreen { return &reviewScreen{} }

func (*reviewScreen) title(m *Model) string { return m.t("installer.review.title") }
func (s *reviewScreen) help(m *Model) string {
	if s.confirming {
		return m.t("installer.review.confirm_help")
	}
	return m.t("installer.review.help")
}

func (s *reviewScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return nil, nil
	}
	switch k.String() {
	case "esc":
		if s.confirming {
			s.confirming = false
			return nil, nil
		}
		return nil, m.goBack()
	case "enter":
		a := &m.answers
		a.Disks.ConfirmWipe = !a.Disks.KeepData
		if err := a.Validate(); err != nil {
			s.err = err.Error()
			return nil, nil
		}
		if len(m.machine.Erases(m.words(), a)) > 0 && !s.confirming {
			s.confirming = true
			return nil, nil
		}
		p := &progressScreen{}
		return nil, m.go2(p)
	}
	return nil, nil
}

// describeNetwork says how the server reaches the network.
func describeNetwork(w installer.Words, n installer.Network) string {
	parts := []string{w.T("installer.review.dhcp")}
	if n.Mode == "static" {
		parts[0] = w.T("installer.review.static", "address", n.Address, "gateway", n.Gateway)
	}
	if n.VLAN > 0 {
		parts = append(parts, w.T("installer.review.vlan", "vlan", n.VLAN))
	}
	if n.Interface != "" {
		parts = append(parts, w.T("installer.review.port", "port", n.Interface))
	} else {
		parts = append(parts, w.T("installer.review.first_port"))
	}
	out := strings.Join(parts, " ")
	switch {
	case n.IPv6 == nil || n.IPv6.Mode == "auto":
		return w.T("installer.review.ipv6_auto", "network", out)
	case n.IPv6.Mode == "static":
		return w.T("installer.review.ipv6_static", "network", out, "address", n.IPv6.Address)
	}
	return w.T("installer.review.ipv6_off", "network", out)
}

func describeDisks(w installer.Words, d installer.Disks) string {
	names := w.List(d.Devices)
	switch d.Layout {
	case "mirror":
		names = w.T("installer.review.mirrored", "disks", names)
	case "custom":
		names += ", " + d.Profile
	}
	if d.KeepData {
		names = w.T("installer.review.keeping", "disks", names)
	}
	return names
}

func describeAccount(w installer.Words, a installer.Account) string {
	var how []string
	if a.PasswordHash != "" {
		how = append(how, w.T("installer.review.password"))
	}
	if n := len(a.SSHKeys); n > 0 {
		how = append(how, w.T("installer.review.ssh_keys", "count", n))
	}
	if a.GitHubKeys != "" {
		how = append(how, w.T("installer.review.github_keys", "login", a.GitHubKeys))
	}
	return w.T("installer.review.account", "login", a.Username, "ways", w.List(how))
}

func (s *reviewScreen) view(m *Model) string {
	w := m.words()
	a := m.answers
	name := a.Hostname
	if name == "" {
		name = "racksail"
	}
	mode := w.T("installer.review.install")
	if a.Disks.KeepData {
		mode = w.T("installer.review.reinstall")
	}
	if a.Mode == installer.ModeRestore && a.Restore != nil {
		dest := describeDestination(w, a.Restore.Destination)
		mode = w.T("installer.review.install_restore", "destination", dest)
		if a.Disks.KeepData {
			mode = w.T("installer.review.reinstall_restore", "destination", dest)
		}
	}
	rows := [][2]string{
		{w.T("installer.review.doing"), mode},
		{w.T("installer.review.name"), name},
		{w.T("installer.review.network"), describeNetwork(w, a.Network)},
		{w.T("installer.review.disks"), describeDisks(w, a.Disks)},
		{w.T("installer.review.admin"), describeAccount(w, a.Account)},
		{w.T("installer.review.language"), installer.LanguageName(a.Locale)},
		{w.T("installer.review.keyboard"), w.KeyboardName(a.Keyboard)},
	}
	// The values line up beside the labels, however long a language's are.
	width := 14
	for _, r := range rows {
		width = max(width, utf8.RuneCountInString(r[0]))
	}
	var b strings.Builder
	for _, r := range rows {
		label := r[0] + strings.Repeat(" ", width-utf8.RuneCountInString(r[0]))
		b.WriteString("  " + label + " " + strings.ReplaceAll(wrap(r[1], 74-width), "\n", "\n"+strings.Repeat(" ", 3+width)) + "\n")
	}
	b.WriteString("\n")
	erases := m.machine.Erases(w, &a)
	switch {
	case a.Disks.KeepData:
		b.WriteString(wrap(w.T("installer.review.keep_data"), 76) + "\n")
	case len(erases) > 0:
		b.WriteString(m.st.danger(m.st.bold(w.T("installer.review.erases"))) + "\n")
		for _, e := range erases {
			b.WriteString(m.st.danger("  ✗ "+e) + "\n")
		}
	default:
		b.WriteString(wrap(w.T("installer.review.nothing_found"), 76) + "\n")
	}
	if s.confirming {
		b.WriteString("\n" + m.st.warning(m.st.bold(wrap(w.T("installer.review.confirm", "disks", w.List(a.Disks.Devices)), 76))) + "\n")
	}
	if s.err != "" {
		b.WriteString("\n" + m.st.danger(wrap(s.err, 76)) + "\n")
	}
	return b.String()
}
