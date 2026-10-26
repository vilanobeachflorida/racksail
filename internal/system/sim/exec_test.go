package sim

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A program's output can go to a file the agent opens for it, whole,
// however much the output cap would keep.
func TestStdoutFile(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	m.SetProgram("/usr/bin/dump", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: bytes.Repeat([]byte("x"), 1000), Stderr: []byte("done")}, nil
	})
	b := m.Backend()
	for _, dir := range []string{"/srv/racksail", "/srv/racksail/dumps"} {
		if err := b.Files.Mkdir(ctx, dir, 0o750, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	out, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/dump", StdoutFile: "/srv/racksail/dumps/a.sql", MaxOutput: 10})
	if err != nil || len(out.Stdout) != 0 || string(out.Stderr) != "done" {
		t.Fatalf("run = %q %q, %v", out.Stdout, out.Stderr, err)
	}
	data, err := b.Files.ReadFile(ctx, "/srv/racksail/dumps/a.sql", 0)
	if err != nil || len(data) != 1000 {
		t.Errorf("the file has %d bytes, %v", len(data), err)
	}
	if _, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/dump", StdoutFile: "dumps/a.sql"}); err == nil {
		t.Error("a relative output file should be refused")
	}
}
