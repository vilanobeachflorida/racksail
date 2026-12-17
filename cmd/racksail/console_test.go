package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

func TestConsoleAndMotd(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "racksail.toml")
	if err := os.WriteFile(cfg, []byte("[panel]\nlisten = \"[::]:9443\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := consoleStatus{Code: "4KQ7-M2XD"}
	if screen := consoleScreen(s, true); !strings.Contains(screen, "    4KQ7-M2XD\n") || !strings.Contains(screen, "no network address") {
		t.Errorf("screen = %s", screen)
	}
	if strings.Contains(s.Render(s.Words), "4KQ7") {
		t.Error("the setup code is for the server's own screen only, never for SSH logins")
	}
	s.PanelURLs, s.Waiting = []string{"https://203.0.113.10:9443"}, &installer.WaitingStatus{Pool: "tank"}
	screen := consoleScreen(s, true)
	if !strings.Contains(screen, "in a browser to see what is missing") || !strings.Contains(screen, "starts it without its pool:\n\n    4KQ7-M2XD\n") ||
		!strings.Contains(screen, "the pool tank wasn't there") || !strings.Contains(screen, "█") {
		t.Errorf("without its data the server's screen says:\n%s", screen)
	}
	if screen := consoleScreen(s, false); strings.ContainsAny(screen, "█▀▄") || !strings.Contains(screen, "https://203.0.113.10:9443") {
		t.Errorf("a screen that can't draw the code says:\n%s", screen)
	}
	out, err := run(t, "console", "--once", "--sim", "--config", cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"in a browser to manage this server", ":9443", "█", "Services:", "Alt+F2"} {
		if !strings.Contains(out, want) {
			t.Errorf("the console lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[2J") {
		t.Error("--once draws without clearing the screen")
	}
	// The console's code is for its own screen; SSH logins get the small
	// mark beside the status instead.
	shown := strings.Split(out, "\n")
	i := slices.IndexFunc(shown, func(l string) bool { return strings.HasPrefix(l, "Open ") })
	url, _, _ := strings.Cut(strings.TrimPrefix(shown[max(i, 0)], "Open "), " ")
	code, err := installer.QRCode(url)
	if i < 0 || err != nil {
		t.Fatalf("the console names no address to scan: %v\n%s", err, out)
	}
	out, err = run(t, "motd", "--sim", "--config", cfg)
	if err != nil || !strings.Contains(out, "The panel:") || strings.Contains(out, strings.SplitN(code, "\n", 2)[0]) {
		t.Errorf("motd = %s, %v", out, err)
	}
	mark := strings.Split(strings.TrimRight(theme.Default().Console.Mark(theme.MarkSmall, theme.NoColor), "\n"), "\n")
	if lines := strings.Split(out, "\n"); len(lines) < 2 || !strings.HasPrefix(lines[1], mark[0]) || !strings.Contains(lines[1], "runs Racksail") {
		t.Errorf("the login message doesn't start with the mark beside the server:\n%s", out)
	}
}
