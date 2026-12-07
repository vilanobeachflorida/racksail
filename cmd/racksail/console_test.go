package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

func TestConsoleAndMotd(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "racksail.toml")
	if err := os.WriteFile(cfg, []byte("[panel]\nlisten = \"[::]:9443\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := consoleStatus{SetupCode: "4KQ7-M2XD"}
	if screen := consoleScreen(installer.English(), s); !strings.Contains(screen, "    4KQ7-M2XD\n") || !strings.Contains(screen, "no network address") {
		t.Errorf("screen = %s", screen)
	}
	if strings.Contains(s.Render(), "4KQ7") {
		t.Error("the setup code is for the server's own screen only, never for SSH logins")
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
	out, err = run(t, "motd", "--sim", "--config", cfg)
	if err != nil || !strings.Contains(out, "The panel:") || strings.Contains(out, "█") {
		t.Errorf("motd = %s, %v", out, err)
	}
}
