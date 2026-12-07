package installer

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

func TestConsoleStatusGolden(t *testing.T) {
	s := ConsoleStatus{
		Hostname: "web1", Version: "1.4.0",
		Addresses: []string{"203.0.113.10", "2001:db8::10"},
		PanelURLs: panelURLs("[::]:8443", []string{"203.0.113.10", "2001:db8::10"}),
		Services:  []ServiceStatus{{Name: "Agent", Unit: AgentUnit, State: "active"}, {Name: "Panel", Unit: PanelUnit, State: "failed"}, {Name: "Edge", Unit: EdgeUnit, State: "active"}},
	}
	golden(t, "console-status", []byte(s.Render(Words{})))
	// SSH logins show the small mark beside it, without color where the
	// login message has none.
	golden(t, "motd", []byte(s.Motd(Words{}, theme.Default().Console, theme.NoColor)))
	colored := s.Motd(Words{}, theme.Default().Console, theme.TrueColor)
	if plain := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(colored, ""); !strings.Contains(colored, "\x1b[38;2;") || plain != s.Motd(Words{}, theme.Default().Console, theme.NoColor) {
		t.Errorf("in color, the login message is laid out apart from it:\n%s", colored)
	}

	s.Services[1].State = "active"
	if att := s.Attention(Words{}); len(att) != 0 {
		t.Errorf("attention = %q", att)
	}
	s.PanelURLs = nil
	if att := s.Attention(Words{}); len(att) != 1 || !strings.Contains(att[0], "no network address") {
		t.Errorf("attention = %q", att)
	}
}

func TestPanelURLs(t *testing.T) {
	addrs := []string{"203.0.113.10", "2001:db8::10"}
	cases := map[string][]string{
		"[::]:8443":            {"https://203.0.113.10:8443", "https://[2001:db8::10]:8443"},
		"0.0.0.0:9443":         {"https://203.0.113.10:9443", "https://[2001:db8::10]:9443"},
		":8443":                {"https://203.0.113.10:8443", "https://[2001:db8::10]:8443"},
		"203.0.113.10:8443":    {"https://203.0.113.10:8443"},
		"panel.example.test:1": {"https://panel.example.test:1"},
	}
	for listen, want := range cases {
		if got := panelURLs(listen, addrs); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", listen, got, want)
		}
	}
}

func TestGatherStatusOnTheSimulatedServer(t *testing.T) {
	m := sim.New(sim.Options{Hostname: "web1"})
	s := GatherStatus(context.Background(), m.Backend(), "1.4.0", "[::]:8443")
	if s.Hostname != "web1" || len(s.PanelURLs) == 0 || !strings.HasPrefix(s.PanelURLs[0], "https://") || strings.Contains(s.PanelURLs[0], "[") {
		t.Errorf("status = %+v", s)
	}
	if len(s.Services) != 3 || s.Services[1].Unit != PanelUnit || s.Services[2].State != "listening" || !s.Services[2].Running() {
		t.Errorf("services = %+v", s.Services)
	}
}

func TestQRCode(t *testing.T) {
	code, err := QRCode("https://203.0.113.10:8443")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(code, "\n"), "\n")
	// A version 2 code is 25 modules wide, with four of quiet zone each side.
	width := len([]rune(lines[0]))
	if width != 33 || len(lines) != 17 {
		t.Errorf("the code is %d wide and %d lines tall:\n%s", width, len(lines), code)
	}
	if strings.Trim(lines[0], "█") != "" {
		t.Errorf("the quiet zone isn't light:\n%s", code)
	}
	for _, l := range lines {
		if len([]rune(l)) != width {
			t.Fatalf("ragged line %q", l)
		}
	}
}
