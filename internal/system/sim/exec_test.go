package sim

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A program's output can go to a writer the caller opened, whole, however
// much the output cap would keep, and a writer that fails fails the run.
func TestStdout(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	m.SetProgram("/usr/bin/dump", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: bytes.Repeat([]byte("x"), 1000), Stderr: []byte("done")}, nil
	})
	b := m.Backend()
	var dump bytes.Buffer
	out, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/dump", Stdout: &dump, MaxOutput: 10})
	if err != nil || len(out.Stdout) != 0 || string(out.Stderr) != "done" {
		t.Fatalf("run = %q %q, %v", out.Stdout, out.Stderr, err)
	}
	if dump.Len() != 1000 {
		t.Errorf("the writer has %d bytes", dump.Len())
	}
	if _, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/dump", Stdout: failingWriter{}}); err == nil {
		t.Error("a writer that fails should fail the run")
	}
}

// failingWriter fails every write, as a full disk does.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }
