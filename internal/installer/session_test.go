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

// The session keeps the consoles and the basic graphics the image was
// started with, and which of its serial ports the machine lacks, which
// the new system's GRUB isn't set up on.
func TestNewSessionReadsTheConsoles(t *testing.T) {
	ctx := context.Background()
	for typ, absent := range map[string][]string{"4\n": nil, "0\n": {"ttyS0"}} {
		m := sim.New(sim.Options{})
		files := m.Backend().Files
		if err := simWrite(ctx, files, "/proc/cmdline", []byte("BOOT_IMAGE=/live/vmlinuz boot=live nomodeset console=ttyS0,115200n8 console=tty0\n"), 0o444); err != nil {
			t.Fatal(err)
		}
		if err := simWrite(ctx, files, "/sys/class/tty/ttyS0/type", []byte(typ), 0o444); err != nil {
			t.Fatal(err)
		}
		s, err := NewSession(ctx, m.Backend(), ImageSource)
		if err != nil {
			t.Fatal(err)
		}
		if o := s.Options; !slices.Equal(o.Consoles, []string{"ttyS0,115200n8", "tty0"}) || !o.BasicGraphics || !slices.Equal(o.AbsentPorts, absent) {
			t.Errorf("ttyS0 of type %q: %+v", strings.TrimSpace(typ), o)
		}
	}
}
