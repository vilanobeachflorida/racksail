package tui

import (
	"fmt"
	"strings"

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

func (*reviewScreen) title() string { return "Review" }
func (s *reviewScreen) help() string {
	if s.confirming {
		return "Enter erase and install · Esc don't"
	}
	return "Enter install · Esc back"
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
		if len(m.machine.Erases(a)) > 0 && !s.confirming {
			s.confirming = true
			return nil, nil
		}
		p := &progressScreen{}
		return nil, m.go2(p)
	}
	return nil, nil
}

// describeNetwork says how the server reaches the network.
func describeNetwork(n installer.Network) string {
	out := "DHCP"
	if n.Mode == "static" {
		out = n.Address + " via " + n.Gateway
	}
	if n.VLAN > 0 {
		out += fmt.Sprintf(" on VLAN %d", n.VLAN)
	}
	if n.Interface != "" {
		out += " on " + n.Interface
	} else {
		out += " on the first port with a link"
	}
	switch {
	case n.IPv6 == nil || n.IPv6.Mode == "auto":
		out += "; IPv6 automatic"
	case n.IPv6.Mode == "static":
		out += "; IPv6 " + n.IPv6.Address
	default:
		out += "; no IPv6"
	}
	return out
}

func describeDisks(d installer.Disks) string {
	names := strings.Join(d.Devices, " and ")
	switch d.Layout {
	case "mirror":
		names += ", mirrored"
	case "custom":
		names += ", " + d.Profile
	}
	if d.KeepData {
		names += ", keeping the data"
	}
	return names
}

func describeAccount(a installer.Account) string {
	var how []string
	if a.PasswordHash != "" {
		how = append(how, "a password")
	}
	switch n := len(a.SSHKeys); {
	case n == 1:
		how = append(how, "1 SSH key")
	case n > 1:
		how = append(how, fmt.Sprintf("%d SSH keys", n))
	}
	if a.GitHubKeys != "" {
		how = append(how, a.GitHubKeys+"'s GitHub keys")
	}
	return a.Username + ", with " + strings.Join(how, " and ")
}

func (s *reviewScreen) view(m *Model) string {
	a := m.answers
	name := a.Hostname
	if name == "" {
		name = "racksail"
	}
	mode := "Install Racksail"
	if a.Disks.KeepData {
		mode = "Reinstall Racksail, keeping the data"
	}
	if a.Mode == installer.ModeRestore && a.Restore != nil {
		mode += ", then restore the server from its backup at " + describeDestination(a.Restore.Destination)
	}
	rows := [][2]string{
		{"Doing", mode},
		{"Server's name", name},
		{"Network", describeNetwork(a.Network)},
		{"Disks", describeDisks(a.Disks)},
		{"Admin", describeAccount(a.Account)},
		{"Keyboard", a.Keyboard},
	}
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "  %-14s %s\n", r[0], strings.ReplaceAll(wrap(r[1], 60), "\n", "\n"+strings.Repeat(" ", 17)))
	}
	b.WriteString("\n")
	erases := m.machine.Erases(&a)
	switch {
	case a.Disks.KeepData:
		b.WriteString(wrap("The system is installed afresh and its settings with it; the sites, apps, databases and backups on the disks stay.", 76) + "\n")
	case len(erases) > 0:
		b.WriteString(m.st.danger(m.st.bold("Installing erases:")) + "\n")
		for _, e := range erases {
			b.WriteString(m.st.danger("  ✗ "+e) + "\n")
		}
	default:
		b.WriteString(wrap("The chosen disks hold nothing the installer recognizes. Installing erases them all the same.", 76) + "\n")
	}
	if s.confirming {
		b.WriteString("\n" + m.st.warning(m.st.bold(wrap("Press Enter again to erase "+strings.Join(a.Disks.Devices, " and ")+" and install. This can't be undone.", 76))) + "\n")
	}
	if s.err != "" {
		b.WriteString("\n" + m.st.danger(wrap(s.err, 76)) + "\n")
	}
	return b.String()
}
