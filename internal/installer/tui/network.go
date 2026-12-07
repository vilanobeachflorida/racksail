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
	labels, values := []string{m.say("installer.network.port.first")}, []string{""}
	for _, p := range m.machine.Ports() {
		label := m.say("installer.network.port.no_link", "port", p.Name)
		if p.Carrier {
			label = m.say("installer.network.port.link", "port", p.Name)
			if p.SpeedMbps > 0 {
				label = m.say("installer.network.port.speed", "port", p.Name, "speed", p.SpeedMbps)
			}
		}
		labels = append(labels, label)
		id := p.Name
		if p.MAC != "" {
			id = strings.ToLower(p.MAC)
		}
		values = append(values, id)
	}
	port := choice("port", m.say("installer.network.port"), labels, values)
	v4 := choice("ipv4", m.say("installer.network.ipv4"), []string{m.say("installer.network.dhcp"), m.say("installer.network.static")}, []string{"dhcp", "static"})
	static := func() bool { return v4.value() == "static" }
	addr := text("address", m.say("installer.network.address"), "203.0.113.10/24", 43)
	addr.shown = static
	gw := text("gateway", m.say("installer.network.gateway"), "203.0.113.1", 39)
	gw.shown = static
	dns := text("dns", m.say("installer.network.dns"), m.say("installer.network.dns.placeholder"), 200)
	vlan := text("vlan", m.say("installer.network.vlan"), m.say("installer.network.vlan.placeholder"), 4)
	v6 := choice("ipv6", m.say("installer.network.ipv6"), []string{m.say("installer.network.ipv6.auto"), m.say("installer.network.static"), m.say("installer.network.ipv6.off")}, []string{"auto", "static", "off"})
	v6static := func() bool { return v6.value() == "static" }
	addr6 := text("address6", m.say("installer.network.address6"), "2001:db8::10/64", 64)
	addr6.shown = v6static
	gw6 := text("gateway6", m.say("installer.network.gateway6"), m.say("installer.form.optional"), 64)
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
		return m.say("installer.network.repair.title")
	}
	return m.say("installer.network.title")
}

type appliedMsg struct {
	change agent.UplinkChange
	err    error
}

func (*networkScreen) help(m *Model) string {
	return m.say("installer.help.form")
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
			return n, f.fail("address", m.say("installer.network.address.invalid"))
		}
		gw, err := netip.ParseAddr(n.Gateway)
		if err != nil || !gw.Is4() {
			return n, f.fail("gateway", m.say("installer.network.gateway.invalid"))
		}
		if !p.Masked().Contains(gw) {
			return n, f.fail("gateway", m.say("installer.network.gateway.elsewhere", "network", p.Masked().String()))
		}
	}
	for _, d := range strings.FieldsFunc(f.value("dns"), func(r rune) bool { return r == ' ' || r == ',' }) {
		if _, err := netip.ParseAddr(d); err != nil {
			return n, f.fail("dns", m.say("installer.network.dns.invalid", "value", strconv.Quote(d)))
		}
		n.DNS = append(n.DNS, d)
	}
	if v := f.value("vlan"); v != "" {
		id, err := strconv.Atoi(v)
		if err != nil || id < 1 || id > 4094 {
			return n, f.fail("vlan", m.say("installer.network.vlan.invalid"))
		}
		n.VLAN = id
	}
	switch mode := f.value("ipv6"); mode {
	case "auto":
	case "static":
		n.IPv6 = &installer.IPv6{Mode: mode, Address: f.value("address6"), Gateway: f.value("gateway6")}
		if p, err := netip.ParsePrefix(n.IPv6.Address); err != nil || !p.Addr().Is6() {
			return n, f.fail("address6", m.say("installer.network.address6.invalid"))
		}
		if n.IPv6.Gateway != "" {
			if a, err := netip.ParseAddr(n.IPv6.Gateway); err != nil || !a.Is6() {
				return n, f.fail("gateway6", m.say("installer.network.gateway6.invalid"))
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
			s.status = m.st.danger(wrap(m.say("installer.network.not_changed", "error", m.errText(msg.err)), 76))
			return nil, nil
		}
		m.con.uplink = &msg.change
		m.cur = newKeepUplinkScreen(msg.change)
		return nil, keepTick()
	case repairedMsg:
		s.busy = false
		if msg.err != nil {
			s.status = m.st.danger(wrap(m.say("installer.network.not_repaired", "error", m.errText(msg.err)), 76))
			return nil, nil
		}
		cmd := m.goBack()
		if r, ok := m.cur.(*rescueMenuScreen); ok {
			r.status = m.st.success(m.say("installer.network.repaired"))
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
		s.status = m.say("installer.network.repairing")
		return nil, func() tea.Msg { return repairedMsg{m.env.RepairNetwork(m.ctx, n)} }
	}
	if s.console {
		s.busy = true
		s.status = m.say("installer.network.changing")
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
		b.WriteString(wrap(m.say("installer.network.repair.lead"), 76))
	case s.console:
		b.WriteString(wrap(m.say("installer.network.console.lead", "wait", installer.HumanDurationIn(m.w, m.con.opts.Confirm)), 76))
	default:
		b.WriteString(wrap(m.say("installer.network.lead"), 76))
	}
	b.WriteString("\n\n")
	b.WriteString(s.form.view(m.st))
	if addrs := liveAddresses(m.machine.Interfaces); addrs != "" && !s.repair {
		b.WriteString("\n" + m.st.dim(wrap(m.say("installer.network.now", "addresses", addrs), 76)) + "\n")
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
