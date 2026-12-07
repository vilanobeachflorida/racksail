package installer

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/boombuler/barcode/qr"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// ServiceStatus is one of Racksail's services as the console shows it.
type ServiceStatus struct {
	Name string `json:"name"`
	Unit string `json:"unit"`
	// Socket is the unit that starts the service on its first connection.
	Socket string `json:"socket,omitempty"`
	// State is systemd's active state: active, failed, inactive and so on,
	// or listening for a service its socket starts when it is needed.
	State string `json:"state"`
}

// Running reports whether the service is up, or ready to start on demand.
func (s ServiceStatus) Running() bool {
	return s.State == "active" || s.State == "reloading" || s.State == "listening"
}

// ConsoleStatus is what the server's console and its SSH login message
// show: where the panel is, whether Racksail's services run, and the server.
type ConsoleStatus struct {
	Hostname  string          `json:"hostname"`
	Version   string          `json:"version"`
	Addresses []string        `json:"addresses"`
	PanelURLs []string        `json:"panelUrls"`
	Services  []ServiceStatus `json:"services"`
}

// consoleServices are the services the console shows, in its order.
var consoleServices = []ServiceStatus{
	{Name: "Agent", Unit: AgentUnit},
	{Name: "Panel", Unit: PanelUnit, Socket: PanelSocket},
	{Name: "Edge", Unit: EdgeUnit, Socket: EdgeSocket},
}

// GatherStatus reads the console's status from the server. listen is the
// panel's listen address from its settings, such as [::]:8443; a panel that
// listens on every address is reached on each of the server's global ones.
// What can't be read is left out rather than failing the screen, which is
// the first place to look when something is wrong.
func GatherStatus(ctx context.Context, b *system.Backend, version, listen string) ConsoleStatus {
	s := ConsoleStatus{Version: version}
	if name, err := b.Network.Hostname(ctx); err == nil {
		s.Hostname = name
	}
	if ifaces, err := b.Network.Interfaces(ctx); err == nil {
		for _, iface := range ifaces {
			if iface.Type == "loopback" {
				continue
			}
			for _, a := range iface.Addresses {
				p, err := netip.ParsePrefix(a.CIDR)
				if err != nil || !p.Addr().IsGlobalUnicast() {
					continue
				}
				s.Addresses = append(s.Addresses, p.Addr().String())
			}
		}
	}
	// IPv4 first: it's what most people type.
	slices.SortStableFunc(s.Addresses, func(a, b string) int {
		return boolOrder(strings.Contains(a, ":"), strings.Contains(b, ":"))
	})
	s.PanelURLs = panelURLs(listen, s.Addresses)
	for _, svc := range consoleServices {
		svc.State = "unknown"
		if st, err := b.Units.Status(ctx, svc.Unit); err == nil {
			svc.State = st.ActiveState
		}
		if svc.State == "inactive" && svc.Socket != "" {
			if st, err := b.Units.Status(ctx, svc.Socket); err == nil && st.ActiveState == "active" {
				svc.State = "listening"
			}
		}
		s.Services = append(s.Services, svc)
	}
	return s
}

func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// panelURLs are the addresses the panel answers on.
func panelURLs(listen string, addrs []string) []string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		host, port = "", "8443"
	}
	if ip, err := netip.ParseAddr(host); err == nil && !ip.IsUnspecified() {
		return []string{"https://" + net.JoinHostPort(ip.String(), port)}
	}
	if host != "" && host != "::" && host != "0.0.0.0" && net.ParseIP(host) == nil {
		return []string{"https://" + net.JoinHostPort(host, port)}
	}
	var out []string
	for _, a := range addrs {
		out = append(out, "https://"+net.JoinHostPort(a, port))
	}
	return out
}

// serviceWords are the catalog's names of the console's services, and
// what it says when one of them is down.
var serviceWords = map[string][2]string{
	"Agent": {"installer.status.agent", "installer.status.agent_down"},
	"Panel": {"installer.status.panel", "installer.status.panel_down"},
	"Edge":  {"installer.status.edge", "installer.status.edge_down"},
}

// Title is the service's name in the words' language.
func (s ServiceStatus) Title(w Words) string {
	if keys, ok := serviceWords[s.Name]; ok {
		return w.T(keys[0])
	}
	return s.Name
}

// Attention lists what needs looking at, in sentences in the words'
// language.
func (s ConsoleStatus) Attention(w Words) []string {
	var out []string
	if len(s.PanelURLs) == 0 {
		out = append(out, w.T("installer.status.no_address"))
	}
	for _, svc := range s.Services {
		if svc.Running() {
			continue
		}
		key := "installer.status.down"
		if keys, ok := serviceWords[svc.Name]; ok {
			key = keys[1]
		}
		out = append(out, w.T(key, "service", svc.Name, "state", svc.State, "unit", svc.Unit))
	}
	return out
}

// Render writes the status as text in the words' language: the server,
// the panel's addresses and the services, then what needs attention.
func (s ConsoleStatus) Render(w Words) string {
	return strings.Join(s.summary(w), "\n") + "\n" + s.attention(w)
}

// Motd writes the status in the words' language the way the SSH login
// message shows it: the small mark, in the palette's colors at depth,
// beside the server, the panel's addresses and the services, and what
// needs attention below them, where its long lines have the width to
// themselves.
func (s ConsoleStatus) Motd(w Words, pal theme.Console, depth theme.ColorDepth) string {
	mark := strings.Split(strings.TrimRight(pal.Mark(theme.MarkSmall, depth), "\n"), "\n")
	width := theme.MarkWidth(theme.MarkSmall)
	text := s.summary(w)
	var b strings.Builder
	for i := 0; i < len(mark) || i < len(text); i++ {
		left := strings.Repeat(" ", width)
		if i < len(mark) {
			// The mark's lines end where its shapes do.
			drawn := utf8.RuneCountInString(sgrCodes.ReplaceAllString(mark[i], ""))
			left = mark[i] + strings.Repeat(" ", max(0, width-drawn))
		}
		right := ""
		if i < len(text) {
			right = text[i]
		}
		b.WriteString(strings.TrimRight(left+"   "+right, " ") + "\n")
	}
	b.WriteString(s.attention(w))
	return b.String()
}

// sgrCodes are the escape codes that color the mark.
var sgrCodes = lazyregexp.New("\x1b\\[[0-9;]*m")

// summary is the server, the panel's addresses and the services, a line
// each, in the words' language.
func (s ConsoleStatus) summary(w Words) []string {
	runs := w.T("installer.status.runs", "name", s.Hostname, "version", s.Version)
	if s.Hostname == "" {
		runs = w.T("installer.status.runs_unnamed", "version", s.Version)
	}
	lines := []string{runs, ""}
	if len(s.PanelURLs) > 0 {
		lines = append(lines, w.T("installer.status.panel_urls"))
		for _, u := range s.PanelURLs {
			lines = append(lines, "  "+u)
		}
		lines = append(lines, "")
	}
	lines = append(lines, w.T("installer.status.services"))
	// The names line up however long a language's are.
	width := 6
	for _, svc := range s.Services {
		width = max(width, utf8.RuneCountInString(svc.Title(w)))
	}
	for _, svc := range s.Services {
		state := w.T("installer.status.running")
		if svc.State == "listening" {
			state = w.T("installer.status.listening")
		}
		if !svc.Running() {
			state = w.T("installer.status.stopped", "state", svc.State)
		}
		name := svc.Title(w)
		lines = append(lines, "  "+name+strings.Repeat(" ", width-utf8.RuneCountInString(name))+" "+state)
	}
	return lines
}

// attention is what needs looking at under its heading, with a blank line
// before it, or nothing when all is well.
func (s ConsoleStatus) attention(w Words) string {
	att := s.Attention(w)
	if len(att) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n" + w.T("installer.status.attention") + "\n")
	for _, a := range att {
		fmt.Fprintf(&b, "  - %s\n", a)
	}
	return b.String()
}

// QRCode draws a QR code of text with Unicode half blocks, two rows of
// modules to a line of text. The console draws light text on a dark
// background, so the code's light modules, its quiet zone included, are the
// ones drawn: phones then read it as the dark-on-light code it is.
func QRCode(text string) (string, error) {
	code, err := qr.Encode(text, qr.M, qr.Auto)
	if err != nil {
		return "", err
	}
	// The QR standard asks for a margin of four modules; phones miss
	// codes with less.
	const quiet = 4
	size := code.Bounds().Dx()
	light := func(x, y int) bool {
		x, y = x-quiet, y-quiet
		if x < 0 || y < 0 || x >= size || y >= size {
			return true
		}
		r, _, _, _ := code.At(x, y).RGBA()
		return r > 0x7fff
	}
	var b strings.Builder
	total := size + 2*quiet
	for y := 0; y < total; y += 2 {
		for x := 0; x < total; x++ {
			top, bottom := light(x, y), y+1 < total && light(x, y+1)
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}
