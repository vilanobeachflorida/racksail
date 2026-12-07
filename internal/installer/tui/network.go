package tui

import (
	"net/netip"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// networkScreen asks how the server reaches the network: which port,
// DHCP or a static address, a VLAN and IPv6. The rescue mode uses it to
// repair an installed server's network.
type networkScreen struct {
	form   form
	repair bool
	// console changes the running server's uplink from its console.
	console bool
	status  string
	busy    bool
}

func newNetworkScreen(m *Model, repair bool) *networkScreen {
	s := &networkScreen{repair: repair}
	labels, values := []string{m.t("installer.network.first_port")}, []string{""}
	for _, p := range m.machine.Ports() {
		state := m.t("installer.network.no_link", "port", p.Name)
		if p.Carrier {
			state = m.t("installer.network.link", "port", p.Name)
			if p.SpeedMbps > 0 {
				state = m.t("installer.network.link_speed", "port", p.Name, "speed", p.SpeedMbps)
			}
		}
		labels = append(labels, state)
		id := p.Name
		if p.MAC != "" {
			id = strings.ToLower(p.MAC)
		}
		values = append(values, id)
	}
	port := choice("port", m.t("installer.network.port"), labels, values)
	v4 := choice("ipv4", m.t("installer.network.ipv4"), []string{m.t("installer.network.dhcp"), m.t("installer.network.static")}, []string{"dhcp", "static"})
	static := func() bool { return v4.value() == "static" }
	addr := text("address", m.t("installer.network.address"), "203.0.113.10/24", 43)
	addr.shown = static
	gw := text("gateway", m.t("installer.network.gateway"), "203.0.113.1", 39)
	gw.shown = static
	dns := text("dns", m.t("installer.network.dns"), m.t("installer.network.dns_placeholder"), 200)
	vlan := text("vlan", m.t("installer.network.vlan"), m.t("installer.network.vlan_placeholder"), 4)
	v6 := choice("ipv6", m.t("installer.network.ipv6"), []string{m.t("installer.network.automatic"), m.t("installer.network.static"), m.t("installer.network.off")}, []string{"auto", "static", "off"})
	v6static := func() bool { return v6.value() == "static" }
	addr6 := text("address6", m.t("installer.network.address6"), "2001:db8::10/64", 64)
	addr6.shown = v6static
	gw6 := text("gateway6", m.t("installer.network.gateway6"), m.t("installer.network.optional"), 64)
	gw6.shown = v6static
	s.form.fields = []*field{port, v4, addr, gw, dns, vlan, v6, addr6, gw6}
	n := m.answers.Network
	if repair {
		n = installer.Network{Mode: "dhcp"}
	}
	port.set(n.Interface)
	v4.set(n.Mode)
	addr.set(n.Address)
	gw.set(n.Gateway)
	dns.set(strings.Join(n.DNS, " "))
	if n.VLAN > 0 {
		vlan.set(strconv.Itoa(n.VLAN))
	}
	if n.IPv6 != nil {
		v6.set(n.IPv6.Mode)
		addr6.set(n.IPv6.Address)
		gw6.set(n.IPv6.Gateway)
	}
	return s
}

func (s *networkScreen) title(m *Model) string {
	if s.repair {
		return m.t("installer.network.repair_title")
	}
	return m.t("installer.network.title")
}

type appliedMsg struct {
	change agent.UplinkChange
	err    error
}

func (*networkScreen) help(m *Model) string {
	return m.t("installer.help.change")
}

func (s *networkScreen) focus() tea.Cmd { return s.form.focusField() }

// read turns the form into the network answer, marking what is wrong.
func (s *networkScreen) read(m *Model) (installer.Network, tea.Cmd) {
	f := &s.form
	f.clearErrors()
	n := installer.Network{Mode: f.value("ipv4"), Interface: f.value("port")}
	if n.Mode == "static" {
		n.Address, n.Gateway = f.value("address"), f.value("gateway")
		p, err := netip.ParsePrefix(n.Address)
		if err != nil || !p.Addr().Is4() {
			return n, f.fail("address", m.t("installer.network.address_invalid"))
		}
		gw, err := netip.ParseAddr(n.Gateway)
		if err != nil || !gw.Is4() {
			return n, f.fail("gateway", m.t("installer.network.gateway_invalid"))
		}
		if !p.Masked().Contains(gw) {
			return n, f.fail("gateway", m.t("installer.network.gateway_off_network", "network", p.Masked().String()))
		}
	}
	for _, d := range strings.FieldsFunc(f.value("dns"), func(r rune) bool { return r == ' ' || r == ',' }) {
		if _, err := netip.ParseAddr(d); err != nil {
			return n, f.fail("dns", m.t("installer.network.dns_invalid", "value", strconv.Quote(d)))
		}
		n.DNS = append(n.DNS, d)
	}
	if v := f.value("vlan"); v != "" {
		id, err := strconv.Atoi(v)
		if err != nil || id < 1 || id > 4094 {
			return n, f.fail("vlan", m.t("installer.network.vlan_invalid"))
		}
		n.VLAN = id
	}
	switch mode := f.value("ipv6"); mode {
	case "auto":
	case "static":
		n.IPv6 = &installer.IPv6{Mode: mode, Address: f.value("address6"), Gateway: f.value("gateway6")}
		if p, err := netip.ParsePrefix(n.IPv6.Address); err != nil || !p.Addr().Is6() {
			return n, f.fail("address6", m.t("installer.network.address6_invalid"))
		}
		if n.IPv6.Gateway != "" {
			if a, err := netip.ParseAddr(n.IPv6.Gateway); err != nil || !a.Is6() {
				return n, f.fail("gateway6", m.t("installer.network.gateway6_invalid"))
			}
		}
	default:
		n.IPv6 = &installer.IPv6{Mode: mode}
	}
	return n, nil
}

type repairedMsg struct{ err error }

func (s *networkScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case appliedMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap(m.t("installer.network.change_failed", "error", consoleError(m, msg.err)), 76))
			return nil, nil
		}
		m.con.uplink = &msg.change
		m.cur = newKeepUplinkScreen(msg.change)
		return nil, keepTick()
	case repairedMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap(m.t("installer.network.repair_failed", "error", msg.err.Error()), 76))
			return nil, nil
		}
		cmd := m.goBack()
		if r, ok := m.cur.(*rescueMenuScreen); ok {
			r.status = m.st.success(m.t("installer.network.repaired"))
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
	cmd, submit := s.form.update(msg)
	if !submit {
		return nil, cmd
	}
	n, cmd := s.read(m)
	if cmd != nil {
		return nil, cmd
	}
	if s.repair {
		s.busy = true
		s.status = m.t("installer.network.repairing")
		return nil, func() tea.Msg { return repairedMsg{m.env.RepairNetwork(m.ctx, n)} }
	}
	if s.console {
		s.busy = true
		s.status = m.t("installer.network.changing")
		by, confirm := m.con.by, m.con.opts.Confirm
		return nil, func() tea.Msg {
			change, err := m.con.env.ApplyUplink(m.ctx, by, n, confirm)
			return appliedMsg{change, err}
		}
	}
	m.answers.Network = n
	return nil, m.go2(newDisksScreen(m))
}

func (s *networkScreen) view(m *Model) string {
	var b strings.Builder
	switch {
	case s.repair:
		b.WriteString(wrap(m.t("installer.network.repair_intro"), 76))
	case s.console:
		b.WriteString(wrap(m.t("installer.network.console_intro", "wait", humanDuration(m.words(), m.con.opts.Confirm)), 76))
	default:
		b.WriteString(wrap(m.t("installer.network.intro"), 76))
	}
	b.WriteString("\n\n")
	b.WriteString(s.form.view(m.st))
	if addrs := liveAddresses(m.machine.Interfaces); addrs != "" && !s.repair {
		b.WriteString("\n" + m.st.dim(wrap(m.t("installer.network.now", "addresses", addrs), 76)) + "\n")
	}
	if s.status != "" {
		b.WriteString("\n" + s.status + "\n")
	}
	return b.String()
}

// liveAddresses says which addresses the installer's own ports have, which
// is what DHCP gave them.
func liveAddresses(ifaces []system.Interface) string {
	var out []string
	for _, ifc := range ifaces {
		if ifc.Type != "ether" {
			continue
		}
		for _, a := range ifc.Addresses {
			if p, err := netip.ParsePrefix(a.CIDR); err == nil && p.Addr().IsGlobalUnicast() {
				out = append(out, ifc.Name+" "+a.CIDR)
			}
		}
	}
	return strings.Join(out, ", ")
}
