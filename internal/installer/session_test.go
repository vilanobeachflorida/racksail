package installer

import (
	"context"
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
