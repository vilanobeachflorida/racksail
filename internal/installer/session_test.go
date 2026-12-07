package installer

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The keyboard screen's layout reaches the console through the agent, and
// a serial console, whose keyboard is at the other end, is left alone.
func TestSetKeyboardLoadsTheLayoutOnTheConsole(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	var ran []string
	record := func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		ran = append(ran, cmd.Path+" "+strings.Join(cmd.Args, " "))
		return system.Output{Stdout: []byte("keymaps 0-127\n")}, nil
	}
	m.SetProgram("/usr/bin/ckbcomp", record)
	m.SetProgram("/usr/bin/loadkeys", record)
	s, err := NewSession(ctx, m.Backend(), ImageSource)
	if err != nil {
		t.Fatal(err)
	}
	s.Console = "ttyS0"
	if err := s.SetKeyboard(ctx, "fr"); err != nil || len(ran) != 0 {
		t.Errorf("serial console: %v, ran %q", err, ran)
	}
	s.Console = "tty1"
	if err := s.SetKeyboard(ctx, "fr-latin9"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, "; ") != "/usr/bin/ckbcomp -layout fr -variant latin9; /usr/bin/loadkeys " {
		t.Errorf("ran %q", ran)
	}
	if err := s.SetKeyboard(ctx, "not a layout"); err == nil {
		t.Error("a layout that isn't one was loaded")
	}
}

// A session keeps the consoles the image was started with, from its kernel
// command line, for the server it installs; a machine that doesn't say has
// none to keep.
func TestSessionKeepsTheImagesConsoles(t *testing.T) {
	ctx := context.Background()
	m, err := SimulatedImage()
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSession(ctx, m.Backend(), ImageSource)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ttyS0,115200n8", "tty0"}; !slices.Equal(s.Options.Consoles, want) {
		t.Errorf("consoles = %q, want %q", s.Options.Consoles, want)
	}
	if err := m.Backend().Files.WriteFile(ctx, "/proc/cmdline", []byte("boot=live console=tty0 console=ttyAMA0,115200n8\n"), 0o444, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if s, err = NewSession(ctx, m.Backend(), ImageSource); err != nil || !slices.Equal(s.Options.Consoles, []string{"tty0", "ttyAMA0,115200n8"}) {
		t.Errorf("arm64's consoles = %q, %v", s.Options.Consoles, err)
	}
	if s, err = NewSession(ctx, sim.New(sim.Options{}).Backend(), ImageSource); err != nil || s.Options.Consoles != nil {
		t.Errorf("without a kernel command line: %q, %v", s.Options.Consoles, err)
	}
}
