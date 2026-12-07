package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// reviewScreen shows the answers and what installing erases, and starts
// the install once the person at the console confirms.
type reviewScreen struct {
	confirming bool
	err        string
}

func newReviewScreen(*Model) *reviewScreen { return &reviewScreen{} }

func (*reviewScreen) title(m *Model) string { return m.say("installer.review.title") }
func (s *reviewScreen) help(m *Model) string {
	if s.confirming {
		return m.say("installer.review.help.confirm")
	}
	return m.say("installer.review.help")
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
		if len(m.machine.ErasesIn(m.w, a)) > 0 && !s.confirming {
			s.confirming = true
			return nil, nil
		}
		p := &progressScreen{}
		return nil, m.go2(p)
	}
	return nil, nil
}

// describeNetwork says how the server reaches the network.
func describeNetwork(w i18n.Words, n installer.Network) string {
	out := w.Say("installer.review.network.dhcp")
	if n.Mode == "static" {
		out = w.Say("installer.review.network.static", "address", n.Address, "gateway", n.Gateway)
	}
	if n.VLAN > 0 {
		out = w.Say("installer.review.network.vlan", "network", out, "vlan", n.VLAN)
	}
	if n.Interface != "" {
		out = w.Say("installer.review.network.port", "network", out, "port", n.Interface)
	} else {
		out = w.Say("installer.review.network.first_port", "network", out)
	}
	switch {
	case n.IPv6 == nil || n.IPv6.Mode == "auto":
		out = w.Say("installer.review.network.ipv6_auto", "network", out)
	case n.IPv6.Mode == "static":
		out = w.Say("installer.review.network.ipv6_static", "network", out, "address", n.IPv6.Address)
	default:
		out = w.Say("installer.review.network.ipv6_off", "network", out)
	}
	return out
}

func describeDisks(w i18n.Words, d installer.Disks) string {
	names := installer.AndList(w, d.Devices)
	switch d.Layout {
	case "mirror":
		names = w.Say("installer.review.disks.mirror", "disks", names)
	case "custom":
		names = w.Say("installer.review.disks.profile", "disks", names, "profile", d.Profile)
	}
	if d.KeepData {
		names = w.Say("installer.review.disks.keep", "disks", names)
	}
	return names
}

func describeAccount(w i18n.Words, a installer.Account) string {
	var how []string
	if a.PasswordHash != "" {
		how = append(how, w.Say("installer.review.admin.password"))
	}
	if n := len(a.SSHKeys); n > 0 {
		how = append(how, w.Say("installer.review.admin.keys", "count", n))
	}
	if a.GitHubKeys != "" {
		how = append(how, w.Say("installer.review.admin.github", "login", a.GitHubKeys))
	}
	return w.Say("installer.review.admin", "login", a.Username, "ways", installer.AndList(w, how))
}

func (s *reviewScreen) view(m *Model) string {
	a := m.answers
	name := a.Hostname
	if name == "" {
		name = "racksail"
	}
	mode := m.say("installer.review.mode.install")
	if a.Disks.KeepData {
		mode = m.say("installer.review.mode.reinstall")
	}
	if a.Mode == installer.ModeRestore && a.Restore != nil {
		mode = m.say("installer.review.mode.restore", "mode", mode, "destination", describeDestination(m.w, a.Restore.Destination))
	}
	rows := [][2]string{
		{m.say("installer.review.doing"), mode},
		{m.say("installer.review.hostname"), name},
		{m.say("installer.review.network"), describeNetwork(m.w, a.Network)},
		{m.say("installer.review.disks"), describeDisks(m.w, a.Disks)},
		{m.say("installer.review.admin.label"), describeAccount(m.w, a.Account)},
		{m.say("installer.review.keyboard"), a.Keyboard},
	}
	if m.languages() != nil {
		rows = append(rows, [2]string{m.say("installer.review.language"), m.say("installer.review.language.value", "language", installer.LanguageName(m.w), "locale", a.Locale)})
	}
	// The labels line up, however long the language makes them.
	width := 14
	for _, r := range rows {
		width = max(width, utf8.RuneCountInString(r[0]))
	}
	var b strings.Builder
	for _, r := range rows {
		label := r[0] + strings.Repeat(" ", width-utf8.RuneCountInString(r[0]))
		fmt.Fprintf(&b, "  %s %s\n", label, strings.ReplaceAll(wrap(r[1], 74-width), "\n", "\n"+strings.Repeat(" ", width+3)))
	}
	b.WriteString("\n")
	erases := m.machine.ErasesIn(m.w, &a)
	switch {
	case a.Disks.KeepData:
		b.WriteString(wrap(m.say("installer.review.keeping"), 76) + "\n")
	case len(erases) > 0:
		b.WriteString(m.st.danger(m.st.bold(m.say("installer.review.erases"))) + "\n")
		for _, e := range erases {
			b.WriteString(m.st.danger("  ✗ "+e) + "\n")
		}
	default:
		b.WriteString(wrap(m.say("installer.review.nothing_found"), 76) + "\n")
	}
	if s.confirming {
		b.WriteString("\n" + m.st.warning(m.st.bold(wrap(m.say("installer.review.confirm", "disks", installer.AndList(m.w, a.Disks.Devices)), 76))) + "\n")
	}
	if s.err != "" {
		b.WriteString("\n" + m.st.danger(wrap(s.err, 76)) + "\n")
	}
	return b.String()
}
