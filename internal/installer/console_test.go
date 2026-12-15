package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/usb"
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

// The server's screen says what a server that runs from a USB stick waits
// for, with the code of the page about it.
func TestWaitingStatus(t *testing.T) {
	m := sim.New(sim.Options{Hostname: "nas", Stick: true})
	b := m.Backend()
	ctx := t.Context()
	disks, err := b.Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	there := usb.PoolDisk{Serial: disks[0].Serial, Model: disks[0].Model}
	gone := func(n int) []usb.PoolDisk {
		out := []usb.PoolDisk{there}
		for i := range n {
			out = append(out, usb.PoolDisk{Serial: fmt.Sprintf("WD-WX12D500%d", i), Model: "WDC WD80EFAX"})
		}
		return out
	}
	for name, c := range map[string]struct {
		st      usb.State
		want    []string
		without string
	}{
		"new":      {usb.State{Phase: usb.PhaseNew}, nil, ""},
		"ready":    {usb.State{Phase: usb.PhaseReady, Pool: &usb.Pool{Name: "tank", Disks: gone(1)}}, nil, ""},
		"one disk": {usb.State{Phase: usb.PhaseWaiting, Pool: &usb.Pool{Name: "tank", Disks: gone(1)}}, []string{"the pool tank isn't there", "Missing: WDC WD80EFAX, serial number ending in 5000. "}, there.Serial},
		"five disks": {usb.State{Phase: usb.PhaseWaiting, Pool: &usb.Pool{Name: "tank", Disks: gone(5)}},
			[]string{"ending in 5001; 3 more disks. Once"}, "WD-WX12D5000"},
		"back":       {usb.State{Phase: usb.PhaseWaiting, Pool: &usb.Pool{Name: "tank", Disks: gone(0)}}, []string{"All of its disks are connected now"}, ""},
		"unusable":   {usb.State{Phase: usb.PhaseWaiting, Problem: "bad superblock", Pool: &usb.Pool{Name: "tank"}}, []string{"the pool tank can't be used: bad superblock"}, ""},
		"unreadable": {usb.State{Phase: usb.PhaseWaiting, Problem: "they are damaged"}, []string{"USB stick can't be read: they are damaged"}, ""},
	} {
		raw, err := json.Marshal(c.st)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Files.WriteFile(ctx, system.StickStateFile, raw, 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		s := GatherStatus(ctx, b, "1.4.0", "[::]:8443")
		text := s.Render(Words{})
		if waits := c.st.Phase == usb.PhaseWaiting; (s.Waiting != nil) != waits || waits != strings.Contains(text, "runs without its data") {
			t.Errorf("%s: %+v, and it says %q", name, s.Waiting, text)
		}
		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q lacks %q", name, text, want)
			}
		}
		if c.without != "" && strings.Contains(text, c.without) {
			t.Errorf("%s: %q has a whole serial number", name, text)
		}
	}

	// The page's code is another than the one for the first admin.
	for file, code := range map[string]string{SetupCodeFile: "SETUP", WaitingCodeFile: "WAITS"} {
		if err := simWrite(ctx, b.Files, "/var/lib/racksail/"+file, []byte(code+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := (ConsoleStatus{}).ReadCode(ctx, b, "/var/lib/racksail"); code != "SETUP" {
		t.Errorf("the screen shows the code %q", code)
	}
	if code := (ConsoleStatus{Waiting: &WaitingStatus{}}).ReadCode(ctx, b, "/var/lib/racksail"); code != "WAITS" {
		t.Errorf("while it waits, the screen shows the code %q", code)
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
